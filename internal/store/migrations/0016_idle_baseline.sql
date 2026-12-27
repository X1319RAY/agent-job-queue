-- Ignore historical completions on first check. Projects with an existing
-- idle escalation keep using its last_event, including work since that event.
ALTER TABLE project_state ADD COLUMN baseline_event INTEGER NOT NULL DEFAULT 0;
UPDATE project_state SET baseline_event=(SELECT COALESCE(MAX(id),0) FROM job_events);
