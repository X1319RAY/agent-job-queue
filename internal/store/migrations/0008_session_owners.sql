-- The principal who started each CLI session. The first recorded owner wins
-- and never changes; resume jobs only pass an existing owner on to a new ID.
CREATE TABLE IF NOT EXISTS session_owners (
 agent_session_id TEXT PRIMARY KEY,
 owner TEXT NOT NULL,
 created_at INTEGER NOT NULL
);
-- Backfill sessions outside lanes from the mode=new jobs they came from
-- (review jobs belong to their root job's submitter). Sessions whose
-- submitters disagree stay unowned.
INSERT OR IGNORE INTO session_owners
 SELECT j.agent_session_id, min(coalesce(r.created_by, j.created_by)), min(j.created_at)
 FROM jobs j LEFT JOIN jobs r ON r.id = j.root_id
 WHERE j.agent_session_id IS NOT NULL AND j.mode = 'new' AND j.attempt > 0 AND j.lane_id IS NULL
 GROUP BY j.agent_session_id
 HAVING count(DISTINCT coalesce(r.created_by, j.created_by)) = 1;
-- Lane sessions belong to the lane creator.
INSERT OR IGNORE INTO session_owners
 SELECT g.agent_session_id, min(l.created_by), min(g.created_at)
 FROM agent_sessions g JOIN session_lanes l ON l.id = g.lane_id
 WHERE g.agent_session_id IS NOT NULL
 GROUP BY g.agent_session_id;
