ALTER TABLE jobs ADD COLUMN project TEXT;
UPDATE jobs SET project=(SELECT project FROM session_lanes WHERE id=jobs.lane_id)
 WHERE lane_id IS NOT NULL AND mcp=0;
UPDATE jobs SET project=(SELECT root.project FROM jobs root WHERE root.id=jobs.root_id)
 WHERE root_id IS NOT NULL AND mcp=0;
CREATE INDEX jobs_project_state ON jobs(project,state) WHERE project IS NOT NULL;

ALTER TABLE escalations ADD COLUMN project TEXT;
ALTER TABLE escalations ADD COLUMN outcome TEXT;
ALTER TABLE escalations ADD COLUMN last_event INTEGER;
CREATE UNIQUE INDEX open_project_idle ON escalations(project)
 WHERE reason='project_idle' AND state='open';
CREATE INDEX idle_history ON escalations(project,last_event) WHERE project IS NOT NULL;
CREATE TABLE project_state (
 project TEXT PRIMARY KEY,
 done INTEGER NOT NULL DEFAULT 0,
 round INTEGER NOT NULL DEFAULT 0
);
INSERT INTO project_state(project) SELECT DISTINCT project FROM jobs WHERE project IS NOT NULL;
