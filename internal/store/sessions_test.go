package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSessionMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	files, _ := migrationFS.ReadDir("migrations")
	for _, f := range files[:4] {
		b, _ := migrationFS.ReadFile("migrations/" + f.Name())
		if _, err = db.Exec(string(b)); err != nil {
			t.Fatal(err)
		}
	}
	_, err = db.Exec("PRAGMA user_version=4; INSERT INTO jobs(id,idempotency_key,kind,agent,mode,permission,workdir,prompt,state,created_by,created_at,updated_at) VALUES('old','k','produce','claude','new','read_only','/work','original','queued','reed',1,1)")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func() []any {
		rows, err := db.Query("SELECT * FROM jobs WHERE id='old'")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		cols, err := rows.Columns()
		if err != nil || !rows.Next() {
			t.Fatal(err)
		}
		values := make([]any, len(cols))
		args := make([]any, len(cols))
		for i := range values {
			args[i] = &values[i]
		}
		if err := rows.Scan(args...); err != nil {
			t.Fatal(err)
		}
		return values
	}
	before := snapshot()
	s, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if after := snapshot(); !reflect.DeepEqual(before, after[:len(before)]) {
		t.Fatal("migration changed original row")
	}
	j, err := s.Get(t.Context(), "old")
	if err != nil || j.Prompt != "original" || j.LaneID != "" {
		t.Fatal(j, err)
	}
}
func laneJob(key string) NewJob {
	n := produceJob(key)
	n.AutoReview = new(false)
	n.TargetWorker = "w"
	n.Session = &SessionSpec{Project: "demo", Charter: "keep this"}
	return n
}
func laneClaim(t *testing.T, s *Store, want bool) *Job {
	t.Helper()
	j, e := s.ClaimIn(t.Context(), "w", []string{"claude", "codex"}, nil, "session_lanes")
	if e != nil || (j != nil) != want {
		t.Fatalf("claim %v %v", j, e)
	}
	return j
}
func TestLaneQueue(t *testing.T) {
	s, c, _ := newTestStore(t)
	ctx := t.Context()
	a := mustCreate(t, s, laneJob("a"))
	n := laneJob("b")
	n.TargetWorker = ""
	n.Workdir = ""
	b := mustCreate(t, s, n)
	if a.LaneID == "" || a.LaneID != b.LaneID || b.TargetWorker != "w" {
		t.Fatal(b)
	}
	n.IdempotencyKey = "x"
	n.Workdir = "/wrong"
	if _, _, e := s.CreateJob(ctx, n, "a", false); !errors.Is(e, ErrLaneMismatch) {
		t.Fatal(e)
	}
	if j, e := s.Claim(ctx, "w", []string{"claude"}); j != nil || e != nil {
		t.Fatal(j, e)
	}
	j := laneClaim(t, s, true)
	if j.ID != a.ID || j.Mode != "new" || !strings.Contains(j.SessionPreamble, "keep this") {
		t.Fatal(j)
	}
	laneClaim(t, s, false)
	if _, e := s.Heartbeat(ctx, j.ID, Lease{"w", 1}, HeartbeatInput{AgentSessionID: "abc"}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Fail(ctx, j.ID, Lease{"w", 1}, FailInput{ErrorClass: "timeout"}); e != nil {
		t.Fatal(e)
	}
	laneClaim(t, s, false)
	c.Advance(time.Minute)
	j = laneClaim(t, s, true)
	if j.Mode != "resume" || j.AgentSessionID != "abc" || j.SessionPreamble == "" {
		t.Fatal(j)
	}
	if _, e := s.Complete(ctx, j.ID, Lease{"w", 2}, CompleteInput{AgentSessionID: "def"}); e != nil {
		t.Fatal(e)
	}
	for i := 1; i <= 2; i++ {
		j = laneClaim(t, s, true)
		if j.ID != b.ID || j.AgentSessionID != "def" {
			t.Fatal(j)
		}
		if _, e := s.Fail(ctx, j.ID, Lease{"w", i}, FailInput{ErrorClass: "session_not_found"}); e != nil {
			t.Fatal(e)
		}
		c.Advance(time.Minute)
	}
	j = laneClaim(t, s, true)
	if j.Mode != "new" || !strings.Contains(j.SessionPreamble, "degraded") {
		t.Fatal(j)
	}
	for _, q := range []string{"DELETE FROM session_events", "UPDATE session_events SET actor='x'"} {
		if _, e := s.db.Exec(q); e == nil {
			t.Fatal(q)
		}
	}
}
func TestLaneHandoff(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := t.Context()
	for _, k := range []string{"a", "b", "c"} {
		mustCreate(t, s, laneJob(k))
	}
	for range 2 {
		j := laneClaim(t, s, true)
		if j.LaneOp != "" {
			t.Fatal(j)
		}
		if _, e := s.Complete(ctx, j.ID, Lease{"w", 1}, CompleteInput{AgentSessionID: "abc", Result: []byte(`{"session_signal":{"rotate":true,"reason":"confusion","detail":"lost"}}`)}); e != nil {
			t.Fatal(e)
		}
	}
	h := laneClaim(t, s, true)
	if h.LaneOp != "handoff" || h.Permission != "read_only" || h.AutoReview || h.Mode != "resume" {
		t.Fatal(h)
	}
	if _, e := s.Complete(ctx, h.ID, Lease{"w", 1}, CompleteInput{Result: []byte(`{"output":{"purpose":"continue me","decisions":[],"artifacts":[],"constraints":[],"open_tasks":[],"notes":""}}`)}); e != nil {
		t.Fatal(e)
	}
	j := laneClaim(t, s, true)
	if j.Mode != "new" || !strings.Contains(j.SessionPreamble, "continue me") {
		t.Fatal(j)
	}
}

func finishTestJob(t *testing.T, s *Store, j *Job, id, result string) {
	t.Helper()
	if _, err := s.Complete(t.Context(), j.ID, Lease{"w", j.Attempt}, CompleteInput{Result: []byte(result), AgentSessionID: id}); err != nil {
		t.Fatal(err)
	}
}
func TestLaneWorkflowPriority(t *testing.T) {
	s, _, _ := newTestStore(t)
	n := laneJob("root")
	n.AutoReview = new(true)
	root := mustCreate(t, s, n)
	b := mustCreate(t, s, laneJob("waiting"))
	j := laneClaim(t, s, true)
	finishTestJob(t, s, j, "first", "{}")
	review := laneClaim(t, s, true)
	if root.Project != "demo" || review.Project != root.Project || review.Kind != "review" || review.LaneID != "" {
		t.Fatal(review)
	}
	laneClaim(t, s, false)
	if _, err := s.ChangeLane(t.Context(), root.LaneID, "rotate", "reed", LaneChange{Detail: "reset", Handoff: "digest"}); err != nil {
		t.Fatal(err)
	}
	finishTestJob(t, s, review, "", reviewResult("changes_requested", "issue"))
	fix := laneClaim(t, s, true)
	if fix.Project != root.Project || fix.Kind != "fix" || fix.LaneID != root.LaneID || fix.GenerationID == j.GenerationID || fix.Mode != "new" {
		t.Fatal(fix)
	}
	if !strings.Contains(fix.SessionPreamble, "## Original task\n"+root.Prompt) || strings.Contains(fix.SessionPreamble, "reset") {
		t.Fatal(fix.SessionPreamble)
	}
	finishTestJob(t, s, fix, "second", "{}")
	finishTestJob(t, s, laneClaim(t, s, true), "", reviewResult("approved"))
	next := laneClaim(t, s, true)
	if next.ID != b.ID || next.AgentSessionID != "second" {
		t.Fatal(next)
	}
}
func TestLaneHandoffFailures(t *testing.T) {
	for _, class := range []string{"cancelled", "session_not_found", "schema_invalid", "session_busy", "rate_limited"} {
		t.Run(class, func(t *testing.T) {
			s, c, _ := newTestStore(t)
			ctx := t.Context()
			root := mustCreate(t, s, laneJob("a"))
			mustCreate(t, s, laneJob("b"))
			j := laneClaim(t, s, true)
			l, e := s.ChangeLane(ctx, root.LaneID, "rotate", "reed", LaneChange{Detail: "manual"})
			if e != nil || l.Request == nil || l.State != "active" {
				t.Fatal(l, e)
			}
			finishTestJob(t, s, j, "sid", "{}")
			h := laneClaim(t, s, true)
			if h.LaneOp != "handoff" {
				t.Fatal(h)
			}
			if class == "cancelled" {
				if _, e = s.Cancel(ctx, h.ID, "reed"); e != nil {
					t.Fatal(e)
				}
				laneClaim(t, s, false)
				if _, e = s.ChangeLane(ctx, l.ID, "unblock", "muse", LaneChange{Action: "rotate", Detail: "recover"}); e != nil {
					t.Fatal(e)
				}
				events, e := s.LaneEvents(ctx, l.ID)
				if e != nil || !strings.Contains(encoded(events), "recover") || !strings.Contains(encoded(events), "muse") {
					t.Fatal(e)
				}
			} else {
				for {
					failed, e := s.Fail(ctx, h.ID, Lease{"w", h.Attempt}, FailInput{ErrorClass: class})
					if e != nil {
						t.Fatal(e)
					}
					if failed.State == "dead" {
						break
					}
					laneClaim(t, s, false)
					c.Advance(time.Hour)
					h = laneClaim(t, s, true)
					if h.LaneOp != "handoff" || h.Attempt != 2 {
						t.Fatal(h)
					}
					if class == "rate_limited" || class == "session_busy" {
						if h.MaxAttempts != 3 {
							t.Fatal(h)
						}
						return
					}
				}
			}
			l, e = s.Lane(ctx, l.ID)
			if e != nil || l.Current.Number != 2 || l.Current.Source != "digest" || class != "cancelled" && !l.Current.Degraded {
				t.Fatal(l, e)
			}
			if class == "session_not_found" && l.Generations[1].State != "lost" {
				t.Fatal(l)
			}
			if j = laneClaim(t, s, true); j.Mode != "new" {
				t.Fatal(j)
			}
		})
	}
}
func TestLanePolicyAndBlock(t *testing.T) {
	for _, reason := range []string{"binding_mismatch", "history_lost", "rotation_limit"} {
		t.Run(reason, func(t *testing.T) {
			s, c, _ := newTestStore(t)
			ctx := t.Context()
			a := mustCreate(t, s, laneJob("one"))
			mustCreate(t, s, laneJob("two"))
			_, e := s.ChangeLane(ctx, a.LaneID, "update", "muse", LaneChange{Policy: []byte(`{"on_history_lost":"block","max_rotations_per_day":0,"max_input_tokens":10}`)})
			if e != nil {
				t.Fatal(e)
			}
			switch reason {
			case "binding_mismatch":
				if _, e = s.db.Exec("UPDATE agent_sessions SET workdir='/mismatch'"); e != nil {
					t.Fatal(e)
				}
				laneClaim(t, s, false)
			case "history_lost":
				finishTestJob(t, s, laneClaim(t, s, true), "sid", "{}")
				for range 2 {
					j := laneClaim(t, s, true)
					if _, e = s.Fail(ctx, j.ID, Lease{"w", j.Attempt}, FailInput{ErrorClass: ErrClassSessionNotFound}); e != nil {
						t.Fatal(e)
					}
					c.Advance(time.Minute)
				}
			case "rotation_limit":
				finishTestJob(t, s, laneClaim(t, s, true), "sid", `{"usage":{"input_tokens":11}}`)
			}
			laneClaim(t, s, false)
			l, e := s.Lane(ctx, a.LaneID)
			if e != nil || l.State != "blocked" || !strings.Contains(string(l.Blocked), reason) {
				t.Fatal(l, e)
			}
			if _, e = s.ChangeLane(ctx, l.ID, "unblock", "reed", LaneChange{Action: "retry"}); !errors.Is(e, ErrValidation) {
				t.Fatal(e)
			}
			if _, e = s.ChangeLane(ctx, l.ID, "unblock", "reed", LaneChange{Action: "retry", Detail: "restored"}); e != nil {
				t.Fatal(e)
			}
		})
	}
}

// A session with no mode=new job (here one only seen through a resume job)
// has no known owner, so only the owner of the queue may adopt it.
func TestAdoptNeedsSessionCreator(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := t.Context()
	n := laneJob("orphan")
	n.Session = nil
	n.Mode = ModeResume
	n.AgentSessionID = "orphan"
	mustCreate(t, s, n)
	finishTestJob(t, s, laneClaim(t, s, true), "orphan", "{}")
	adopt := NewLane{SessionSpec: SessionSpec{Project: "orphan"}, Adopt: "orphan"}
	if _, _, e := s.CreateLane(ctx, adopt, "reed", false); !errors.Is(e, ErrUnknownSession) {
		t.Fatal(e)
	}
	if _, created, e := s.CreateLane(ctx, adopt, "reed", true); e != nil || !created {
		t.Fatal(created, e)
	}
}
func TestLaneAdoptAndExplicitResume(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := t.Context()
	n := laneJob("legacy")
	n.Session = nil
	mustCreate(t, s, n)
	finishTestJob(t, s, laneClaim(t, s, true), "existing", "{}")
	n.IdempotencyKey = "outside"
	n.Mode = ModeResume
	n.AgentSessionID = "existing"
	mustCreate(t, s, n)
	l, created, e := s.CreateLane(ctx, NewLane{SessionSpec: SessionSpec{Project: "import"}, Adopt: "existing"}, "reed", false)
	if e != nil || !created || l.Current.Trigger != "adopt" {
		t.Fatal(l, e)
	}
	n.IdempotencyKey = "explicit"
	a := mustCreate(t, s, n)
	if a.LaneID != l.ID {
		t.Fatal(a)
	}
	j := laneClaim(t, s, true)
	laneClaim(t, s, false)
	finishTestJob(t, s, j, "existing", "{}")
	if _, e = s.ChangeLane(ctx, l.ID, "rotate", "reed", LaneChange{Reason: "manual", Detail: "archive", Handoff: "digest"}); e != nil {
		t.Fatal(e)
	}
	j = laneClaim(t, s, true)
	if j.ID != a.ID || j.Mode != "resume" || j.AgentSessionID != "existing" {
		t.Fatal(j)
	}
}
func TestLaneConcurrent(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := t.Context()
	type result struct {
		j Job
		e error
	}
	ch := make(chan result, 4)
	for _, key := range []string{"a", "b", "c", "d"} {
		go func() { j, _, e := s.CreateJob(ctx, laneJob(key), "reed", false); ch <- result{j, e} }()
	}
	var lane string
	for range 4 {
		r := <-ch
		if r.e != nil || lane != "" && r.j.LaneID != lane {
			t.Fatal(r)
		}
		lane = r.j.LaneID
	}
	for range 4 {
		go func() {
			j, e := s.ClaimIn(ctx, "w", []string{"claude"}, nil, "session_lanes")
			if j == nil {
				j = &Job{}
			}
			ch <- result{*j, e}
		}()
	}
	n := 0
	for range 4 {
		r := <-ch
		if r.e != nil {
			t.Fatal(r.e)
		}
		if r.j.ID != "" {
			n++
		}
	}
	if n != 1 {
		t.Fatal(n)
	}
}

func TestLaneReapCancellationAndRotationLimit(t *testing.T) {
	s, c, _ := newTestStore(t)
	ctx := t.Context()
	a := mustCreate(t, s, laneJob("old"))
	j := laneClaim(t, s, true)
	if _, e := s.Heartbeat(ctx, j.ID, Lease{"w", 1}, HeartbeatInput{AgentSessionID: "sid"}); e != nil {
		t.Fatal(e)
	}
	c.Advance(3 * time.Minute)
	j = laneClaim(t, s, true)
	if j.Mode != "resume" || !strings.Contains(j.SessionPreamble, "interrupted") {
		t.Fatal(j)
	}
	if _, err := s.Fail(ctx, j.ID, Lease{"w", j.Attempt}, FailInput{ErrorClass: ErrClassSessionBusy}); err != nil {
		t.Fatal(err)
	}
	c.Advance(time.Minute)
	j = laneClaim(t, s, true)
	if !strings.Contains(j.SessionPreamble, "interrupted") {
		t.Fatal("lost interruption")
	}
	if _, e := s.Cancel(ctx, j.ID, "reed"); e != nil {
		t.Fatal(e)
	}
	if _, e := s.ChangeLane(ctx, a.LaneID, "update", "reed", LaneChange{Policy: []byte(`{"max_input_tokens":10}`)}); e != nil {
		t.Fatal(e)
	}
	for i, key := range []string{"a", "b", "c", "d"} {
		mustCreate(t, s, laneJob(key))
		j = laneClaim(t, s, true)
		if i == 0 && !strings.Contains(j.SessionPreamble, "interrupted") {
			t.Fatal(j)
		}
		finishTestJob(t, s, j, "", `{"usage":{"input_tokens":11}}`)
		if i == 0 {
			h := laneClaim(t, s, true)
			if _, e := s.Fail(ctx, h.ID, Lease{"w", 1}, FailInput{ErrorClass: ErrClassSessionNotFound}); e != nil {
				t.Fatal(e)
			}
		}
	}
	l, e := s.Lane(ctx, a.LaneID)
	if e != nil || l.State != "blocked" || l.Current.Number != 4 || !strings.Contains(string(l.Blocked), "rotation_limit") {
		t.Fatal(l, e)
	}
}
func TestLaneRetryCancelledHandoff(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := t.Context()
	a := mustCreate(t, s, laneJob("a"))
	finishTestJob(t, s, laneClaim(t, s, true), "sid", "{}")
	rotate := func() {
		t.Helper()
		if _, e := s.ChangeLane(ctx, a.LaneID, "rotate", "reed", LaneChange{Detail: "reset"}); e != nil {
			t.Fatal(e)
		}
	}
	rotate()
	h := laneClaim(t, s, true)
	if _, e := s.Cancel(ctx, h.ID, "reed"); e != nil {
		t.Fatal(e)
	}
	if _, e := s.ChangeLane(ctx, a.LaneID, "unblock", "reed", LaneChange{Action: "retry", Detail: "restored"}); e != nil {
		t.Fatal(e)
	}
	rotate()
	if next := laneClaim(t, s, true); next.LaneOp != "handoff" || next.ID == h.ID {
		t.Fatal(next)
	}
}

func TestLaneExplicitSessionChange(t *testing.T) {
	s, _, _ := newTestStore(t)
	mustCreate(t, s, laneJob("initial"))
	finishTestJob(t, s, laneClaim(t, s, true), "sid", "{}")
	n := laneJob("explicit")
	n.Session = nil
	n.Mode = ModeResume
	n.AgentSessionID = "sid"
	mustCreate(t, s, n)
	finishTestJob(t, s, laneClaim(t, s, true), "sid2", "{}")
	mustCreate(t, s, laneJob("next"))
	j := laneClaim(t, s, true)
	if j.AgentSessionID != "sid2" {
		t.Fatal(j.AgentSessionID)
	}
}
func TestLaneManualMigration(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := t.Context()
	a := mustCreate(t, s, laneJob("a"))
	finishTestJob(t, s, laneClaim(t, s, true), "sid", "{}")
	l, e := s.ChangeLane(ctx, a.LaneID, "rotate", "reed", LaneChange{Worker: "new", Workdir: "/new", Detail: "hardware failed"})
	if e != nil || !l.Current.Degraded || l.Current.Worker != "new" || l.Current.Workdir != "/new" {
		t.Fatal(l, e)
	}
	n := laneJob("b")
	n.Workdir = ""
	n.TargetWorker = ""
	mustCreate(t, s, n)
	laneClaim(t, s, false)
	j, e := s.ClaimIn(ctx, "new", []string{"claude"}, nil, "session_lanes")
	if e != nil || j == nil || j.Mode != "new" || j.Workdir != "/new" {
		t.Fatal(j, e)
	}
}

func TestDeferredRotationAndUnblockAudit(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := t.Context()
	a := mustCreate(t, s, laneJob("first"))
	running := laneClaim(t, s, true)
	l, err := s.ChangeLane(ctx, a.LaneID, "rotate", "muse", LaneChange{Reason: "custom text", Detail: "scope changed"})
	if err != nil || l.Request == nil || l.State != "active" || l.Current.Number != 1 {
		t.Fatal(l, err)
	}
	laneClaim(t, s, false)
	finishTestJob(t, s, running, "sid", "{}")
	h := laneClaim(t, s, true)
	if strings.Contains(h.Prompt, "scope changed") || strings.Contains(h.Prompt, "custom text") || h.LaneOp != "handoff" || h.AgentSessionID != "sid" {
		t.Fatal(h)
	}
	if _, err = s.Cancel(ctx, h.ID, "reed"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ChangeLane(ctx, a.LaneID, "unblock", "reed", LaneChange{Action: "rotate", Detail: "old history unreliable"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ kind, actor, reason string }{
		{"rotation_requested", "muse", "scope changed"},
		{"lane_unblocked", "reed", "old history unreliable"},
		{"rotation_requested", "reed", "old history unreliable"},
	} {
		var n int
		err = s.db.QueryRow(`SELECT count(*) FROM session_events WHERE lane_id=? AND type=? AND actor=? AND json_extract(detail,'$.detail')=?`, a.LaneID, want.kind, want.actor, want.reason).Scan(&n)
		if err != nil || n != 1 {
			t.Fatal(want, n, err)
		}
	}
}

func TestLaneResumeFailures(t *testing.T) {
	for _, scenario := range []string{"limited", "success", "mismatch"} {
		t.Run(scenario, func(t *testing.T) {
			s, c, _ := newTestStore(t)
			ctx := t.Context()
			a := mustCreate(t, s, laneJob("first"))
			finishTestJob(t, s, laneClaim(t, s, true), "sid", "{}")
			mustCreate(t, s, laneJob("second"))
			fail := func(class string) {
				j := laneClaim(t, s, true)
				if _, err := s.Fail(ctx, j.ID, Lease{"w", j.Attempt}, FailInput{ErrorClass: class}); err != nil {
					t.Fatal(err)
				}
				c.Advance(2 * time.Hour)
			}
			fail(ErrClassSessionNotFound)
			switch scenario {
			case "limited":
				fail(ErrClassRateLimited)
				l, e := s.Lane(ctx, a.LaneID)
				if e != nil || l.Failures != 1 || l.Current.Failures != 1 {
					t.Errorf("failures %d/%d %v", l.Failures, l.Current.Failures, e)
				}
				fail(ErrClassSessionNotFound)
				l, e = s.Lane(ctx, a.LaneID)
				if e != nil || l.Current.Trigger != "history_lost" {
					t.Fatal(l.Current.Trigger, e)
				}
			case "success":
				finishTestJob(t, s, laneClaim(t, s, true), "sid", "{}")
				l, e := s.Lane(ctx, a.LaneID)
				if e != nil || l.Current.Failures != 0 {
					t.Fatal(l, e)
				}
			case "mismatch":
				j := laneClaim(t, s, true)
				if _, e := s.db.Exec("UPDATE agent_sessions SET workdir='/other' WHERE id=?", j.GenerationID); e != nil {
					t.Fatal(e)
				}
				if _, e := s.Fail(ctx, j.ID, Lease{"w", j.Attempt}, FailInput{ErrorClass: ErrClassSessionNotFound}); e != nil {
					t.Fatal(e)
				}
				l, e := s.Lane(ctx, a.LaneID)
				if e != nil || l.State != "blocked" || !strings.Contains(string(l.Blocked), "binding_mismatch") {
					t.Fatal(l, e)
				}
			}
		})
	}
}

func TestHistoricalResume(t *testing.T) {
	for _, op := range []string{"close", "rotate"} {
		t.Run(op, func(t *testing.T) {
			s, _, _ := newTestStore(t)
			a := mustCreate(t, s, laneJob("a"))
			finishTestJob(t, s, laneClaim(t, s, true), "sid", "{}")
			if _, e := s.ChangeLane(t.Context(), a.LaneID, op, "reed", LaneChange{Detail: "archive", Handoff: "digest"}); e != nil {
				t.Fatal(e)
			}
			n := laneJob("old")
			n.Session = nil
			n.Mode = ModeResume
			n.AgentSessionID = "sid"
			mustCreate(t, s, n)
			if j := laneClaim(t, s, true); j.LaneID != "" || j.AgentSessionID != "sid" {
				t.Fatal(j)
			}
		})
	}
}
func TestLaneMetadata(t *testing.T) {
	s, _, _ := newTestStore(t)
	a := mustCreate(t, s, laneJob("first"))
	if _, e := s.ChangeLane(t.Context(), a.LaneID, "rotate", "reed", LaneChange{Reason: "manual"}); e == nil {
		t.Error("accepted missing detail")
	}
	var broken Lane
	broken.Charter = "keep this"
	broken.Current.Handoff = []byte("{")
	pre := preamble(broken)
	if !strings.Contains(pre, "degraded") || !strings.Contains(pre, "keep this") {
		t.Error(pre)
	}
	n := laneJob("next")
	n.TargetWorker = " w "
	mustCreate(t, s, n)
}

func TestCancelQueuedHandoff(t *testing.T) {
	s, _, _ := newTestStore(t)
	a := mustCreate(t, s, laneJob("first"))
	finishTestJob(t, s, laneClaim(t, s, true), "sid", "{}")
	ctx := t.Context()
	if _, err := s.ChangeLane(ctx, a.LaneID, "rotate", "reed", LaneChange{Detail: "reset"}); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := s.db.QueryRow("SELECT id FROM jobs WHERE lane_op='handoff'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Cancel(ctx, id, "reed"); err != nil {
		t.Fatal(err)
	}
	l, err := s.Lane(ctx, a.LaneID)
	if err != nil || l.State != "blocked" || l.Current.End != "completed" {
		t.Fatal(l.Current.End, err)
	}
}
