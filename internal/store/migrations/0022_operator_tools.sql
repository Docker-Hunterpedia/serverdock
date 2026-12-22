-- 0022: one-off commands, notification channels, change requests, git providers, config
-- files and restore tests (plan 0038). Never edited once merged: later changes get the next
-- number.
--
-- Two tables are rebuilt because a STRICT table's CHECK changes only by a rebuild (the 0015
-- pattern): task_runs and notify_channels. Every id is kept, and the AUTOINCREMENT counter of
-- task_runs is carried over (an id is also a container's label, so it is never used twice).
-- Times are INTEGER unix seconds (UTC) unless a table's neighbours use text.

-- One-off commands: kind 'run' has no job and no deploy, and keeps its command.
CREATE TABLE task_runs_new (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id   INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	kind         TEXT NOT NULL CHECK (kind IN ('cron', 'before_deploy', 'after_deploy', 'run')),
	cron_id      INTEGER REFERENCES cron_jobs(id) ON DELETE CASCADE,
	deploy_id    INTEGER REFERENCES deploys(id) ON DELETE CASCADE,
	version      INTEGER,
	manual       INTEGER NOT NULL DEFAULT 0 CHECK (manual IN (0, 1)),
	state        TEXT NOT NULL CHECK (state IN ('running', 'succeeded', 'failed', 'timed_out', 'cancelled', 'skipped', 'missed')),
	container_id TEXT,
	scheduled_at INTEGER,
	started_at   INTEGER NOT NULL,
	deadline_at  INTEGER,
	finished_at  INTEGER,
	exit_code    INTEGER,
	reason       TEXT NOT NULL DEFAULT '',
	output       TEXT NOT NULL DEFAULT '',
	output_cut   INTEGER NOT NULL DEFAULT 0 CHECK (output_cut IN (0, 1)),
	command_json TEXT CHECK (command_json IS NULL OR json_valid(command_json)),  -- argv, kind 'run' only
	CHECK ((kind = 'cron') = (cron_id IS NOT NULL)),
	CHECK ((kind IN ('cron', 'run')) = (deploy_id IS NULL)),
	CHECK ((kind = 'run') = (command_json IS NOT NULL)),
	CHECK ((state = 'running') = (finished_at IS NULL))
) STRICT;
INSERT INTO task_runs_new (id, service_id, kind, cron_id, deploy_id, version, manual, state, container_id, scheduled_at, started_at, deadline_at, finished_at, exit_code, reason, output, output_cut)
SELECT id, service_id, kind, cron_id, deploy_id, version, manual, state, container_id, scheduled_at, started_at, deadline_at, finished_at, exit_code, reason, output, output_cut FROM task_runs;
DELETE FROM sqlite_sequence WHERE name = 'task_runs_new';
INSERT INTO sqlite_sequence (name, seq) SELECT 'task_runs_new', seq FROM sqlite_sequence WHERE name = 'task_runs';
DROP TABLE task_runs;
ALTER TABLE task_runs_new RENAME TO task_runs;
CREATE INDEX task_runs_cron ON task_runs(cron_id, id) WHERE cron_id IS NOT NULL;
CREATE INDEX task_runs_deploy ON task_runs(deploy_id) WHERE deploy_id IS NOT NULL;
CREATE INDEX task_runs_service ON task_runs(service_id);
CREATE INDEX task_runs_running ON task_runs(id) WHERE state = 'running';

-- Notification channels: five more kinds, and the projects a channel is for.
CREATE TABLE notify_channels_new (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	name            TEXT    NOT NULL UNIQUE,
	kind            TEXT    NOT NULL CHECK (kind IN ('webhook', 'telegram', 'email', 'discord', 'slack', 'ntfy', 'gotify', 'pushover')),
	enabled         INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	config_json     TEXT    NOT NULL,
	secret          BLOB,                                      -- secretbox, AAD "notify_channels/<name>"
	created_at      INTEGER NOT NULL,
	updated_at      INTEGER NOT NULL,
	last_sent_at    INTEGER,
	last_error      TEXT,
	last_attempt_at INTEGER,
	-- The projects whose alerts go here, a JSON array of project ids. NULL: every alert. An
	-- alert that is about no project (the server, a disk, sign-ins) goes to every channel.
	projects_json   TEXT CHECK (projects_json IS NULL OR json_valid(projects_json))
) STRICT;
INSERT INTO notify_channels_new (id, name, kind, enabled, config_json, secret, created_at, updated_at, last_sent_at, last_error, last_attempt_at)
SELECT id, name, kind, enabled, config_json, secret, created_at, updated_at, last_sent_at, last_error, last_attempt_at FROM notify_channels;
DELETE FROM sqlite_sequence WHERE name = 'notify_channels_new';
INSERT INTO sqlite_sequence (name, seq) SELECT 'notify_channels_new', seq FROM sqlite_sequence WHERE name = 'notify_channels';
DROP TABLE notify_channels;
ALTER TABLE notify_channels_new RENAME TO notify_channels;

-- Change requests from an AI client (ADR 0006): what a read token with can_propose asked for,
-- waiting for a person. input_json never holds a secret: an action with a secret input cannot
-- be requested.
ALTER TABLE api_tokens ADD COLUMN can_propose INTEGER NOT NULL DEFAULT 0 CHECK (can_propose IN (0, 1) AND (can_propose = 0 OR scope = 'read'));
CREATE TABLE change_requests (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	token_id    INTEGER REFERENCES api_tokens(id) ON DELETE SET NULL,
	token_name  TEXT    NOT NULL,                              -- as it was then
	action      TEXT    NOT NULL,
	target      TEXT    NOT NULL,
	service_id  INTEGER NOT NULL,                              -- no reference: a new service with the old name is another one
	risk        TEXT    NOT NULL CHECK (risk IN ('mutate', 'destructive')),
	input_json  TEXT    NOT NULL CHECK (json_valid(input_json) AND length(input_json) <= 16384),
	reason      TEXT    NOT NULL CHECK (length(reason) <= 1000),
	state       TEXT    NOT NULL CHECK (state IN ('pending', 'running', 'done', 'failed', 'rejected', 'expired')),
	created_at  INTEGER NOT NULL,
	expires_at  INTEGER NOT NULL,
	decided_at  INTEGER,
	decided_by  TEXT,                                          -- the user's id
	job_id      INTEGER,                                       -- the job it queued, when it did
	result      TEXT    NOT NULL DEFAULT '',                   -- ServerDock's own words
	CHECK ((state IN ('pending', 'expired')) = (decided_at IS NULL))
) STRICT;
CREATE INDEX change_requests_state ON change_requests(state, id);

-- GitLab, Gitea (and Forgejo) and Bitbucket. A webhook accepts one provider's deliveries only.
ALTER TABLE webhooks ADD COLUMN provider TEXT NOT NULL DEFAULT 'generic' CHECK (provider IN ('generic', 'gitlab', 'gitea', 'bitbucket'));
-- Commit statuses to those hosts use a token of their own, never the one a Dockerfile can read
-- (G18). A build freezes where its statuses go; status_provider NULL with a status_repo is
-- GitHub, as before.
ALTER TABLE git_sources ADD COLUMN status_provider TEXT CHECK (status_provider IS NULL OR status_provider IN ('gitlab', 'gitea', 'bitbucket'));
ALTER TABLE git_sources ADD COLUMN status_credential_id INTEGER REFERENCES git_credentials(id) ON DELETE RESTRICT;
ALTER TABLE builds ADD COLUMN status_provider TEXT CHECK (status_provider IS NULL OR status_provider IN ('gitlab', 'gitea', 'bitbucket'));
ALTER TABLE builds ADD COLUMN status_host TEXT;

-- Config files: immutable, encrypted versions of a service's complete list of files, like
-- service_env_versions.
CREATE TABLE service_file_versions (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id  INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	version     INTEGER NOT NULL CHECK (version >= 1),
	ciphertext  BLOB NOT NULL,                    -- secretbox, AAD "service_file_versions/<service_id>/v<version>"
	paths_json  TEXT NOT NULL,                    -- for display only; never authoritative
	actor_kind  TEXT NOT NULL,
	actor_id    TEXT NOT NULL,
	created_at  TEXT NOT NULL,
	UNIQUE(service_id, version)
) STRICT;
CREATE TRIGGER service_file_versions_immutable BEFORE UPDATE ON service_file_versions
BEGIN
	SELECT RAISE(ABORT, 'file versions are immutable');
END;
ALTER TABLE services ADD COLUMN file_version_id INTEGER REFERENCES service_file_versions(id) ON DELETE RESTRICT;
CREATE TRIGGER services_file_version_own_insert BEFORE INSERT ON services
WHEN NEW.file_version_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM service_file_versions WHERE id = NEW.file_version_id AND service_id = NEW.id)
BEGIN
	SELECT RAISE(ABORT, 'file_version_id must be a version of the same service');
END;
CREATE TRIGGER services_file_version_own_update BEFORE UPDATE OF file_version_id ON services
WHEN NEW.file_version_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM service_file_versions WHERE id = NEW.file_version_id AND service_id = NEW.id)
BEGIN
	SELECT RAISE(ABORT, 'file_version_id must be a version of the same service');
END;
-- Set by `admin reset --forget-app-secrets`, like env_lost.
ALTER TABLE services ADD COLUMN files_lost INTEGER NOT NULL DEFAULT 0 CHECK (files_lost IN (0, 1));

-- Restore tests: a backup restored into a throwaway container and read back. Off unless an
-- admin sets restore_test_days; a scheduled backup queues the test, it has no timer. The row
-- outlives its backup, so "tested on" stays true.
ALTER TABLE databases ADD COLUMN restore_test_days INTEGER NOT NULL DEFAULT 0 CHECK (restore_test_days BETWEEN 0 AND 90);
CREATE TABLE restore_tests (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id  INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	backup_id   INTEGER REFERENCES backups(id) ON DELETE SET NULL,
	state       TEXT NOT NULL CHECK (state IN ('running', 'passed', 'failed', 'not_run')), -- not_run: nothing was learned about the backup
	detail      TEXT NOT NULL DEFAULT '' CHECK (length(detail) <= 512),   -- ServerDock's own words
	job_id      INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	started_at  TEXT NOT NULL,
	finished_at TEXT,
	CHECK ((state = 'running') = (finished_at IS NULL))
) STRICT;
CREATE INDEX restore_tests_service ON restore_tests(service_id, id);
