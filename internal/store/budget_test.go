package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// q8Budget is the budget the user chose (Q8): 60 minutes, 6 claims, the same
// cause twice, per root job.
var q8Budget = Budget{MaxRuntime: 60 * time.Minute, MaxClaims: 6, MaxSameCause: 2}

func newBudgetStore(t *testing.T, b Budget) (*Store, *fakeClock) {
	t.Helper()
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	s, err := Open(filepath.Join(t.TempDir(), "jobs.db"), Options{Now: clk.Now, Lease: 2 * time.Minute,
		RetryBase: time.Second, RetryMax: time.Second, Budget: b})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, clk
}

func budgetEscalation(t *testing.T, s *Store, rootID string) Escalation {
	t.Helper()
	es, err := s.ListEscalations(context.Background(), EscalationFilter{State: EscalationOpen})
	if err != nil {
		t.Fatal(err)
	}
	var found []Escalation
	for _, e := range es {
		if e.Reason == ReasonBudgetExceeded {
			found = append(found, e)
		}
	}
	if len(found) != 1 || found[0].JobID != rootID {
		t.Fatalf("budget escalations = %+v (all %+v), want one on %s", found, es, rootID)
	}
	return found[0]
}

func detailOf(t *testing.T, e Escalation) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal(e.Detail, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestBudgetSameCauseCountsOtherJobsOfTheWorkflow(t *testing.T) {
	s, clk := newBudgetStore(t, q8Budget)
	ctx := context.Background()
	nj := produceJob("same")
	nj.MaxAttempts = 5
	j := mustCreate(t, s, nj)
	// The root fails once, is retried and completes.
	c := mustClaim(t, s, "w", "claude")
	got, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: "nonzero_exit"})
	if err != nil || got.State != StateQueued {
		t.Fatalf("first failure: state %s, %v; want queued", got.State, err)
	}
	clk.Advance(2 * time.Second)
	c = mustClaim(t, s, "w", "claude")
	if _, err := s.Complete(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, CompleteInput{Result: json.RawMessage(`{"text":"done"}`)}); err != nil {
		t.Fatal(err)
	}
	// The same cause in another job of the workflow stops it.
	rv := mustClaim(t, s, "w", "codex")
	got, err = s.Fail(ctx, rv.ID, Lease{Owner: "w", Attempt: rv.Attempt}, FailInput{ErrorClass: "nonzero_exit"})
	if err != nil || got.State != StateDead {
		t.Fatalf("same cause in another job: state %s, %v; want dead", got.State, err)
	}
	d := detailOf(t, budgetEscalation(t, s, j.ID))
	if d["limit"] != BudgetSameCause || d["error_class"] != "nonzero_exit" || d["used"] != 2.0 || d["max"] != 2.0 {
		t.Fatalf("detail = %v", d)
	}
}

// Retries of one job are limited by max_attempts, not by the same-cause budget.
func TestBudgetSameCauseDoesNotCountRetriesOfOneJob(t *testing.T) {
	s, clk := newBudgetStore(t, q8Budget)
	ctx := context.Background()
	j := mustCreate(t, s, produceJob("retries")) // max_attempts 3
	for i, want := range []string{StateQueued, StateQueued, StateDead} {
		c := mustClaim(t, s, "w")
		got, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: "timeout"})
		if err != nil || got.State != want {
			t.Fatalf("failure %d: state %s, %v; want %s", i+1, got.State, err, want)
		}
		clk.Advance(2 * time.Second)
	}
	got, _ := s.Get(ctx, j.ID)
	if got.ErrorClass != "timeout" {
		t.Fatalf("error_class = %q, want timeout (dead by max_attempts, not budget)", got.ErrorClass)
	}
	es, _ := s.ListEscalations(ctx, EscalationFilter{State: EscalationOpen})
	for _, e := range es {
		if e.Reason == ReasonBudgetExceeded {
			t.Fatalf("unexpected budget escalation: %+v", e)
		}
	}
}

func TestBudgetDifferentCausesDoNotAddUp(t *testing.T) {
	s, clk := newBudgetStore(t, q8Budget)
	ctx := context.Background()
	nj := produceJob("diff")
	nj.MaxAttempts = 5
	j := mustCreate(t, s, nj)
	for _, class := range []string{"nonzero_exit", "timeout", ErrClassSessionBusy, ErrClassSessionBusy} {
		c := mustClaim(t, s, "w")
		got, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: class})
		if err != nil || got.State != StateQueued {
			t.Fatalf("%s: state %s, %v; want queued", class, got.State, err)
		}
		clk.Advance(time.Minute)
	}
}

func TestBudgetClaimLimitCountsTheWholeWorkflow(t *testing.T) {
	s, clk := newBudgetStore(t, Budget{MaxClaims: 2})
	ctx := context.Background()
	nj := produceJob("claims")
	nj.MaxAttempts = 5
	j := mustCreate(t, s, nj)
	// Free requeues (session busy) do not count as claims.
	c := mustClaim(t, s, "w")
	if _, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: ErrClassSessionBusy}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	c = mustClaim(t, s, "w")
	if _, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: "nonzero_exit"}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	// The second counted claim succeeds; the review is the third.
	c = mustClaim(t, s, "w")
	if _, err := s.Complete(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, CompleteInput{Result: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if next, err := s.Claim(ctx, "w", []string{"claude", "codex"}); err != nil || next != nil {
		t.Fatalf("claim over budget = %+v, %v; want none", next, err)
	}
	jobs, err := s.List(ctx, ListFilter{RootID: j.ID})
	if err != nil {
		t.Fatal(err)
	}
	var review Job
	for _, x := range jobs {
		if x.Kind == KindReview {
			review = x
		}
	}
	if review.State != StateDead || review.ErrorClass != ErrClassBudgetExceeded {
		t.Fatalf("review = %s/%s, want dead/%s", review.State, review.ErrorClass, ErrClassBudgetExceeded)
	}
	d := detailOf(t, budgetEscalation(t, s, j.ID))
	if d["limit"] != BudgetClaims || d["used"] != 2.0 || d["max"] != 2.0 {
		t.Fatalf("detail = %v", d)
	}
	root, _ := s.Get(ctx, j.ID)
	if root.ReviewStatus != ReviewEscalated {
		t.Fatalf("root review_status = %s, want escalated", root.ReviewStatus)
	}
}

func TestBudgetClaimsAllowAdditionalReviewRounds(t *testing.T) {
	for _, tc := range []struct {
		rounds       int
		retryProduce bool
		exhaust      bool
	}{
		{rounds: 3, retryProduce: true},
		{rounds: 4},
		{rounds: 10},
		{rounds: 3, retryProduce: true, exhaust: true},
	} {
		t.Run(fmt.Sprintf("rounds=%d/retry=%t/exhaust=%t", tc.rounds, tc.retryProduce, tc.exhaust), func(t *testing.T) {
			s, clk := newBudgetStore(t, q8Budget)
			ctx := context.Background()
			nj := produceJob("long-review")
			nj.MaxReviewRounds = tc.rounds
			root := mustCreate(t, s, nj)
			failNext := func(agent, class string) {
				t.Helper()
				j := mustClaim(t, s, "w", agent)
				got, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: j.Attempt}, FailInput{ErrorClass: class})
				if err != nil || got.State != StateQueued {
					t.Fatalf("failure: state %s, %v; want queued", got.State, err)
				}
				clk.Advance(2 * time.Second)
			}
			if tc.retryProduce {
				failNext("claude", "nonzero_exit")
			}
			completeNext(t, s, "w", []string{"claude"}, `{}`, "sess-A")
			for round := 1; round < tc.rounds; round++ {
				completeNext(t, s, "w", []string{"codex"}, reviewResult("changes_requested", fmt.Sprint(round)), "")
				completeNext(t, s, "w", []string{"claude"}, `{}`, "sess-A")
			}
			want := ReviewApproved
			if tc.exhaust {
				failNext("codex", "timeout")
				failNext("codex", "timeout")
				if j, err := s.Claim(ctx, "w", []string{"codex"}); err != nil || j != nil {
					t.Fatalf("claim over budget = %+v, %v; want none", j, err)
				}
				d := detailOf(t, budgetEscalation(t, s, root.ID))
				if d["limit"] != BudgetClaims || d["used"] != 8.0 || d["max"] != 8.0 {
					t.Fatalf("detail = %v", d)
				}
				want = ReviewEscalated
			} else {
				completeNext(t, s, "w", []string{"codex"}, reviewResult("approved"), "")
			}
			got, err := s.Get(ctx, root.ID)
			if err != nil || got.ReviewStatus != want {
				t.Fatalf("review_status = %q, %v; want %q", got.ReviewStatus, err, want)
			}
		})
	}
}

func TestBudgetRuntimeStopsARunningJobAtHeartbeat(t *testing.T) {
	s, clk := newBudgetStore(t, q8Budget)
	ctx := context.Background()
	j := mustCreate(t, s, produceJob("long"))
	c := mustClaim(t, s, "w")
	l := Lease{Owner: "w", Attempt: c.Attempt}
	for i := 0; i < 59; i++ {
		clk.Advance(time.Minute)
		if _, err := s.Heartbeat(ctx, j.ID, l, HeartbeatInput{}); err != nil {
			t.Fatalf("heartbeat at %d min: %v", i+1, err)
		}
	}
	clk.Advance(time.Minute)
	if _, err := s.Heartbeat(ctx, j.ID, l, HeartbeatInput{}); !errors.Is(err, ErrLeaseMismatch) {
		t.Fatalf("heartbeat at 60 min = %v, want ErrLeaseMismatch so the worker stops the run", err)
	}
	got, _ := s.Get(ctx, j.ID)
	if got.State != StateDead || got.ErrorClass != ErrClassBudgetExceeded {
		t.Fatalf("job = %s/%s, want dead/%s", got.State, got.ErrorClass, ErrClassBudgetExceeded)
	}
	d := detailOf(t, budgetEscalation(t, s, j.ID))
	if d["limit"] != BudgetRuntime || d["max"] != 3600.0 {
		t.Fatalf("detail = %v", d)
	}
}

func TestBudgetRuntimeAddsUpAttemptsAndSkipsWaiting(t *testing.T) {
	s, clk := newBudgetStore(t, Budget{MaxRuntime: 30 * time.Minute})
	ctx := context.Background()
	nj := produceJob("sum")
	nj.MaxAttempts = 5
	j := mustCreate(t, s, nj)
	beat := func(l Lease, minutes int) error {
		for i := 0; i < minutes; i++ {
			clk.Advance(time.Minute)
			if _, err := s.Heartbeat(ctx, j.ID, l, HeartbeatInput{}); err != nil {
				return err
			}
		}
		return nil
	}
	c := mustClaim(t, s, "w")
	if err := beat(Lease{Owner: "w", Attempt: c.Attempt}, 20); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: "nonzero_exit"}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(3 * time.Hour) // waiting in the queue does not count
	c = mustClaim(t, s, "w")
	l := Lease{Owner: "w", Attempt: c.Attempt}
	if err := beat(l, 9); err != nil {
		t.Fatalf("29 minutes used: %v", err)
	}
	if err := beat(l, 1); !errors.Is(err, ErrLeaseMismatch) {
		t.Fatalf("30 minutes used = %v, want ErrLeaseMismatch", err)
	}
}

func TestBudgetUsage(t *testing.T) {
	s, clk := newBudgetStore(t, q8Budget)
	ctx := context.Background()
	nj := produceJob("usage")
	nj.MaxAttempts = 5
	j := mustCreate(t, s, nj)
	c := mustClaim(t, s, "w")
	clk.Advance(90 * time.Second)
	if _, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: "nonzero_exit"}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour) // waiting in the queue
	c = mustClaim(t, s, "w")
	clk.Advance(30 * time.Second)
	u, err := s.BudgetUsage(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Claims != 2 || u.Runtime != 2*time.Minute || u.SameCause["nonzero_exit"] != 1 {
		t.Fatalf("usage = %+v", u)
	}
}

func TestNoBudgetMeansNoLimit(t *testing.T) {
	s, clk := newBudgetStore(t, Budget{})
	ctx := context.Background()
	nj := produceJob("free")
	nj.MaxAttempts = 3
	j := mustCreate(t, s, nj)
	for i := 0; i < 2; i++ {
		c := mustClaim(t, s, "w")
		got, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: "nonzero_exit"})
		if err != nil || got.State != StateQueued {
			t.Fatalf("failure %d: %s, %v; want queued without a budget", i+1, got.State, err)
		}
		clk.Advance(time.Minute)
	}
}

func TestKillSwitchStopsRunningAndHoldsQueued(t *testing.T) {
	s, _ := newBudgetStore(t, Budget{})
	ctx := context.Background()
	running := mustCreate(t, s, produceJob("run"))
	c := mustClaim(t, s, "w")
	waiting := mustCreate(t, s, produceJob("wait"))

	k, err := s.SetKillSwitch(ctx, true, "muse")
	if err != nil || !k.Engaged || k.By != "muse" || k.At == nil {
		t.Fatalf("engage = %+v, %v", k, err)
	}
	got, _ := s.Get(ctx, running.ID)
	if got.State != StateCancelled {
		t.Fatalf("running job = %s, want cancelled", got.State)
	}
	// The worker's next heartbeat sees the lease is gone and stops the CLI.
	if _, err := s.Heartbeat(ctx, running.ID, Lease{Owner: "w", Attempt: c.Attempt}, HeartbeatInput{}); !errors.Is(err, ErrLeaseMismatch) {
		t.Fatalf("heartbeat = %v, want ErrLeaseMismatch", err)
	}
	if j, err := s.Claim(ctx, "w", []string{"claude"}); err != nil || j != nil {
		t.Fatalf("claim while engaged = %+v, %v; want none", j, err)
	}
	if got, _ := s.Get(ctx, waiting.ID); got.State != StateQueued {
		t.Fatalf("queued job = %s, want it held in the queue", got.State)
	}
	if k, err := s.KillSwitch(ctx); err != nil || !k.Engaged {
		t.Fatalf("state = %+v, %v", k, err)
	}

	if k, err := s.SetKillSwitch(ctx, false, "reed"); err != nil || k.Engaged || k.By != "reed" {
		t.Fatalf("release = %+v, %v", k, err)
	}
	if j := mustClaim(t, s, "w", "claude"); j.ID != waiting.ID {
		t.Fatalf("claimed %s after release, want %s", j.ID, waiting.ID)
	}
}

func TestKillSwitchStartsReleased(t *testing.T) {
	s, _ := newBudgetStore(t, Budget{})
	k, err := s.KillSwitch(context.Background())
	if err != nil || k.Engaged || k.At != nil {
		t.Fatalf("initial = %+v, %v", k, err)
	}
}
