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
// when the job started belong to someone else: they are never committed, and
// a job that changes one of them fails instead.

// gitSnapshot records the repository state before a run.
type gitSnapshot struct {
	root  string            // repository top level
	dirty map[string]string // path (relative to root, slash-separated) -> content hash
}

// commitResult is what the worker adds to the job result.
type commitResult struct {
	SHA   string   `json:"sha,omitempty"`
	Paths []string `json:"paths"`
}

type dirtyOverlap struct{ paths []string }

func (d *dirtyOverlap) Error() string {
	return "the job changed files that already had uncommitted changes when it started: " + strings.Join(d.paths, ", ")
}

func runGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--literal-pathspecs", "-C", dir}, args...)...)
	cmd.Env = append(childEnv(), "GIT_TERMINAL_PROMPT=0")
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
	snap := gitSnapshot{root: root, dirty: map[string]string{}}
	for _, p := range paths {
		snap.dirty[p] = contentHash(root, p)
	}
	return snap, nil
}

// commitJob commits the paths inside workdir that the job changed. It returns
// a *dirtyOverlap, and commits nothing, if the job changed a path that was
// already dirty at the snapshot.
func commitJob(ctx context.Context, snap gitSnapshot, workdir, title, jobID string) (commitResult, error) {
	res := commitResult{Paths: []string{}}
	now, err := changedPaths(ctx, snap.root)
	if err != nil {
		return res, err
	}
	still := map[string]bool{}
	overlap := []string{}
	for _, p := range now {
		still[p] = true
		if h, was := snap.dirty[p]; was {
			if contentHash(snap.root, p) != h {
				overlap = append(overlap, p)
			}
			continue
		}
		if inWorkdir(snap.root, workdir, p) && !slices.Contains(res.Paths, p) {
			res.Paths = append(res.Paths, p)
		}
	}
	for p := range snap.dirty {
		if !still[p] { // committed, reverted or otherwise resolved by the job
			overlap = append(overlap, p)
		}
	}
	if len(overlap) > 0 {
		slices.Sort(overlap)
		return commitResult{Paths: []string{}}, &dirtyOverlap{paths: overlap}
	}
	if len(res.Paths) == 0 {
		return res, nil
	}
	slices.Sort(res.Paths)
	if _, err := runGit(ctx, snap.root, append([]string{"add", "-A", "--"}, res.Paths...)...); err != nil {
		return res, err
	}
	subject := strings.TrimSpace(title)
	if subject == "" {
		subject = "job " + jobID
	}
	msg := "ajq: " + subject + "\n\nAjq-Job: " + jobID + "\n"
	if _, err := runGit(ctx, snap.root, append([]string{"commit", "-q", "--no-verify", "-m", msg, "--"}, res.Paths...)...); err != nil {
		return res, err
	}
	out, err := runGit(ctx, snap.root, "rev-parse", "HEAD")
	if err != nil {
		return res, err
	}
	res.SHA = strings.TrimSpace(string(out))
	return res, nil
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
	Root  string            `json:"root"`
	Dirty map[string]string `json:"dirty"`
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
			return gitSnapshot{root: saved.Root, dirty: saved.Dirty}, nil
		}
	}
	snap, err := snapshotGit(ctx, workdir)
	if err != nil {
		return snap, err
	}
	b, err := json.Marshal(savedSnapshot{Root: snap.root, Dirty: snap.dirty})
	if err != nil {
		return snap, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return snap, err
	}
	return snap, os.WriteFile(path, b, 0o600)
}
