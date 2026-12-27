package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/X1319RAY/agent-job-queue/internal/auth"
)

// Escalation states and the actions that resolve them.
const (
	EscalationOpen     = "open"
	EscalationResolved = "resolved"
	// EscalationClose resolves an escalation: the orchestrator or the user dealt with it.
	EscalationClose = "close"
	// EscalationForward hands an escalation to the user. It stays open.
	EscalationForward = "forward"
)

// ReasonReviewEscalated marks a workflow whose review loop gave up.
const ReasonReviewEscalated = "review_escalated"

// ReasonKillSwitch marks a queue-wide emergency stop.
const ReasonKillSwitch = "kill_switch"

// Escalation is a condition that needs a decision the queue cannot make. Detail
// holds enumerated values only (agent, error class, times), never free text
// from a run, so the orchestrator can read it whoever proposed the job.
type Escalation struct {
	Project    string          `json:"project,omitempty"`
	Outcome    string          `json:"outcome,omitempty"`
	ID         int64           `json:"id"`
	JobID      string          `json:"job_id"`
	Reason     string          `json:"reason"`
	Detail     json.RawMessage `json:"detail,omitempty"`
	Forwarded  bool            `json:"forwarded"`
	State      string          `json:"state"`
	CreatedAt  time.Time       `json:"created_at"`
	ResolvedAt *time.Time      `json:"resolved_at,omitempty"`
	ResolvedBy string          `json:"resolved_by,omitempty"`
	Action     string          `json:"action,omitempty"`
	Note       string          `json:"note,omitempty"`
}

type EscalationFilter struct {
	State     string // "" for any
	Forwarded *bool
	After     int64 // only IDs above this
	Limit     int   // default 100, at most 1000
}

const escalationColumns = `id, COALESCE(job_id,''), reason, detail, forwarded, state, created_at, resolved_at,
	COALESCE(resolved_by,''), COALESCE(action,''), COALESCE(note,''),COALESCE(project,''),COALESCE(outcome,'')`

func scanEscalation(r rowScanner) (Escalation, error) {
	var (
		e        Escalation
		detail   sql.NullString
		created  int64
		resolved sql.NullInt64
	)
	if err := r.Scan(&e.ID, &e.JobID, &e.Reason, &detail, &e.Forwarded, &e.State, &created, &resolved,
		&e.ResolvedBy, &e.Action, &e.Note, &e.Project, &e.Outcome); err != nil {
		return Escalation{}, err
	}
	if detail.Valid {
		e.Detail = json.RawMessage(detail.String)
	}
	e.CreatedAt = time.UnixMilli(created).UTC()
	if resolved.Valid {
		t := time.UnixMilli(resolved.Int64).UTC()
		e.ResolvedAt = &t
	}
	return e, nil
}

// addEscalation records an escalation unless the job already has an open one
// for the same reason.
func addEscalation(ctx context.Context, tx *sql.Tx, now int64, jobID, reason string, detail map[string]any) error {
	var open int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM escalations WHERE job_id = ? AND reason = ? AND state = 'open'`,
		jobID, reason).Scan(&open); err != nil {
		return err
	}
	if open > 0 {
		return nil
	}
	var det any
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			return err
		}
		det = string(b)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO escalations (job_id, reason, detail, created_at) VALUES (?, ?, ?, ?)`,
		jobID, reason, det, now)
	return err
}

// ListEscalations returns escalations in ID order.
func (s *Store) ListEscalations(ctx context.Context, f EscalationFilter) ([]Escalation, error) {
	where, args := []string{"id > ?"}, []any{f.After}
	if f.State != "" {
		where, args = append(where, "state = ?"), append(args, f.State)
	}
	if f.Forwarded != nil {
		where, args = append(where, "forwarded = ?"), append(args, *f.Forwarded)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000)
	rows, err := s.db.QueryContext(ctx, `SELECT `+escalationColumns+` FROM escalations WHERE `+
		strings.Join(where, " AND ")+` ORDER BY id LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Escalation{}
	for rows.Next() {
		e, err := scanEscalation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// GetEscalation returns one escalation.
func (s *Store) GetEscalation(ctx context.Context, id int64) (Escalation, error) {
	e, err := scanEscalation(s.db.QueryRowContext(ctx, `SELECT `+escalationColumns+` FROM escalations WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return Escalation{}, ErrNotFound
	}
	return e, err
}

// ResolveEscalation closes an open escalation, or forwards it to the user
// (it stays open). note is at most 500 characters.
func (s *Store) ResolveEscalation(ctx context.Context, id int64, actor, action, note string) (Escalation, error) {
	return s.ResolveFor(ctx, id, auth.Principal{Name: actor}, action, note, "")
}

func (s *Store) ResolveFor(ctx context.Context, id int64, p auth.Principal, action, note, outcome string) (Escalation, error) {
	actor := p.Name
	if action != EscalationClose && action != EscalationForward {
		return Escalation{}, validationErr("action must be %s or %s", EscalationClose, EscalationForward)
	}
	if utf8.RuneCountInString(note) > 500 {
		return Escalation{}, validationErr("note must be at most 500 characters")
	}
	var out Escalation
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		e, err := scanEscalation(tx.QueryRowContext(ctx, `SELECT `+escalationColumns+` FROM escalations WHERE id = ?`, id))
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if e.State != EscalationOpen {
			return fmt.Errorf("%w: escalation is %s", ErrInvalidState, e.State)
		}
		if e.Reason == ReasonProjectIdle && action == EscalationClose {
			switch outcome {
			case "next":
				var active bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE project=? AND state IN ('awaiting_approval','queued','running'))`, e.Project).Scan(&active); err != nil {
					return err
				}
				if !active {
					return fmt.Errorf("%w: next requires an unfinished project job", ErrInvalidState)
				}
			case "done":
			default:
				return validationErr("project_idle close requires outcome next or done")
			}
			if _, err := tx.ExecContext(ctx, `UPDATE project_state SET done=?,round=round+? WHERE project=?`, outcome == "done", outcome == "next", e.Project); err != nil {
				return err
			}
		} else if outcome != "" {
			return validationErr("outcome only applies to project_idle close")
		}
		if action == EscalationClose && p.Has(auth.ScopeTokensWrite) {
			if _, err := tx.ExecContext(ctx, `UPDATE project_state SET round=0 WHERE project=COALESCE(?,(SELECT project FROM jobs WHERE id=?))`, nullStr(e.Project), e.JobID); err != nil {
				return err
			}
		}
		now := s.now()
		if action == EscalationForward {
			_, err = tx.ExecContext(ctx, `UPDATE escalations SET forwarded = 1, action = ?, note = ?, resolved_by = ? WHERE id = ?`,
				action, nullStr(note), actor, id)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE escalations SET state = 'resolved', outcome=?, resolved_at = ?, resolved_by = ?, action = ?, note = ? WHERE id = ?`,
				nullStr(outcome), now, actor, action, nullStr(note), id)
		}
		if err != nil {
			return err
		}
		out, err = scanEscalation(tx.QueryRowContext(ctx, `SELECT `+escalationColumns+` FROM escalations WHERE id = ?`, id))
		return err
	})
	return out, err
}
