package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	git(t, dir, "config", "user.name", "t")
	git(t, dir, "config", "user.email", "t@example.invalid")
	write(t, filepath.Join(dir, "README.md"), "base")
	write(t, filepath.Join(dir, "keep.txt"), "base")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "base")
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The job's own changes are committed; a file that was already dirty when
// the job started is left alone.
func TestCommitOnlyJobChanges(t *testing.T) {
	dir := t.TempDir()
	newRepo(t, dir)
	ctx := context.Background()
	write(t, filepath.Join(dir, "README.md"), "user's unfinished edit")
	write(t, filepath.Join(dir, "staged.txt"), "user staged this")
	git(t, dir, "add", "staged.txt")

	snap, err := snapshotGit(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "new dir", "out.md"), "job output")
	write(t, filepath.Join(dir, "keep.txt"), "job edit")
	c, err := commitJob(ctx, snap, dir, "Write the report", "job-1")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(c.Paths)
	if want := []string{"keep.txt", "new dir/out.md"}; !slices.Equal(c.Paths, want) || c.SHA == "" {
		t.Fatalf("commit = %+v, want paths %v", c, want)
	}
	files := strings.Fields(git(t, dir, "show", "--name-only", "--format=", "HEAD"))
	if slices.Contains(files, "README.md") || slices.Contains(files, "staged.txt") {
		t.Fatalf("commit includes the user's files: %v", files)
	}
	msg := git(t, dir, "log", "-1", "--format=%B")
	if !strings.HasPrefix(msg, "ajq: Write the report") || !strings.Contains(msg, "Ajq-Job: job-1") {
		t.Fatalf("message = %q", msg)
	}
	if st := git(t, dir, "status", "--porcelain"); !strings.Contains(st, "README.md") || !strings.Contains(st, "staged.txt") {
		t.Fatalf("user's changes lost: %q", st)
	}
}

func TestCommitStopsWhenJobTouchesADirtyFile(t *testing.T) {
	dir := t.TempDir()
	newRepo(t, dir)
	ctx := context.Background()
	write(t, filepath.Join(dir, "README.md"), "user's edit")
	snap, err := snapshotGit(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "README.md"), "job overwrote it")
	write(t, filepath.Join(dir, "out.md"), "job output")
	head := git(t, dir, "rev-parse", "HEAD")
	_, err = commitJob(ctx, snap, dir, "", "job-2")
	var overlap *dirtyOverlap
	if !errors.As(err, &overlap) || !slices.Equal(overlap.paths, []string{"README.md"}) {
		t.Fatalf("err = %v, want an overlap on README.md", err)
	}
	if git(t, dir, "rev-parse", "HEAD") != head {
		t.Fatal("committed despite the overlap")
	}
}

func TestCommitNothingAndSubdirWorkdir(t *testing.T) {
	repo := t.TempDir()
	newRepo(t, repo)
	ctx := context.Background()
	work := filepath.Join(repo, "sub")
	write(t, filepath.Join(work, "a.txt"), "base")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "sub")
	snap, err := snapshotGit(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := commitJob(ctx, snap, work, "", "j"); err != nil || len(c.Paths) != 0 || c.SHA != "" {
		t.Fatalf("no changes: %+v, %v", c, err)
	}
	write(t, filepath.Join(work, "a.txt"), "job")
	write(t, filepath.Join(repo, "outside.txt"), "not the job's directory")
	c, err := commitJob(ctx, snap, work, "", "j")
	if err != nil || !slices.Equal(c.Paths, []string{"sub/a.txt"}) {
		t.Fatalf("subdir commit = %+v, %v", c, err)
	}
	if _, err := snapshotGit(ctx, t.TempDir()); err == nil {
		t.Fatal("snapshot outside a repository: want an error")
	}
}

// End to end: a workspace_write job marked "commit" has its changes committed
// by the worker, and the result says what was committed.
func TestWorkerCommitsMarkedJob(t *testing.T) {
	e := setup(t)
	newRepo(t, e.workdir)
	write(t, filepath.Join(e.workdir, "README.md"), "user's edit")
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_WORKDIR_WRITES", "notes/out.md")
	j := e.create(t, func(n *store.NewJob) { n.Ops = []string{store.OpCommit}; n.Title = "Notes" })
	e.runOnce(t)
	got := e.get(t, j.ID)
	if got.State != store.StateSucceeded {
		t.Fatalf("state=%s class=%s msg=%s", got.State, got.ErrorClass, got.ErrorMessage)
	}
	if !strings.Contains(string(got.Result), `"notes/out.md"`) || !strings.Contains(string(got.Result), `"sha"`) {
		t.Fatalf("result lacks the commit: %s", got.Result)
	}
	if files := git(t, e.workdir, "show", "--name-only", "--format=", "HEAD"); files != "notes/out.md" {
		t.Fatalf("committed %q", files)
	}

	t.Setenv("FAKE_WORKDIR_WRITES", "README.md")
	k := e.create(t, func(n *store.NewJob) { n.IdempotencyKey = "overlap"; n.Ops = []string{store.OpCommit} })
	e.runOnce(t)
	if got := e.get(t, k.ID); got.State != store.StateDead || got.ErrorClass != store.ErrClassDirtyOverlap {
		t.Fatalf("overlap: state=%s class=%s msg=%s", got.State, got.ErrorClass, got.ErrorMessage)
	}
}

func TestPromptNotesForMarks(t *testing.T) {
	plain := buildPrompt(store.Job{ID: "j", Kind: "produce", Prompt: "do it"}, "")
	if strings.Contains(plain, "[ajq commit]") || strings.Contains(plain, "[ajq push]") {
		t.Fatalf("unmarked prompt has notes: %q", plain)
	}
	c := buildPrompt(store.Job{ID: "j", Kind: "produce", Prompt: "do it", Ops: []string{store.OpCommit}}, "")
	p := buildPrompt(store.Job{ID: "j", Kind: "produce", Prompt: "do it", Ops: []string{store.OpPush}}, "")
	if !strings.Contains(c, "[ajq commit]") || !strings.Contains(p, "[ajq push]") {
		t.Fatalf("notes missing: %q / %q", c, p)
	}
}

// A retried commit job keeps the starting state of its first attempt: what
// attempt 1 left behind is the job's own work, not someone else's, so the
// retry commits it.
func TestRetriedCommitJobKeepsFirstSnapshot(t *testing.T) {
	e := setup(t)
	newRepo(t, e.workdir)
	t.Setenv("FAKE_CLAUDE", "write_then_exit1")
	t.Setenv("FAKE_WORKDIR_WRITES", "notes/out.md")
	j := e.create(t, func(n *store.NewJob) { n.Ops = []string{store.OpCommit}; n.MaxAttempts = 2 })
	e.runOnce(t)
	if got := e.get(t, j.ID); got.State != store.StateQueued {
		t.Fatalf("after attempt 1: state=%s class=%s", got.State, got.ErrorClass)
	}
	t.Setenv("FAKE_CLAUDE", "ok") // attempt 2 rewrites the same file with the same content
	e.runOnce(t)
	got := e.get(t, j.ID)
	if got.State != store.StateSucceeded {
		t.Fatalf("attempt 2: state=%s class=%s msg=%s", got.State, got.ErrorClass, got.ErrorMessage)
	}
	if files := git(t, e.workdir, "show", "--name-only", "--format=", "HEAD"); files != "notes/out.md" {
		t.Fatalf("committed %q", files)
	}
}

// A commit job that changed nothing is not a success: it fails without retry
// so that an escalation is raised.
func TestCommitJobWithNothingToCommitFails(t *testing.T) {
	e := setup(t)
	newRepo(t, e.workdir)
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_WORKDIR_WRITES", "")
	j := e.create(t, func(n *store.NewJob) { n.Ops = []string{store.OpCommit}; n.MaxAttempts = 3 })
	e.runOnce(t)
	got := e.get(t, j.ID)
	if got.State != store.StateDead || got.ErrorClass != store.ErrClassNothingToCommit {
		t.Fatalf("state=%s class=%s msg=%s", got.State, got.ErrorClass, got.ErrorMessage)
	}
	if n := git(t, e.workdir, "rev-list", "--count", "HEAD"); n != "1" {
		t.Fatalf("commits = %s, want only the base", n)
	}
}
