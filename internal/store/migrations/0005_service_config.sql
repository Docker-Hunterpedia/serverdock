-- 0005: service configuration (docs/plans/0005, M3b step 1). Never edited once
-- merged: later changes are 0006 and up (the runner checks this file's checksum).
--
-- Env versions are immutable and encrypted (secretbox). The AAD is
-- "service_env_versions/<service_id>/v<version>", which is known before the
-- insert, so a version is sealed and inserted in one step and the table needs no
-- UPDATE. Registry secrets use the AAD "registries/<host>/secret"; a host row is
-- never edited (a new host is a new row), so the AAD stays valid for the row's life.
--
-- services.env_version_id is ON DELETE RESTRICT: the current version cannot be
-- deleted while the service points at it. A service delete cascades to its
-- versions in the same statement (the service row is gone first), which is allowed.

CREATE TABLE service_env_versions (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id  INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	version     INTEGER NOT NULL CHECK (version >= 1),
	ciphertext  BLOB NOT NULL,                    -- secretbox, AAD "service_env_versions/<service_id>/v<version>"
	names_json  TEXT NOT NULL,                    -- names and flags for display only; never authoritative
	actor_kind  TEXT NOT NULL,
	actor_id    TEXT NOT NULL,
	created_at  TEXT NOT NULL,
	UNIQUE(service_id, version)
) STRICT;
CREATE TRIGGER service_env_versions_immutable BEFORE UPDATE ON service_env_versions
BEGIN
	SELECT RAISE(ABORT, 'env versions are immutable');
END;

CREATE TABLE service_volumes (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id  INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	kind        TEXT NOT NULL CHECK (kind IN ('volume', 'bind')),
	name        TEXT,                             -- volume: short name ("data")
	host_path   TEXT,                             -- bind: validated absolute host path as entered
	target      TEXT NOT NULL,
	read_only   INTEGER NOT NULL DEFAULT 0 CHECK (read_only IN (0, 1)),
	detached_at TEXT,                             -- removed from the list; the Docker volume is kept
	created_at  TEXT NOT NULL,
	CHECK ((kind = 'volume' AND name IS NOT NULL AND host_path IS NULL)
	    OR (kind = 'bind' AND name IS NULL AND host_path IS NOT NULL))
) STRICT;
CREATE UNIQUE INDEX service_volumes_target ON service_volumes(service_id, target) WHERE detached_at IS NULL;
CREATE UNIQUE INDEX service_volumes_name ON service_volumes(service_id, name) WHERE name IS NOT NULL;

CREATE TABLE registries (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	host          TEXT NOT NULL UNIQUE,           -- normalised; never edited (a new host is a new row)
	username      TEXT,
	secret        BLOB,                           -- secretbox, AAD "registries/<host>/secret"
	allow_private INTEGER NOT NULL DEFAULT 0 CHECK (allow_private IN (0, 1)),
	created_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL,
	CHECK ((username IS NULL) = (secret IS NULL))
) STRICT;

ALTER TABLE services ADD COLUMN env_version_id INTEGER REFERENCES service_env_versions(id) ON DELETE RESTRICT;
-- A service's current version must be one of its own: a pointer to another
-- service's version would run with that service's variables.
CREATE TRIGGER services_env_version_own_insert BEFORE INSERT ON services
WHEN NEW.env_version_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM service_env_versions WHERE id = NEW.env_version_id AND service_id = NEW.id)
BEGIN
	SELECT RAISE(ABORT, 'env_version_id must be a version of the same service');
END;
CREATE TRIGGER services_env_version_own_update BEFORE UPDATE OF env_version_id ON services
WHEN NEW.env_version_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM service_env_versions WHERE id = NEW.env_version_id AND service_id = NEW.id)
BEGIN
	SELECT RAISE(ABORT, 'env_version_id must be a version of the same service');
END;
-- Set by `admin reset --forget-app-secrets`: the service's variables were deleted
-- with the lost master key. A column of its own, not a needs_attention code: that
-- slot holds safety flags (versions_kept, previous_version_down) and a hint every
-- enqueue clears (delete_confirm_again), none of which may be overwritten or may
-- hide this. Cleared when a new env version is saved (step 5/7 code).
ALTER TABLE services ADD COLUMN env_lost INTEGER NOT NULL DEFAULT 0 CHECK (env_lost IN (0, 1));
ALTER TABLE services ADD COLUMN memory_mb INTEGER CHECK (memory_mb IS NULL OR memory_mb >= 32);
ALTER TABLE services ADD COLUMN cpus_milli INTEGER CHECK (cpus_milli IS NULL OR (cpus_milli >= 50 AND cpus_milli % 50 = 0));
ALTER TABLE services ADD COLUMN no_new_privileges INTEGER NOT NULL DEFAULT 0 CHECK (no_new_privileges IN (0, 1));
ALTER TABLE services ADD COLUMN last_oom_at TEXT;
-- The deploy whose container was killed (the event's serverdock.deploy label), so the
-- entry names THAT deploy's memory limit and says whether it is the live version.
-- NULL when the event carried none. SET NULL: a pruned deploy leaves the entry without a limit.
ALTER TABLE services ADD COLUMN last_oom_deploy_id INTEGER REFERENCES deploys(id) ON DELETE SET NULL;

-- A plain column (SQLite cannot ADD COLUMN ... UNIQUE); the partial index makes it
-- unique where it is set.
ALTER TABLE projects ADD COLUMN subnet TEXT;
CREATE UNIQUE INDEX projects_subnet ON projects(subnet) WHERE subnet IS NOT NULL;

-- What a finished service delete did to each named volume: a JSON array of short
-- sentences ("volume sd-...-data kept: in use by another container"), at most 4 KiB, volume
-- names and outcome words only, never a secret. Set by the delete job when it ends;
-- services.delete_result reads it (the service's own rows are gone by then).
ALTER TABLE jobs ADD COLUMN result TEXT CHECK (result IS NULL OR length(result) <= 4096);
