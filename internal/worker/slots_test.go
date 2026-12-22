package worker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/store"
)

// startRun runs the worker loop with fast polling until the test ends.
func (e *env) startRun(t *testing.T, writes, reads int) {
	t.Helper()
	e.w.cfg.PollInterval = 50 * time.Millisecond
	e.w.cfg.Concurrency = writes
	e.w.cfg.ReadOnlyConcurrency = reads
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = e.w.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func (e *env) createPerm(t *testing.T, key, perm string, mut func(*store.NewJob)) store.Job {
	t.Helper()
	return e.create(t, func(n *store.NewJob) {
		n.IdempotencyKey, n.Permission = key, perm
		if mut != nil {
			mut(n)
		}
	})
}

// waitStates waits until every job is in its wanted state, then checks that
// the states stay that way for a while (no extra job starts late).
func (e *env) waitStates(t *testing.T, want map[string]string) {
	t.Helper()
	match := func() bool {
		for id, s := range want {
			if e.get(t, id).State != s {
				return false
			}
		}
		return true
	}
	deadline := time.Now().Add(15 * time.Second)
	for !match() {
		if time.Now().After(deadline) {
			for id := range want {
				t.Logf("%s: %s (want %s)", id, e.get(t, id).State, want[id])
			}
			t.Fatal("states not reached")
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond) // ten poll intervals
	if !match() {
		for id := range want {
			t.Logf("%s: %s (want %s)", id, e.get(t, id).State, want[id])
		}
		t.Fatal("states changed")
	}
}

// read_only jobs do not count against concurrency: with one write slot, a
// write job and two read_only jobs run at once, and a second write job waits.
func TestReadOnlyJobsDoNotUseWriteSlots(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "sleep")
	t.Setenv("FAKE_PID_FILE", t.TempDir()+"/leaf.pid")
	w1 := e.createPerm(t, "w1", store.PermWorkspaceWrite, nil)
	w2 := e.createPerm(t, "w2", store.PermWorkspaceWrite, nil)
	r1 := e.createPerm(t, "r1", store.PermReadOnly, nil)
	r2 := e.createPerm(t, "r2", store.PermReadOnly, nil)
	e.startRun(t, 1, 4)
	e.waitStates(t, map[string]string{
		w1.ID: store.StateRunning, w2.ID: store.StateQueued,
		r1.ID: store.StateRunning, r2.ID: store.StateRunning,
	})
}

// With both kinds of slot free the claim carries no permission filter, so a
// new worker still works against a server older than that field (the API
// rejects unknown fields).
func TestClaimOmitsPermissionsWhenAllSlotsFree(t *testing.T) {
	e := setup(t)
	e.startRun(t, 1, 4)
	deadline := time.Now().Add(5 * time.Second)
	for e.claim.Load() == nil {
		if time.Now().After(deadline) {
			t.Fatal("no claim sent")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if body := e.claim.Load().(string); strings.Contains(body, "permissions") {
		t.Fatalf("claim body = %s, want no permissions", body)
	}
}

// read_only jobs still have their own (configurable) safety limit.
func TestReadOnlyConcurrencyLimit(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "sleep")
	t.Setenv("FAKE_PID_FILE", t.TempDir()+"/leaf.pid")
	r1 := e.createPerm(t, "r1", store.PermReadOnly, nil)
	r2 := e.createPerm(t, "r2", store.PermReadOnly, nil)
	w1 := e.createPerm(t, "w1", store.PermWorkspaceWrite, nil)
	e.startRun(t, 1, 1)
	e.waitStates(t, map[string]string{
		r1.ID: store.StateRunning, r2.ID: store.StateQueued, w1.ID: store.StateRunning,
	})
}

// A lane still runs one job at a time in order, whatever the permission: a
// read_only job behind a running write job in the same lane waits.
func TestLaneStaysSerialWithReadOnlySlots(t *testing.T) {
	e := setup(t)
	t.Setenv("FAKE_CLAUDE", "sleep")
	t.Setenv("FAKE_PID_FILE", t.TempDir()+"/leaf.pid")
	lane := func(n *store.NewJob) {
		n.TargetWorker = "win"
		n.Session = &store.SessionSpec{Project: "serial"}
	}
	a := e.createPerm(t, "a", store.PermWorkspaceWrite, lane)
	b := e.createPerm(t, "b", store.PermReadOnly, lane)
	c := e.createPerm(t, "c", store.PermReadOnly, lane)
	free := e.createPerm(t, "free", store.PermReadOnly, nil)
	e.startRun(t, 1, 4)
	e.waitStates(t, map[string]string{
		a.ID: store.StateRunning, b.ID: store.StateQueued, c.ID: store.StateQueued,
		free.ID: store.StateRunning,
	})
}
