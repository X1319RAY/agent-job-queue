-- 0001: initial schema. Times are Unix milliseconds (UTC).

CREATE TABLE jobs (
  id                 TEXT PRIMARY KEY,
  idempotency_key    TEXT NOT NULL UNIQUE,
  parent_id          TEXT REFERENCES jobs(id),
  root_id            TEXT REFERENCES jobs(id),
  kind               TEXT NOT NULL CHECK (kind IN ('produce','review','fix')),
  agent              TEXT NOT NULL,
  review_agent       TEXT,
  mode               TEXT NOT NULL CHECK (mode IN ('new','resume')),
  permission         TEXT NOT NULL CHECK (permission IN ('read_only','workspace_write')),
  workdir            TEXT NOT NULL,
  prompt             TEXT NOT NULL,
  output_schema      TEXT,
  expected_artifacts TEXT NOT NULL DEFAULT '[]',
  state              TEXT NOT NULL CHECK (state IN
                       ('awaiting_approval','queued','running','succeeded','dead','cancelled')),
  attempt            INTEGER NOT NULL DEFAULT 0,
  max_attempts       INTEGER NOT NULL DEFAULT 3,
  not_before         INTEGER,
  lease_owner        TEXT,
  lease_until        INTEGER,
  pin_worker         TEXT,
  agent_session_id   TEXT,
  result_json        TEXT,
  error_class        TEXT,
  error_message      TEXT,
  auto_review        INTEGER NOT NULL DEFAULT 1,
  review_round       INTEGER NOT NULL DEFAULT 0,
  max_review_rounds  INTEGER NOT NULL DEFAULT 2,
  review_status      TEXT CHECK (review_status IN
                       ('pending','changes_requested','approved','escalated')),
  created_by         TEXT NOT NULL,
  started_at         INTEGER,
  finished_at        INTEGER,
  created_at         INTEGER NOT NULL,
  updated_at         INTEGER NOT NULL
);
CREATE INDEX jobs_by_state ON jobs(state, created_at);
CREATE INDEX jobs_by_root  ON jobs(root_id);
CREATE INDEX jobs_by_session ON jobs(agent_session_id) WHERE agent_session_id IS NOT NULL;

-- Every state change is recorded here. Rows are never updated or deleted.
CREATE TABLE job_events (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id     TEXT NOT NULL REFERENCES jobs(id),
  at         INTEGER NOT NULL,
  type       TEXT NOT NULL,
  from_state TEXT,
  to_state   TEXT,
  attempt    INTEGER,
  actor      TEXT NOT NULL,
  detail     TEXT
);
CREATE INDEX job_events_by_job ON job_events(job_id, id);
CREATE TRIGGER job_events_no_update BEFORE UPDATE ON job_events
BEGIN SELECT RAISE(ABORT, 'job_events is append-only'); END;
CREATE TRIGGER job_events_no_delete BEFORE DELETE ON job_events
BEGIN SELECT RAISE(ABORT, 'job_events is append-only'); END;

-- Per-agent pause, e.g. after hitting a usage limit.
CREATE TABLE agent_status (
  agent              TEXT PRIMARY KEY,
  paused_until       INTEGER,
  reason             TEXT,
  consecutive_limits INTEGER NOT NULL DEFAULT 0,
  updated_at         INTEGER NOT NULL
);
