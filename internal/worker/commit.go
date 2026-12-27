package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// A job marked "commit" (store.OpCommit) has its changes committed by the
// worker after a successful run (ADR-0017). Files that were already changed
// when the job started ("existing changes": the user's work, or an earlier
// job's leftovers) are handled as the agent decides in its AJQ-COMMIT line:
// included in the commit, or left in the working tree. In a file that is
// left, only the job's own hunks are committed; the job fails with
// dirty_overlap only when they cannot be separated from the existing ones.

// maxSnapshotFile is the largest existing change whose content is kept so
// that the job's hunks can be separated from it.
const maxSnapshotFile = 4 << 20

// gitSnapshot records the repository state before a run.
type gitSnapshot struct {
	root    string            // repository top level
	dirty   map[string]string // path (relative to root, slash-separated) -> content hash
	content map[string][]byte // path -> content at the snapshot (absent: missing or too large)
}

// commitDecision is the agent's choice for the existing changes.
type commitDecision struct {
	Include []string    `json:"include"`
	Leave   []leaveNote `json:"leave"`
}

type leaveNote struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

const (
	commitJobOnly      = "job_only"      // existing changes stay in the working tree
	commitWithExisting = "with_existing" // some existing changes were committed too
	reasonNotStated    = "not stated by the agent"
)

// commitResult is what the worker adds to the job result.
type commitResult struct {
	SHA              string      `json:"sha,omitempty"`
	Paths            []string    `json:"paths"`
	Mode             string      `json:"mode,omitempty"`
	IncludedExisting []string    `json:"included_existing"`
	LeftExisting     []leaveNote `json:"left_existing"`
}

type dirtyOverlap struct{ paths []string }

func (d *dirtyOverlap) Error() string {
	return "the job's changes could not be separated from changes that already existed when it started: " + strings.Join(d.paths, ", ")
}

// parseCommitDecision takes the agent's AJQ-COMMIT line, if its answer ends
// with one, and returns the answer without it.
func parseCommitDecision(text string) (string, commitDecision, bool) {
	v := strings.TrimRight(text, "\r\n")
	i := strings.LastIndexByte(v, '\n') + 1
	line := strings.TrimSpace(v[i:])
	const prefix = "AJQ-COMMIT:"
	if !strings.HasPrefix(line, prefix) {
		return text, commitDecision{}, false
	}
	var d commitDecision
	if err := json.Unmarshal([]byte(strings.TrimSpace(line[len(prefix):])), &d); err != nil {
		return text, commitDecision{}, false
	}
	return strings.TrimRight(v[:i], "\r\n"), d, true
}

func runGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return runGitWith(ctx, dir, nil, nil, args...)
}

// runGitWith runs git with extra environment variables and standard input.
func runGitWith(ctx context.Context, dir string, env []string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--literal-pathspecs", "-C", dir}, args...)...)
	cmd.Env = append(append(childEnv(), "GIT_TERMINAL_PROMPT=0"), env...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// changedPaths lists every path git reports as changed, staged or untracked.
func changedPaths(ctx context.Context, root string) ([]string, error) {
	out, err := runGit(ctx, root, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var paths []string
	fields := strings.Split(string(out), "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		paths = append(paths, f[3:])
		if f[0] == 'R' || f[0] == 'C' { // the next field is the original path
			i++
			if i < len(fields) && fields[i] != "" {
				paths = append(paths, fields[i])
			}
		}
	}
	return paths, nil
}

func contentHash(root, rel string) string {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "missing"
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func snapshotGit(ctx context.Context, workdir string) (gitSnapshot, error) {
	out, err := runGit(ctx, workdir, "rev-parse", "--show-toplevel")
	if err != nil {
		return gitSnapshot{}, err
	}
	root := filepath.Clean(strings.TrimSpace(string(out)))
	paths, err := changedPaths(ctx, root)
	if err != nil {
		return gitSnapshot{}, err
	}
	snap := gitSnapshot{root: root, dirty: map[string]string{}, content: map[string][]byte{}}
	for _, p := range paths {
		snap.dirty[p] = contentHash(root, p)
		full := filepath.Join(root, filepath.FromSlash(p))
		if fi, err := os.Stat(full); err == nil && fi.Mode().IsRegular() && fi.Size() <= maxSnapshotFile {
			if b, err := os.ReadFile(full); err == nil {
				snap.content[p] = b
			}
		}
	}
	return snap, nil
}

// commitJob commits the job's changes inside workdir, as decided in d for
// the existing changes. It returns a *dirtyOverlap, and commits nothing, if
// the job's changes to an existing change cannot be separated from it.
func commitJob(ctx context.Context, snap gitSnapshot, workdir, title, jobID string, d commitDecision) (commitResult, error) {
	res := commitResult{Paths: []string{}, IncludedExisting: []string{}, LeftExisting: []leaveNote{}}
	now, err := changedPaths(ctx, snap.root)
	if err != nil {
		return res, err
	}
	present := map[string]bool{}
	for _, p := range now {
		present[p] = true
	}
	include := map[string]bool{}
	for _, p := range d.Include {
		include[filepath.ToSlash(filepath.Clean(p))] = true
	}
	reasons := map[string]string{}
	for _, l := range d.Leave {
		reasons[filepath.ToSlash(filepath.Clean(l.Path))] = strings.TrimSpace(l.Reason)
	}
	leave := func(p string) {
		r := reasons[p]
		if r == "" {
			r = reasonNotStated
		}
		res.LeftExisting = append(res.LeftExisting, leaveNote{Path: p, Reason: r})
	}

	var whole []string           // staged as they are in the working tree
	split := map[string][]byte{} // only the job's hunks: content to stage
	var overlap []string
	for _, p := range now {
		if _, existing := snap.dirty[p]; !existing && inWorkdir(snap.root, workdir, p) && !slices.Contains(whole, p) {
			whole = append(whole, p)
		}
	}
	existing := make([]string, 0, len(snap.dirty))
	for p := range snap.dirty {
		existing = append(existing, p)
	}
	slices.Sort(existing)
	for _, p := range existing {
		touched := !present[p] || contentHash(snap.root, p) != snap.dirty[p]
		switch {
		case include[p] && inWorkdir(snap.root, workdir, p):
			if present[p] {
				whole = append(whole, p)
				res.IncludedExisting = append(res.IncludedExisting, p)
			}
		case !touched:
			leave(p)
		case !present[p]: // the job committed or reverted an existing change
			overlap = append(overlap, p)
		default:
			merged, ok := jobHunks(ctx, snap, p)
			if !ok {
				overlap = append(overlap, p)
				continue
			}
			split[p] = merged
			leave(p)
		}
	}
	if len(overlap) > 0 {
		return commitResult{Paths: []string{}, IncludedExisting: []string{}, LeftExisting: []leaveNote{}}, &dirtyOverlap{paths: overlap}
	}
	res.Paths = append(res.Paths, whole...)
	for p := range split {
		res.Paths = append(res.Paths, p)
	}
	slices.Sort(res.Paths)
	res.Mode = commitJobOnly
	if len(res.IncludedExisting) > 0 {
		res.Mode = commitWithExisting
	}
	if len(res.Paths) == 0 {
		return res, nil
	}
	sha, err := writeCommit(ctx, snap.root, whole, split, commitMessage(title, jobID, res))
	if err != nil {
		return res, err
	}
	res.SHA = sha
	return res, nil
}

// jobHunks returns the HEAD content of p plus only the job's hunks, or false
// if they cannot be separated from the existing change. The check is exact:
// the existing change applied on top must give the working tree back.
func jobHunks(ctx context.Context, snap gitSnapshot, p string) ([]byte, bool) {
	pre, ok := snap.content[p]
	if !ok {
		return nil, false
	}
	head, err := runGit(ctx, snap.root, "show", "HEAD:"+p)
	if err != nil { // not in HEAD: nothing to split against
		return nil, false
	}
	now, err := os.ReadFile(filepath.Join(snap.root, filepath.FromSlash(p)))
	if err != nil {
		return nil, false
	}
	merged, ok := mergeFile(ctx, snap.root, head, pre, now) // HEAD + (pre -> now)
	if !ok {
		return nil, false
	}
	back, ok := mergeFile(ctx, snap.root, merged, head, pre) // + (HEAD -> pre)
	if !ok || !bytes.Equal(back, now) {
		return nil, false
	}
	return merged, true
}

// mergeFile applies the change from base to other onto current (git
// merge-file). It returns false on a conflict or a binary file.
func mergeFile(ctx context.Context, dir string, current, base, other []byte) ([]byte, bool) {
	tmp, err := os.MkdirTemp("", "ajq-merge-")
	if err != nil {
		return nil, false
	}
	defer os.RemoveAll(tmp)
	names := []string{"current", "base", "other"}
	for i, b := range [][]byte{current, base, other} {
		if err := os.WriteFile(filepath.Join(tmp, names[i]), b, 0o600); err != nil {
			return nil, false
		}
	}
	out, err := runGit(ctx, dir, "merge-file", "-p", filepath.Join(tmp, "current"), filepath.Join(tmp, "base"), filepath.Join(tmp, "other"))
	if err != nil { // a conflict count or an error
		return nil, false
	}
	return out, true
}

func commitMessage(title, jobID string, res commitResult) string {
	subject := strings.TrimSpace(title)
	if subject == "" {
		subject = "job " + jobID
	}
	var b strings.Builder
	b.WriteString("ajq: " + subject + "\n\n")
	if len(res.IncludedExisting) > 0 {
		b.WriteString("Existing changes included: " + strings.Join(res.IncludedExisting, ", ") + "\n")
	}
	if len(res.LeftExisting) > 0 {
		left := make([]string, len(res.LeftExisting))
		for i, l := range res.LeftExisting {
			left[i] = l.Path
		}
		b.WriteString("Existing changes left: " + strings.Join(left, ", ") + "\n")
	}
	if len(res.IncludedExisting) > 0 || len(res.LeftExisting) > 0 {
		b.WriteString("\n")
	}
	b.WriteString("Ajq-Commit-Mode: " + res.Mode + "\nAjq-Job: " + jobID + "\n")
	return b.String()
}

// writeCommit builds the commit in a temporary index, so the user's own
// staged changes are not swept in, then moves HEAD and refreshes the
// committed paths in the real index.
func writeCommit(ctx context.Context, root string, whole []string, split map[string][]byte, msg string) (string, error) {
	tmp, err := os.MkdirTemp("", "ajq-index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}
	headOut, err := runGit(ctx, root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", err
	}
	head := strings.TrimSpace(string(headOut))
	if _, err := runGitWith(ctx, root, env, nil, "read-tree", head); err != nil {
		return "", err
	}
	if len(whole) > 0 {
		if _, err := runGitWith(ctx, root, env, nil, append([]string{"add", "-A", "--"}, whole...)...); err != nil {
			return "", err
		}
	}
	paths := slices.Clone(whole)
	for p, content := range split {
		blob, err := runGitWith(ctx, root, env, content, "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		mode := "100644"
		if out, err := runGit(ctx, root, "ls-tree", head, "--", p); err == nil && len(out) > 6 {
			mode = string(out[:6])
		}
		info := mode + "," + strings.TrimSpace(string(blob)) + "," + p
		if _, err := runGitWith(ctx, root, env, nil, "update-index", "--add", "--cacheinfo", info); err != nil {
			return "", err
		}
		paths = append(paths, p)
	}
	tree, err := runGitWith(ctx, root, env, nil, "write-tree")
	if err != nil {
		return "", err
	}
	return finishCommit(ctx, root, head, strings.TrimSpace(string(tree)), msg, paths)
}

func finishCommit(ctx context.Context, root, head, tree, msg string, paths []string) (string, error) {
	out, err := runGitWith(ctx, root, nil, []byte(msg), "commit-tree", tree, "-p", head, "-F", "-")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(out))
	if _, err := runGit(ctx, root, "update-ref", "-m", "ajq: commit job", "HEAD", sha, head); err != nil {
		return "", err
	}
	if _, err := runGit(ctx, root, append([]string{"reset", "-q", "--"}, paths...)...); err != nil {
		return "", err
	}
	return sha, nil
}

// inWorkdir reports whether rel (relative to the repository root) lies in workdir.
func inWorkdir(root, workdir, rel string) bool {
	wd, err := filepath.Abs(workdir)
	if err != nil {
		return false
	}
	if real, err := filepath.EvalSymlinks(wd); err == nil {
		wd = real
	}
	return inside(wd, filepath.Join(root, filepath.FromSlash(rel)))
}

var errNotRepo = errors.New("not a git repository")

// savedSnapshot is the file form of gitSnapshot.
type savedSnapshot struct {
	Root    string            `json:"root"`
	Dirty   map[string]string `json:"dirty"`
	Content map[string][]byte `json:"content,omitempty"`
}

// jobSnapshot returns the starting state of the job's first attempt on this
// worker. The first attempt records it in path; a retry reads it back, so the
// files an earlier attempt left behind count as the job's own work rather
// than as someone else's uncommitted changes.
func jobSnapshot(ctx context.Context, workdir, path string) (gitSnapshot, error) {
	if b, err := os.ReadFile(path); err == nil {
		var saved savedSnapshot
		if err := json.Unmarshal(b, &saved); err == nil && saved.Root != "" {
			if saved.Dirty == nil {
				saved.Dirty = map[string]string{}
			}
			if saved.Content == nil {
				saved.Content = map[string][]byte{}
			}
			return gitSnapshot{root: saved.Root, dirty: saved.Dirty, content: saved.Content}, nil
		}
	}
	snap, err := snapshotGit(ctx, workdir)
	if err != nil {
		return snap, err
	}
	b, err := json.Marshal(savedSnapshot{Root: snap.root, Dirty: snap.dirty, Content: snap.content})
	if err != nil {
		return snap, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return snap, err
	}
	return snap, os.WriteFile(path, b, 0o600)
}
