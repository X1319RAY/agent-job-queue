CREATE TABLE session_lanes_new (
 id TEXT PRIMARY KEY, project TEXT NOT NULL, agent TEXT NOT NULL CHECK(agent IN ('claude','codex','agy')),
 role TEXT NOT NULL, target_worker TEXT NOT NULL, workdir TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('active','rotating','blocked','closed')),
 current_generation_id TEXT REFERENCES agent_sessions(id), charter TEXT,
 policy TEXT NOT NULL DEFAULT '{}', rotation_request TEXT, blocked_reason TEXT,
 consecutive_failures INTEGER NOT NULL DEFAULT 0, created_by TEXT NOT NULL,
 created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, UNIQUE(project,agent,role)
);
INSERT INTO session_lanes_new SELECT * FROM session_lanes;
DROP TABLE session_lanes;
ALTER TABLE session_lanes_new RENAME TO session_lanes;
