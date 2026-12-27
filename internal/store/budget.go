package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"
)

// Budget limits how much one workflow (a root job and its review and fix
// jobs) may use before the queue stops it and escalates to the orchestrator
// (Q8). A zero field means no limit for that measure.
type Budget struct {
	// MaxRuntime is the total running time of all attempts. Time spent
	// waiting for approval, in the queue or in backoff does not count.
	MaxRuntime time.Duration
	// MaxClaims is the base limit on claims for a workflow. Each configured
	// review round beyond the default adds two claims, one for the fix and one
	// for the next review. rate_limited and session_busy are free requeues.
	MaxClaims int
	// MaxSameCause is how many jobs of the workflow may have failed with the
	// same error class. Retries of one job count once (max_attempts limits
	// those). rate_limited and session_busy do not count.
	MaxSameCause int
}

// Budget measures, used as the "limit" value of a budget escalation.
const (
	BudgetRuntime   = "runtime"
	BudgetClaims    = "claims"
	BudgetSameCause = "same_cause"
)

// ErrClassBudgetExceeded marks a job the queue stopped because its workflow
// ran out of budget. It is never retried.
const ErrClassBudgetExceeded = "budget_exceeded"

// ReasonBudgetExceeded is the escalation raised on the root job.
const ReasonBudgetExceeded = "budget_exceeded"

// BudgetUsage is what a workflow has used so far.
type BudgetUsage struct {
	Runtime   time.Duration  `json:"-"`
	Claims    int            `json:"claims"`
	SameCause map[string]int `json:"same_cause"`
}

// freeClasses do not count as claims or as causes: they requeue without
// consuming an attempt.
const freeClassesSQL = `('` + ErrClassRateLimited + `','` + ErrClassSessionBusy + `')`

// BudgetUsage returns the usage of the workflow that rootID belongs to (the
// root itself or any of its children).
func (s *Store) BudgetUsage(ctx context.Context, id string) (BudgetUsage, error) {
	var u BudgetUsage
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := getJob(ctx, tx, id)
		if err != nil {
			return err
		}
		u, err = budgetUsage(ctx, tx, s.now(), rootOf(j))
		return err
	})
	return u, err
}

func rootOf(j Job) string {
	if j.RootID != "" {
		return j.RootID
	}
	return j.ID
}

func budgetUsage(ctx context.Context, q querier, now int64, root string) (BudgetUsage, error) {
	u := BudgetUsage{SameCause: map[string]int{}}
	// Each claim starts an attempt; the attempt ends at the first later event
	// of the same attempt that leaves the running state.
	var runtime int64
	err := q.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(COALESCE((SELECT MIN(x.at) FROM job_events x WHERE x.job_id = c.job_id AND x.attempt = c.attempt
			AND x.id > c.id AND x.type IN ('completed','failed','lease_expired','cancelled','budget_exceeded')), ?) - c.at), 0),
		COALESCE(SUM(NOT EXISTS (SELECT 1 FROM job_events x WHERE x.job_id = c.job_id AND x.attempt = c.attempt
			AND x.id > c.id AND x.type = 'failed' AND json_extract(x.detail, '$.error_class') IN `+freeClassesSQL+`)), 0)
		FROM job_events c JOIN jobs j ON j.id = c.job_id
		WHERE c.type = 'claimed' AND (j.id = ? OR j.root_id = ?)`, now, root, root).Scan(&runtime, &u.Claims)
	if err != nil {
		return u, err
	}
	u.Runtime = time.Duration(runtime) * time.Millisecond
	// Jobs, not failures: retries of one job are limited by its max_attempts.
	rows, err := q.QueryContext(ctx, `SELECT json_extract(e.detail, '$.error_class'), COUNT(DISTINCT e.job_id)
		FROM job_events e JOIN jobs j ON j.id = e.job_id
		WHERE e.type = 'failed' AND (j.id = ? OR j.root_id = ?)
		AND json_extract(e.detail, '$.error_class') NOT IN `+freeClassesSQL+`
		GROUP BY 1`, root, root)
	if err != nil {
		return u, err
	}
	defer rows.Close()
	for rows.Next() {
		var class sql.NullString
		var n int
		if err := rows.Scan(&class, &n); err != nil {
			return u, err
		}
		if class.Valid {
			u.SameCause[class.String] = n
		}
	}
	return u, rows.Err()
}

// overBudget is a measure the workflow has used up: the limit, what was used
// (seconds for runtime) and the maximum.
type overBudget struct {
	limit      string
	used, max  int64
	errorClass string
}

func (o overBudget) detail(agent string) map[string]any {
	d := map[string]any{"limit": o.limit, "used": o.used, "max": o.max, "agent": agent}
	if o.errorClass != "" {
		d["error_class"] = o.errorClass
	}
	return d
}

// runOutOf reports a measure that leaves no room for another claim (or, while
// a job runs, for more running time).
func (b Budget) runOutOf(u BudgetUsage, checkClaims bool) (overBudget, bool) {
	if b.MaxRuntime > 0 && u.Runtime >= b.MaxRuntime {
		return overBudget{limit: BudgetRuntime, used: int64(u.Runtime / time.Second), max: int64(b.MaxRuntime / time.Second)}, true
	}
	if checkClaims && b.MaxClaims > 0 && u.Claims >= b.MaxClaims {
		return overBudget{limit: BudgetClaims, used: int64(u.Claims), max: int64(b.MaxClaims)}, true
	}
	return overBudget{}, false
}

// budgetSpent stops job id (dead, escalated) if its workflow has no budget
// left, and reports whether it did. checkClaims is true before a claim.
func (s *Store) budgetSpent(ctx context.Context, tx *sql.Tx, now int64, id string, checkClaims bool) (bool, error) {
	b := s.opts.Budget
	if b.MaxRuntime <= 0 && (!checkClaims || b.MaxClaims <= 0) {
		return false, nil
	}
	j, err := getJob(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if checkClaims && b.MaxClaims > 0 {
		root := j
		if j.RootID != "" {
			root, err = getJob(ctx, tx, j.RootID)
			if err != nil {
				return false, err
			}
		}
		if root.AutoReview && root.MaxReviewRounds > defaultReviewRounds {
			extraClaims := 2 * (root.MaxReviewRounds - defaultReviewRounds)
			b.MaxClaims = min(b.MaxClaims, math.MaxInt-extraClaims) + extraClaims
		}
	}
	u, err := budgetUsage(ctx, tx, now, rootOf(j))
	if err != nil {
		return false, err
	}
	o, over := b.runOutOf(u, checkClaims)
	if !over {
		return false, nil
	}
	return true, stopForBudget(ctx, tx, now, j, o)
}

// stopForBudget makes a job dead because its workflow ran out of budget, and
// escalates on the root.
func stopForBudget(ctx context.Context, tx *sql.Tx, now int64, j Job, o overBudget) error {
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET lease_owner = NULL, lease_until = NULL, not_before = NULL,
		error_class = ?, error_message = ?, finished_at = ? WHERE id = ?`,
		ErrClassBudgetExceeded, fmt.Sprintf("workflow budget exceeded: %s", o.limit), now, j.ID); err != nil {
		return err
	}
	if err := setState(ctx, tx, now, j, StateDead, "budget_exceeded", "system", o.detail(j.Agent)); err != nil {
		return err
	}
	if err := finishLane(ctx, tx, now, j, StateDead, ErrClassBudgetExceeded, "", nil); err != nil {
		return err
	}
	return escalateBudget(ctx, tx, now, j, o)
}

func escalateBudget(ctx context.Context, tx *sql.Tx, now int64, j Job, o overBudget) error {
	if err := addEscalation(ctx, tx, now, rootOf(j), ReasonBudgetExceeded, o.detail(j.Agent)); err != nil {
		return err
	}
	if j.RootID != "" {
		return escalate(ctx, tx, now, j.RootID, "system", "workflow budget exceeded: "+o.limit)
	}
	return nil
}
