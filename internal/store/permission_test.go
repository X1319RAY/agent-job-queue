package store

import (
	"context"
	"testing"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
)

// Delegated approval covers only read_only proposals from MCP participants,
// even when the limits themselves were widened (ADR-0012).
func TestPermitsReadOnlyMCPOnly(t *testing.T) {
	l := &auth.ApproveLimits{Requesters: []string{"ext"}, Permissions: []string{PermReadOnly, PermWorkspaceWrite}, Agents: []string{"claude"}, Tiers: []string{"standard"}, MaxAttempts: 3,
		Destinations: map[string][]auth.Destination{"ext": {{TargetWorker: "w", Workdir: "/work"}}}}
	j := Job{Kind: KindProduce, Mode: ModeNew, Agent: "claude", Permission: PermReadOnly, MaxAttempts: 1, CreatedBy: "ext", TargetWorker: "w", Workdir: "/work"}
	if !permits(l, j, true) {
		t.Fatal("read_only MCP job not permitted")
	}
	if permits(l, j, false) {
		t.Error("non-MCP job permitted")
	}
	j.Permission = PermWorkspaceWrite
	if permits(l, j, true) {
		t.Error("workspace_write job permitted")
	}
}

// A worker whose write slots are full asks for read_only jobs only; a
// write job ahead of them must not block them, and must stay queued.
func TestClaimFiltersByPermission(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	w := mustCreate(t, s, produceJob("write"))
	ro := produceJob("read")
	ro.Permission = PermReadOnly
	r := mustCreate(t, s, ro)
	readOnly := ClaimFilter{Agents: []string{"claude"}, Permissions: []string{PermReadOnly}}
	got, err := s.ClaimFor(ctx, "w", readOnly)
	if err != nil || got == nil || got.ID != r.ID {
		t.Fatalf("read_only claim = %v %v, want %s", got, err, r.ID)
	}
	if got, _ := s.ClaimFor(ctx, "w", readOnly); got != nil {
		t.Fatalf("read_only-only claim handed out %s (%s)", got.ID, got.Permission)
	}
	got, err = s.ClaimFor(ctx, "w", ClaimFilter{Agents: []string{"claude"}})
	if err != nil || got == nil || got.ID != w.ID {
		t.Fatalf("unfiltered claim = %v %v, want %s", got, err, w.ID)
	}
}

// Lane order holds even when the worker asks only for read_only jobs: a
// read_only job queued behind a write job in the same lane waits for it,
// and does not run beside it.
func TestLaneOrderWithPermissionFilter(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := t.Context()
	mustCreate(t, s, laneJob("write"))
	ro := laneJob("read")
	ro.Permission = PermReadOnly
	mustCreate(t, s, ro)
	f := ClaimFilter{Agents: []string{"claude"}, Permissions: []string{PermReadOnly}, Features: []string{"session_lanes"}}
	if j, err := s.ClaimFor(ctx, "w", f); err != nil || j != nil {
		t.Fatalf("read_only job overtook the lane: %v %v", j, err)
	}
	if first := laneClaim(t, s, true); first.Permission != PermWorkspaceWrite {
		t.Fatalf("first lane job = %s", first.Permission)
	}
	if j, err := s.ClaimFor(ctx, "w", f); err != nil || j != nil {
		t.Fatalf("read_only job ran beside a running lane job: %v %v", j, err)
	}
}
