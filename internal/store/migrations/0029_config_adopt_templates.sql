-- 0029: serverdock.toml, uploads, waiting jobs, applied Compose state, templates and
-- adoption (plan 0044). Additive only. Never edited once merged.
-- Sealed columns (secretbox.AppColumns()):
--   service_config_files.body   AAD "service_config_files/<service_id>/<sha256>/body"
--   compose_stacks.applied      AAD "compose_stacks/<project_id>/applied"

-- A database that was recorded from a service and has not been asked with a wrong password
-- yet: every deploy tries until there is an answer (plan 0044, E).
ALTER TABLE databases ADD COLUMN open_unchecked INTEGER NOT NULL DEFAULT 0 CHECK (open_unchecked IN (0, 1));

-- What a container is started with besides its command: entrypoint, user, working
-- directory, init, shared memory, Docker health check. NULL: the image's own.
ALTER TABLE services ADD COLUMN run_json TEXT CHECK (run_json IS NULL OR (json_valid(run_json) AND length(run_json) <= 16384));

-- Where serverdock.toml is, from the root of the repository. NULL: the file is not read;
-- so it is for every source that exists today. '' is serverdock.toml in the context folder;
-- the code writes it for a new Git source.
ALTER TABLE git_sources ADD COLUMN config_path TEXT CHECK (config_path IS NULL OR length(config_path) <= 255);
-- The switch was off when the Git source went: the next one starts off.
ALTER TABLE services ADD COLUMN config_file_off INTEGER NOT NULL DEFAULT 0 CHECK (config_file_off IN (0, 1));

-- The files as builds read them. Immutable except that a lost master key empties the body.
CREATE TABLE service_config_files (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id  INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	sha256      TEXT NOT NULL CHECK (length(sha256) = 64),
	body        BLOB,                       -- sealed; NULL after admin reset --forget-app-secrets
	created_at  TEXT NOT NULL,
	UNIQUE (service_id, sha256)
) STRICT;

ALTER TABLE builds ADD COLUMN source TEXT NOT NULL DEFAULT 'git' CHECK (source IN ('git', 'upload'));
ALTER TABLE builds ADD COLUMN upload_id TEXT CHECK (upload_id IS NULL OR (source = 'upload' AND length(upload_id) = 32));
ALTER TABLE builds ADD COLUMN upload_sha256 TEXT;
ALTER TABLE builds ADD COLUMN upload_bytes INTEGER;
ALTER TABLE builds ADD COLUMN config_file_id INTEGER REFERENCES service_config_files(id) ON DELETE SET NULL;
CREATE INDEX builds_config_file ON builds(config_file_id) WHERE config_file_id IS NOT NULL;

-- A token that may only upload to one app. upload_only stays when the app is deleted, so
-- the token never becomes an ordinary write token. SET NULL, never CASCADE: 0039 keeps the
-- highest api_tokens row so that its id is not given out twice.
ALTER TABLE api_tokens ADD COLUMN upload_only INTEGER NOT NULL DEFAULT 0
	CHECK (upload_only IN (0, 1) AND (upload_only = 0 OR scope = 'write'));
ALTER TABLE api_tokens ADD COLUMN upload_service_id INTEGER REFERENCES services(id) ON DELETE SET NULL
	CHECK (upload_service_id IS NULL OR upload_only = 1);
-- A later rebuild of services must make this trigger again.
CREATE TRIGGER api_tokens_upload_revoke BEFORE DELETE ON services
BEGIN
	UPDATE api_tokens SET revoked_at = unixepoch() WHERE upload_service_id = OLD.id AND revoked_at IS NULL;
END;

-- A queued job that starts only after others succeeded (depends_on). A succeeded job that
-- is pruned takes its rows along; a job that ends otherwise ends its followers first.
CREATE TABLE job_waits (
	job_id       INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
	after_job_id INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
	PRIMARY KEY (job_id, after_job_id),
	CHECK (job_id <> after_job_id)
) STRICT, WITHOUT ROWID;
CREATE INDEX job_waits_after ON job_waits(after_job_id);

-- What the file said when a stack was last applied, one entry per service: the base of the
-- three-way comparison. account: whether a template's first account is claimed.
CREATE TABLE compose_stacks (
	project_id       INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
	applied          BLOB,                  -- sealed JSON; NULL: unknown, the next apply asks
	source           TEXT NOT NULL CHECK (source IN ('file', 'template', 'adopted')),
	template         TEXT,
	template_version TEXT,
	account          TEXT CHECK (account IS NULL OR (account IN ('unclaimed', 'claimed') AND source = 'template')),
	applied_at       TEXT NOT NULL,
	CHECK ((source = 'template') = (template IS NOT NULL AND template_version IS NOT NULL))
) STRICT;

CREATE TABLE adoptions (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id   INTEGER REFERENCES projects(id) ON DELETE SET NULL,
	project_name TEXT NOT NULL,
	source_name  TEXT NOT NULL,             -- the Compose project or container name, cleaned
	digest       TEXT NOT NULL,             -- of the plan the admin confirmed
	choices_json TEXT NOT NULL CHECK (json_valid(choices_json)),  -- names, ports, confirmations; never a value
	limit_min    INTEGER NOT NULL DEFAULT 30 CHECK (limit_min BETWEEN 1 AND 360),  -- from the first stop to 'adopted'
	state        TEXT NOT NULL CHECK (state IN ('queued', 'creating', 'stopping', 'copying', 'starting',
	                                            'adopted', 'returning', 'returned', 'attention', 'closed')),
	job_id       INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	step_job_id  INTEGER REFERENCES jobs(id) ON DELETE SET NULL,  -- the one deploy that may run now
	reason_code  TEXT,
	reason       TEXT CHECK (reason IS NULL OR length(reason) <= 512),
	stopped_at   TEXT,                      -- when the first old container was stopped
	created_at   TEXT NOT NULL,
	finished_at  TEXT
) STRICT;

-- The old containers, with what "go back" needs. Written BEFORE each one is touched.
CREATE TABLE adoption_containers (
	adoption_id     INTEGER NOT NULL REFERENCES adoptions(id) ON DELETE CASCADE,
	container_id    TEXT NOT NULL CHECK (length(container_id) = 64),
	container_name  TEXT NOT NULL,
	created         TEXT NOT NULL,          -- Docker's creation time: part of the identity check
	started_at      TEXT NOT NULL,          -- Docker's StartedAt: a changed one means it ran again
	position        INTEGER NOT NULL,       -- start order
	service_id      INTEGER REFERENCES services(id) ON DELETE SET NULL,
	image_id        TEXT NOT NULL,
	image_digest    TEXT NOT NULL,          -- repo@sha256:...
	was_running     INTEGER NOT NULL CHECK (was_running IN (0, 1)),
	restart_name    TEXT NOT NULL,
	restart_max     INTEGER NOT NULL DEFAULT 0,
	policy_touched  INTEGER NOT NULL DEFAULT 0 CHECK (policy_touched IN (0, 1)),
	stop_touched    INTEGER NOT NULL DEFAULT 0 CHECK (stop_touched IN (0, 1)),
	gone            INTEGER NOT NULL DEFAULT 0 CHECK (gone IN (0, 1)),  -- not found when going back: skipped
	PRIMARY KEY (adoption_id, container_id)
) STRICT;
CREATE INDEX adoption_containers_service ON adoption_containers(service_id);

CREATE TABLE adoption_mounts (
	adoption_id   INTEGER NOT NULL,
	container_id  TEXT NOT NULL,
	target        TEXT NOT NULL,
	kind          TEXT NOT NULL CHECK (kind IN ('volume', 'folder', 'file')),
	source        TEXT NOT NULL,            -- volume name or resolved host path; shown to admins only
	new_name      TEXT,                     -- the new volume's short name; NULL for a file
	state         TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'copying', 'checked')),
	entries       INTEGER,
	bytes         INTEGER,
	PRIMARY KEY (adoption_id, container_id, target),
	FOREIGN KEY (adoption_id, container_id) REFERENCES adoption_containers(adoption_id, container_id) ON DELETE CASCADE
) STRICT;

-- ---- Domains on enrolled servers, paused by mistake (plan 0031 D9) ----
-- Until this version a restart of ServerDock counted against the certificate restart budget
-- of every name on an enrolled server, so names with a certificate were paused. Lifted once;
-- a pause that Let's Encrypt asked for stays.
DELETE FROM acme_restart_log WHERE name IN (
	SELECT d.name FROM domains d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
	WHERE p.server_name IS NOT NULL AND d.acme_paused = 1 AND d.acme_le_paused = 0);
UPDATE domains SET acme_paused = 0, acme_pause_streak = 0, paused_until = NULL
WHERE acme_paused = 1 AND acme_le_paused = 0 AND service_id IN (
	SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.server_name IS NOT NULL);
