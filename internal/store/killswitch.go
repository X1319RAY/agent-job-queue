package store

import (
	"context"
	"database/sql"
	"time"
)

// KillSwitch is the queue-wide emergency stop. While engaged, claims hand out
// nothing; engaging it also cancels every running job, so each worker stops
// its CLI at the next heartbeat. Queued jobs stay queued and run again after
// the switch is released.
type KillSwitch struct {
	Engaged bool       `json:"engaged"`
	By      string     `json:"changed_by,omitempty"`
	At      *time.Time `json:"changed_at,omitempty"`
}

// KillSwitch returns the current state. It starts released.
func (s *Store) KillSwitch(ctx context.Context) (KillSwitch, error) {
	return readKillSwitch(ctx, s.db)
}

func readKillSwitch(ctx context.Context, q querier) (KillSwitch, error) {
	var (
		k  KillSwitch
		by sql.NullString
		at sql.NullInt64
	)
	err := q.QueryRowContext(ctx, `SELECT engaged, changed_by, changed_at FROM kill_switch WHERE id = 1`).Scan(&k.Engaged, &by, &at)
	if err == sql.ErrNoRows {
		return KillSwitch{}, nil
	}
	k.By, k.At = by.String, msPtr(at)
	return k, err
}

func killSwitchEngaged(ctx context.Context, q querier) (bool, error) {
	k, err := readKillSwitch(ctx, q)
	return k.Engaged, err
}

// SetKillSwitch engages or releases the switch. Engaging cancels running
// jobs; cancelling a workflow child escalates its workflow as usual. Each
// transition to engaged also raises a queue-wide escalation.
func (s *Store) SetKillSwitch(ctx context.Context, engaged bool, actor string) (KillSwitch, error) {
	var out KillSwitch
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		wasEngaged, err := killSwitchEngaged(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO kill_switch (id, engaged, changed_by, changed_at) VALUES (1, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET engaged = excluded.engaged, changed_by = excluded.changed_by, changed_at = excluded.changed_at`,
			engaged, actor, now); err != nil {
			return err
		}
		if engaged && !wasEngaged {
			if _, err := tx.ExecContext(ctx, `INSERT INTO escalations (reason, detail, created_at)
				VALUES (?, json_object('changed_by', ?), ?)`, ReasonKillSwitch, actor, now); err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE state = 'running'`)
			if err != nil {
				return err
			}
			running := []Job{}
			for rows.Next() {
				j, err := scanJob(rows)
				if err != nil {
					rows.Close()
					return err
				}
				running = append(running, j)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, j := range running {
				if _, err := tx.ExecContext(ctx, `UPDATE jobs SET lease_until = NULL, finished_at = ? WHERE id = ?`, now, j.ID); err != nil {
					return err
				}
				if err := setState(ctx, tx, now, j, StateCancelled, "cancelled", actor, map[string]any{"reason": "kill_switch"}); err != nil {
					return err
				}
				if err := finishLane(ctx, tx, now, j, StateCancelled, "cancelled", "", nil); err != nil {
					return err
				}
				if j.RootID != "" {
					if err := escalate(ctx, tx, now, j.RootID, actor, "kill switch"); err != nil {
						return err
					}
				}
			}
		}
		out, err = readKillSwitch(ctx, tx)
		return err
	})
	return out, err
}
