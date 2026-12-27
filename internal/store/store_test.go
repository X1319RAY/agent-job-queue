package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
)

// fakeClock lets tests move time forward deterministically.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestStore(t *testing.T) (*Store, *fakeClock, string) {
	t.Helper()
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	path := filepath.Join(t.TempDir(), "jobs.db")
	s, err := Open(path, Options{Now: clk.Now, Lease: 2 * time.Minute})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, clk, path
}

func produceJob(key string) NewJob {
	return NewJob{
		IdempotencyKey: key,
		Kind:           KindProduce,
		Agent:          "claude",
		Mode:           ModeNew,
		Permission:     PermWorkspaceWrite,
		Workdir:        "/work/demo",
		Prompt:         "write a haiku",
		MaxAttempts:    3,
	}
}

// reedOwner is the queue owner, who may continue any CLI session or lane.
var reedOwner = auth.Principal{Name: "reed", Scopes: map[string]bool{auth.ScopeTokensWrite: true}}

func mustCreate(t *testing.T, s *Store, nj NewJob) Job {
	t.Helper()
	j, _, err := s.CreateFor(context.Background(), nj, reedOwner, false)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return j
}

func mustClaim(t *testing.T, s *Store, worker string, agents ...string) Job {
	t.Helper()
	if len(agents) == 0 {
		agents = []string{"claude", "codex"}
	}
	j, err := s.Claim(context.Background(), worker, agents)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if j == nil {
		t.Fatalf("claim: expected a job, got none")
	}
	return *j
}

func TestCreateJobIsIdempotent(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()

	a, created, err := s.CreateJob(ctx, produceJob("k1"), "reed", false)
	if err != nil || !created {
		t.Fatalf("first create: created=%v err=%v", created, err)
	}
	b, created, err := s.CreateJob(ctx, produceJob("k1"), "reed", false)
	if err != nil {
		t.Fatalf("second create: %v", err)
	}
	if created {
		t.Fatalf("second create with same key must not create a new job")
	}
	if a.ID != b.ID {
		t.Fatalf("expected same job, got %s and %s", a.ID, b.ID)
	}
	jobs, err := s.List(ctx, ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("expected exactly 1 job, got %d", len(jobs))
	}
}

func TestCreateJobValidation(t *testing.T) {
	s, _, _ := newTestStore(t)
	cases := map[string]func(*NewJob){
		"missing key":      func(j *NewJob) { j.IdempotencyKey = "" },
		"bad kind":         func(j *NewJob) { j.Kind = KindFix },
		"bad permission":   func(j *NewJob) { j.Permission = "root" },
		"resume no sess":   func(j *NewJob) { j.Mode = ModeResume },
		"empty prompt":     func(j *NewJob) { j.Prompt = "" },
		"artifact escapes": func(j *NewJob) { j.ExpectedArtifacts = []string{"../x"} },
		"artifact abs":     func(j *NewJob) { j.ExpectedArtifacts = []string{"/etc/passwd"} },
		"bad schema":       func(j *NewJob) { j.OutputSchema = json.RawMessage(`[1]`) },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			nj := produceJob("v-" + name)
			mut(&nj)
			_, _, err := s.CreateJob(context.Background(), nj, "reed", false)
			if !errors.Is(err, ErrValidation) {
				t.Fatalf("expected ErrValidation, got %v", err)
			}
		})
	}
}

func TestApprovalGate(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	j, _, err := s.CreateJob(ctx, produceJob("k"), "muse", true)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != StateAwaitingApproval {
		t.Fatalf("state = %s", j.State)
	}
	if got, _ := s.Claim(ctx, "w1", []string{"claude"}); got != nil {
		t.Fatalf("awaiting_approval job must not be claimable")
	}
	if _, err := s.Approve(ctx, j.ID, auth.Principal{Name: "reed"}, Approval{Basis: "manual"}); err != nil {
		t.Fatal(err)
	}
	mustClaim(t, s, "w1")
	if _, err := s.Approve(ctx, j.ID, auth.Principal{Name: "reed"}, Approval{Basis: "manual"}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("approving a running job: expected ErrInvalidState, got %v", err)
	}
}

func TestConcurrentClaimHandsOutJobOnce(t *testing.T) {
	s, clk, path := newTestStore(t)
	mustCreate(t, s, produceJob("only"))

	// A second, independent connection pool simulates a separate process.
	s2, err := Open(path, Options{Now: clk.Now, Lease: 2 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	const n = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := 0
	errs := []error{}
	for i := 0; i < n; i++ {
		wg.Add(1)
		st := s
		if i%2 == 1 {
			st = s2
		}
		go func(st *Store, i int) {
			defer wg.Done()
			j, err := st.Claim(context.Background(), "w", []string{"claude"})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			if j != nil {
				got++
			}
		}(st, i)
	}
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("claim errors: %v", errs)
	}
	if got != 1 {
		t.Fatalf("expected exactly 1 successful claim, got %d", got)
	}
}

func TestClaimFiltersByAgent(t *testing.T) {
	s, _, _ := newTestStore(t)
	mustCreate(t, s, produceJob("k"))
	if j, _ := s.Claim(context.Background(), "w", []string{"codex"}); j != nil {
		t.Fatalf("codex-only worker must not get a claude job")
	}
}

func TestExpiredLeaseReturnsJobToQueue(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()
	j := mustCreate(t, s, produceJob("k"))
	first := mustClaim(t, s, "w1")
	if first.Attempt != 1 {
		t.Fatalf("attempt = %d", first.Attempt)
	}

	clk.Advance(3 * time.Minute) // past the 2 minute lease
	n, err := s.Reap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("reaped %d jobs, want 1", n)
	}
	got, _ := s.Get(ctx, j.ID)
	if got.State != StateQueued || got.LeaseOwner != "" {
		t.Fatalf("after reap: state=%s owner=%q", got.State, got.LeaseOwner)
	}
	second := mustClaim(t, s, "w2")
	if second.Attempt != 2 || second.LeaseOwner != "w2" {
		t.Fatalf("second claim: attempt=%d owner=%s", second.Attempt, second.LeaseOwner)
	}
}

func TestClaimReapsExpiredLeasesItself(t *testing.T) {
	s, clk, _ := newTestStore(t)
	mustCreate(t, s, produceJob("k"))
	mustClaim(t, s, "w1")
	clk.Advance(3 * time.Minute)
	j := mustClaim(t, s, "w2") // no separate reaper run
	if j.Attempt != 2 {
		t.Fatalf("attempt = %d", j.Attempt)
	}
}

func TestHeartbeatExtendsLease(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()
	mustCreate(t, s, produceJob("k"))
	j := mustClaim(t, s, "w1")
	clk.Advance(90 * time.Second)
	hb, err := s.Heartbeat(ctx, j.ID, Lease{Owner: "w1", Attempt: 1}, HeartbeatInput{Started: true, AgentSessionID: "sess-1"})
	if err != nil {
		t.Fatal(err)
	}
	if hb.StartedAt == nil || hb.AgentSessionID != "sess-1" {
		t.Fatalf("heartbeat did not record start/session: %+v", hb)
	}
	clk.Advance(90 * time.Second) // 180s after claim, 90s after heartbeat
	if n, _ := s.Reap(ctx); n != 0 {
		t.Fatalf("lease should have been extended, reaped %d", n)
	}
}

func TestStaleAttemptIsRejected(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()
	mustCreate(t, s, produceJob("k"))
	old := mustClaim(t, s, "w1")
	clk.Advance(3 * time.Minute)
	cur := mustClaim(t, s, "w2")

	oldLease := Lease{Owner: "w1", Attempt: old.Attempt}
	if _, err := s.Complete(ctx, old.ID, oldLease, CompleteInput{Result: json.RawMessage(`{"text":"late"}`)}); !errors.Is(err, ErrLeaseMismatch) {
		t.Fatalf("stale complete: expected ErrLeaseMismatch, got %v", err)
	}
	if _, err := s.Heartbeat(ctx, old.ID, oldLease, HeartbeatInput{}); !errors.Is(err, ErrLeaseMismatch) {
		t.Fatalf("stale heartbeat: expected ErrLeaseMismatch, got %v", err)
	}
	if _, err := s.Fail(ctx, old.ID, oldLease, FailInput{ErrorClass: "nonzero_exit"}); !errors.Is(err, ErrLeaseMismatch) {
		t.Fatalf("stale fail: expected ErrLeaseMismatch, got %v", err)
	}
	// Same owner name but an old attempt number is stale too.
	if _, err := s.Complete(ctx, cur.ID, Lease{Owner: "w2", Attempt: 1}, CompleteInput{}); !errors.Is(err, ErrLeaseMismatch) {
		t.Fatalf("wrong attempt: expected ErrLeaseMismatch, got %v", err)
	}
	done, err := s.Complete(ctx, cur.ID, Lease{Owner: "w2", Attempt: cur.Attempt}, CompleteInput{Result: json.RawMessage(`{"text":"ok"}`)})
	if err != nil {
		t.Fatalf("current complete: %v", err)
	}
	if done.State != StateSucceeded {
		t.Fatalf("state = %s", done.State)
	}
}

func TestCompleteAfterLeaseExpiryIsRejected(t *testing.T) {
	s, clk, _ := newTestStore(t)
	mustCreate(t, s, produceJob("k"))
	j := mustClaim(t, s, "w1")
	clk.Advance(3 * time.Minute) // expired, but not reaped yet
	_, err := s.Complete(context.Background(), j.ID, Lease{Owner: "w1", Attempt: 1}, CompleteInput{})
	if !errors.Is(err, ErrLeaseMismatch) {
		t.Fatalf("expected ErrLeaseMismatch, got %v", err)
	}
}

func TestCompleteIsIdempotentForSameAttempt(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	nj := produceJob("k")
	nj.AutoReview = boolPtr(false)
	mustCreate(t, s, nj)
	j := mustClaim(t, s, "w1")
	l := Lease{Owner: "w1", Attempt: 1}
	if _, err := s.Complete(ctx, j.ID, l, CompleteInput{Result: json.RawMessage(`{"text":"a"}`)}); err != nil {
		t.Fatal(err)
	}
	// The worker's outbox may resend after a lost response.
	again, err := s.Complete(ctx, j.ID, l, CompleteInput{Result: json.RawMessage(`{"text":"a"}`)})
	if err != nil {
		t.Fatalf("resend must succeed idempotently: %v", err)
	}
	if again.State != StateSucceeded {
		t.Fatalf("state = %s", again.State)
	}
	evs, _ := s.Events(ctx, j.ID)
	completed := 0
	for _, e := range evs {
		if e.Type == "completed" {
			completed++
		}
	}
	if completed != 1 {
		t.Fatalf("expected 1 completed event, got %d", completed)
	}
}

func TestFailRetriesThenDead(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()
	nj := produceJob("k")
	nj.MaxAttempts = 2
	j := mustCreate(t, s, nj)

	c1 := mustClaim(t, s, "w")
	got, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c1.Attempt}, FailInput{ErrorClass: "nonzero_exit", ErrorMessage: "exit 1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateQueued {
		t.Fatalf("after 1st failure state = %s", got.State)
	}
	if j2, _ := s.Claim(ctx, "w", []string{"claude"}); j2 != nil {
		t.Fatalf("retry must wait for backoff")
	}
	clk.Advance(10 * time.Minute)
	c2 := mustClaim(t, s, "w")
	got, err = s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c2.Attempt}, FailInput{ErrorClass: "nonzero_exit"})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateDead {
		t.Fatalf("after max attempts state = %s, want dead", got.State)
	}
}

func TestLeaseExpiryAtMaxAttemptsIsDead(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()
	nj := produceJob("k")
	nj.MaxAttempts = 1
	j := mustCreate(t, s, nj)
	mustClaim(t, s, "w")
	clk.Advance(3 * time.Minute)
	if _, err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, j.ID)
	if got.State != StateDead || got.ErrorClass != "lease_expired" {
		t.Fatalf("state=%s class=%s", got.State, got.ErrorClass)
	}
}

func TestRateLimitPausesAgentWithoutConsumingAttempt(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()
	nj := produceJob("k")
	nj.MaxAttempts = 1
	j := mustCreate(t, s, nj)
	c := mustClaim(t, s, "w")
	got, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: ErrClassRateLimited, RetryAfter: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	// attempt stays monotonic (it is the fencing token); the budget grows instead.
	if got.State != StateQueued || got.Attempt != 1 || got.MaxAttempts != 2 {
		t.Fatalf("state=%s attempt=%d max=%d, want queued/1/2", got.State, got.Attempt, got.MaxAttempts)
	}
	mustCreate(t, s, produceJob("other"))
	if j2, _ := s.Claim(ctx, "w", []string{"claude"}); j2 != nil {
		t.Fatalf("paused agent must not be handed jobs")
	}
	agents, _ := s.Agents(ctx)
	if len(agents) != 1 || agents[0].Agent != "claude" || agents[0].PausedUntil == nil {
		t.Fatalf("agent status = %+v", agents)
	}
	clk.Advance(31 * time.Minute)
	mustClaim(t, s, "w")
}

func TestAgentLimitReasonAfterPauseAndSuccess(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()
	mustCreate(t, s, produceJob("limited"))
	claimed := mustClaim(t, s, "w")
	const reason = "usage limit reached"
	_, err := s.Fail(ctx, claimed.ID, Lease{Owner: "w", Attempt: claimed.Attempt}, FailInput{
		ErrorClass: ErrClassRateLimited, ErrorMessage: reason, RetryAfter: 30 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	status := func() AgentStatus {
		t.Helper()
		agents, err := s.Agents(ctx)
		if err != nil || len(agents) != 1 {
			t.Fatalf("Agents() = %+v, %v; want one agent", agents, err)
		}
		return agents[0]
	}
	paused := status()
	if paused.PausedUntil == nil || paused.Reason != reason || paused.ConsecutiveLimits != 1 {
		t.Fatalf("active pause = %+v", paused)
	}
	clk.Advance(paused.PausedUntil.Sub(clk.Now()))
	if got := status(); got.PausedUntil != nil || got.Reason != "" || got.ConsecutiveLimits != 1 {
		t.Errorf("at pause expiry = %+v; want no deadline or reason and one consecutive limit", got)
	}

	retry := mustClaim(t, s, "w")
	_, err = s.Complete(ctx, retry.ID, Lease{Owner: "w", Attempt: retry.Attempt}, CompleteInput{})
	if err != nil {
		t.Fatal(err)
	}
	if got := status(); got.Reason != "" || got.PausedUntil != nil ||
		got.ConsecutiveLimits != 0 || !got.UpdatedAt.Equal(paused.UpdatedAt) {
		t.Errorf("after success = %+v; want no pause or reason, zero consecutive limits and updated_at %v", got, paused.UpdatedAt)
	}
}

// A job that changed protected paths (CLI settings, git hooks) is never
// retried: running it again in the same, already-changed directory would load
// what it wrote.
func TestProtectedPathModifiedIsNotRetried(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	nj := produceJob("k")
	nj.MaxAttempts = 3
	j := mustCreate(t, s, nj)
	c := mustClaim(t, s, "w")
	got, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: ErrClassProtectedPathModified, ErrorMessage: ".claude/settings.json"})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateDead || got.ErrorClass != ErrClassProtectedPathModified {
		t.Fatalf("state=%s class=%s, want dead/%s", got.State, got.ErrorClass, ErrClassProtectedPathModified)
	}
}

// A job the CLI refused a tool to is not retried: the same prompt with the
// same permissions is refused again. It escalates like any dead job.
func TestPermissionDeniedIsNotRetried(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	nj := produceJob("k")
	nj.MaxAttempts = 3
	j := mustCreate(t, s, nj)
	c := mustClaim(t, s, "w")
	got, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: ErrClassPermissionDenied, ErrorMessage: "Bash"})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateDead || got.ErrorClass != ErrClassPermissionDenied {
		t.Fatalf("state=%s class=%s, want dead/%s", got.State, got.ErrorClass, ErrClassPermissionDenied)
	}
	es, err := s.ListEscalations(ctx, EscalationFilter{})
	if err != nil || len(es) != 1 || es[0].Reason != ErrClassPermissionDenied {
		t.Fatalf("escalations = %+v, %v", es, err)
	}
}

// A job that keeps reporting rate_limited gets only MaxRateLimitRequeues free
// requeues; then it is an ordinary failure that does not pause the agent.
func TestRateLimitRequeuesAreCapped(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()
	nj := produceJob("k")
	nj.MaxAttempts = 1
	j := mustCreate(t, s, nj)
	for i := 0; i < MaxRateLimitRequeues; i++ {
		clk.Advance(24 * time.Hour)
		c := mustClaim(t, s, "w")
		got, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: ErrClassRateLimited})
		if err != nil || got.State != StateQueued || got.ErrorClass != ErrClassRateLimited {
			t.Fatalf("round %d: %+v %v", i, got, err)
		}
	}
	clk.Advance(24 * time.Hour)
	before, _ := s.Agents(ctx)
	c := mustClaim(t, s, "w")
	got, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: ErrClassRateLimited})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateDead || got.ErrorClass != ErrClassRateLimitExhausted {
		t.Fatalf("state=%s class=%s, want dead/%s", got.State, got.ErrorClass, ErrClassRateLimitExhausted)
	}
	after, _ := s.Agents(ctx)
	if len(after) != 1 || len(before) != 1 || after[0].ConsecutiveLimits != before[0].ConsecutiveLimits || after[0].PausedUntil != nil {
		t.Fatalf("agent paused again: before %+v after %+v", before, after)
	}
}

func TestCancel(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	j := mustCreate(t, s, produceJob("k"))
	c := mustClaim(t, s, "w")
	if _, err := s.Cancel(ctx, j.ID, "reed"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Heartbeat(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, HeartbeatInput{}); !errors.Is(err, ErrLeaseMismatch) {
		t.Fatalf("heartbeat on cancelled job: expected ErrLeaseMismatch, got %v", err)
	}
	if _, err := s.Cancel(ctx, j.ID, "reed"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("second cancel: expected ErrInvalidState, got %v", err)
	}
}

func TestEventsAreAppendOnly(t *testing.T) {
	s, _, _ := newTestStore(t)
	mustCreate(t, s, produceJob("k"))
	if _, err := s.db.Exec(`UPDATE job_events SET type='x'`); err == nil {
		t.Fatalf("job_events update must be rejected")
	}
	if _, err := s.db.Exec(`DELETE FROM job_events`); err == nil {
		t.Fatalf("job_events delete must be rejected")
	}
}

func boolPtr(b bool) *bool { return &b }

// A short title tells people what a job is for, since prompts are long.
func TestCreateJobTitle(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	nj := produceJob("t1")
	nj.Title = "  第5幕 差分集計  "
	j := mustCreate(t, s, nj)
	if j.Title != "第5幕 差分集計" {
		t.Fatalf("title = %q, want trimmed", j.Title)
	}
	got, _ := s.Get(ctx, j.ID)
	if got.Title != "第5幕 差分集計" {
		t.Fatalf("stored title = %q", got.Title)
	}
	if j := mustCreate(t, s, produceJob("t2")); j.Title != "" {
		t.Fatalf("title without one = %q, want empty", j.Title)
	}

	for name, title := range map[string]string{
		"too long": strings.Repeat("あ", 201),
		"newline":  "a\nb",
	} {
		nj := produceJob("bad-" + name)
		nj.Title = title
		if _, _, err := s.CreateJob(ctx, nj, "reed", false); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: expected ErrValidation, got %v", name, err)
		}
	}
}

// A job aimed at one worker is claimed only by that worker.
func TestClaimHonoursTargetWorker(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	nj := produceJob("dw-only")
	nj.TargetWorker = "dw-worker"
	j := mustCreate(t, s, nj)
	if j.TargetWorker != "dw-worker" {
		t.Fatalf("target_worker = %q", j.TargetWorker)
	}
	if got, _ := s.Claim(ctx, "mv-worker", []string{"claude"}); got != nil {
		t.Fatalf("mv-worker claimed a job aimed at dw-worker")
	}
	if got := mustClaim(t, s, "dw-worker", "claude"); got.ID != j.ID {
		t.Fatalf("dw-worker claimed %s, want %s", got.ID, j.ID)
	}
}

// Jobs without a target stay open to every worker, as before.
func TestClaimWithoutTargetWorkerIsOpen(t *testing.T) {
	s, _, _ := newTestStore(t)
	a := mustCreate(t, s, produceJob("any-1"))
	b := mustCreate(t, s, produceJob("any-2"))
	if got := mustClaim(t, s, "mv-worker", "claude"); got.ID != a.ID {
		t.Fatalf("mv-worker claimed %s", got.ID)
	}
	if got := mustClaim(t, s, "dw-worker", "claude"); got.ID != b.ID {
		t.Fatalf("dw-worker claimed %s", got.ID)
	}
}

// The store accepts only worker names the caller says exist.
func TestCreateRejectsUnknownTargetWorker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.db")
	s, err := Open(path, Options{IsWorker: func(n string) bool { return n == "dw-worker" }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	nj := produceJob("typo")
	nj.TargetWorker = "dw-wroker"
	if _, _, err := s.CreateJob(context.Background(), nj, "reed", false); !errors.Is(err, ErrValidation) {
		t.Fatalf("unknown target_worker: got %v, want ErrValidation", err)
	}
	nj.TargetWorker = "dw-worker"
	if _, _, err := s.CreateJob(context.Background(), nj, "reed", false); err != nil {
		t.Fatalf("known target_worker: %v", err)
	}
}

// A worker that says where it may run only gets jobs whose workdir is inside
// one of those roots, so a Linux worker never takes a Windows job.
func TestClaimInSkipsJobsOutsideWorkdirs(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	win := produceJob("win")
	win.Workdir = `C:\ajq\work`
	w := mustCreate(t, s, win)
	lin := produceJob("lin")
	lin.Workdir = "/home/me/ajq/work/repo"
	l := mustCreate(t, s, lin)

	got, err := s.ClaimIn(ctx, "dw-worker", []string{"claude"}, []string{"/home/me/ajq/work"})
	if err != nil || got == nil || got.ID != l.ID {
		t.Fatalf("dw claimed %v (err %v), want %s", got, err, l.ID)
	}
	if got, _ := s.ClaimIn(ctx, "dw-worker", []string{"claude"}, []string{"/home/me/ajq/work"}); got != nil {
		t.Fatalf("dw claimed Windows job %s", got.ID)
	}
	got, err = s.ClaimIn(ctx, "mv-worker", []string{"claude"}, []string{`c:/AJQ/Work`})
	if err != nil || got == nil || got.ID != w.ID {
		t.Fatalf("mv claimed %v (err %v), want %s", got, err, w.ID)
	}
}

// Workers that send no roots (older builds) still claim anything, as before.
func TestClaimInWithoutWorkdirsIsOpen(t *testing.T) {
	s, _, _ := newTestStore(t)
	nj := produceJob("any")
	nj.Workdir = `C:\ajq\work`
	j := mustCreate(t, s, nj)
	got, err := s.ClaimIn(context.Background(), "old-worker", []string{"claude"}, nil)
	if err != nil || got == nil || got.ID != j.ID {
		t.Fatalf("claimed %v (err %v), want %s", got, err, j.ID)
	}
}

func openRouted(t *testing.T, route func(target string) (string, error)) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "jobs.db"), Options{Route: route})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// The store asks Route for the worker when a job names none, and stores it;
// Route's error is a validation error.
func TestCreateRoutesWithoutTarget(t *testing.T) {
	only := "dw-worker"
	s := openRouted(t, func(target string) (string, error) {
		if target != "" {
			return target, nil
		}
		if only == "" {
			return "", errors.New("set target_worker")
		}
		return only, nil
	})
	j := mustCreate(t, s, produceJob("routed"))
	if j.TargetWorker != "dw-worker" {
		t.Fatalf("target_worker = %q, want dw-worker", j.TargetWorker)
	}
	only = ""
	if _, _, err := s.CreateJob(context.Background(), produceJob("ambiguous"), "reed", false); !errors.Is(err, ErrValidation) {
		t.Fatalf("unroutable job: err = %v, want validation error", err)
	}
}

// A resumed session runs where the session lives: on the worker that ran it.
func TestCreateResumeFollowsSessionWorker(t *testing.T) {
	s := openRouted(t, func(target string) (string, error) {
		if target != "" {
			return target, nil
		}
		return "", errors.New("ambiguous")
	})
	ctx := context.Background()
	nj := produceJob("first")
	nj.TargetWorker = "mv-worker"
	mustCreate(t, s, nj)
	got := mustClaim(t, s, "mv-worker", "claude")
	if _, err := s.Complete(ctx, got.ID, Lease{Owner: "mv-worker", Attempt: got.Attempt},
		CompleteInput{AgentSessionID: "sess-1", Result: json.RawMessage(`{"text":"ok"}`)}); err != nil {
		t.Fatal(err)
	}
	r := produceJob("again")
	r.Mode = ModeResume
	r.AgentSessionID = "sess-1"
	j, _, err := s.CreateJob(ctx, r, "reed", false)
	if err != nil {
		t.Fatal(err)
	}
	if j.TargetWorker != "mv-worker" {
		t.Fatalf("resume target_worker = %q, want mv-worker", j.TargetWorker)
	}
}

func TestListEventsLimits(t *testing.T) {
	s, _, _ := newTestStore(t)
	j := mustCreate(t, s, produceJob("event-limit"))
	ctx := context.Background()
	_, err := s.db.ExecContext(ctx, `WITH RECURSIVE numbers(n) AS (
		VALUES (1) UNION ALL SELECT n + 1 FROM numbers WHERE n < 1001
	)
	INSERT INTO job_events(job_id, at, type, actor)
	SELECT ?, 0, 'test', 'system' FROM numbers`, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ limit, want int }{{0, 100}, {1, 1}, {1000, 1000}, {1001, 1000}} {
		events, err := s.ListEvents(ctx, 1, []string{"test"}, tc.limit)
		if err != nil || len(events) != tc.want {
			t.Fatalf("limit %d: got %d events, error %v, want %d events", tc.limit, len(events), err, tc.want)
		}
		if events[0].ID != 2 || events[len(events)-1].ID != int64(tc.want+1) {
			t.Fatalf("limit %d: unexpected ID range %d–%d", tc.limit, events[0].ID, events[len(events)-1].ID)
		}
	}
}

func TestApprovalEventRollback(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	j, _, err := s.CreateJob(ctx, produceJob("rollback"), "muse", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("CREATE TRIGGER reject_approval BEFORE INSERT ON job_events WHEN NEW.type='approved' BEGIN SELECT RAISE(ABORT,'approval failed'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Approve(ctx, j.ID, auth.Principal{Name: "reed"}, Approval{Basis: "manual"}); err == nil || !strings.Contains(err.Error(), "approval failed") {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, j.ID); err != nil || got.State != StateAwaitingApproval {
		t.Fatal(got.State, err)
	}
}

func TestRejectUnsafeReportedSession(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	const bad = "--settings"
	_, hb := s.Heartbeat(ctx, "job", Lease{}, HeartbeatInput{AgentSessionID: bad})
	_, done := s.Complete(ctx, "job", Lease{}, CompleteInput{AgentSessionID: bad, Result: json.RawMessage("{}")})
	_, fail := s.Fail(ctx, "job", Lease{}, FailInput{AgentSessionID: bad, ErrorClass: "failed"})
	for name, err := range map[string]error{"heartbeat": hb, "complete": done, "fail": fail} {
		if !errors.Is(err, ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
