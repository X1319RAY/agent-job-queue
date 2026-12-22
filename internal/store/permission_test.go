package store

import (
	"context"
	"testing"
)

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
