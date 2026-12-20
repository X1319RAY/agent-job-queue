package worker

import (
	"context"
	"slices"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// End to end over HTTP with the fake CLIs: produce (claude) -> review (codex) -> approved.
func TestE2EProduceReviewApproved(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_CODEX", "review_approved")
	root := e.create(t, func(n *store.NewJob) { n.AutoReview = nil }) // default: review on

	e.runOnce(t) // produce
	e.runOnce(t) // review
	got := e.get(t, root.ID)
	if got.ReviewStatus != store.ReviewApproved {
		t.Fatalf("review_status=%q", got.ReviewStatus)
	}
	kids, _ := e.st.List(context.Background(), store.ListFilter{RootID: root.ID})
	if len(kids) != 1 || kids[0].Agent != "codex" || kids[0].State != store.StateSucceeded {
		t.Fatalf("children: %+v", kids)
	}
	if ran, _ := e.w.RunOnce(context.Background()); ran {
		t.Fatalf("nothing should be left to run")
	}
}

// produce -> review(changes) -> fix (resumes the producer's session) -> review(same issue) -> escalated.
func TestE2EReviewLoopEscalates(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "ok")
	t.Setenv("FAKE_CODEX", "review_changes")
	root := e.create(t, func(n *store.NewJob) { n.AutoReview = nil })

	e.runOnce(t) // produce
	producer := e.get(t, root.ID)
	e.runOnce(t) // review 1: changes_requested
	e.runOnce(t) // fix 1
	args := e.lastArgs(t)
	if i := slices.Index(args, "--resume"); i < 0 || args[i+1] != producer.AgentSessionID {
		t.Fatalf("fix must resume session %s, args %q", producer.AgentSessionID, args)
	}
	e.runOnce(t) // review 2: same issue again
	got := e.get(t, root.ID)
	if got.ReviewStatus != store.ReviewEscalated {
		t.Fatalf("review_status=%q", got.ReviewStatus)
	}
	if ran, _ := e.w.RunOnce(context.Background()); ran {
		t.Fatalf("nothing should be left to run after escalation")
	}
}
