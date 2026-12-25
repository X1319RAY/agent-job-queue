package worker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// A workspace_write job that writes a CLI settings file (hooks run outside the
// sandbox) fails without retry, and the worker stops claiming until a person
// removes the quarantine marker.
func TestProtectedPathChangeFailsAndStopsClaims(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_WORKDIR_WRITES", ".claude/settings.json README.md")
	j := e.create(t, nil)
	e.runOnce(t)

	got := e.get(t, j.ID)
	if got.State != store.StateDead || got.ErrorClass != store.ErrClassProtectedPathModified {
		t.Fatalf("state=%s class=%s msg=%s", got.State, got.ErrorClass, got.ErrorMessage)
	}
	if !strings.Contains(got.ErrorMessage, filepath.Join(".claude", "settings.json")) || strings.Contains(got.ErrorMessage, "README.md") {
		t.Fatalf("message should name the protected path only: %q", got.ErrorMessage)
	}
	markers, _ := filepath.Glob(filepath.Join(e.dataDir, "quarantine", "*.json"))
	if len(markers) != 1 || !strings.Contains(got.ErrorMessage, markers[0]) {
		t.Fatalf("markers=%v msg=%q", markers, got.ErrorMessage)
	}

	// The next job, even read_only, must not run while the marker exists.
	t.Setenv("FAKE_WORKDIR_WRITES", "")
	next := e.create(t, func(n *store.NewJob) { n.IdempotencyKey = "next"; n.Permission = store.PermReadOnly })
	ran, err := e.w.RunOnce(context.Background())
	if ran || err == nil || !strings.Contains(err.Error(), "quarantine") {
		t.Fatalf("RunOnce while quarantined: ran=%v err=%v", ran, err)
	}
	if s := e.get(t, next.ID).State; s != store.StateQueued {
		t.Fatalf("next job state=%s, want queued", s)
	}

	if err := os.Remove(markers[0]); err != nil {
		t.Fatal(err)
	}
	e.runOnce(t)
	if s := e.get(t, next.ID).State; s != store.StateSucceeded {
		t.Fatalf("after clearing the marker: state=%s", s)
	}
}

// Files that only steer later prompts or that people run by hand do not fail
// the job; they are listed in the result as warnings.
func TestProtectedPathWarningInResult(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_WORKDIR_WRITES", "CLAUDE.md src/main.go")
	j := e.create(t, nil)
	e.runOnce(t)

	got := e.get(t, j.ID)
	if got.State != store.StateSucceeded {
		t.Fatalf("state=%s class=%s msg=%s", got.State, got.ErrorClass, got.ErrorMessage)
	}
	var res struct {
		Changes []protectedChange `json:"protected_changes"`
	}
	json.Unmarshal(got.Result, &res)
	if len(res.Changes) != 1 || res.Changes[0].Path != filepath.Join(e.workdir, "CLAUDE.md") ||
		res.Changes[0].Level != levelWarn || res.Changes[0].Change != "added" {
		t.Fatalf("protected_changes = %+v (result %s)", res.Changes, got.Result)
	}
	if m, _ := filepath.Glob(filepath.Join(e.dataDir, "quarantine", "*")); len(m) != 0 {
		t.Fatalf("warnings must not quarantine: %v", m)
	}
}

// Git hooks live at the repository root, which may be above the job's
// workdir; the scan goes up to the allowed root.
func TestProtectedPathAboveWorkdir(t *testing.T) {
	e := setup(t)
	sub := filepath.Join(e.workdir, "sub")
	os.MkdirAll(filepath.Join(e.workdir, ".git", "hooks"), 0o755)
	os.MkdirAll(sub, 0o755)
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_WORKDIR_WRITES", "../.git/hooks/pre-commit")
	j := e.create(t, func(n *store.NewJob) { n.Workdir = sub })
	e.runOnce(t)

	got := e.get(t, j.ID)
	if got.State != store.StateDead || !strings.Contains(got.ErrorMessage, filepath.Join(".git", "hooks", "pre-commit")) {
		t.Fatalf("state=%s class=%s msg=%s", got.State, got.ErrorClass, got.ErrorMessage)
	}
}

// A failed run is checked too: the files exist whether or not the CLI
// succeeded. Protected files the job did not touch are not reported.
func TestProtectedPathCheckedOnFailedRun(t *testing.T) {
	e := setup(t)
	os.MkdirAll(filepath.Join(e.workdir, ".git"), 0o755)
	os.WriteFile(filepath.Join(e.workdir, ".git", "config"), []byte("[core]\n"), 0o644)
	t.Setenv("FAKE_CLAUDE", "write_then_exit1")
	t.Setenv("FAKE_WORKDIR_WRITES", ".mcp.json")
	j := e.create(t, nil)
	e.runOnce(t)
	got := e.get(t, j.ID)
	if got.State != store.StateDead || got.ErrorClass != store.ErrClassProtectedPathModified ||
		!strings.Contains(got.ErrorMessage, ".mcp.json") || strings.Contains(got.ErrorMessage, "config") {
		t.Fatalf("state=%s class=%s msg=%s", got.State, got.ErrorClass, got.ErrorMessage)
	}
}

// read_only jobs cannot write, so they are not scanned and never quarantine.
func TestReadOnlyJobIsNotScanned(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_WORKDIR_WRITES", ".claude/settings.json")
	j := e.create(t, func(n *store.NewJob) { n.Permission = store.PermReadOnly })
	e.runOnce(t)
	if got := e.get(t, j.ID); got.State != store.StateSucceeded {
		t.Fatalf("state=%s class=%s", got.State, got.ErrorClass)
	}
}

func TestSnapshotDiff(t *testing.T) {
	root := t.TempDir()
	w := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w(".claude/settings.json", "{}")
	w(".git/hooks/pre-commit.sample", "x")
	w(".git/config", "[core]")
	w(".git/objects/aa/bb", "object") // not protected
	w("AGENTS.md", "rules")
	w(".mcp.json", "{}")
	before := snapshotProtected([]string{root})

	w(".claude/settings.json", `{"hooks":{}}`)        // modified, block
	os.Remove(filepath.Join(root, "AGENTS.md"))       // removed, warn
	w(".git/objects/cc/dd", "object")                 // ignored
	w(".vscode/tasks.json", "{}")                     // added, block
	os.Chmod(filepath.Join(root, ".mcp.json"), 0o755) // mode change, block
	after := snapshotProtected([]string{root})

	got := map[string]protectedChange{}
	for _, c := range diffProtected(before, after) {
		rel, _ := filepath.Rel(root, c.Path)
		got[filepath.ToSlash(rel)] = c
	}
	want := map[string][2]string{
		".claude/settings.json": {"modified", levelBlock},
		"AGENTS.md":             {"removed", levelWarn},
		".vscode/tasks.json":    {"added", levelBlock},
	}
	if os.PathSeparator == '/' { // Windows has no executable bit
		want[".mcp.json"] = [2]string{"modified", levelBlock}
	}
	if len(got) != len(want) {
		t.Fatalf("changes = %+v", got)
	}
	for p, wnt := range want {
		if c, ok := got[p]; !ok || c.Change != wnt[0] || c.Level != wnt[1] {
			t.Fatalf("%s: got %+v, want %v", p, c, wnt)
		}
	}
}

func TestScanDirsStopsAtAllowedRoot(t *testing.T) {
	root := t.TempDir()
	allowed := filepath.Join(root, "allowed")
	wd := filepath.Join(allowed, "a", "b")
	os.MkdirAll(wd, 0o755)
	dirs, err := scanDirs(wd, []string{allowed})
	if err != nil {
		t.Fatal(err)
	}
	real := func(p string) string { r, _ := filepath.EvalSymlinks(p); return r }
	want := []string{real(wd), real(filepath.Join(allowed, "a")), real(allowed)}
	if strings.Join(dirs, "|") != strings.Join(want, "|") {
		t.Fatalf("dirs = %v, want %v", dirs, want)
	}
}
