-- 0027: processes and replicas, the release step, static sites and public ports
-- (docs/plans/0043). Never edited once merged: later changes get the next number.
--
-- Nothing is rebuilt. A later rebuild of services, domains or databases must make the
-- triggers on them again.

-- The main process is the service itself. Extra processes are a JSON list, checked in Go.
ALTER TABLE services ADD COLUMN replicas INTEGER NOT NULL DEFAULT 1 CHECK (replicas BETWEEN 1 AND 10);
ALTER TABLE services ADD COLUMN processes_json TEXT CHECK (processes_json IS NULL OR (json_valid(processes_json) AND length(processes_json) <= 32768));

-- A static site: {"dir": "/site", "spa": true}. NULL: an app with containers.
ALTER TABLE services ADD COLUMN static_json TEXT CHECK (static_json IS NULL OR (json_valid(static_json) AND length(static_json) <= 1024));
-- 1: a folder of ready files, built with ServerDock's own Dockerfile.
ALTER TABLE git_sources ADD COLUMN static_folder INTEGER NOT NULL DEFAULT 0 CHECK (static_folder IN (0, 1));

-- 1: the release step (before_deploy) was started. Written before its container starts, so a
-- crash never looks like "nothing ran".
ALTER TABLE deploys ADD COLUMN release_ran INTEGER NOT NULL DEFAULT 0 CHECK (release_ran IN (0, 1));
UPDATE deploys SET release_ran = 1 WHERE id IN (
	SELECT deploy_id FROM deploy_stages WHERE stage = 'before_deploy' AND state IN ('ok', 'failed', 'running'));

-- Every container of a deploy. k = 1 is the main process's first and has the address that
-- deploys.ip holds too. live = 1 only while the deploy is queued or running: then the address
-- is reserved. The live version's addresses are held through services.active_deploy_id, as before.
CREATE TABLE deploy_instances (
	deploy_id   INTEGER NOT NULL REFERENCES deploys(id) ON DELETE CASCADE,
	k           INTEGER NOT NULL CHECK (k BETWEEN 1 AND 20),
	process     TEXT NOT NULL DEFAULT '',               -- '' is the main process
	replica     INTEGER NOT NULL CHECK (replica BETWEEN 1 AND 10),
	server_name TEXT COLLATE NOCASE,                    -- as in deploys: NULL is the panel's server
	ip          TEXT NOT NULL,
	live        INTEGER NOT NULL DEFAULT 1 CHECK (live IN (0, 1)),
	PRIMARY KEY (deploy_id, k),
	UNIQUE (deploy_id, process, replica)
) STRICT, WITHOUT ROWID;
INSERT INTO deploy_instances (deploy_id, k, process, replica, server_name, ip, live)
SELECT id, 1, '', 1, server_name, ip, status IN ('queued', 'running') FROM deploys WHERE ip IS NOT NULL;
CREATE UNIQUE INDEX deploy_instances_ip_live ON deploy_instances(ifnull(server_name, '') COLLATE NOCASE, ip) WHERE live = 1;
CREATE TRIGGER deploy_instances_release AFTER UPDATE OF status ON deploys
WHEN NEW.status NOT IN ('queued', 'running')
BEGIN
	UPDATE deploy_instances SET live = 0 WHERE deploy_id = NEW.id AND live = 1;
END;

-- Public TCP and UDP ports, and access to a database from outside.
CREATE TABLE port_forwards (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id     INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	proto          TEXT NOT NULL CHECK (proto IN ('tcp', 'udp')),
	public_port    INTEGER NOT NULL CHECK (public_port BETWEEN 1024 AND 65535),
	container_port INTEGER NOT NULL CHECK (container_port BETWEEN 1 AND 65535),
	mode           TEXT NOT NULL CHECK (mode IN ('plain', 'postgres', 'mysql', 'tls')),  -- plain: an app; the others: a database
	allow_json     TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(allow_json) AND json_type(allow_json) = 'array'),
	public         INTEGER NOT NULL DEFAULT 0 CHECK (public IN (0, 1)),   -- 1: everyone, said on purpose
	names_json     TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(names_json) AND json_type(names_json) = 'array'),
	held           INTEGER NOT NULL DEFAULT 0 CHECK (held IN (0, 1)),     -- 1: closed since a state restore, until an admin confirms
	created_at     INTEGER NOT NULL,                    -- unix seconds, UTC
	updated_at     INTEGER NOT NULL,
	UNIQUE (proto, public_port),
	CHECK (proto = 'tcp' OR mode = 'plain'),
	CHECK (mode = 'plain' OR public = 0),
	CHECK ((json_array_length(allow_json) = 0) = (public = 1))
) STRICT;
CREATE INDEX port_forwards_service ON port_forwards(service_id);

-- One TCP port has one owner; a database is never open without TLS; a forward never goes
-- around the web entry of a service. The same rules are refused earlier, in words, in Go.
CREATE TRIGGER port_forwards_check_insert BEFORE INSERT ON port_forwards
BEGIN
	SELECT RAISE(ABORT, 'the port is the public port of a service')
	WHERE NEW.proto = 'tcp' AND EXISTS (SELECT 1 FROM services WHERE public_port = NEW.public_port);
	SELECT RAISE(ABORT, 'a database needs database access, and only a database can have it')
	WHERE (NEW.mode = 'plain') = EXISTS (SELECT 1 FROM databases WHERE service_id = NEW.service_id);
	SELECT RAISE(ABORT, 'a connection pooler cannot be opened')
	WHERE EXISTS (SELECT 1 FROM db_poolers WHERE service_id = NEW.service_id);
	SELECT RAISE(ABORT, 'the port is the web port of the service')
	WHERE NEW.proto = 'tcp' AND NEW.mode = 'plain' AND EXISTS (
		SELECT 1 FROM services s WHERE s.id = NEW.service_id AND s.container_port = NEW.container_port
		AND (s.public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains d WHERE d.service_id = s.id)));
END;
CREATE TRIGGER port_forwards_check_update BEFORE UPDATE OF service_id, proto, public_port, container_port, mode ON port_forwards
BEGIN
	SELECT RAISE(ABORT, 'the port is the public port of a service')
	WHERE NEW.proto = 'tcp' AND EXISTS (SELECT 1 FROM services WHERE public_port = NEW.public_port);
	SELECT RAISE(ABORT, 'a database needs database access, and only a database can have it')
	WHERE (NEW.mode = 'plain') = EXISTS (SELECT 1 FROM databases WHERE service_id = NEW.service_id);
	SELECT RAISE(ABORT, 'a connection pooler cannot be opened')
	WHERE EXISTS (SELECT 1 FROM db_poolers WHERE service_id = NEW.service_id);
	SELECT RAISE(ABORT, 'the port is the web port of the service')
	WHERE NEW.proto = 'tcp' AND NEW.mode = 'plain' AND EXISTS (
		SELECT 1 FROM services s WHERE s.id = NEW.service_id AND s.container_port = NEW.container_port
		AND (s.public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains d WHERE d.service_id = s.id)));
END;
CREATE TRIGGER services_ports_insert BEFORE INSERT ON services
WHEN NEW.public_port IS NOT NULL
BEGIN
	SELECT RAISE(ABORT, 'the port is used by a port forward')
	WHERE EXISTS (SELECT 1 FROM port_forwards WHERE proto = 'tcp' AND public_port = NEW.public_port);
END;
CREATE TRIGGER services_ports_update BEFORE UPDATE OF public_port, container_port ON services
BEGIN
	SELECT RAISE(ABORT, 'the port is used by a port forward')
	WHERE NEW.public_port IS NOT NULL
		AND EXISTS (SELECT 1 FROM port_forwards WHERE proto = 'tcp' AND public_port = NEW.public_port);
	SELECT RAISE(ABORT, 'the web port of the service has a port forward')
	WHERE (NEW.public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains WHERE service_id = NEW.id))
		AND EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.id AND proto = 'tcp' AND mode = 'plain' AND container_port = NEW.container_port);
END;
CREATE TRIGGER domains_ports_insert BEFORE INSERT ON domains
WHEN NEW.service_id IS NOT NULL
BEGIN
	SELECT RAISE(ABORT, 'the web port of the service has a port forward')
	WHERE EXISTS (SELECT 1 FROM port_forwards f JOIN services s ON s.id = f.service_id
		WHERE f.service_id = NEW.service_id AND f.proto = 'tcp' AND f.mode = 'plain' AND f.container_port = s.container_port);
END;
CREATE TRIGGER domains_ports_update BEFORE UPDATE OF service_id ON domains
WHEN NEW.service_id IS NOT NULL
BEGIN
	SELECT RAISE(ABORT, 'the web port of the service has a port forward')
	WHERE EXISTS (SELECT 1 FROM port_forwards f JOIN services s ON s.id = f.service_id
		WHERE f.service_id = NEW.service_id AND f.proto = 'tcp' AND f.mode = 'plain' AND f.container_port = s.container_port);
END;
-- A service that becomes a database (plan 0044, databases.register) must have no forward.
CREATE TRIGGER databases_ports_insert BEFORE INSERT ON databases
WHEN EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.service_id)
BEGIN
	SELECT RAISE(ABORT, 'close the public ports of the service first');
END;
CREATE TRIGGER databases_ports_update BEFORE UPDATE OF service_id ON databases
WHEN EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.service_id)
BEGIN
	SELECT RAISE(ABORT, 'close the public ports of the service first');
END;
-- The same for a connection pooler: it is never reached from outside.
CREATE TRIGGER db_poolers_ports_insert BEFORE INSERT ON db_poolers
WHEN EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.service_id)
BEGIN
	SELECT RAISE(ABORT, 'close the public ports of the service first');
END;
CREATE TRIGGER db_poolers_ports_update BEFORE UPDATE OF service_id ON db_poolers
WHEN EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.service_id)
BEGIN
	SELECT RAISE(ABORT, 'close the public ports of the service first');
END;
