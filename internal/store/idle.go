package store

import (
	"context"
	"database/sql"
	"time"
)

const ReasonProjectIdle = "project_idle"

// CheckIdle runs only when the server has an orchestrator. Event IDs
// distinguish completions even when several transitions share a millisecond.
func (s *Store) CheckIdle(ctx context.Context, after time.Duration, maxRounds int) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if stopped, err := killSwitchEngaged(ctx, tx); err != nil || stopped {
			return err
		}
		now := s.now()
		// SQLite takes the bare job_id from the row with the single MAX.
		_, err := tx.ExecContext(ctx, `WITH finished AS (
 SELECT p.project,p.round,v.job_id,MAX(v.id) AS last_event,
 SUM(j.state='succeeded') AS succeeded,SUM(j.state='dead') AS dead,SUM(j.state='cancelled') AS cancelled
 FROM project_state p JOIN jobs j ON j.project=p.project JOIN job_events v ON v.job_id=j.id
 WHERE p.done=0 AND v.to_state IN ('succeeded','dead','cancelled') AND v.from_state<>v.to_state
 AND v.id>COALESCE((SELECT MAX(last_event) FROM escalations WHERE project=p.project),p.baseline_event)
 AND NOT EXISTS (SELECT 1 FROM jobs a WHERE a.project=p.project AND a.state IN ('awaiting_approval','queued','running'))
 AND NOT EXISTS (SELECT 1 FROM escalations e WHERE e.project=p.project AND e.state='open')
 AND NOT EXISTS (SELECT 1 FROM jobs b JOIN escalations e ON e.job_id=b.id WHERE b.project=p.project AND e.state='open')
 GROUP BY p.project HAVING SUM(j.finished_at>?)=0
)
INSERT INTO escalations(project,reason,created_at,forwarded,last_event,detail)
SELECT project,'project_idle',?,round>=?,last_event,
 json_object('project',project,'last_job',job_id,'round',round,'succeeded',succeeded,'dead',dead,'cancelled',cancelled)
FROM finished`, now-after.Milliseconds(), now, maxRounds)
		return err
	})
}
