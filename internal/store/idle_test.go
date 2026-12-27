package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
)

func TestProjectIdle(t *testing.T) {
	s, c, _ := newTestStore(t)
	ctx := context.Background()
	p := auth.Principal{Name: "orch", Orchestrator: true}
	create := func(i int) Job {
		n := produceJob(fmt.Sprint(i))
		n.Project = "demo"
		j, _, err := s.CreateFor(ctx, n, p, false)
		if err != nil || j.Project != "demo" {
			t.Fatal(j, err)
		}
		return j
	}
	tick := func(want int) Escalation {
		t.Helper()
		if err := s.CheckIdle(ctx, 3*time.Minute, 5); err != nil {
			t.Fatal(err)
		}
		es, err := s.ListEscalations(ctx, EscalationFilter{State: "open"})
		if err != nil || len(es) != want {
			t.Fatal(es, err)
		}
		if want == 0 {
			return Escalation{}
		}
		return es[0]
	}
	j := create(0)
	for i := 0; i <= 5; i++ {
		if _, err := s.Cancel(ctx, j.ID, p.Name); err != nil {
			t.Fatal(err)
		}
		c.Advance(3*time.Minute - time.Millisecond)
		tick(0)
		c.Advance(time.Millisecond)
		e := tick(1)
		tick(1)
		if e.Project != "demo" || e.JobID != "" || e.Reason != "project_idle" || e.Forwarded != (i == 5) {
			t.Fatal(e)
		}
		ns, err := s.PendingNotices(ctx, true)
		if err != nil || len(ns) != i/5 {
			t.Fatal(ns, err)
		}
		if _, err := s.ResolveFor(ctx, e.ID, p, "close", "", "next"); !errors.Is(err, ErrInvalidState) {
			t.Fatal(err)
		}
		if i == 5 {
			if _, err := s.ResolveFor(ctx, e.ID, p, "close", "", "done"); err != nil {
				t.Fatal(err)
			}
			tick(0)
			break
		}
		j = create(i + 1)
		if _, err := s.ResolveFor(ctx, e.ID, p, "close", "", "next"); err != nil {
			t.Fatal(err)
		}
		tick(0)
	}
}

func TestIdleBlockersAndReplies(t *testing.T) {
	s, c, _ := newTestStore(t)
	ctx := t.Context()
	p := auth.Principal{Name: "orch", Orchestrator: true}
	n := produceJob("dead")
	n.Project = "demo"
	n.MaxAttempts = 1
	j := mustCreate(t, s, n)
	claimed := mustClaim(t, s, "w")
	if _, err := s.Fail(ctx, j.ID, Lease{Owner: "w", Attempt: claimed.Attempt}, FailInput{ErrorClass: "nonzero_exit"}); err != nil {
		t.Fatal(err)
	}
	check := func(want int) []Escalation {
		t.Helper()
		c.Advance(3 * time.Minute)
		if err := s.CheckIdle(ctx, 3*time.Minute, 5); err != nil {
			t.Fatal(err)
		}
		es, err := s.ListEscalations(ctx, EscalationFilter{})
		if err != nil || len(es) != want {
			t.Fatal(es, err)
		}
		return es
	}
	dead := check(1)[0]
	if _, err := s.ResolveFor(ctx, dead.ID, p, "close", "", "done"); !errors.Is(err, ErrValidation) {
		t.Fatal(err)
	}
	n.IdempotencyKey = "pending"
	pending, _, err := s.CreateFor(ctx, n, p, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveFor(ctx, dead.ID, p, "close", "", ""); err != nil {
		t.Fatal(err)
	}
	check(1)
	if _, err := s.Cancel(ctx, pending.ID, p.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetKillSwitch(ctx, true, "owner"); err != nil {
		t.Fatal(err)
	}
	check(2)
	if _, err := s.SetKillSwitch(ctx, false, "owner"); err != nil {
		t.Fatal(err)
	}
	e := check(3)[2]
	if !strings.Contains(string(e.Detail), `"dead":1`) || !strings.Contains(string(e.Detail), `"cancelled":1`) {
		t.Fatal(string(e.Detail))
	}
	for _, outcome := range []string{"", "other", "forward"} {
		if _, err := s.ResolveFor(ctx, e.ID, p, "close", "", outcome); !errors.Is(err, ErrValidation) {
			t.Fatal(err)
		}
	}
	if f, err := s.ResolveFor(ctx, e.ID, p, "forward", "", ""); err != nil || !f.Forwarded || f.State != "open" {
		t.Fatal(f, err)
	}
	check(3)
	ns, err := s.PendingNotices(ctx, false)
	if err != nil || len(ns) != 2 || ns[1].Project != "demo" || ns[1].Kind != NoticeForwarded {
		t.Fatal(ns, err)
	}
}
