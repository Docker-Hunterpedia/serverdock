-- 0021: scheduled jobs, commands before and after a deploy, site rules (plan 0037). Never
-- edited once merged: later changes get the next number.
--
-- Additive only (no table rebuild). Times are INTEGER unix seconds (UTC).

-- Maintenance mode: the switch and the app's own words ('' is ServerDock's text).
ALTER TABLE services ADD COLUMN maintenance INTEGER NOT NULL DEFAULT 0 CHECK (maintenance IN (0, 1));
ALTER TABLE services ADD COLUMN maintenance_message TEXT NOT NULL DEFAULT '';

-- The commands around a deploy: {"command": [argv], "timeout_s": n}. Frozen into a deploy's
-- snapshot when it is queued.
ALTER TABLE services ADD COLUMN before_deploy_json TEXT;
ALTER TABLE services ADD COLUMN after_deploy_json TEXT;

-- A whole domain that sends its visitors to another domain of the same service. When that
-- one is removed, this one serves the app again.
ALTER TABLE domains ADD COLUMN redirect_to_id INTEGER REFERENCES domains(id) ON DELETE SET NULL;
ALTER TABLE domains ADD COLUMN redirect_permanent INTEGER NOT NULL DEFAULT 0 CHECK (redirect_permanent IN (0, 1));
CREATE INDEX domains_redirect ON domains(redirect_to_id) WHERE redirect_to_id IS NOT NULL;

-- The people who may open a protected app. A service with no row here is open.
CREATE TABLE site_logins (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id    INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	username      TEXT NOT NULL,
	password_hash TEXT NOT NULL,                  -- proxyspec.HashPassword; never shown, never logged
	created_at    INTEGER NOT NULL,
	updated_at    INTEGER NOT NULL,
	UNIQUE (service_id, username)
) STRICT;

CREATE TABLE path_redirects (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	path       TEXT NOT NULL,
	target     TEXT NOT NULL,
	permanent  INTEGER NOT NULL DEFAULT 0 CHECK (permanent IN (0, 1)),
	created_at INTEGER NOT NULL,
	UNIQUE (service_id, path)
) STRICT;

CREATE TABLE cron_jobs (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id   INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	name         TEXT NOT NULL,
	schedule     TEXT NOT NULL,                   -- five fields
	timezone     TEXT NOT NULL,                   -- IANA name
	command_json TEXT NOT NULL,                   -- argv
	timeout_s    INTEGER NOT NULL CHECK (timeout_s BETWEEN 10 AND 86400),
	enabled      INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	next_at      INTEGER,                         -- NULL while it is off
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL,
	UNIQUE (service_id, name),
	CHECK ((enabled = 1) = (next_at IS NOT NULL))
) STRICT;
CREATE INDEX cron_jobs_next ON cron_jobs(next_at) WHERE next_at IS NOT NULL;

-- One run of a command in a container of its own. The id is also the container's
-- serverdock.task label, so it is never used twice (AUTOINCREMENT).
CREATE TABLE task_runs (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id   INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	kind         TEXT NOT NULL CHECK (kind IN ('cron', 'before_deploy', 'after_deploy')),
	cron_id      INTEGER REFERENCES cron_jobs(id) ON DELETE CASCADE,
	deploy_id    INTEGER REFERENCES deploys(id) ON DELETE CASCADE,  -- the deploy a command belongs to
	version      INTEGER,                         -- the number of the version it ran in
	manual       INTEGER NOT NULL DEFAULT 0 CHECK (manual IN (0, 1)),
	state        TEXT NOT NULL CHECK (state IN ('running', 'succeeded', 'failed', 'timed_out', 'cancelled', 'skipped', 'missed')),
	container_id TEXT,
	scheduled_at INTEGER,                         -- the time the schedule asked for
	started_at   INTEGER NOT NULL,
	deadline_at  INTEGER,                         -- when a running one is stopped
	finished_at  INTEGER,
	exit_code    INTEGER,
	reason       TEXT NOT NULL DEFAULT '',        -- ServerDock's own words
	output       TEXT NOT NULL DEFAULT '',        -- the end of its output, secrets removed
	output_cut   INTEGER NOT NULL DEFAULT 0 CHECK (output_cut IN (0, 1)),
	CHECK ((kind = 'cron') = (cron_id IS NOT NULL)),
	CHECK ((kind = 'cron') = (deploy_id IS NULL)),
	CHECK ((state = 'running') = (finished_at IS NULL))
) STRICT;
CREATE INDEX task_runs_cron ON task_runs(cron_id, id) WHERE cron_id IS NOT NULL;
CREATE INDEX task_runs_deploy ON task_runs(deploy_id) WHERE deploy_id IS NOT NULL;
CREATE INDEX task_runs_service ON task_runs(service_id);
CREATE INDEX task_runs_running ON task_runs(id) WHERE state = 'running';
