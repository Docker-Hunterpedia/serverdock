-- 0026: backup targets, volume backups, versions of databases and poolers
-- (docs/plans/0042). Never edited once merged: later changes get the next number.
--
-- Engine, kind and mode lists are checked in Go from here on.
-- Filled in Go at the first start, not here:
--   * backup_targets row 1 from backup_target, and target_id of existing backups
--     (the secret has to be sealed again, which needs the master key);
--   * databases.engine_version from the live deploy's image tag.

-- Where copies go. A removed target keeps its row without the secret, so target_id
-- never points at nothing.
CREATE TABLE backup_targets (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	name           TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
	kind           TEXT NOT NULL,                  -- s3 | local | sftp
	is_default     INTEGER NOT NULL DEFAULT 0 CHECK (is_default IN (0, 1)),
	state_archives INTEGER NOT NULL DEFAULT 0 CHECK (state_archives IN (0, 1)),
	settings_json  TEXT NOT NULL CHECK (json_valid(settings_json)),  -- the place and the user, never a secret
	secret         BLOB,                           -- secretbox, AAD "backup_targets/<id>/secret"; the kind is inside
	host_key       TEXT,                           -- sftp: the pinned key, "<type> <base64>"
	marker         TEXT NOT NULL,                  -- local: the random id in the folder
	place_since    TEXT NOT NULL,                  -- older copies may be at another place: "missing" then means "could not tell"
	removed_at     TEXT,
	created_at     TEXT NOT NULL,
	updated_at     TEXT NOT NULL,
	CHECK (removed_at IS NULL OR (secret IS NULL AND is_default = 0 AND state_archives = 0))
) STRICT;
CREATE UNIQUE INDEX backup_targets_default ON backup_targets(is_default) WHERE is_default = 1;
CREATE UNIQUE INDEX backup_targets_state ON backup_targets(state_archives) WHERE state_archives = 1;
CREATE UNIQUE INDEX backup_targets_name ON backup_targets(name) WHERE removed_at IS NULL;

-- The hidden part of a volume's Docker name: '' = "...-<name>", else "...-<name>.<part>".
ALTER TABLE service_volumes ADD COLUMN part TEXT NOT NULL DEFAULT ''
	CHECK (part = '' OR (kind = 'volume' AND length(part) = 8));

-- The backups rebuild: every column with its id; no engine or kind list; two new columns.
CREATE TABLE backups_new (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id     INTEGER REFERENCES services(id) ON DELETE SET NULL,  -- kept as history when the database is deleted
	service_ref    TEXT NOT NULL,
	engine         TEXT NOT NULL,
	kind           TEXT NOT NULL,                  -- scheduled | manual | pre_restore | pre_update | pre_upgrade
	state          TEXT NOT NULL CHECK (state IN ('running', 'verified', 'failed', 'deleted')),
	object_key     TEXT NOT NULL UNIQUE,
	dump_bytes     INTEGER,
	dump_sha256    TEXT,
	raw_bytes      INTEGER,
	stored_bytes   INTEGER,
	error          TEXT,
	job_id         INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	started_at     TEXT NOT NULL,
	finished_at    TEXT,
	missing_at     TEXT,
	target_id      INTEGER REFERENCES backup_targets(id),
	engine_version TEXT                            -- "17", "8.4"; NULL = unknown
) STRICT;
INSERT INTO backups_new (id, service_id, service_ref, engine, kind, state, object_key, dump_bytes, dump_sha256, raw_bytes, stored_bytes, error, job_id, started_at, finished_at, missing_at)
SELECT id, service_id, service_ref, engine, kind, state, object_key, dump_bytes, dump_sha256, raw_bytes, stored_bytes, error, job_id, started_at, finished_at, missing_at FROM backups;
-- The counter comes along, so that a new backup never gets an old one's id (as in 0015).
DELETE FROM sqlite_sequence WHERE name = 'backups_new';
INSERT INTO sqlite_sequence (name, seq) SELECT 'backups_new', seq FROM sqlite_sequence WHERE name = 'backups';
DROP TABLE backups;
ALTER TABLE backups_new RENAME TO backups;
CREATE INDEX backups_service ON backups(service_id, id);

-- The databases rebuild: every column; no engine list; two new columns.
CREATE TABLE databases_new (
	service_id        INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
	engine            TEXT NOT NULL,
	db_name           TEXT NOT NULL,               -- empty for redis
	db_user           TEXT NOT NULL,               -- empty for redis
	schedule_cron     TEXT,
	schedule_tz       TEXT NOT NULL DEFAULT 'UTC',
	keep              INTEGER NOT NULL DEFAULT 7 CHECK (keep BETWEEN 1 AND 90),
	created_at        TEXT NOT NULL,
	restore_test_days INTEGER NOT NULL DEFAULT 0 CHECK (restore_test_days BETWEEN 0 AND 90),
	engine_version    TEXT,                        -- of the live deploy; NULL = unknown
	target_id         INTEGER REFERENCES backup_targets(id)  -- NULL = the default target
) STRICT;
INSERT INTO databases_new (service_id, engine, db_name, db_user, schedule_cron, schedule_tz, keep, created_at, restore_test_days)
SELECT service_id, engine, db_name, db_user, schedule_cron, schedule_tz, keep, created_at, restore_test_days FROM databases;
DROP TABLE databases;
ALTER TABLE databases_new RENAME TO databases;

-- A try of an upgrade is a restore test with another version. NULL = the live version.
ALTER TABLE restore_tests ADD COLUMN engine_version TEXT;

CREATE TABLE volume_schedules (
	service_id    INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	volume        TEXT NOT NULL,                   -- the user's name; follows a switch by itself
	schedule_cron TEXT,                            -- NULL = by hand only
	schedule_tz   TEXT NOT NULL DEFAULT 'UTC',
	keep          INTEGER NOT NULL DEFAULT 7 CHECK (keep BETWEEN 1 AND 90),
	mode          TEXT NOT NULL,                   -- stop | live
	max_hold_min  INTEGER NOT NULL DEFAULT 30 CHECK (max_hold_min BETWEEN 1 AND 360),
	target_id     INTEGER REFERENCES backup_targets(id),  -- NULL = the default target
	paused_reason TEXT,                            -- set after a failure by any limit; saving clears it
	created_at    TEXT NOT NULL,
	PRIMARY KEY (service_id, volume)
) STRICT;

-- Copies of volumes. Not in backups: every query there means database dumps.
CREATE TABLE volume_backups (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id     INTEGER REFERENCES services(id) ON DELETE SET NULL,
	service_ref    TEXT NOT NULL,
	volume         TEXT NOT NULL,
	part           TEXT NOT NULL DEFAULT '',       -- which Docker volume was read
	engine         TEXT,                           -- the data volume of a database, else NULL
	engine_version TEXT,
	kind           TEXT NOT NULL,                  -- scheduled | manual
	mode           TEXT NOT NULL,                  -- stop | live
	state          TEXT NOT NULL CHECK (state IN ('running', 'verified', 'failed', 'deleted')),
	warning        TEXT,                           -- much smaller than the newest copy without one; no clean-up until a person accepts it (then NULL)
	target_id      INTEGER REFERENCES backup_targets(id),
	object_key     TEXT NOT NULL UNIQUE,
	dump_bytes     INTEGER,
	dump_sha256    TEXT,
	raw_bytes      INTEGER,
	stored_bytes   INTEGER,
	entries        INTEGER,
	skipped        INTEGER,                        -- devices and sockets left out
	tree_sha256    TEXT,                           -- names, owners, modes, times, links and contents, in any order
	changed        TEXT,                           -- files of a live copy that changed while they were read
	hold_ms        INTEGER,                        -- how long the app was down
	copy_ms        INTEGER,
	error          TEXT,
	job_id         INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	started_at     TEXT NOT NULL,
	finished_at    TEXT,
	missing_at     TEXT
) STRICT;
CREATE INDEX volume_backups_series ON volume_backups(service_id, volume, id);

-- Every Docker volume of a service that is not mounted now. The row is written before
-- Docker creates the volume, so that nothing is ever left without a record.
CREATE TABLE spare_volumes (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id       INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	volume           TEXT NOT NULL,
	part             TEXT NOT NULL,                -- '' = the first volume of that name
	state            TEXT NOT NULL CHECK (state IN ('filling', 'ready', 'kept', 'failed', 'found')),  -- found: Docker had it, no row did
	reason           TEXT NOT NULL,                -- restore | upgrade | undo | found
	target           TEXT NOT NULL,                -- its mount path in the container
	volume_backup_id INTEGER REFERENCES volume_backups(id) ON DELETE SET NULL,
	engine_version   TEXT,
	raw_bytes        INTEGER,
	error            TEXT,
	job_id           INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	created_at       TEXT NOT NULL,
	since            TEXT NOT NULL,                -- of the present state
	UNIQUE (service_id, volume, part)
) STRICT;
CREATE UNIQUE INDEX spare_volumes_one_restore ON spare_volumes(service_id, volume)
	WHERE state IN ('filling', 'ready') AND reason = 'restore';
-- ServerDock removes the volume of a failed row by itself. One that a person is to decide
-- about, or that holds the data from before a switch, must never become one.
CREATE TRIGGER spare_volumes_no_silent_removal BEFORE UPDATE OF state ON spare_volumes
WHEN OLD.state IN ('found', 'kept') AND NEW.state = 'failed'
BEGIN SELECT RAISE(ABORT, 'a kept or found volume cannot become a failed one'); END;

-- What each switch, upgrade and undo changed; an undo reads its way back here.
CREATE TABLE volume_switches (
	id                INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id        INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	volume            TEXT NOT NULL,
	reason            TEXT NOT NULL,               -- restore | upgrade | undo
	from_part         TEXT NOT NULL,
	to_part           TEXT NOT NULL,
	from_target       TEXT NOT NULL,
	to_target         TEXT NOT NULL,
	from_image        TEXT NOT NULL,
	to_image          TEXT NOT NULL,
	from_command_json TEXT CHECK (from_command_json IS NULL OR json_valid(from_command_json)),
	to_command_json   TEXT CHECK (to_command_json IS NULL OR json_valid(to_command_json)),
	from_version      TEXT,
	to_version        TEXT,
	deploy_id         INTEGER REFERENCES deploys(id) ON DELETE SET NULL,
	backup_id         INTEGER REFERENCES backups(id) ON DELETE SET NULL,  -- the pre_upgrade dump
	created_at        TEXT NOT NULL
) STRICT;
CREATE INDEX volume_switches_service ON volume_switches(service_id, id);

CREATE TABLE db_poolers (
	service_id  INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,       -- the pooler
	database_id INTEGER NOT NULL UNIQUE REFERENCES databases(service_id) ON DELETE CASCADE,
	mode        TEXT NOT NULL,                     -- transaction | session
	max_clients INTEGER NOT NULL CHECK (max_clients BETWEEN 10 AND 2000),
	pool_size   INTEGER NOT NULL CHECK (pool_size BETWEEN 1 AND 50),
	created_at  TEXT NOT NULL
) STRICT;
