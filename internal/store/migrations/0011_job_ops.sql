-- Structured marks on a job ("push"), never derived from the prompt. A side
-- table keeps the migration safe to apply twice.
CREATE TABLE IF NOT EXISTS job_ops (
    job_id TEXT PRIMARY KEY REFERENCES jobs(id),
    ops TEXT NOT NULL
);
