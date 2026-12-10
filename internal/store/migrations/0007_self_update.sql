-- M7b (plan 0010 D3): the terminal job state 'deferred' (an update that waited too
-- long for other jobs). A STRICT table's CHECK changes only by a rebuild. The runner
-- applies this with foreign keys off and runs foreign_key_check before the commit;
-- deploys.job_id refers to jobs by name, so the rebuilt table keeps the reference.
-- New system kinds (housekeeping, update) need no schema change: kind is free text.
CREATE TABLE jobs_new (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	kind           TEXT NOT NULL,                  -- deploy | restart | service_delete | domains_pause | domains_resume | housekeeping | update
	lock_key       TEXT NOT NULL,                  -- "service:<id>", or "install:<area>" for system jobs
	state          TEXT NOT NULL CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'cancelled', 'deferred')),
	actor_kind     TEXT NOT NULL,
	actor_id       TEXT NOT NULL,
	actor_session  TEXT,
	actor_blob     TEXT NOT NULL,
	confirm        TEXT,
	enqueued_at    TEXT NOT NULL,
	payload_json   TEXT NOT NULL,
	attempt        INTEGER NOT NULL DEFAULT 1,
	max_attempts   INTEGER NOT NULL DEFAULT 1,
	run_after      TEXT NOT NULL,
	timeout_s      INTEGER NOT NULL,
	cancel_requested INTEGER NOT NULL DEFAULT 0,
	cancel_reason  TEXT,
	boot_id        TEXT,
	request_id     TEXT,
	created_at     TEXT NOT NULL,
	started_at     TEXT,
	finished_at    TEXT,
	error          TEXT,
	result         TEXT CHECK (result IS NULL OR length(result) <= 4096)
) STRICT;
INSERT INTO jobs_new (id, kind, lock_key, state, actor_kind, actor_id, actor_session, actor_blob, confirm, enqueued_at, payload_json,
	attempt, max_attempts, run_after, timeout_s, cancel_requested, cancel_reason, boot_id, request_id, created_at, started_at, finished_at, error, result)
SELECT id, kind, lock_key, state, actor_kind, actor_id, actor_session, actor_blob, confirm, enqueued_at, payload_json,
	attempt, max_attempts, run_after, timeout_s, cancel_requested, cancel_reason, boot_id, request_id, created_at, started_at, finished_at, error, result
FROM jobs;
DROP TABLE jobs;
ALTER TABLE jobs_new RENAME TO jobs;
CREATE INDEX jobs_due ON jobs(state, run_after);
CREATE INDEX jobs_session ON jobs(actor_session) WHERE state IN ('queued', 'running');
CREATE UNIQUE INDEX jobs_one_running_per_lock ON jobs(lock_key) WHERE state = 'running';
