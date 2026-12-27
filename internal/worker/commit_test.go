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
	"time"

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
	c, err := commitJob(ctx, snap, dir, "Write the report", "job-1", commitDecision{})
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
	_, err = commitJob(ctx, snap, dir, "", "job-2", commitDecision{})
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
	if c, err := commitJob(ctx, snap, work, "", "j", commitDecision{}); err != nil || len(c.Paths) != 0 || c.SHA != "" {
		t.Fatalf("no changes: %+v, %v", c, err)
	}
	write(t, filepath.Join(work, "a.txt"), "job")
	write(t, filepath.Join(repo, "outside.txt"), "not the job's directory")
	c, err := commitJob(ctx, snap, work, "", "j", commitDecision{})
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

const tenLines = "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\n"

// In a file that already had uncommitted changes, only the job's own hunks
// are committed; the earlier change stays in the working tree.
func TestCommitSplitsJobHunkFromExistingHunk(t *testing.T) {
	dir := t.TempDir()
	newRepo(t, dir)
	ctx := context.Background()
	write(t, filepath.Join(dir, "doc.txt"), tenLines)
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "doc")
	write(t, filepath.Join(dir, "doc.txt"), strings.Replace(tenLines, "l1\n", "USER\n", 1))
	snap, err := snapshotGit(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "doc.txt"), strings.Replace(strings.Replace(tenLines, "l1\n", "USER\n", 1), "l9\n", "JOB\n", 1))
	c, err := commitJob(ctx, snap, dir, "Edit l9", "job-s", commitDecision{})
	if err != nil {
		t.Fatal(err)
	}
	if c.Mode != commitJobOnly || !slices.Equal(c.Paths, []string{"doc.txt"}) {
		t.Fatalf("commit = %+v", c)
	}
	committed := git(t, dir, "show", "HEAD:doc.txt")
	if !strings.Contains(committed, "JOB") || strings.Contains(committed, "USER") {
		t.Fatalf("committed doc.txt = %q", committed)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "doc.txt")); !strings.Contains(string(b), "USER") || !strings.Contains(string(b), "JOB") {
		t.Fatalf("working tree lost a change: %q", b)
	}
	if d := git(t, dir, "diff", "HEAD", "--", "doc.txt"); !strings.Contains(d, "+USER") || strings.Contains(d, "JOB") {
		t.Fatalf("left over diff = %q", d)
	}
	if len(c.LeftExisting) != 1 || c.LeftExisting[0].Path != "doc.txt" || c.LeftExisting[0].Reason != reasonNotStated {
		t.Fatalf("left = %+v", c.LeftExisting)
	}
}

// The agent may include existing changes that belong to this work (an
// earlier job's leftovers); they go into the same commit.
func TestCommitIncludesExistingWhenDecided(t *testing.T) {
	dir := t.TempDir()
	newRepo(t, dir)
	ctx := context.Background()
	write(t, filepath.Join(dir, "keep.txt"), "earlier job's leftover")
	write(t, filepath.Join(dir, "README.md"), "user's edit")
	snap, err := snapshotGit(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "out.md"), "job output")
	d := commitDecision{Include: []string{"keep.txt"}, Leave: []leaveNote{{Path: "README.md", Reason: "the user's unrelated draft"}}}
	c, err := commitJob(ctx, snap, dir, "Finish it", "job-i", d)
	if err != nil {
		t.Fatal(err)
	}
	if c.Mode != commitWithExisting || !slices.Equal(c.Paths, []string{"keep.txt", "out.md"}) || !slices.Equal(c.IncludedExisting, []string{"keep.txt"}) {
		t.Fatalf("commit = %+v", c)
	}
	if len(c.LeftExisting) != 1 || c.LeftExisting[0].Reason != "the user's unrelated draft" {
		t.Fatalf("left = %+v", c.LeftExisting)
	}
	msg := git(t, dir, "log", "-1", "--format=%B")
	for _, want := range []string{"Ajq-Commit-Mode: with_existing", "Existing changes included: keep.txt", "Existing changes left: README.md", "Ajq-Job: job-i"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message lacks %q: %q", want, msg)
		}
	}
	if st := git(t, dir, "status", "--porcelain"); !strings.Contains(st, "README.md") || strings.Contains(st, "keep.txt") {
		t.Fatalf("status = %q", st)
	}
}

// The agent's decision is a last line of its answer; the worker removes it
// from the text it stores.
func TestParseCommitDecision(t *testing.T) {
	text, d, ok := parseCommitDecision("done\n" + `AJQ-COMMIT: {"include":["a.txt"],"leave":[{"path":"b.txt","reason":"user's"}]}` + "\n")
	if !ok || text != "done" || !slices.Equal(d.Include, []string{"a.txt"}) || len(d.Leave) != 1 || d.Leave[0].Reason != "user's" {
		t.Fatalf("parsed = %q %+v %v", text, d, ok)
	}
	if text, _, ok := parseCommitDecision("no line here"); ok || text != "no line here" {
		t.Fatalf("plain text: %q %v", text, ok)
	}
	if _, _, ok := parseCommitDecision("x\nAJQ-COMMIT: {not json"); ok {
		t.Fatal("bad JSON accepted")
	}
}

// End to end: the worker reads the decision from the agent's answer.
func TestWorkerHonoursCommitDecision(t *testing.T) {
	e := setup(t)
	newRepo(t, e.workdir)
	write(t, filepath.Join(e.workdir, "keep.txt"), "earlier job's leftover")
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_WORKDIR_WRITES", "notes/out.md")
	t.Setenv("FAKE_RESULT_TEXT", "done\n"+`AJQ-COMMIT: {"include":["keep.txt"]}`)
	j := e.create(t, func(n *store.NewJob) { n.Ops = []string{store.OpCommit} })
	e.runOnce(t)
	got := e.get(t, j.ID)
	if got.State != store.StateSucceeded {
		t.Fatalf("state=%s class=%s msg=%s", got.State, got.ErrorClass, got.ErrorMessage)
	}
	if files := strings.Fields(git(t, e.workdir, "show", "--name-only", "--format=", "HEAD")); !slices.Equal(files, []string{"keep.txt", "notes/out.md"}) {
		t.Fatalf("committed %v", files)
	}
	if r := string(got.Result); !strings.Contains(r, `"mode":"with_existing"`) || strings.Contains(r, "AJQ-COMMIT") {
		t.Fatalf("result = %s", r)
	}
}

// Jobs without the push mark get an environment in which git has no
// credential helper and gh has no login, so the network mark alone does
// not let them push.
func TestCredentialsOnlyForPushJobs(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	// Keep inherited Git configuration from overriding the dummy helper.
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	newRepo(t, dir)
	git(t, dir, "config", "credential.https://example.invalid.helper", "!f() { echo username=u; echo password=secret; }; f")
	fill := func(env []string) string {
		cmd := exec.Command("git", "-C", dir, "credential", "fill")
		cmd.Env = append(os.Environ(), env...)
		cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=")
		cmd.Stdin = strings.NewReader("protocol=https\nhost=example.invalid\n\n")
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	if out := fill(nil); !strings.Contains(out, "password=secret") {
		t.Fatalf("setup: the helper does not answer: %q", out)
	}
	plain := jobEnv(store.Job{Ops: []string{store.OpNetwork}}, t.TempDir())
	if out := fill(plain); strings.Contains(out, "password=secret") {
		t.Fatalf("a network job still gets credentials: %q", out)
	}
	if !slices.ContainsFunc(plain, func(e string) bool { return strings.HasPrefix(e, "GH_CONFIG_DIR=") }) {
		t.Fatalf("gh login not hidden: %q", plain)
	}
	push := jobEnv(store.Job{Ops: []string{store.OpPush}}, t.TempDir())
	if out := fill(push); !strings.Contains(out, "password=secret") {
		t.Fatalf("a push job lost its credentials: %q", out)
	}
}

func TestKillSwitchHoldsClaimsAfterInterruptingCommit(t *testing.T) {
	e := setupWorker(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	newRepo(t, e.workdir)
	staged := filepath.Join(e.workdir, "staged.txt")
	write(t, staged, "user's staged edit")
	git(t, e.workdir, "add", "staged.txt")
	head := git(t, e.workdir, "rev-parse", "HEAD")
	t.Setenv("FAKE_CLAUDE", "sleep")
	t.Setenv("FAKE_WORKDIR_WRITES", "keep.txt")
	j := e.create(t, func(n *store.NewJob) { n.Ops = []string{store.OpCommit} })
	next := e.create(t, func(n *store.NewJob) {
		n.IdempotencyKey = "next"
		n.Ops = []string{store.OpCommit}
	})
	done := make(chan error, 1)
	go func() {
		_, err := e.w.RunOnce(ctx)
		done <- err
	}()
	for {
		b, _ := os.ReadFile(filepath.Join(e.workdir, "keep.txt"))
		if string(b) != "base" && len(b) > 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("fake CLI did not edit the working tree")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := e.st.SetKillSwitch(ctx, true, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := e.get(t, j.ID); got.State != store.StateCancelled {
		t.Fatalf("state = %s, want cancelled", got.State)
	}
	if _, err := e.st.SetKillSwitch(ctx, false, "owner"); err != nil {
		t.Fatal(err)
	}
	marker := e.w.quarantined()
	if marker == "" {
		t.Fatal("missing interrupted commit marker")
	}
	if ran, err := e.w.RunOnce(ctx); ran || err == nil {
		t.Fatalf("RunOnce while quarantined = %v, %v", ran, err)
	}
	if got := e.get(t, next.ID); got.State != store.StateQueued {
		t.Fatalf("next state = %s, want queued", got.State)
	}
	if git(t, e.workdir, "rev-parse", "HEAD") != head ||
		git(t, e.workdir, "show", ":staged.txt") != "user's staged edit" ||
		git(t, e.workdir, "diff", "--name-only") != "keep.txt" {
		t.Fatal("interruption changed HEAD, the staged edit, or the partial work")
	}
	write(t, filepath.Join(e.workdir, "keep.txt"), "base")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_CLAUDE", "ok")
	e.runOnce(t)
	if got := e.get(t, next.ID); got.State != store.StateSucceeded {
		t.Fatalf("next state after recovery = %s/%s", got.State, got.ErrorClass)
	}
}
