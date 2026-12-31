-- 0041: moving in (docs/plans/0056 D9). Never edited once merged.

-- One open move for each old panel. report_json holds plain fields only: no variable's
-- value, password or hash; login and database user names are among them. sealed holds
-- commands and password hashes, under the master key.
CREATE TABLE movein (
	id          INTEGER PRIMARY KEY,
	kind        TEXT    NOT NULL CHECK (kind IN ('dokploy', 'coolify', 'docker')),
	server_name TEXT,                         -- NULL: this server
	old_version TEXT,
	state       TEXT    NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'done', 'cancelled')),
	report_json TEXT    NOT NULL,
	sealed      BLOB,
	records_at  TEXT,
	cleanup     TEXT    NOT NULL DEFAULT 'unknown' CHECK (cleanup IN ('off', 'on', 'unknown', 'ticked')),
	created_by  TEXT    NOT NULL,
	created_at  TEXT    NOT NULL,
	ended_at    TEXT
) STRICT;
CREATE UNIQUE INDEX movein_open ON movein(coalesce(server_name, '')) WHERE state = 'open';

-- The apps that move together.
CREATE TABLE movein_groups (
	id             INTEGER PRIMARY KEY,
	movein_id      INTEGER NOT NULL REFERENCES movein(id) ON DELETE CASCADE,
	name           TEXT    NOT NULL,
	position       INTEGER NOT NULL,
	state          TEXT    NOT NULL DEFAULT 'found' CHECK (state IN ('found', 'chosen', 'creating', 'copying', 'returning', 'starting', 'tested', 'failed')),
	reason         TEXT,
	job_id         INTEGER,
	choices_json   TEXT,
	sealed_choices BLOB,
	tested_at      TEXT,
	updated_at     TEXT    NOT NULL,
	UNIQUE (movein_id, name)
) STRICT;

-- One old app. policy_touched and stop_touched are written before Docker is touched, so
-- that ServerDock starts only what it stopped itself.
CREATE TABLE movein_items (
	id             INTEGER PRIMARY KEY,
	group_id       INTEGER NOT NULL REFERENCES movein_groups(id) ON DELETE CASCADE,
	old_kind       TEXT    NOT NULL CHECK (old_kind IN ('service', 'container')),
	old_id         TEXT    NOT NULL,
	old_created    TEXT    NOT NULL,
	old_name       TEXT    NOT NULL,
	old_copies     INTEGER,
	old_restart    TEXT,
	old_image_id   TEXT,
	env_digest     BLOB,
	policy_touched INTEGER NOT NULL DEFAULT 0 CHECK (policy_touched IN (0, 1)),
	stop_touched   INTEGER NOT NULL DEFAULT 0 CHECK (stop_touched IN (0, 1)),
	service_id     INTEGER REFERENCES services(id) ON DELETE SET NULL,
	data_way       TEXT    NOT NULL DEFAULT 'none' CHECK (data_way IN ('none', 'dump', 'volume'))
) STRICT;
CREATE INDEX movein_items_group ON movein_items(group_id);
CREATE INDEX movein_items_service ON movein_items(service_id);

CREATE TABLE movein_mounts (
	item_id INTEGER NOT NULL REFERENCES movein_items(id) ON DELETE CASCADE,
	target  TEXT    NOT NULL,
	kind    TEXT    NOT NULL,
	source  TEXT    NOT NULL,
	volume  TEXT,
	bytes   INTEGER,
	PRIMARY KEY (item_id, target)
) STRICT;
