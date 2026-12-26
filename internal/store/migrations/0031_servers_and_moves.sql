-- 0031: moving apps between servers, certificates whose key is made on the server that uses
-- them, and an internal CA (docs/plans/0046). Never edited once merged: later changes get the
-- next number.

-- One move or copy of an app to another server. These rows alone decide which of the apps may
-- run (internal/deploy/moves.go, mayRun). Server names have no foreign key: like deploys, the
-- row is history and outlives a forgotten server. NULL is the panel's server. instance and
-- cert_serial pin the machine the admin confirmed; only a renewal, or a new confirmation of the
-- same instance for Go back, changes the serial.
CREATE TABLE app_moves (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	mode             TEXT NOT NULL CHECK (mode IN ('move', 'copy')),
	from_service_id  INTEGER REFERENCES services(id) ON DELETE SET NULL,
	from_ref         TEXT NOT NULL,                 -- <project>/<service> at the start
	from_server      TEXT COLLATE NOCASE,
	from_instance    TEXT,
	from_cert_serial TEXT,
	from_deploy_id   INTEGER REFERENCES deploys(id) ON DELETE SET NULL,  -- the version Go back deploys
	to_service_id    INTEGER REFERENCES services(id) ON DELETE SET NULL,
	to_ref           TEXT NOT NULL,
	to_server        TEXT COLLATE NOCASE,
	to_instance      TEXT,
	to_cert_serial   TEXT,
	state            TEXT NOT NULL CHECK (state IN ('preparing', 'running', 'switched', 'returning', 'returned', 'done', 'failed')),
	step             TEXT NOT NULL DEFAULT '',      -- for the page only; nothing depends on it
	choices_json     TEXT NOT NULL CHECK (json_valid(choices_json)),  -- names, domains, jobs, limits; never a value
	swap_names       INTEGER NOT NULL DEFAULT 0 CHECK (swap_names IN (0, 1)),  -- wanted: the new project takes the old one's name
	swapped          INTEGER NOT NULL DEFAULT 0 CHECK (swapped IN (0, 1)),     -- this pair of projects is swapped now: set on all its switched rows together
	max_hold_min     INTEGER NOT NULL DEFAULT 30 CHECK (max_hold_min BETWEEN 1 AND 360),
	deploy_id        INTEGER REFERENCES deploys(id) ON DELETE SET NULL,
	job_id           INTEGER REFERENCES jobs(id) ON DELETE SET NULL,  -- the build first, if there is one, then the move
	raw_bytes        INTEGER,                       -- all volumes together
	copy_ms          INTEGER,
	stopped_at       TEXT,                          -- written BEFORE the old app is stopped
	up_at            TEXT,                          -- the new app passed its health check
	reason_code      TEXT,
	reason           TEXT CHECK (reason IS NULL OR length(reason) <= 512),
	actor_kind       TEXT NOT NULL,
	actor_id         TEXT NOT NULL,
	created_at       TEXT NOT NULL,
	finished_at      TEXT,
	CHECK (ifnull(from_server, '') <> ifnull(to_server, '') COLLATE NOCASE),
	CHECK ((from_server IS NULL) = (from_instance IS NULL) AND (from_server IS NULL) = (from_cert_serial IS NULL)),
	CHECK ((to_server IS NULL) = (to_instance IS NULL) AND (to_server IS NULL) = (to_cert_serial IS NULL)),
	CHECK (mode = 'move' OR (state IN ('preparing', 'running', 'done', 'failed') AND swap_names = 0))
) STRICT;
-- "Open" is preparing, running and returning. switched is not: the new app is then an ordinary app.
CREATE UNIQUE INDEX app_moves_open ON app_moves(from_service_id)
	WHERE from_service_id IS NOT NULL AND state IN ('preparing', 'running', 'returning');
CREATE INDEX app_moves_from ON app_moves(from_service_id) WHERE from_service_id IS NOT NULL;
CREATE UNIQUE INDEX app_moves_to ON app_moves(to_service_id) WHERE to_service_id IS NOT NULL;

-- Deleting either app, by whatever path, ends the way back.
CREATE TRIGGER app_moves_app_deleted BEFORE DELETE ON services
WHEN EXISTS (SELECT 1 FROM app_moves WHERE state IN ('switched', 'returned') AND (from_service_id = OLD.id OR to_service_id = OLD.id))
BEGIN
	UPDATE app_moves SET state = 'done', finished_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
	WHERE state IN ('switched', 'returned') AND (from_service_id = OLD.id OR to_service_id = OLD.id);
END;

-- 1 after a state restore, until the app's live container was seen running or a person confirmed.
-- Meanwhile its scheduled jobs, deploy hooks and automatic updates wait.
ALTER TABLE services ADD COLUMN restore_hold INTEGER NOT NULL DEFAULT 0 CHECK (restore_hold IN (0, 1));

-- A push that started nothing because a restore held the app or a move refused it: when, and
-- the commit it named, if it named one, and which of the two it was. Cleared when a deploy
-- other than a redeploy or a rollback goes live.
ALTER TABLE services ADD COLUMN refused_push_at TEXT;
ALTER TABLE services ADD COLUMN refused_push_commit TEXT CHECK (refused_push_commit IS NULL OR length(refused_push_commit) <= 64);
ALTER TABLE services ADD COLUMN refused_push_reason TEXT CHECK (refused_push_reason IN ('held', 'moved'));

-- The internal CA. The root's key is never stored: it signs one issuer and is thrown away.
-- issuer_key: secretbox AppColumns, AAD "internal_ca/<id>/issuer_key". A new row is written as
-- 'retired' and becomes 'active' in the same transaction, because the AAD needs the id.
CREATE TABLE internal_ca (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	name        TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
	zones_json  TEXT NOT NULL CHECK (json_valid(zones_json) AND json_type(zones_json) = 'array'),
	root_pem    TEXT NOT NULL,
	issuer_pem  TEXT NOT NULL,
	issuer_key  BLOB,
	state       TEXT NOT NULL CHECK (state IN ('active', 'retired', 'lost')),
	not_after   TEXT NOT NULL,                     -- of the root and of the issuer
	created_at  TEXT NOT NULL,
	CHECK ((state = 'active') = (issuer_key IS NOT NULL))
) STRICT;
CREATE UNIQUE INDEX internal_ca_one_active ON internal_ca(state) WHERE state = 'active';

-- A certificate whose private key was made on, and never leaves, the server that uses it.
-- Public data only. During a move a domain has one row for each of the two servers.
CREATE TABLE site_certificates (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	domain_id    INTEGER NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
	server_name  TEXT COLLATE NOCASE REFERENCES servers(name) ON DELETE CASCADE,  -- NULL: the panel's server
	source       TEXT NOT NULL CHECK (source IN ('own', 'internal')),  -- signed by the admin's CA, or by internal_ca
	ca_id        INTEGER REFERENCES internal_ca(id) ON DELETE RESTRICT,
	state        TEXT NOT NULL CHECK (state IN ('requested', 'installed', 'failed')),
	chain_pem    TEXT,                             -- the installed one; kept while a new one is requested
	sha256       TEXT,
	not_after    TEXT,
	reason       TEXT CHECK (reason IS NULL OR length(reason) <= 300),
	requested_at TEXT NOT NULL,
	installed_at TEXT,
	CHECK ((source = 'internal') = (ca_id IS NOT NULL)),
	CHECK (state <> 'installed' OR (chain_pem IS NOT NULL AND sha256 IS NOT NULL AND not_after IS NOT NULL))
) STRICT;
CREATE UNIQUE INDEX site_certificates_one ON site_certificates(domain_id, ifnull(server_name, '') COLLATE NOCASE);
CREATE INDEX site_certificates_ca ON site_certificates(ca_id) WHERE ca_id IS NOT NULL;
