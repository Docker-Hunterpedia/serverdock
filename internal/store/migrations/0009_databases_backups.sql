-- 0009: service command, one-click databases and their backups (docs/plans/0008,
-- M6). Never edited once merged: later changes are 0010 and up (the runner checks
-- this file's checksum). Additive only (no table rebuild).
--
-- services.command_json is the service's argv as a JSON array of strings, or NULL
-- for the image's own command. It may hold $(NAME) references to the service's own
-- variables (expanded at container create); it never holds a secret value.
--
-- backup_target is one row (id 1). Its secret is secretbox ciphertext with the AAD
-- "backup_target/secret" and is listed in secretbox.AppColumns(), so the start and
-- `admin reset` refusal counts it.
--
-- A backup's data key is NOT stored here: it is sealed with the master key inside
-- the object's own header (ADR 0015), so a backup can be opened without its row.

ALTER TABLE services ADD COLUMN command_json TEXT CHECK (command_json IS NULL OR json_valid(command_json));

CREATE TABLE databases (
	service_id    INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
	engine        TEXT NOT NULL CHECK (engine IN ('postgres', 'mysql', 'redis')),
	db_name       TEXT NOT NULL,                  -- empty for redis
	db_user       TEXT NOT NULL,                  -- empty for redis
	schedule_cron TEXT,                           -- 5-field cron; NULL = no scheduled backups
	schedule_tz   TEXT NOT NULL DEFAULT 'UTC',    -- IANA name
	keep          INTEGER NOT NULL DEFAULT 7 CHECK (keep BETWEEN 1 AND 90),
	created_at    TEXT NOT NULL
) STRICT;

CREATE TABLE backup_target (
	id            INTEGER PRIMARY KEY CHECK (id = 1),
	endpoint      TEXT NOT NULL,                  -- https://host[:port] (http only with allow_http)
	region        TEXT NOT NULL,
	bucket        TEXT NOT NULL,
	prefix        TEXT NOT NULL DEFAULT '',
	access_key    TEXT NOT NULL,
	secret        BLOB NOT NULL,                  -- secretbox, AAD "backup_target/secret"
	path_style    INTEGER NOT NULL DEFAULT 1 CHECK (path_style IN (0, 1)),
	allow_http    INTEGER NOT NULL DEFAULT 0 CHECK (allow_http IN (0, 1)),
	allow_private INTEGER NOT NULL DEFAULT 0 CHECK (allow_private IN (0, 1)),
	updated_at    TEXT NOT NULL
) STRICT;

CREATE TABLE backups (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id   INTEGER REFERENCES services(id) ON DELETE SET NULL,  -- kept as history when the database is deleted
	service_ref  TEXT NOT NULL,                   -- "<project>/<service>" at the time of the backup
	engine       TEXT NOT NULL CHECK (engine IN ('postgres', 'mysql', 'redis')),
	kind         TEXT NOT NULL CHECK (kind IN ('scheduled', 'manual', 'pre_restore')),
	state        TEXT NOT NULL CHECK (state IN ('running', 'verified', 'failed', 'deleted')),
	object_key   TEXT NOT NULL UNIQUE,
	dump_bytes   INTEGER,                         -- size of the gzip stream (the encrypted plaintext)
	dump_sha256  TEXT,                            -- hex SHA-256 of that stream
	raw_bytes    INTEGER,                         -- size of the dump before compression (a restore needs it)
	stored_bytes INTEGER,                         -- size of the object in the bucket
	error        TEXT,                            -- at most 512 bytes, cleaned
	job_id       INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	started_at   TEXT NOT NULL,
	finished_at  TEXT
) STRICT;
CREATE INDEX backups_service ON backups(service_id, id);

CREATE TABLE restores (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id    INTEGER REFERENCES services(id) ON DELETE SET NULL,
	backup_id     INTEGER NOT NULL REFERENCES backups(id) ON DELETE RESTRICT,
	pre_backup_id INTEGER REFERENCES backups(id) ON DELETE SET NULL,
	state         TEXT NOT NULL CHECK (state IN ('running', 'succeeded', 'failed')),
	error         TEXT,
	job_id        INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	started_at    TEXT NOT NULL,
	finished_at   TEXT
) STRICT;
