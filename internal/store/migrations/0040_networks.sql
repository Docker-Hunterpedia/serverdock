-- 0040: networks of one's own and shared networks (docs/plans/0053, ADR 0056).
-- Never edited once merged.

-- A network of one project (project_id), or one shared by projects of a server (NULL).
-- The id is never used again: it names the Docker network serverdock-<id8>-n<id>.
CREATE TABLE networks (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	server_name TEXT COLLATE NOCASE REFERENCES servers(name) ON DELETE CASCADE,  -- NULL: this server
	project_id  INTEGER REFERENCES projects(id) ON DELETE CASCADE,               -- NULL: shared
	name        TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 30),
	subnet      TEXT,                                                            -- its /25, NULL until chosen
	made        INTEGER NOT NULL DEFAULT 0 CHECK (made IN (0, 1)),               -- Docker has had it
	created_at  TEXT NOT NULL
) STRICT;
CREATE UNIQUE INDEX networks_name ON networks(ifnull(server_name, '') COLLATE NOCASE, ifnull(project_id, 0), name);
CREATE UNIQUE INDEX networks_subnet ON networks(ifnull(server_name, '') COLLATE NOCASE, subnet) WHERE subnet IS NOT NULL;
CREATE INDEX networks_project ON networks(project_id);

CREATE TABLE network_members (
	network_id INTEGER NOT NULL REFERENCES networks(id) ON DELETE CASCADE,
	service_id INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	PRIMARY KEY (network_id, service_id)
) STRICT;
CREATE INDEX network_members_service ON network_members(service_id);

-- network_rev is raised by every change of what a service should be on; network_applied_rev
-- is the revision its containers were last brought to. Different: the change is pending.
ALTER TABLE services ADD COLUMN no_internet INTEGER NOT NULL DEFAULT 0 CHECK (no_internet IN (0, 1));
ALTER TABLE services ADD COLUMN network_rev INTEGER NOT NULL DEFAULT 0;
ALTER TABLE services ADD COLUMN network_applied_rev INTEGER NOT NULL DEFAULT 0;

-- A member is a service of the network's project, or, of a shared network, of its server.
CREATE TRIGGER network_members_own BEFORE INSERT ON network_members
BEGIN
	SELECT RAISE(ABORT, 'the service does not belong to this network''s project or server')
	WHERE NOT EXISTS (SELECT 1 FROM networks n, services s, projects p
		WHERE n.id = NEW.network_id AND s.id = NEW.service_id AND p.id = s.project_id
		AND (n.project_id = s.project_id OR (n.project_id IS NULL AND ifnull(n.server_name, '') = ifnull(p.server_name, '') COLLATE NOCASE)));
END;
CREATE TRIGGER network_members_added AFTER INSERT ON network_members
BEGIN
	UPDATE services SET network_rev = network_rev + 1 WHERE id = NEW.service_id;
END;
-- Also fired when a network is deleted: its members' containers must leave it.
CREATE TRIGGER network_members_removed AFTER DELETE ON network_members
BEGIN
	UPDATE services SET network_rev = network_rev + 1 WHERE id = OLD.service_id;
END;
CREATE TRIGGER services_internet_rev AFTER UPDATE OF no_internet ON services
WHEN NEW.no_internet <> OLD.no_internet
BEGIN
	UPDATE services SET network_rev = network_rev + 1 WHERE id = NEW.id;
END;

-- "No internet" and a way in from outside exclude each other, checked at the write so that
-- every way of writing meets it (plan 0053 D4).
CREATE TRIGGER services_no_internet_set BEFORE UPDATE OF no_internet ON services
WHEN NEW.no_internet = 1
BEGIN
	SELECT RAISE(ABORT, 'a service with a domain, a public port or database access from outside cannot be without internet')
	WHERE NEW.public_port IS NOT NULL OR NEW.database_open = 1
		OR EXISTS (SELECT 1 FROM domains WHERE service_id = NEW.id)
		OR EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.id);
END;
CREATE TRIGGER services_no_internet_open BEFORE UPDATE OF public_port, database_open ON services
WHEN NEW.no_internet = 1 AND (NEW.public_port IS NOT NULL OR NEW.database_open = 1)
BEGIN
	SELECT RAISE(ABORT, 'the service has no internet, so it cannot be opened to outside: allow internet first');
END;
CREATE TRIGGER services_no_internet_insert BEFORE INSERT ON services
WHEN NEW.no_internet = 1 AND (NEW.public_port IS NOT NULL OR NEW.database_open = 1)
BEGIN
	SELECT RAISE(ABORT, 'the service has no internet, so it cannot be opened to outside: allow internet first');
END;
CREATE TRIGGER domains_no_internet_insert BEFORE INSERT ON domains
WHEN NEW.service_id IS NOT NULL
BEGIN
	SELECT RAISE(ABORT, 'the service has no internet, so it cannot be opened to outside: allow internet first')
	WHERE EXISTS (SELECT 1 FROM services WHERE id = NEW.service_id AND no_internet = 1);
END;
CREATE TRIGGER domains_no_internet_update BEFORE UPDATE OF service_id ON domains
WHEN NEW.service_id IS NOT NULL
BEGIN
	SELECT RAISE(ABORT, 'the service has no internet, so it cannot be opened to outside: allow internet first')
	WHERE EXISTS (SELECT 1 FROM services WHERE id = NEW.service_id AND no_internet = 1);
END;
CREATE TRIGGER port_forwards_no_internet_insert BEFORE INSERT ON port_forwards
BEGIN
	SELECT RAISE(ABORT, 'the service has no internet, so it cannot be opened to outside: allow internet first')
	WHERE EXISTS (SELECT 1 FROM services WHERE id = NEW.service_id AND no_internet = 1);
END;
CREATE TRIGGER port_forwards_no_internet_update BEFORE UPDATE OF service_id ON port_forwards
BEGIN
	SELECT RAISE(ABORT, 'the service has no internet, so it cannot be opened to outside: allow internet first')
	WHERE EXISTS (SELECT 1 FROM services WHERE id = NEW.service_id AND no_internet = 1);
END;
