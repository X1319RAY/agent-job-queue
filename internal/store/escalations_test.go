package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDeadJobRaisesOneEscalation(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	nj := produceJob("dead")
	nj.MaxAttempts = 1
	j := mustCreate(t, s, nj)
	c := mustClaim(t, s, "w")
	if _, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: "nonzero_exit", ErrorMessage: "secret output"}); err != nil {
		t.Fatal(err)
	}
	es, err := s.ListEscalations(ctx, EscalationFilter{State: EscalationOpen})
	if err != nil || len(es) != 1 {
		t.Fatalf("escalations = %v, %v; want one", es, err)
	}
	e := es[0]
	if e.JobID != j.ID || e.Reason != "nonzero_exit" || e.State != EscalationOpen || e.Forwarded {
		t.Fatalf("escalation = %+v", e)
	}
	// Free text from the run never reaches the escalation (R17).
	if strings.Contains(string(e.Detail), "secret") {
		t.Fatalf("detail leaks the error message: %s", e.Detail)
	}
}

func TestRetriedFailureRaisesNoEscalation(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	j := mustCreate(t, s, produceJob("retry"))
	c := mustClaim(t, s, "w")
	if _, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: "nonzero_exit"}); err != nil {
		t.Fatal(err)
	}
	if es, _ := s.ListEscalations(ctx, EscalationFilter{}); len(es) != 0 {
		t.Fatalf("escalations = %v, want none while attempts remain", es)
	}
}

func TestRateLimitRaisesEscalationWithResumeTime(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()
	j := mustCreate(t, s, produceJob("limit"))
	for i := 0; i < 2; i++ {
		c := mustClaim(t, s, "w")
		if _, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: ErrClassRateLimited, RetryAfter: time.Minute}); err != nil {
			t.Fatal(err)
		}
		clk.Advance(3 * time.Hour)
	}
	es, err := s.ListEscalations(ctx, EscalationFilter{State: EscalationOpen})
	if err != nil || len(es) != 1 {
		t.Fatalf("escalations = %v, %v; want one open rate_limited per job", es, err)
	}
	if es[0].Reason != ErrClassRateLimited || !strings.Contains(string(es[0].Detail), `"paused_until"`) || !strings.Contains(string(es[0].Detail), `"agent":"claude"`) {
		t.Fatalf("escalation = %+v", es[0])
	}
}

func TestResolveEscalation(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	nj := produceJob("resolve")
	nj.MaxAttempts = 1
	j := mustCreate(t, s, nj)
	c := mustClaim(t, s, "w")
	if _, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: "nonzero_exit"}); err != nil {
		t.Fatal(err)
	}
	es, _ := s.ListEscalations(ctx, EscalationFilter{})
	id := es[0].ID

	if _, err := s.ResolveEscalation(ctx, id, "muse", "explode", ""); !errors.Is(err, ErrValidation) {
		t.Fatalf("unknown action: err = %v", err)
	}
	if _, err := s.ResolveEscalation(ctx, id, "muse", EscalationForward, strings.Repeat("x", 501)); !errors.Is(err, ErrValidation) {
		t.Fatalf("long note: err = %v", err)
	}
	e, err := s.ResolveEscalation(ctx, id, "muse", EscalationForward, "needs the user")
	if err != nil || !e.Forwarded || e.State != EscalationOpen {
		t.Fatalf("forward = %+v, %v", e, err)
	}
	fw := true
	if got, _ := s.ListEscalations(ctx, EscalationFilter{Forwarded: &fw}); len(got) != 1 {
		t.Fatalf("forwarded list = %v", got)
	}
	e, err = s.ResolveEscalation(ctx, id, "reed", EscalationClose, "done")
	if err != nil || e.State != EscalationResolved || e.ResolvedBy != "reed" || e.Action != EscalationClose || e.Note != "done" {
		t.Fatalf("close = %+v, %v", e, err)
	}
	if _, err := s.ResolveEscalation(ctx, id, "reed", EscalationClose, ""); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("second close: err = %v", err)
	}
	if _, err := s.ResolveEscalation(ctx, 999, "reed", EscalationClose, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: err = %v", err)
	}
	if got, _ := s.ListEscalations(ctx, EscalationFilter{State: EscalationOpen}); len(got) != 0 {
		t.Fatalf("open after close = %v", got)
	}
}

func TestListEscalationsAfterCursor(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	for _, k := range []string{"a", "b"} {
		nj := produceJob(k)
		nj.MaxAttempts = 1
		j := mustCreate(t, s, nj)
		c := mustClaim(t, s, "w")
		if _, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: "nonzero_exit"}); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := s.ListEscalations(ctx, EscalationFilter{})
	if len(all) != 2 || all[0].ID >= all[1].ID {
		t.Fatalf("list = %v, want two in ID order", all)
	}
	if got, _ := s.ListEscalations(ctx, EscalationFilter{After: all[0].ID}); len(got) != 1 || got[0].ID != all[1].ID {
		t.Fatalf("after = %v", got)
	}
}
