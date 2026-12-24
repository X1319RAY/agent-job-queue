ALTER TABLE jobs ADD COLUMN request_key TEXT;
ALTER TABLE jobs ADD COLUMN request_hash BLOB;
ALTER TABLE jobs ADD COLUMN mcp INTEGER NOT NULL DEFAULT 0;
UPDATE jobs SET request_key=idempotency_key;
CREATE UNIQUE INDEX jobs_by_request ON jobs(created_by,request_key);
CREATE INDEX jobs_by_requester_state ON jobs(created_by,state);
