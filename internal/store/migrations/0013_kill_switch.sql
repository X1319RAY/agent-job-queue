-- The kill switch: while engaged, no job is handed to a worker. One row, id 1.
CREATE TABLE IF NOT EXISTS kill_switch (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    engaged INTEGER NOT NULL DEFAULT 0,
    changed_by TEXT,
    changed_at INTEGER
);
