CREATE TABLE session_lanes (
 id TEXT PRIMARY KEY, project TEXT NOT NULL, agent TEXT NOT NULL CHECK(agent IN ('claude','codex')),
 role TEXT NOT NULL, target_worker TEXT NOT NULL, workdir TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('active','rotating','blocked','closed')),
 current_generation_id TEXT REFERENCES agent_sessions(id), charter TEXT,
 policy TEXT NOT NULL DEFAULT '{}', rotation_request TEXT, blocked_reason TEXT,
 consecutive_failures INTEGER NOT NULL DEFAULT 0, created_by TEXT NOT NULL,
 created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, UNIQUE(project,agent,role)
);
CREATE TABLE agent_sessions (
 id TEXT PRIMARY KEY, lane_id TEXT NOT NULL REFERENCES session_lanes(id),
 generation INTEGER NOT NULL, agent TEXT NOT NULL, agent_session_id TEXT,
 worker TEXT NOT NULL, workdir TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('pending','active','retired','lost')),
 predecessor_id TEXT REFERENCES agent_sessions(id), switch_trigger TEXT, switch_reason TEXT,
 handoff_json TEXT, handoff_source TEXT, degraded INTEGER NOT NULL DEFAULT 0,
 handoff_job_id TEXT REFERENCES jobs(id), job_count INTEGER NOT NULL DEFAULT 0,
 last_input_tokens INTEGER, resume_failures INTEGER NOT NULL DEFAULT 0, last_end TEXT,
 created_at INTEGER NOT NULL, activated_at INTEGER, ended_at INTEGER, last_used_at INTEGER,
 UNIQUE(lane_id,generation)
);
CREATE UNIQUE INDEX session_identity ON agent_sessions(agent,agent_session_id) WHERE agent_session_id IS NOT NULL;
CREATE TABLE session_events (
 id INTEGER PRIMARY KEY, lane_id TEXT NOT NULL REFERENCES session_lanes(id),
 generation_id TEXT REFERENCES agent_sessions(id), job_id TEXT REFERENCES jobs(id),
 at INTEGER NOT NULL, type TEXT NOT NULL, actor TEXT NOT NULL, detail TEXT
);
CREATE INDEX session_history ON session_events(lane_id,id);
CREATE TRIGGER session_no_update BEFORE UPDATE ON session_events
BEGIN SELECT RAISE(ABORT,'session_events is append-only'); END;
CREATE TRIGGER session_no_delete BEFORE DELETE ON session_events
BEGIN SELECT RAISE(ABORT,'session_events is append-only'); END;
ALTER TABLE jobs ADD COLUMN lane_id TEXT REFERENCES session_lanes(id);
ALTER TABLE jobs ADD COLUMN generation_id TEXT REFERENCES agent_sessions(id);
ALTER TABLE jobs ADD COLUMN lane_op TEXT CHECK(lane_op IN ('handoff'));
ALTER TABLE jobs ADD COLUMN session_preamble TEXT;
CREATE INDEX jobs_by_lane ON jobs(lane_id,state,created_at) WHERE lane_id IS NOT NULL;
