package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type Rotation struct {
	Trigger string `json:"trigger"`
	Reason  string `json:"reason"`
	Detail  string `json:"detail"`
	Actor   string `json:"requested_by"`
	Job     string `json:"job_id,omitempty"`
	At      int64  `json:"at"`
	Handoff string `json:"handoff"`
	Worker  string `json:"target_worker,omitempty"`
	Workdir string `json:"workdir,omitempty"`
}
type LaneChange struct {
	Charter *string         `json:"charter,omitempty"`
	Policy  json.RawMessage `json:"policy,omitempty"`
	Reason  string          `json:"reason,omitempty"`
	Detail  string          `json:"detail,omitempty"`
	Action  string          `json:"action,omitempty"`
	Handoff string          `json:"handoff,omitempty"`
	Worker  string          `json:"target_worker,omitempty"`
	Workdir string          `json:"workdir,omitempty"`
}

func (s *Store) ChangeLane(ctx context.Context, id, op, actor string, in LaneChange) (Lane, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		l, err := loadLane(ctx, tx, id, false)
		if err != nil {
			return err
		}
		now := s.now()
		if l.State == "closed" {
			return ErrInvalidState
		}
		switch op {
		case "update":
			if in.Worker != "" || in.Workdir != "" || in.Charter == nil && in.Policy == nil || in.Detail != "" || in.Reason != "" || in.Action != "" || in.Handoff != "" {
				return validationErr("only charter and policy can be changed")
			}
			if in.Charter != nil {
				l.Charter = *in.Charter
				if utf8.RuneCountInString(l.Charter) > 8000 {
					return validationErr("charter too long")
				}
			}
			if in.Policy != nil {
				p, e := parsePolicy(in.Policy)
				if e != nil {
					return e
				}
				l.Policy = json.RawMessage(encoded(p))
			}
			if _, err = tx.Exec("UPDATE session_lanes SET charter=?,policy=?,updated_at=? WHERE id=?", l.Charter, string(l.Policy), now, id); err != nil {
				return err
			}
			return laneEvent(tx, now, l, "", "charter_updated", actor, in)
		case "close":
			var busy bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM jobs WHERE lane_id=? AND (state IN ('running','queued','awaiting_approval') OR review_status IN ('pending','changes_requested')))", id).Scan(&busy); err != nil {
				return err
			}
			if busy || l.State == "rotating" {
				return ErrInvalidState
			}
			if _, err = tx.Exec("UPDATE session_lanes SET state='closed',updated_at=? WHERE id=?", now, id); err != nil {
				return err
			}
			return laneEvent(tx, now, l, "", "lane_closed", actor, in)
		case "unblock":
			if l.State != "blocked" {
				return ErrInvalidState
			}
			if (in.Action != "retry" && in.Action != "rotate") || strings.TrimSpace(in.Detail) == "" {
				return validationErr("action and detail required")
			}
			if _, err = tx.Exec("UPDATE session_lanes SET state='active',blocked_reason=NULL,rotation_request=NULL,updated_at=? WHERE id=?", now, id); err != nil {
				return err
			}
			if err = laneEvent(tx, now, l, "", "lane_unblocked", actor, in); err != nil {
				return err
			}
			if in.Action == "retry" {
				_, err = tx.Exec("UPDATE agent_sessions SET resume_failures=0,state=CASE WHEN agent_session_id IS NULL THEN 'pending' ELSE 'active' END,ended_at=NULL WHERE id=?", l.CurrentID)
				return err
			}
			in.Handoff = "digest"
			in.Reason = "unblock"
		case "rotate":
			if l.State != "active" || l.Request != nil {
				return ErrInvalidState
			}
			if strings.TrimSpace(in.Detail) == "" {
				return validationErr("rotation detail required")
			}
			if in.Reason == "" {
				in.Reason = "manual"
			}
		default:
			return ErrNotFound
		}
		if in.Handoff == "" {
			in.Handoff = "agent"
		}
		if in.Handoff != "digest" && in.Handoff != "agent" {
			return validationErr("invalid handoff")
		}
		if in.Worker == "" {
			in.Worker = l.Worker
		}
		if in.Workdir == "" {
			in.Workdir = l.Workdir
		}
		if _, err = s.destination(in.Worker, in.Workdir); err != nil {
			return err
		}
		return requestRotation(ctx, tx, now, l, Rotation{
			Trigger: "manual", Reason: in.Reason, Detail: in.Detail, Actor: actor, At: now,
			Handoff: in.Handoff, Worker: in.Worker, Workdir: in.Workdir,
		})
	})
	if err != nil {
		return Lane{}, err
	}
	return s.Lane(ctx, id)
}
func blockLane(tx *sql.Tx, now int64, l Lane, job, reason string) error {
	d := map[string]string{"reason": reason}
	if _, e := tx.Exec("UPDATE session_lanes SET state='blocked',blocked_reason=?,rotation_request=NULL,updated_at=? WHERE id=?", encoded(d), now, l.ID); e != nil {
		return e
	}
	return laneEvent(tx, now, l, job, "lane_blocked", "system", d)
}
func matchesBinding(j Job, g Generation) bool {
	return j.TargetWorker == g.Worker && sameDir(j.Workdir, g.Workdir)
}

const interruptedPreamble = "The previous attempt was interrupted. Check partial work in the history before continuing."

func bindLane(ctx context.Context, tx *sql.Tx, now int64, id, worker string) (bool, error) {
	j, e := getJob(ctx, tx, id)
	if e != nil || j.LaneID == "" {
		return e == nil, e
	}
	l, e := loadLane(ctx, tx, j.LaneID, false)
	if e != nil {
		return false, e
	}
	g := l.Current
	if !matchesBinding(j, g) {
		return false, blockLane(tx, now, l, id, "binding_mismatch")
	}
	// Explicit resumes retain their supplied ID, even across rotation.
	if j.Mode == ModeResume && j.GenerationID == "" && j.LaneOp == "" {
		if j.AgentSessionID == g.Session && g.End == "interrupted" {
			if _, e = tx.Exec("UPDATE jobs SET session_preamble=? WHERE id=?", interruptedPreamble, j.ID); e != nil {
				return false, e
			}
		} else if _, e = tx.Exec("UPDATE jobs SET session_preamble=NULL WHERE id=?", j.ID); e != nil {
			return false, e
		}
		return true, laneEvent(tx, now, l, id, "session_bound", worker, j.AgentSessionID)
	}
	mode, pre := ModeNew, ""
	if g.Session != "" {
		mode = ModeResume
		if g.End == "interrupted" {
			pre = interruptedPreamble
		}
	} else {
		pre = preamble(l)
		if j.Kind == KindFix {
			var original string
			if err := tx.QueryRowContext(ctx, "SELECT prompt FROM jobs WHERE id=?", j.RootID).Scan(&original); err != nil {
				return false, err
			}
			if pre != "" {
				pre += "\n\n"
			}
			pre += "## Original task\n" + original
		}
	}
	if _, e = tx.Exec("UPDATE jobs SET generation_id=?,mode=?,agent_session_id=?,session_preamble=? WHERE id=?", g.ID, mode, nullStr(g.Session), nullStr(pre), id); e != nil {
		return false, e
	}
	return true, laneEvent(tx, now, l, id, "session_bound", worker, mode)
}
func recordSession(tx *sql.Tx, now int64, j Job, id string) error {
	if j.LaneID == "" || id == "" {
		return nil
	}
	// An explicitly resumed job has no late binding. Only update the
	// current generation if it still owns the exact ID that was resumed.
	if j.GenerationID == "" {
		err := tx.QueryRow(`SELECT g.id FROM agent_sessions g JOIN session_lanes l ON l.current_generation_id=g.id WHERE l.id=? AND g.agent_session_id=?`, j.LaneID, j.AgentSessionID).Scan(&j.GenerationID)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
	}
	var old string
	if e := tx.QueryRow("SELECT coalesce(agent_session_id,'') FROM agent_sessions WHERE id=?", j.GenerationID).Scan(&old); e != nil {
		return e
	}
	if old == id {
		return nil
	}
	if _, e := tx.Exec("UPDATE agent_sessions SET agent_session_id=?,state='active',activated_at=coalesce(activated_at,?) WHERE id=?", id, now, j.GenerationID); e != nil {
		return e
	}
	return laneEvent(tx, now, Lane{ID: j.LaneID, CurrentID: j.GenerationID}, j.ID, "session_id_recorded", j.LeaseOwner, map[string]string{"before": old, "after": id})
}

type SessionSignal struct {
	Rotate bool   `json:"rotate"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

func (s SessionSignal) Valid() bool {
	switch s.Reason {
	case "confusion", "premise_change", "context_bloat", "other":
		return strings.TrimSpace(s.Detail) != ""
	}
	return false
}
func finishLane(ctx context.Context, tx *sql.Tx, now int64, j Job, to, class, id string, result json.RawMessage) error {
	if j.LaneID == "" || j.State != StateRunning && j.LaneOp == "" {
		return nil
	}
	// A requeue without spending the retry budget does not end the session.
	if to == StateQueued && (class == ErrClassSessionBusy || class == ErrClassRateLimited) {
		if j.LaneOp == "handoff" {
			return nil
		}
		l, err := loadLane(ctx, tx, j.LaneID, false)
		if err != nil {
			return err
		}
		return startRotation(ctx, tx, now, l)
	}
	if e := recordSession(tx, now, j, id); e != nil {
		return e
	}
	l, e := loadLane(ctx, tx, j.LaneID, false)
	if e != nil {
		return e
	}
	g := l.Current
	if j.GenerationID == "" && j.LaneOp == "" && j.AgentSessionID != g.Session && (id == "" || id != g.Session) {
		return startRotation(ctx, tx, now, l)
	}
	if j.State != StateRunning && j.LaneOp == "handoff" && to == StateCancelled {
		return blockLane(tx, now, l, j.ID, "handoff_cancelled")
	}
	var data struct {
		Signal SessionSignal `json:"session_signal"`
		Usage  struct {
			Input *int `json:"input_tokens"`
		} `json:"usage"`
		Output map[string]any `json:"output"`
	}
	if len(result) > 0 {
		_ = json.Unmarshal(result, &data)
	}
	success := to == StateSucceeded
	end := "failed"
	if success {
		end = "completed"
	} else if class == "timeout" || class == "worker_shutdown" || class == "lease_expired" || class == "cancelled" {
		end = "interrupted"
	}
	missing := class == ErrClassSessionNotFound && j.Mode == ModeResume
	if missing && !matchesBinding(j, g) {
		return blockLane(tx, now, l, j.ID, "binding_mismatch")
	}
	if _, e = tx.Exec(`UPDATE agent_sessions SET last_end=?,last_used_at=?,resume_failures=CASE WHEN ? THEN resume_failures+1 WHEN ? THEN 0 ELSE resume_failures END,
 job_count=job_count+?,last_input_tokens=coalesce(?,last_input_tokens) WHERE id=?`, end, now, missing, success, success && j.LaneOp == "", data.Usage.Input, g.ID); e != nil {
		return e
	}
	if j.LaneOp == "handoff" {
		if to == StateQueued {
			return nil
		}
		if to == StateCancelled {
			return blockLane(tx, now, l, j.ID, "handoff_cancelled")
		}
		typ := "handoff_completed"
		if !success || data.Output == nil {
			typ = "handoff_failed"
			data.Output = nil
			if class == "" {
				class = "invalid_output"
			}
		}
		if e = laneEvent(tx, now, l, j.ID, typ, j.LeaseOwner, class); e != nil {
			return e
		}
		if missing {
			if e = markLost(tx, now, &l, j.ID); e != nil {
				return e
			}
		}
		return nextGeneration(tx, now, l, j.ID, data.Output)
	}
	if _, e = tx.Exec("UPDATE session_lanes SET updated_at=?,consecutive_failures=CASE WHEN ? THEN 0 ELSE consecutive_failures+1 END WHERE id=?", now, success, l.ID); e != nil {
		return e
	}
	p, e := parsePolicy(l.Policy)
	if e != nil {
		return e
	}
	r := Rotation{Actor: "system", Job: j.ID, At: now, Handoff: "agent"}
	if missing && g.Failures >= 1 {
		if e = markLost(tx, now, &l, j.ID); e != nil {
			return e
		}
		if l.Request == nil && p.History == "block" {
			return blockLane(tx, now, l, j.ID, "history_lost")
		}
		r.Trigger, r.Reason, r.Handoff = "history_lost", "session_not_found", "digest"
	}
	if l.Request != nil {
		return startRotation(ctx, tx, now, l)
	}
	count := g.Count
	if success {
		count++
	}
	if r.Trigger == "" && data.Signal.Rotate && data.Signal.Valid() && len(j.OutputSchema) == 0 {
		if p.SelfReport && g.Count >= p.MinJobs {
			r.Trigger, r.Reason, r.Detail, r.Actor = "self_report", data.Signal.Reason, data.Signal.Detail, j.LeaseOwner
		} else if e = laneEvent(tx, now, l, j.ID, "rotation_suppressed", "system", data.Signal); e != nil {
			return e
		}
	}
	if r.Trigger == "" && success {
		if p.MaxInput != nil && data.Usage.Input != nil && *data.Usage.Input > *p.MaxInput {
			r.Trigger, r.Reason = "auto_threshold", "max_input_tokens"
		} else if p.MaxJobs != nil && count > *p.MaxJobs {
			r.Trigger, r.Reason = "auto_threshold", "max_jobs_per_generation"
		}
	}
	if r.Trigger == "" {
		return nil
	}
	var n int
	if e = tx.QueryRow("SELECT count(*) FROM agent_sessions WHERE lane_id=? AND switch_trigger IN ('self_report','history_lost','auto_threshold') AND created_at>?", l.ID, now-(24*time.Hour).Milliseconds()).Scan(&n); e != nil {
		return e
	}
	if n >= p.MaxRotations {
		if e = laneEvent(tx, now, l, j.ID, "rotation_suppressed", "system", r); e != nil {
			return e
		}
		return blockLane(tx, now, l, j.ID, "rotation_limit")
	}
	return requestRotation(ctx, tx, now, l, r)
}
func markLost(tx *sql.Tx, now int64, l *Lane, job string) error {
	l.Current.State = "lost"
	if _, e := tx.Exec("UPDATE agent_sessions SET state='lost',ended_at=? WHERE id=?", now, l.CurrentID); e != nil {
		return e
	}
	return laneEvent(tx, now, *l, job, "generation_lost", "system", "session_not_found")
}
func requestRotation(ctx context.Context, tx *sql.Tx, now int64, l Lane, r Rotation) error {
	if _, e := tx.Exec("UPDATE session_lanes SET rotation_request=?,updated_at=? WHERE id=?", encoded(r), now, l.ID); e != nil {
		return e
	}
	if e := laneEvent(tx, now, l, r.Job, "rotation_requested", r.Actor, r); e != nil {
		return e
	}
	l.Request = &r
	return startRotation(ctx, tx, now, l)
}
func startRotation(ctx context.Context, tx *sql.Tx, now int64, l Lane) error {
	r, g := l.Request, l.Current
	if r == nil || l.Running > 0 {
		return nil
	}
	if g.State != "active" || r.Handoff == "digest" || r.Worker != "" && r.Worker != l.Worker || r.Workdir != "" && !sameDir(r.Workdir, l.Workdir) {
		return nextGeneration(tx, now, l, "", nil)
	}
	if _, e := tx.Exec("UPDATE session_lanes SET state='rotating' WHERE id=?", l.ID); e != nil {
		return e
	}
	var tier, model string
	e := tx.QueryRow("SELECT coalesce(tier,''),coalesce(model,'') FROM jobs WHERE lane_id=? AND generation_id=? AND lane_op IS NULL ORDER BY updated_at DESC,id DESC LIMIT 1", l.ID, g.ID).Scan(&tier, &model)
	if e != nil && e != sql.ErrNoRows {
		return e
	}
	// A cancelled handoff remains terminal. After unblock(retry) a later
	// request needs a fresh job without reusing the cancelled job's key.
	key := fmt.Sprintf("%s:handoff:%d", l.ID, g.Number)
	var cancelled int
	if err := tx.QueryRow("SELECT count(*) FROM jobs WHERE lane_id=? AND lane_op='handoff' AND state='cancelled' AND (idempotency_key=? OR idempotency_key LIKE ?)", l.ID, key, key+":retry:%").Scan(&cancelled); err != nil {
		return err
	}
	if cancelled > 0 {
		key += fmt.Sprintf(":retry:%d", cancelled)
	}
	j, created, e := insertJob(ctx, tx, now, jobRow{
		lane: l.ID, op: "handoff", kind: KindProduce, key: key,
		title: fmt.Sprintf("session handoff: %s/%s/%s gen %d", l.Project, l.Agent, l.Role, g.Number),
		agent: l.Agent, mode: ModeResume, session: g.Session, permission: PermReadOnly, target: g.Worker, workdir: g.Workdir,
		tier: tier, model: model, state: StateQueued, maxAttempts: 2, createdBy: "system", schema: json.RawMessage(HandoffOutputSchema),
		prompt: fmt.Sprintf("This session is being replaced (%s). Write a handoff for your successor who cannot see this conversation. Include only current facts, concrete paths, decisions and reasons.", rotationCode(r.Trigger, r.Reason)),
	})
	if e != nil {
		return e
	}
	if !created {
		return blockLane(tx, now, l, j.ID, "handoff_conflict")
	}
	return laneEvent(tx, now, l, j.ID, "handoff_started", "system", r)
}
