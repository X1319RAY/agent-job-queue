-- 0003: pin_worker becomes target_worker. One column says which worker may claim a job:
-- set by the submitter (POST /jobs target_worker) or, for workflow children, copied from the root.
ALTER TABLE jobs RENAME COLUMN pin_worker TO target_worker;
