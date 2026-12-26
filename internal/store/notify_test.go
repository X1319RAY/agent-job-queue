package store

import (
	"context"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
)

func TestPendingNotices(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	creator := auth.Principal{Name: "muse", Scopes: map[string]bool{auth.ScopeCreate: true}}
	push, _, err := s.CreateFor(ctx, pushJob("p"), creator, false)
	if err != nil {
		t.Fatal(err)
	}
	nj := produceJob("dead")
	nj.MaxAttempts = 1
	dead := mustCreate(t, s, nj)
	c := mustClaim(t, s, "w")
	if _, err := s.Fail(ctx, dead.ID, Lease{Owner: "w", Attempt: c.Attempt}, FailInput{ErrorClass: "nonzero_exit"}); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, s, produceJob("queued")) // queued: no notice

	got, err := s.PendingNotices(ctx, false)
	if err != nil || len(got) != 1 || got[0].Kind != NoticeApproval || got[0].JobID != push.ID ||
		got[0].CreatedBy != "muse" || len(got[0].Ops) != 1 {
		t.Fatalf("notices with an orchestrator = %+v, %v; want the approval only", got, err)
	}
	all, _ := s.PendingNotices(ctx, true)
	if len(all) != 2 || all[1].Kind != NoticeEscalation || all[1].Reason != "nonzero_exit" {
		t.Fatalf("notices without an orchestrator = %+v", all)
	}
	if err := s.MarkNoticesSent(ctx, all[0].Ref); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.PendingNotices(ctx, true); len(got) != 1 || got[0].Kind != NoticeEscalation {
		t.Fatalf("after marking = %+v", got)
	}
	es, _ := s.ListEscalations(ctx, EscalationFilter{})
	if _, err := s.ResolveEscalation(ctx, es[0].ID, "muse", EscalationForward, ""); err != nil {
		t.Fatal(err)
	}
	got, _ = s.PendingNotices(ctx, false)
	if len(got) != 1 || got[0].Kind != NoticeForwarded || got[0].Reason != "nonzero_exit" {
		t.Fatalf("forwarded = %+v", got)
	}
	// A baseline marks everything pending as sent, so enabling the webhook
	// does not replay old items.
	if err := s.MarkAllNoticesSent(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.PendingNotices(ctx, true); len(got) != 0 {
		t.Fatalf("after baseline = %+v", got)
	}
}
