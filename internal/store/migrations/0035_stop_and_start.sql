-- 0035: Stop and Start a service (docs/plans/0052). Never edited once merged.

-- stopped_at is the wanted state: set in the transaction of services.stop, cleared by
-- services.start or by the commit of a deploy queued after the stop. NULL: it should run.
ALTER TABLE services ADD COLUMN stopped_at TEXT;
-- The job of the newest Stop. Only a job with a higher id may start the service again.
ALTER TABLE services ADD COLUMN stop_job_id INTEGER;
-- Who stopped it. What an administrator stopped, only an administrator starts.
ALTER TABLE services ADD COLUMN stopped_by_kind TEXT CHECK (stopped_by_kind IN ('user', 'token'));
ALTER TABLE services ADD COLUMN stopped_by_id TEXT;
ALTER TABLE services ADD COLUMN stopped_by_admin INTEGER NOT NULL DEFAULT 0 CHECK (stopped_by_admin IN (0, 1));
-- A push that started nothing because the service was stopped (refused_push_reason has a
-- CHECK for held and moved only).
ALTER TABLE services ADD COLUMN refused_push_stopped INTEGER NOT NULL DEFAULT 0 CHECK (refused_push_stopped IN (0, 1));

-- Every read of a service asks for its newest Stop or Start job, and for a deploy or restart
-- after it, and for its queued or running job. jobs_power holds only Stops and Starts, so that
-- the newest one is found without reading a service's whole history.
CREATE INDEX jobs_lock ON jobs(lock_key, state, id);
CREATE INDEX jobs_power ON jobs(lock_key, id) WHERE kind IN ('service_stop', 'service_start');
