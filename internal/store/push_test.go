package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
)

func pushJob(key string) NewJob {
	nj := produceJob(key)
	nj.Ops = []string{OpPush}
	return nj
}

func TestPushJobValidation(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	ro := pushJob("ro")
	ro.Permission = PermReadOnly
	bogus := produceJob("bogus")
	bogus.Ops = []string{"deploy"}
	dup := pushJob("dup")
	dup.Ops = []string{OpPush, OpPush}
	agy := pushJob("agy")
	agy.Agent = "agy"
	review := pushJob("review")
	review.Kind = KindReview
	both := pushJob("both")
	both.Ops = []string{OpPush, OpCommit}
	roCommit := produceJob("ro-commit")
	roCommit.Permission = PermReadOnly
	roCommit.Ops = []string{OpCommit}
	for name, nj := range map[string]NewJob{"read_only": ro, "unknown op": bogus, "duplicate": dup, "agy": agy, "review kind": review,
		"push and commit": both, "read_only commit": roCommit} {
		if _, _, err := s.CreateFor(ctx, nj, reedOwner, false); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: err = %v, want validation", name, err)
		}
	}
}

func TestPushJobAlwaysWaitsForTheOwner(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	creator := auth.Principal{Name: "muse", Scopes: map[string]bool{auth.ScopeCreate: true}}
	j, _, err := s.CreateFor(ctx, pushJob("p"), creator, false)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != StateAwaitingApproval || j.AutoReview || len(j.Ops) != 1 || j.Ops[0] != OpPush {
		t.Fatalf("push job = state %s auto_review %v ops %v", j.State, j.AutoReview, j.Ops)
	}
	unlimited := auth.Principal{Name: "orchestrator", Scopes: map[string]bool{auth.ScopeApprove: true}}
	if _, err := s.Approve(ctx, j.ID, unlimited, Approval{Basis: "manual"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("approval by a non-owner: err = %v, want forbidden", err)
	}
	owner := auth.Principal{Name: "reed", Scopes: map[string]bool{auth.ScopeApprove: true, auth.ScopeTokensWrite: true}}
	if got, err := s.Approve(ctx, j.ID, owner, Approval{Basis: "manual"}); err != nil || got.State != StateQueued {
		t.Fatalf("owner approval = %v, %v", got.State, err)
	}
	// The mark survives a reload from the database.
	if got, err := s.Get(ctx, j.ID); err != nil || len(got.Ops) != 1 {
		t.Fatalf("reloaded ops = %v, %v", got.Ops, err)
	}
	plain := mustCreate(t, s, produceJob("plain"))
	if plain.Ops == nil || len(plain.Ops) != 0 {
		t.Fatalf("plain job ops = %#v, want an empty list", plain.Ops)
	}
}

func TestMCPCannotMarkPush(t *testing.T) {
	s, _, _ := newTestStore(t)
	ext := auth.Principal{Name: "ext", MCP: true, MaxPending: 5, Scopes: map[string]bool{auth.ScopePropose: true}}
	if _, _, err := s.CreateFor(context.Background(), pushJob("m"), ext, true); !errors.Is(err, ErrValidation) {
		t.Fatalf("mcp push proposal: err = %v", err)
	}
}

// The owner may approve a push job they queued themselves: only the owner
// approves a push, so the rule against approving one's own job would leave
// such a job stuck forever. The exception covers push jobs only.
func TestOwnerApprovesOwnPushJob(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	owner := auth.Principal{Name: "reed", Scopes: map[string]bool{auth.ScopeCreate: true, auth.ScopeApprove: true, auth.ScopeTokensWrite: true}}
	j, _, err := s.CreateFor(ctx, pushJob("own"), owner, false)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != StateAwaitingApproval {
		t.Fatalf("owner's push job state = %s, want awaiting_approval", j.State)
	}
	if got, err := s.Approve(ctx, j.ID, owner, Approval{Basis: "manual"}); err != nil || got.State != StateQueued {
		t.Fatalf("owner approving own push job = %v, %v", got.State, err)
	}

	// Without the push mark, approving one's own job is still forbidden.
	other := auth.Principal{Name: "muse", Scopes: map[string]bool{auth.ScopeCreate: true}}
	otherApproving := auth.Principal{Name: "muse", Scopes: map[string]bool{auth.ScopeApprove: true, auth.ScopeTokensWrite: true}}
	resume := produceJob("own-plain")
	resume.Mode = "resume"
	resume.AgentSessionID = "someone-elses-session"
	waiting, _, err := s.CreateFor(ctx, resume, other, false)
	if err != nil || waiting.State != StateAwaitingApproval {
		t.Fatalf("setup: %v %v", waiting.State, err)
	}
	if _, err := s.Approve(ctx, waiting.ID, otherApproving, Approval{Basis: "manual"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("approving own unmarked job: err = %v, want forbidden", err)
	}
}

func TestNetworkJobValidation(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	mk := func(key, agent, perm string, ops ...string) NewJob {
		nj := produceJob(key)
		nj.Agent, nj.Permission, nj.Ops = agent, perm, ops
		return nj
	}
	for name, nj := range map[string]NewJob{
		"agy":               mk("n-agy", "agy", PermWorkspaceWrite, OpNetwork),
		"codex read_only":   mk("n-cro", "codex", PermReadOnly, OpNetwork),
		"duplicate":         mk("n-dup", "claude", PermWorkspaceWrite, OpNetwork, OpNetwork),
		"push with network": mk("n-push", "claude", PermWorkspaceWrite, OpPush, OpNetwork),
	} {
		if _, _, err := s.CreateFor(ctx, nj, reedOwner, false); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: err = %v, want validation", name, err)
		}
	}
	creator := auth.Principal{Name: "muse", Scopes: map[string]bool{auth.ScopeCreate: true}}
	for _, nj := range []NewJob{mk("n-ok1", "claude", PermReadOnly, OpNetwork), mk("n-ok2", "codex", PermWorkspaceWrite, OpNetwork, OpCommit)} {
		j, _, err := s.CreateFor(ctx, nj, creator, false)
		if err != nil {
			t.Fatal(err)
		}
		// The network mark alone does not ask for approval (ADR-0019, option A).
		if j.State != StateQueued || !slices.Contains(j.Ops, OpNetwork) {
			t.Fatalf("network job = %s %v", j.State, j.Ops)
		}
	}
	ext := auth.Principal{Name: "ext", MCP: true, MaxPending: 5, Scopes: map[string]bool{auth.ScopePropose: true}}
	if _, _, err := s.CreateFor(ctx, mk("n-mcp", "claude", PermReadOnly, OpNetwork), ext, true); !errors.Is(err, ErrValidation) {
		t.Fatalf("mcp network proposal: err = %v", err)
	}
}
