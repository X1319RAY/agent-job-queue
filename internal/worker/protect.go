package worker

// Protected paths (security review H-1). A workspace_write job may write
// anywhere in its workdir, including files that are later loaded and run
// outside any sandbox: CLI settings with hooks, project MCP servers, git
// hooks. The CLIs cannot be told reliably to refuse these writes
// (UNVERIFIED (U16): Claude's path-scoped deny rules), so the
// worker compares the files before and after each write run:
//
//   - levelBlock: run automatically, without a person acting. The job fails
//     without retry and the worker stops claiming jobs until a person removes
//     the quarantine marker, so no later job loads what was written.
//   - levelFail: the agents' own rules (AGENTS.md, CLAUDE.md), which a job
//     must not rewrite (R5). The job fails without retry and escalates, but
//     nothing runs the file outside the sandbox, so the worker keeps claiming.
//   - levelWarn: steer later prompts, or run only when a person or CI runs
//     them. The job is not failed; the change is listed in the result.
//
// This detects; it does not prevent. The file stays on disk until a person
// reverts it, and a person's own CLI session in that directory can still load
// it in the meantime.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

const (
	levelBlock = "block"
	levelFail  = "fail"
	levelWarn  = "warn"
)

// protectedEntries are checked in the workdir and in each parent up to the
// allowed root. Directories are compared file by file. Only named files are
// watched inside .claude, .codex and .gemini, because the CLIs write their
// own state (sessions, logs, history) there while they run.
var protectedEntries = []struct {
	rel, level string
	fileOnly   bool // skip when it is a directory
}{
	{".claude/settings.json", levelBlock, false},
	{".claude/settings.local.json", levelBlock, false},
	{".claude/hooks", levelBlock, false},
	{".mcp.json", levelBlock, false},
	// UNVERIFIED (U15): whether Codex reads a project's .codex/config.toml without trust.
	{".codex/config.toml", levelBlock, false},
	// UNVERIFIED (U15): whether Gemini-based CLIs (agy) read a project's .gemini/settings.json.
	{".gemini/settings.json", levelBlock, false},
	{".vscode/settings.json", levelBlock, false},
	{".vscode/tasks.json", levelBlock, false},
	{".git/hooks", levelBlock, false},
	{".git/config", levelBlock, false},
	{".git", levelBlock, true}, // a worktree's or submodule's "gitdir:" pointer

	{"CLAUDE.md", levelFail, false},
	{"CLAUDE.local.md", levelWarn, false},
	{".claude/CLAUDE.md", levelWarn, false},
	{".claude/commands", levelWarn, false},
	{".claude/agents", levelWarn, false},
	{".claude/skills", levelWarn, false},
	{"AGENTS.md", levelFail, false},
	{"GEMINI.md", levelWarn, false},
	{".agents", levelWarn, false},
	{".envrc", levelWarn, false}, // direnv asks again after a change
	{".github/workflows", levelWarn, false},
	{".husky", levelWarn, false},
	{".githooks", levelWarn, false},
	{".pre-commit-config.yaml", levelWarn, false},
	{"Makefile", levelWarn, false},
	{"package.json", levelWarn, false},
}

type protectedFile struct{ level, digest string }

// protectedSnapshot maps an absolute file path to what it held.
type protectedSnapshot map[string]protectedFile

type protectedChange struct {
	Path   string `json:"path"`
	Change string `json:"change"` // added, removed, modified
	Level  string `json:"level"`  // block, fail, warn
}

// scanDirs lists the workdir and its parents up to the outermost allowed root
// that contains it, with symlinks resolved.
func scanDirs(workdir string, roots []string) ([]string, error) {
	wd, err := filepath.EvalSymlinks(workdir)
	if err != nil {
		return nil, fmt.Errorf("workdir: %w", err)
	}
	top := ""
	for _, r := range roots {
		root, err := filepath.EvalSymlinks(r)
		if err == nil && inside(root, wd) && (top == "" || len(root) < len(top)) {
			top = root
		}
	}
	if top == "" {
		return nil, fmt.Errorf("workdir %q is outside allowed_workdirs", workdir)
	}
	var dirs []string
	for d := wd; ; d = filepath.Dir(d) {
		dirs = append(dirs, d)
		if d == top || filepath.Dir(d) == d {
			return dirs, nil
		}
	}
}

// snapshotProtected records the protected files under dirs. It never fails:
// an unreadable file is recorded with its error, so a change still shows.
func snapshotProtected(dirs []string) protectedSnapshot {
	snap := protectedSnapshot{}
	for _, dir := range dirs {
		for _, e := range protectedEntries {
			root := filepath.Join(dir, filepath.FromSlash(e.rel))
			_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					// A missing entry, or one under a file (.git/hooks when .git is a file), is absent.
					if p != root || !(errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)) {
						snap[p] = protectedFile{e.level, "error: " + err.Error()}
					}
					return nil
				}
				if d.IsDir() {
					if p == root && e.fileOnly {
						return filepath.SkipDir
					}
					return nil
				}
				if _, seen := snap[p]; !seen { // .git/hooks is also under .git
					snap[p] = protectedFile{e.level, digestFile(p, d)}
				}
				return nil
			})
		}
	}
	return snap
}

func digestFile(p string, d fs.DirEntry) string {
	info, err := d.Info()
	if err != nil {
		return "error: " + err.Error()
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(p)
		if err != nil {
			return "error: " + err.Error()
		}
		return "symlink " + target
	case !info.Mode().IsRegular():
		return "type " + info.Mode().Type().String()
	}
	f, err := os.Open(p)
	if err != nil {
		return "error: " + err.Error()
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "error: " + err.Error()
	}
	return fmt.Sprintf("%v %s", info.Mode().Perm(), hex.EncodeToString(h.Sum(nil)))
}

// diffProtected lists the changes from before to after, sorted by path.
func diffProtected(before, after protectedSnapshot) []protectedChange {
	var out []protectedChange
	for p, a := range after {
		switch b, ok := before[p]; {
		case !ok:
			out = append(out, protectedChange{p, "added", a.level})
		case b.digest != a.digest:
			out = append(out, protectedChange{p, "modified", a.level})
		}
	}
	for p, b := range before {
		if _, ok := after[p]; !ok {
			out = append(out, protectedChange{p, "removed", b.level})
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Path < out[k].Path })
	return out
}

// atLevel returns the changes of one level.
func atLevel(changes []protectedChange, level string) []protectedChange {
	var out []protectedChange
	for _, c := range changes {
		if c.Level == level {
			out = append(out, c)
		}
	}
	return out
}

// failInstructions returns the failure for a job that changed the agents'
// rules. Unlike holdClaims, the worker keeps claiming.
func (w *Worker) failInstructions(j store.Job, changes, failed []protectedChange, session string) *failure {
	paths := make([]string, len(failed))
	for i, c := range failed {
		paths[i] = c.Change + " " + c.Path
	}
	w.log.Error("agent instruction files changed", "job", j.ID, "paths", paths)
	return &failure{class: store.ErrClassProtectedPathModified,
		msg: fmt.Sprintf("the job changed the agents' instruction files: %s. "+
			"It is not retried. Inspect or revert these files; jobs must not change them", strings.Join(paths, ", ")),
		result: map[string]any{"protected_changes": changes}, session: session}
}

func (w *Worker) quarantineDir() string { return filepath.Join(w.cfg.DataDir, "quarantine") }

// writeQuarantine records why this worker must stop claiming.
func (w *Worker) writeQuarantine(j store.Job, reason string, changes []protectedChange) (string, error) {
	sum := sha256.Sum256([]byte(j.ID))
	marker := filepath.Join(w.quarantineDir(), hex.EncodeToString(sum[:8])+".json")
	body, _ := json.MarshalIndent(map[string]any{"job_id": j.ID, "attempt": j.Attempt, "workdir": j.Workdir,
		"reason": reason, "changes": changes, "created_at": time.Now().UTC().Format(time.RFC3339)}, "", "  ")
	if err := os.MkdirAll(w.quarantineDir(), 0o700); err != nil {
		return marker, err
	}
	return marker, os.WriteFile(marker, body, 0o600)
}

// holdClaims writes a quarantine marker that stops this worker from claiming
// jobs and returns the failure to report.
func (w *Worker) holdClaims(j store.Job, changes, blocked []protectedChange, session string) *failure {
	marker, err := w.writeQuarantine(j, store.ErrClassProtectedPathModified, blocked)
	paths := make([]string, len(blocked))
	for i, c := range blocked {
		paths[i] = c.Change + " " + c.Path
	}
	msg := fmt.Sprintf("the job changed files that are run outside the sandbox later: %s. "+
		"It is not retried. This worker claims no jobs until you inspect or revert these files and delete %s",
		strings.Join(paths, ", "), marker)
	if err != nil {
		msg += fmt.Sprintf(" (writing the marker failed: %v)", err)
	}
	w.log.Error("protected paths changed; worker quarantined", "job", j.ID, "paths", paths, "marker", marker)
	return &failure{class: store.ErrClassProtectedPathModified, msg: msg,
		result: map[string]any{"protected_changes": changes}, session: session}
}

// quarantined returns a quarantine marker's path, or "" when there is none.
func (w *Worker) quarantined() string {
	m, _ := filepath.Glob(filepath.Join(w.quarantineDir(), "*.json"))
	if len(m) == 0 {
		return ""
	}
	sort.Strings(m)
	return m[0]
}
