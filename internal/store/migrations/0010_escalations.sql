-- Escalations: a job reached a point where the queue cannot decide by itself
-- (it died, or its agent hit a usage limit). The orchestrator reads open ones,
-- and closes them or forwards them to the user. Detail holds enumerated
-- values only, never free text from a run (R17).
CREATE TABLE IF NOT EXISTS escalations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    job_id TEXT NOT NULL REFERENCES jobs(id),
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
CREATE INDEX IF NOT EXISTS escalations_state ON escalations (state, id);
CREATE INDEX IF NOT EXISTS escalations_job ON escalations (job_id, reason, state);
