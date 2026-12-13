-- 0019: apps on remote servers (docs/plans/0031, ADR 0030). Never edited once merged: later
-- changes are 0020 and up (the runner checks this file's checksum).
--
-- A project runs on one server: set when the project is created, never changed. NULL means
-- this server (the name "local" can never be a servers row, and SQLite allows ADD COLUMN ...
-- REFERENCES only with a NULL default), so every existing row stays local with no rewrite.
-- Services have no server column: every reader reaches the server through
-- services.project_id -> projects.server_name.
ALTER TABLE projects ADD COLUMN server_name TEXT COLLATE NOCASE REFERENCES servers(name) ON DELETE RESTRICT;

CREATE TRIGGER projects_server_fixed BEFORE UPDATE OF server_name ON projects
WHEN ifnull(OLD.server_name, '') <> ifnull(NEW.server_name, '') COLLATE NOCASE
BEGIN SELECT RAISE(ABORT, 'a project cannot change server'); END;

-- A service stays in its project: it reaches its server only through the project, so moving it
-- would move the service to another server's containers without a deploy.
CREATE TRIGGER services_project_fixed BEFORE UPDATE OF project_id ON services
WHEN OLD.project_id <> NEW.project_id
BEGIN SELECT RAISE(ABORT, 'a service cannot change project'); END;

-- Project subnets are unique per server. An expression has no column collation in SQLite, so
-- ifnull(...) would compare BINARY: NOCASE is said again here. Writers also store the registry's
-- canonical spelling of the name.
DROP INDEX projects_subnet;
CREATE UNIQUE INDEX projects_subnet ON projects(ifnull(server_name, '') COLLATE NOCASE, subnet) WHERE subnet IS NOT NULL;
CREATE INDEX projects_server ON projects(server_name) WHERE server_name IS NOT NULL;

-- History: the server a deploy ran on, copied from its project in the enqueue transaction. No
-- foreign key: a deploy outlives a forgotten server. Addresses are unique per server.
ALTER TABLE deploys ADD COLUMN server_name TEXT COLLATE NOCASE;
DROP INDEX deploys_ip_live;
CREATE UNIQUE INDEX deploys_ip_live ON deploys(ifnull(server_name, '') COLLATE NOCASE, ip)
	WHERE ip IS NOT NULL AND status IN ('queued', 'running');

-- Registry credentials go only to the servers listed here; this server always may.
CREATE TABLE registry_servers (
	registry_id INTEGER NOT NULL REFERENCES registries(id) ON DELETE CASCADE,
	server_name TEXT NOT NULL COLLATE NOCASE REFERENCES servers(name) ON DELETE CASCADE,
	PRIMARY KEY (registry_id, server_name)
) STRICT;

-- What the hub keeps about an enrolled server: the instance id the agent reported, the app
-- subnet it picked, its last server_info and when it was last seen.
ALTER TABLE servers ADD COLUMN instance_id  TEXT;
ALTER TABLE servers ADD COLUMN app_subnet   TEXT;
ALTER TABLE servers ADD COLUMN info_json    TEXT;
ALTER TABLE servers ADD COLUMN last_seen_at TEXT;
