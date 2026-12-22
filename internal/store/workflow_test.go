package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// completeCurrent claims the next job for worker w and completes it with result.
func completeNext(t *testing.T, s *Store, w string, agents []string, result string, session string) Job {
	t.Helper()
	j := mustClaim(t, s, w, agents...)
	done, err := s.Complete(context.Background(), j.ID, Lease{Owner: w, Attempt: j.Attempt},
		CompleteInput{Result: json.RawMessage(result), AgentSessionID: session})
	if err != nil {
		t.Fatalf("complete %s (%s): %v", j.ID, j.Kind, err)
	}
	return done
}

func reviewResult(verdict string, issueIDs ...string) string {
	issues := []map[string]string{}
	for _, id := range issueIDs {
		issues = append(issues, map[string]string{"id": id, "title": "issue " + id, "detail": ""})
	}
	b, _ := json.Marshal(map[string]any{
		"text":   "review",
		"output": map[string]any{"verdict": verdict, "severity": "minor", "issues": issues},
	})
	return string(b)
}

func TestProduceSuccessCreatesCrossVendorReadOnlyReview(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	root := mustCreate(t, s, produceJob("k"))
	completeNext(t, s, "win", []string{"claude"}, `{"text":"done"}`, "sess-A")

	got, _ := s.Get(ctx, root.ID)
	if got.ReviewStatus != ReviewPending {
		t.Fatalf("root review_status = %q", got.ReviewStatus)
	}
	rv := mustClaim(t, s, "win", "codex")
	if rv.Kind != KindReview || rv.Agent != "codex" || rv.Permission != PermReadOnly {
		t.Fatalf("review job = kind %s agent %s perm %s", rv.Kind, rv.Agent, rv.Permission)
	}
	if rv.RootID != root.ID || rv.ParentID != root.ID || rv.ReviewRound != 1 {
		t.Fatalf("review linkage: root=%s parent=%s round=%d", rv.RootID, rv.ParentID, rv.ReviewRound)
	}
	if len(rv.OutputSchema) == 0 {
		t.Fatalf("review job must carry the review output schema")
	}
	if rv.TargetWorker != "win" {
		t.Fatalf("review must be pinned to the producing worker, got %q", rv.TargetWorker)
	}
}

func TestReviewApproved(t *testing.T) {
	s, _, _ := newTestStore(t)
	root := mustCreate(t, s, produceJob("k"))
	completeNext(t, s, "win", []string{"claude"}, `{"text":"done"}`, "sess-A")
	completeNext(t, s, "win", []string{"codex"}, reviewResult("approved"), "")
	got, _ := s.Get(context.Background(), root.ID)
	if got.ReviewStatus != ReviewApproved {
		t.Fatalf("review_status = %q", got.ReviewStatus)
	}
}

func TestReviewLoopEscalatesAtRoundLimit(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	root := mustCreate(t, s, produceJob("k")) // max_review_rounds defaults to 2

	completeNext(t, s, "win", []string{"claude"}, `{"text":"v1"}`, "sess-A")
	completeNext(t, s, "win", []string{"codex"}, reviewResult("changes_requested", "a"), "")

	fix := mustClaim(t, s, "win", "claude")
	if fix.Kind != KindFix || fix.Mode != ModeResume || fix.AgentSessionID != "sess-A" {
		t.Fatalf("fix job: kind=%s mode=%s session=%q", fix.Kind, fix.Mode, fix.AgentSessionID)
	}
	if fix.Permission != PermWorkspaceWrite {
		t.Fatalf("fix permission = %s", fix.Permission)
	}
	if _, err := s.Complete(ctx, fix.ID, Lease{Owner: "win", Attempt: fix.Attempt},
		CompleteInput{Result: json.RawMessage(`{"text":"v2"}`), AgentSessionID: "sess-A"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, root.ID); got.ReviewStatus != ReviewPending {
		t.Fatalf("after fix review_status = %q", got.ReviewStatus)
	}

	r2 := completeNext(t, s, "win", []string{"codex"}, reviewResult("changes_requested", "b"), "")
	if r2.ReviewRound != 2 {
		t.Fatalf("second review round = %d", r2.ReviewRound)
	}
	got, _ := s.Get(ctx, root.ID)
	if got.ReviewStatus != ReviewEscalated {
		t.Fatalf("review_status = %q, want escalated", got.ReviewStatus)
	}
	if j, _ := s.Claim(ctx, "win", []string{"claude", "codex"}); j != nil {
		t.Fatalf("no further jobs expected after escalation, got %s %s", j.Kind, j.ID)
	}
}

func TestReviewRepeatedIssuesEscalate(t *testing.T) {
	s, _, _ := newTestStore(t)
	nj := produceJob("k")
	nj.MaxReviewRounds = 5
	root := mustCreate(t, s, nj)
	completeNext(t, s, "win", []string{"claude"}, `{"text":"v1"}`, "sess-A")
	completeNext(t, s, "win", []string{"codex"}, reviewResult("changes_requested", "a", "b"), "")
	completeNext(t, s, "win", []string{"claude"}, `{"text":"v2"}`, "sess-A")
	completeNext(t, s, "win", []string{"codex"}, reviewResult("changes_requested", "b", "a"), "")
	got, _ := s.Get(context.Background(), root.ID)
	if got.ReviewStatus != ReviewEscalated {
		t.Fatalf("review_status = %q, want escalated on repeated issues", got.ReviewStatus)
	}
}

func TestReviewBlockedEscalates(t *testing.T) {
	s, _, _ := newTestStore(t)
	root := mustCreate(t, s, produceJob("k"))
	completeNext(t, s, "win", []string{"claude"}, `{"text":"v1"}`, "sess-A")
	completeNext(t, s, "win", []string{"codex"}, reviewResult("blocked", "x"), "")
	got, _ := s.Get(context.Background(), root.ID)
	if got.ReviewStatus != ReviewEscalated {
		t.Fatalf("review_status = %q", got.ReviewStatus)
	}
}

func TestDeadChildEscalatesRoot(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	root := mustCreate(t, s, produceJob("k"))
	completeNext(t, s, "win", []string{"claude"}, `{"text":"v1"}`, "sess-A")
	s.opts.RetryBase = time.Nanosecond // make retries immediately claimable
	for i := 0; i < 3; i++ {           // review job inherits max_attempts=3
		rv := mustClaim(t, s, "win", "codex")
		if _, err := s.Fail(ctx, rv.ID, Lease{Owner: "win", Attempt: rv.Attempt}, FailInput{ErrorClass: "nonzero_exit"}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.Get(ctx, root.ID)
	if got.ReviewStatus != ReviewEscalated {
		t.Fatalf("review_status = %q", got.ReviewStatus)
	}
}

func TestAutoReviewDisabled(t *testing.T) {
	s, _, _ := newTestStore(t)
	nj := produceJob("k")
	nj.AutoReview = boolPtr(false)
	root := mustCreate(t, s, nj)
	completeNext(t, s, "win", []string{"claude"}, `{"text":"v1"}`, "sess-A")
	if j, _ := s.Claim(context.Background(), "win", []string{"claude", "codex"}); j != nil {
		t.Fatalf("no review expected")
	}
	got, _ := s.Get(context.Background(), root.ID)
	if got.ReviewStatus != "" {
		t.Fatalf("review_status = %q", got.ReviewStatus)
	}
}

func TestWorkflowChildrenAreIdempotent(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	root := mustCreate(t, s, produceJob("k"))
	completeNext(t, s, "win", []string{"claude"}, `{"text":"v1"}`, "sess-A")
	jobs, _ := s.List(ctx, ListFilter{RootID: root.ID})
	if len(jobs) != 1 {
		t.Fatalf("expected 1 child, got %d", len(jobs))
	}
	if jobs[0].IdempotencyKey != fmt.Sprintf("%s:review:1", root.ID) {
		t.Fatalf("child key = %s", jobs[0].IdempotencyKey)
	}
}

func TestResumeJobNotClaimedWhileSessionRunning(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	a := produceJob("a")
	a.Mode, a.AgentSessionID = ModeResume, "sess-X"
	b := produceJob("b")
	b.Mode, b.AgentSessionID = ModeResume, "sess-X"
	mustCreate(t, s, a)
	mustCreate(t, s, b)
	mustClaim(t, s, "w1")
	if j, _ := s.Claim(ctx, "w2", []string{"claude"}); j != nil {
		t.Fatalf("second resume of the same session must wait")
	}
}

// The reviewer judges the fix's reply against the original task, so the fix
// prompt must ask for the corrected result in the task's own format, not for a
// summary of changes (which broke "reply with names only" tasks).
func TestFixPromptAsksForResultInOriginalFormat(t *testing.T) {
	s, _, _ := newTestStore(t)
	mustCreate(t, s, produceJob("k"))
	completeNext(t, s, "win", []string{"claude"}, `{"text":"v1"}`, "sess-A")
	completeNext(t, s, "win", []string{"codex"}, reviewResult("changes_requested", "a"), "")

	fix := mustClaim(t, s, "win", "claude")
	if strings.Contains(strings.ToLower(fix.Prompt), "summarise what you changed") {
		t.Fatalf("fix prompt still asks for a change summary:\n%s", fix.Prompt)
	}
	for _, want := range []string{"format the original task asks for", "Do not add a summary of your changes"} {
		if !strings.Contains(fix.Prompt, want) {
			t.Fatalf("fix prompt lacks %q:\n%s", want, fix.Prompt)
		}
	}
}

// Review and fix jobs carry the root's title, so the list says what they belong to.
func TestWorkflowChildrenInheritTitle(t *testing.T) {
	s, _, _ := newTestStore(t)
	nj := produceJob("k")
	nj.Title = "README を直す"
	mustCreate(t, s, nj)
	completeNext(t, s, "win", []string{"claude"}, `{"text":"v1"}`, "sess-A")
	rv := completeNext(t, s, "win", []string{"codex"}, reviewResult("changes_requested", "a"), "")
	if rv.Title != "README を直す" {
		t.Fatalf("review title = %q", rv.Title)
	}
	fix := mustClaim(t, s, "win", "claude")
	if fix.Kind != KindFix || fix.Title != "README を直す" {
		t.Fatalf("fix kind=%s title=%q", fix.Kind, fix.Title)
	}
}

// Review and fix jobs run on the worker the root was aimed at.
func TestWorkflowChildrenFollowTargetWorker(t *testing.T) {
	s, _, _ := newTestStore(t)
	nj := produceJob("k")
	nj.TargetWorker = "dw"
	mustCreate(t, s, nj)
	completeNext(t, s, "dw", []string{"claude"}, `{"text":"v1"}`, "sess-A")
	if j, _ := s.Claim(context.Background(), "mv", []string{"codex"}); j != nil {
		t.Fatalf("mv claimed the review of a dw job")
	}
	rv := completeNext(t, s, "dw", []string{"codex"}, reviewResult("changes_requested", "a"), "")
	if rv.TargetWorker != "dw" {
		t.Fatalf("review target_worker = %q", rv.TargetWorker)
	}
	if j, _ := s.Claim(context.Background(), "mv", []string{"claude"}); j != nil {
		t.Fatalf("mv claimed the fix of a dw job")
	}
	if fix := mustClaim(t, s, "dw", "claude"); fix.Kind != KindFix || fix.TargetWorker != "dw" {
		t.Fatalf("fix kind=%s target=%q", fix.Kind, fix.TargetWorker)
	}
}

func TestListIncludesReviewsOfLatestNonReviews(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()
	old := mustCreate(t, s, produceJob("old"))
	completeNext(t, s, "win", []string{"claude"}, `{"text":"old"}`, "old")
	clk.Advance(time.Second)
	root := mustCreate(t, s, produceJob("root"))
	completeNext(t, s, "win", []string{"claude"}, `{"text":"new"}`, "new")
	for i := 0; i < 4; i++ {
		clk.Advance(time.Second)
		mustCreate(t, s, produceJob(fmt.Sprintf("new-%d", i)))
	}
	jobs, err := s.List(ctx, ListFilter{Limit: 5, IncludeReviews: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 6 {
		t.Fatalf("got %d jobs, want five non-reviews and one review", len(jobs))
	}
	for _, j := range jobs {
		if j.ID == old.ID || (j.Kind == KindReview && j.ParentID != root.ID) {
			t.Fatalf("unexpected old job or review: %s", j.ID)
		}
	}
	legacy, err := s.List(ctx, ListFilter{Limit: 5})
	if err != nil || len(legacy) != 5 {
		t.Fatalf("legacy listing: %d, %v", len(legacy), err)
	}
}

func TestListIncludesReviewOfLatestFix(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()
	mustCreate(t, s, produceJob("root"))
	clk.Advance(time.Second)
	completeNext(t, s, "win", []string{"claude"}, `{"text":"v1"}`, "sess")
	clk.Advance(time.Second)
	completeNext(t, s, "win", []string{"codex"}, reviewResult("changes_requested", "a"), "")
	clk.Advance(time.Second)
	fix := completeNext(t, s, "win", []string{"claude"}, `{"text":"v2"}`, "sess")
	jobs, err := s.List(ctx, ListFilter{Limit: 1, IncludeReviews: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || jobs[0].Kind != KindReview || jobs[0].ParentID != fix.ID || jobs[1].ID != fix.ID {
		t.Fatalf("wanted only the fix and its own review, got %+v", jobs)
	}
}
