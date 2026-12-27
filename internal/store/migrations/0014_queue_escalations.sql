-- Queue-wide escalations have no job. Keep existing IDs for notification refs.
ALTER TABLE escalations RENAME TO escalations_old;
CREATE TABLE escalations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    job_id TEXT REFERENCES jobs(id),
    reason TEXT NOT NULL,
    detail TEXT,
    forwarded INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'resolved')),
    created_at INTEGER NOT NULL,
    resolved_at INTEGER,
    resolved_by TEXT,
    action TEXT,
    note TEXT
);
INSERT INTO escalations (id, job_id, reason, detail, forwarded, state, created_at, resolved_at, resolved_by, action, note)
SELECT id, job_id, reason, detail, forwarded, state, created_at, resolved_at, resolved_by, action, note
FROM escalations_old;
DROP TABLE escalations_old;
CREATE INDEX escalations_state ON escalations (state, id);
CREATE INDEX escalations_job ON escalations (job_id, reason, state);
