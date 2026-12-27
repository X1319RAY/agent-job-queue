package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/adapter"
	"github.com/X1319RAY/agent-job-queue/internal/api"
	"github.com/X1319RAY/agent-job-queue/internal/auth"
	"github.com/X1319RAY/agent-job-queue/internal/client"
	"github.com/X1319RAY/agent-job-queue/internal/store"
)

const testWorkerToken = "test-worker-token" // dummy, tests only

type env struct {
	st       *store.Store
	w        *Worker
	workdir  string
	artDir   string
	dataDir  string
	argsFile string
	failRep  atomic.Bool  // make complete/fail requests answer 503
	claim    atomic.Value // last claim request body (string)
}

type handlerTransport struct{ http.Handler }

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func setup(t *testing.T) *env {
	return setupWorker(t, false)
}

func setupWorker(t *testing.T, inProcess bool) *env {
	t.Helper()
	e := &env{}
	root := t.TempDir()
	var err error
	e.st, err = store.Open(filepath.Join(root, "jobs.db"), store.Options{RetryBase: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.st.Close() })
	ts, err := auth.Parse([]byte(fmt.Sprintf(`{"version":1,"tokens":[{"name":"win","sha256":"%s","scopes":["worker"]}]}`,
		auth.HashToken(testWorkerToken))))
	if err != nil {
		t.Fatal(err)
	}
	h := api.New(e.st, ts, nil)
	handler := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/jobs/claim") {
			b, _ := io.ReadAll(r.Body)
			e.claim.Store(string(b))
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
		if e.failRep.Load() && (strings.HasSuffix(r.URL.Path, "/complete") || strings.HasSuffix(r.URL.Path, "/fail")) {
			http.Error(rw, "unavailable", http.StatusServiceUnavailable)
			return
		}
		h.ServeHTTP(rw, r)
	})
	var c *client.Client
	if inProcess {
		c = client.New("http://ajq.test", testWorkerToken)
		c.HTTP.Transport = handlerTransport{handler}
	} else {
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		c = client.New(srv.URL, testWorkerToken)
	}

	e.workdir = filepath.Join(root, "work")
	e.artDir = filepath.Join(root, "artifacts")
	e.dataDir = filepath.Join(root, "data")
	e.argsFile = filepath.Join(root, "args.json")
	os.MkdirAll(e.workdir, 0o755)
	t.Setenv("AJQ_FAKE_CLI", "1")
	t.Setenv("FAKE_ARGS_FILE", e.argsFile)

	e.w, err = New(Config{
		Client: c,
		Adapters: map[string]adapter.Adapter{
			"claude": fakeAdapter{adapter.NewClaude(adapter.ClaudeConfig{Command: fakeCommand("claude")})},
			"codex":  fakeAdapter{adapter.NewCodex(adapter.CodexConfig{Command: fakeCommand("codex")})},
		},
		Timeouts:          map[string]time.Duration{"claude": 20 * time.Second, "codex": 20 * time.Second},
		DataDir:           e.dataDir,
		ArtifactsDir:      e.artDir,
		AllowedWorkdirs:   []string{e.workdir},
		HeartbeatInterval: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) create(t *testing.T, mut func(*store.NewJob)) store.Job {
	t.Helper()
	no := false
	nj := store.NewJob{IdempotencyKey: t.Name(), Agent: "claude", Permission: store.PermWorkspaceWrite,
		Workdir: e.workdir, Prompt: "make a report", AutoReview: &no}
	if mut != nil {
		mut(&nj)
	}
	j, _, err := e.st.CreateJob(context.Background(), nj, "test", false)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func (e *env) runOnce(t *testing.T) {
	t.Helper()
	ran, err := e.w.RunOnce(context.Background())
	if err != nil || !ran {
		t.Fatalf("RunOnce: ran=%v err=%v", ran, err)
	}
}

func (e *env) get(t *testing.T, id string) store.Job {
	t.Helper()
	j, err := e.st.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func (e *env) lastArgs(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(e.argsFile)
	if err != nil {
		t.Fatal(err)
	}
	var a []string
	json.Unmarshal(b, &a)
	return a
}

func TestSuccessPromotesArtifacts(t *testing.T) {
	t.Setenv("AJQ_TOKEN", "dummy")
	t.Setenv("OTHER_SECRET", "dummy")
	t.Setenv("FAKE_CHECK_ENV", "1")
	t.Setenv("CODEX_HOME", "test-home")
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_ARTIFACTS", "report.md sub/data.json")
	j := e.create(t, func(n *store.NewJob) { n.ExpectedArtifacts = []string{"report.md", "sub/data.json"} })
	e.runOnce(t)

	got := e.get(t, j.ID)
	if got.State != store.StateSucceeded {
		t.Fatalf("state=%s class=%s msg=%s", got.State, got.ErrorClass, got.ErrorMessage)
	}
	final := filepath.Join(e.artDir, j.ID, "final")
	if _, err := os.Stat(filepath.Join(final, "sub", "data.json")); err != nil {
		t.Fatalf("artifact not promoted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.artDir, j.ID, "attempt-1")); !os.IsNotExist(err) {
		t.Fatalf("attempt dir should be gone after promotion")
	}
	var res map[string]any
	json.Unmarshal(got.Result, &res)
	if len(res["artifacts"].([]any)) != 2 || res["artifact_dir"] != final {
		t.Fatalf("result = %s", got.Result)
	}
	if got.AgentSessionID == "" {
		t.Fatalf("worker-chosen session id not recorded")
	}
	args := e.lastArgs(t)
	if i := slices.Index(args, "--session-id"); i < 0 || args[i+1] != got.AgentSessionID {
		t.Fatalf("args %q, session %s", args, got.AgentSessionID)
	}
	if got.StartedAt == nil {
		t.Fatalf("started_at not set")
	}
	entries, _ := os.ReadDir(filepath.Join(e.dataDir, "outbox"))
	for _, en := range entries {
		if !en.IsDir() {
			t.Fatalf("outbox not empty: %s", en.Name())
		}
	}
}

func TestNonzeroExitFails(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "exit1")
	j := e.create(t, nil)
	e.runOnce(t)
	got := e.get(t, j.ID)
	if got.State != store.StateQueued || got.ErrorClass != "nonzero_exit" || !strings.Contains(got.ErrorMessage, "boom") {
		t.Fatalf("state=%s class=%s msg=%q", got.State, got.ErrorClass, got.ErrorMessage)
	}
}

func TestIsErrorTrueFailsEvenWithSuccessSubtype(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "is_error")
	j := e.create(t, nil)
	e.runOnce(t)
	got := e.get(t, j.ID)
	if got.State != store.StateQueued || got.ErrorClass != "agent_error" {
		t.Fatalf("state=%s class=%s", got.State, got.ErrorClass)
	}
	if _, err := os.Stat(filepath.Join(e.artDir, j.ID, "final")); !os.IsNotExist(err) {
		t.Fatalf("failed attempt must not be published")
	}
}

func TestTimeoutKillsProcessTree(t *testing.T) {
	e := setup(t)
	e.w.cfg.Timeouts["claude"] = time.Second
	pidFile := filepath.Join(t.TempDir(), "leaf.pid")
	t.Setenv("FAKE_CLAUDE", "sleep")
	t.Setenv("FAKE_PID_FILE", pidFile)
	j := e.create(t, nil)
	start := time.Now()
	e.runOnce(t)
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("run took %s; timeout not enforced", d)
	}
	got := e.get(t, j.ID)
	if got.ErrorClass != "timeout" {
		t.Fatalf("class=%s", got.ErrorClass)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("grandchild never started: %v", err)
	}
	pid, _ := strconv.Atoi(string(b))
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("grandchild %d still alive after tree kill", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestMissingArtifactFails(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_ARTIFACTS", "")
	j := e.create(t, func(n *store.NewJob) { n.ExpectedArtifacts = []string{"report.md"} })
	e.runOnce(t)
	if got := e.get(t, j.ID); got.ErrorClass != "artifact_missing" {
		t.Fatalf("class=%s", got.ErrorClass)
	}
}

func TestSchemaInvalidFails(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "bad_json_output")
	j := e.create(t, func(n *store.NewJob) { n.OutputSchema = json.RawMessage(store.ReviewOutputSchema) })
	e.runOnce(t)
	if got := e.get(t, j.ID); got.ErrorClass != "schema_invalid" {
		t.Fatalf("class=%s msg=%s", got.ErrorClass, got.ErrorMessage)
	}
}

func TestRateLimitPausesAgent(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "rate_limit")
	j := e.create(t, nil)
	e.runOnce(t)
	got := e.get(t, j.ID)
	if got.ErrorClass != store.ErrClassRateLimited || got.State != store.StateQueued {
		t.Fatalf("state=%s class=%s", got.State, got.ErrorClass)
	}
	agents, _ := e.st.Agents(context.Background())
	if len(agents) != 1 || agents[0].PausedUntil == nil {
		t.Fatalf("agent not paused: %+v", agents)
	}
}

func TestCodexRateLimitPausesUntilReset(t *testing.T) {
	e := setupWorker(t, true)
	reset := time.Now().Add(2 * time.Hour).Truncate(time.Minute)
	t.Setenv("FAKE_CODEX", "rate_limit_reset")
	t.Setenv("FAKE_RESULT_TEXT", reset.Format("3:04 PM"))
	j := e.create(t, func(n *store.NewJob) { n.Agent = "codex" })
	e.runOnce(t)
	got := e.get(t, j.ID)
	if got.ErrorClass != store.ErrClassRateLimited || got.State != store.StateQueued {
		t.Fatalf("state=%s class=%s", got.State, got.ErrorClass)
	}
	agents, err := e.st.Agents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0].PausedUntil == nil {
		t.Fatalf("agent not paused: %+v", agents)
	}
	if delta := agents[0].PausedUntil.Sub(reset); delta < -time.Second || delta > 5*time.Second {
		t.Fatalf("paused until %v, want approximately %v", agents[0].PausedUntil, reset)
	}
}

func TestCodexTurnFailed(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CODEX", "turn_failed")
	j := e.create(t, func(n *store.NewJob) { n.Agent = "codex" })
	e.runOnce(t)
	got := e.get(t, j.ID)
	if got.State != store.StateQueued || !strings.Contains(got.ErrorMessage, "model refused") {
		t.Fatalf("state=%s class=%s msg=%q", got.State, got.ErrorClass, got.ErrorMessage)
	}
}

func TestForbiddenWorkdir(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "ok")
	// The server only filters by path text, so a symlink inside an allowed
	// root that points outside it must still be caught by the worker.
	link := filepath.Join(e.workdir, "escape")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	j := e.create(t, func(n *store.NewJob) { n.Workdir = link })
	e.runOnce(t)
	if got := e.get(t, j.ID); got.ErrorClass != "forbidden_workdir" {
		t.Fatalf("class=%s", got.ErrorClass)
	}
}

func TestOutboxSurvivesServerOutage(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_ARTIFACTS", "report.md")
	j := e.create(t, func(n *store.NewJob) { n.ExpectedArtifacts = []string{"report.md"} })
	e.failRep.Store(true)
	e.runOnce(t)
	if got := e.get(t, j.ID); got.State != store.StateRunning {
		t.Fatalf("state=%s; report should not have arrived", got.State)
	}
	pending, _ := filepath.Glob(filepath.Join(e.dataDir, "outbox", "*.json"))
	if len(pending) != 1 {
		t.Fatalf("expected 1 outbox entry, got %d", len(pending))
	}
	if _, err := os.Stat(filepath.Join(e.artDir, j.ID, "final")); !os.IsNotExist(err) {
		t.Fatalf("must not publish before the server accepts the result")
	}
	e.failRep.Store(false)
	e.w.FlushOutbox(context.Background())
	if got := e.get(t, j.ID); got.State != store.StateSucceeded {
		t.Fatalf("after flush state=%s", got.State)
	}
	if _, err := os.Stat(filepath.Join(e.artDir, j.ID, "final", "report.md")); err != nil {
		t.Fatalf("not promoted after flush: %v", err)
	}
	if pending, _ := filepath.Glob(filepath.Join(e.dataDir, "outbox", "*.json")); len(pending) != 0 {
		t.Fatalf("outbox not drained")
	}
}

func TestCancelWhileRunningKillsProcess(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "sleep")
	t.Setenv("FAKE_PID_FILE", filepath.Join(t.TempDir(), "leaf.pid"))
	j := e.create(t, nil)
	go func() {
		for {
			time.Sleep(100 * time.Millisecond)
			if g, _ := e.st.Get(context.Background(), j.ID); g.State == store.StateRunning && g.StartedAt != nil {
				e.st.Cancel(context.Background(), j.ID, "reed")
				return
			}
		}
	}()
	start := time.Now()
	e.runOnce(t)
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("worker kept running %s after cancel", d)
	}
	if got := e.get(t, j.ID); got.State != store.StateCancelled {
		t.Fatalf("state=%s", got.State)
	}
}

// The worker tells the server its allowed_workdirs, so a job for another
// machine's folder stays queued instead of failing here.
func TestClaimSkipsJobOutsideAllowedWorkdirs(t *testing.T) {
	e := setup(t)
	j := e.create(t, func(nj *store.NewJob) { nj.Workdir = filepath.Join(filepath.Dir(e.workdir), "elsewhere") })
	ran, err := e.w.RunOnce(context.Background())
	if err != nil || ran {
		t.Fatalf("RunOnce: ran=%v err=%v, want no job", ran, err)
	}
	if got := e.get(t, j.ID); got.State != store.StateQueued {
		t.Fatalf("state = %s, want queued", got.State)
	}
}

// The worker reports its configured allowed_workdirs as written, so people
// can see them in the workers dialog.
func TestClaimReportsAllowedWorkdirs(t *testing.T) {
	e := setup(t)
	if _, err := e.w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Allowed []string `json:"allowed_workdirs"`
	}
	raw, _ := e.claim.Load().(string)
	if err := json.Unmarshal([]byte(raw), &body); err != nil || !slices.Equal(body.Allowed, []string{e.workdir}) {
		t.Fatalf("claim body %s: allowed_workdirs = %v, want [%s]", raw, body.Allowed, e.workdir)
	}
}

func TestResolvedModelFallback(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "ok")
	j := e.create(t, func(n *store.NewJob) { n.Model = "sonnet" })
	e.runOnce(t)
	var result map[string]any
	if err := json.Unmarshal(e.get(t, j.ID).Result, &result); err != nil || result["model"] != "sonnet" || result["model_source"] != "resolved" {
		t.Fatal(err, result)
	}
}

func TestReloadAllowedWorkdirs(t *testing.T) {
	e := setup(t)
	t.Setenv("AJQ_TOKEN", "dummy")
	p := filepath.Join(t.TempDir(), "worker.json")
	other := t.TempDir()
	write := func(roots ...string) {
		t.Helper()
		b, err := json.Marshal(FileConfig{ServerURL: "http://x", AllowedWorkdirs: roots})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(e.workdir)
	cfg, err := LoadConfig(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Preserve the fixture's client and fake CLI while using the loaded config source.
	e.w.cfg.configPath = cfg.configPath
	ctx := context.Background()
	j := e.create(t, func(n *store.NewJob) { n.Workdir = other })
	if got, err := e.w.claim(ctx, nil); err != nil || got != nil {
		t.Fatalf("initial claim: %v %v", got, err)
	}
	write(e.workdir, other)
	got, err := e.w.claim(ctx, nil)
	if err != nil || got == nil || got.ID != j.ID {
		t.Fatalf("added root claim: %v %v", got, err)
	}
	var body struct {
		Allowed []string `json:"allowed_workdirs"`
	}
	if err := json.Unmarshal([]byte(e.claim.Load().(string)), &body); err != nil || !slices.Equal(body.Allowed, []string{e.workdir, other}) {
		t.Fatalf("reported roots: %v %v", body.Allowed, err)
	}
	write(e.workdir)
	_, failure, _ := e.w.execute(ctx, *got, "", "", "")
	if failure == nil || failure.class != "forbidden_workdir" {
		t.Fatalf("removed root: %v", failure)
	}
	for _, broken := range []string{"{", "{}{}", "{}", `{"allowed_workdirs":["relative"]}`, `{"allowed_workdirs":[]}`} {
		if err := os.WriteFile(p, []byte(broken), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := e.w.claim(ctx, nil); err == nil || got != nil {
			t.Fatalf("broken config claim: %v %v", got, err)
		}
		_, failure, _ := e.w.execute(ctx, *got, "", "", "")
		if failure == nil {
			t.Fatal("broken config allowed execution")
		}
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if got, err := e.w.claim(ctx, nil); err == nil || got != nil {
		t.Fatalf("missing config claim: %v %v", got, err)
	}
	write(e.workdir)
	if _, err := e.w.claim(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(e.claim.Load().(string)), &body); err != nil || !slices.Equal(body.Allowed, []string{e.workdir}) {
		t.Fatalf("reported removal: %v %v", body.Allowed, err)
	}
}
