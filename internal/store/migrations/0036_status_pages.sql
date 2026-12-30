-- 0036: status pages (plan 0063, S6 and S7), and the domain kind 'status'.
--
-- The kinds of a domain are in a CHECK, so the domains table is built again: the triggers on
-- other tables that name it go first (the rename would fail on them), then the table is made,
-- filled and renamed, and its indexes and triggers are made again as they were. The runner
-- runs this with foreign keys off, in one transaction, and checks them afterwards.

CREATE TABLE status_pages (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	title      TEXT NOT NULL,
	intro      TEXT NOT NULL DEFAULT '',
	zone       TEXT NOT NULL DEFAULT 'UTC',
	published  INTEGER NOT NULL DEFAULT 0 CHECK (published IN (0, 1)),
	indexable  INTEGER NOT NULL DEFAULT 0 CHECK (indexable IN (0, 1)),
	created_at INTEGER NOT NULL
) STRICT;

CREATE TABLE status_page_checks (
	page_id      INTEGER NOT NULL REFERENCES status_pages(id) ON DELETE CASCADE,
	check_id     INTEGER NOT NULL REFERENCES uptime_checks(id) ON DELETE CASCADE,
	position     INTEGER NOT NULL,
	group_name   TEXT NOT NULL DEFAULT '',
	visitor_name TEXT NOT NULL,
	show_address INTEGER NOT NULL DEFAULT 0 CHECK (show_address IN (0, 1)),
	PRIMARY KEY (page_id, check_id)
) STRICT;
CREATE INDEX status_page_checks_check ON status_page_checks(check_id);

CREATE TABLE status_incidents (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	page_id    INTEGER NOT NULL REFERENCES status_pages(id) ON DELETE CASCADE,
	title      TEXT NOT NULL,
	created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX status_incidents_page ON status_incidents(page_id);

CREATE TABLE status_incident_updates (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	incident_id INTEGER NOT NULL REFERENCES status_incidents(id) ON DELETE CASCADE,
	stage       TEXT NOT NULL CHECK (stage IN ('investigating', 'identified', 'monitoring', 'resolved')),
	body        TEXT NOT NULL,
	at          INTEGER NOT NULL
) STRICT;
CREATE INDEX status_incident_updates_incident ON status_incident_updates(incident_id);

CREATE TABLE status_incident_checks (
	incident_id INTEGER NOT NULL REFERENCES status_incidents(id) ON DELETE CASCADE,
	check_id    INTEGER NOT NULL REFERENCES uptime_checks(id) ON DELETE CASCADE,
	PRIMARY KEY (incident_id, check_id)
) STRICT;

CREATE TABLE status_maintenance (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	page_id    INTEGER NOT NULL REFERENCES status_pages(id) ON DELETE CASCADE,
	title      TEXT NOT NULL,
	start_at   INTEGER NOT NULL,
	end_at     INTEGER NOT NULL CHECK (end_at > start_at),
	created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX status_maintenance_page ON status_maintenance(page_id);

CREATE TABLE status_maintenance_checks (
	maintenance_id INTEGER NOT NULL REFERENCES status_maintenance(id) ON DELETE CASCADE,
	check_id       INTEGER NOT NULL REFERENCES uptime_checks(id) ON DELETE CASCADE,
	PRIMARY KEY (maintenance_id, check_id)
) STRICT;

-- 1. The triggers on other tables that name domains.
DROP TRIGGER domain_certificates_upload_only;
DROP TRIGGER port_forwards_check_insert;
DROP TRIGGER port_forwards_check_update;
DROP TRIGGER services_ports_update;

-- 2. The new table, every row, the old one gone, the name back.
CREATE TABLE domains_new (
	id                INTEGER PRIMARY KEY AUTOINCREMENT,
	name              TEXT NOT NULL UNIQUE,       -- ASCII form, lowercase, no trailing dot; never edited
	kind              TEXT NOT NULL CHECK (kind IN ('app', 'panel', 'status')),
	service_id        INTEGER REFERENCES services(id) ON DELETE CASCADE,
	cert_source       TEXT NOT NULL DEFAULT 'acme' CHECK (cert_source IN ('acme', 'upload')),
	test_certs        INTEGER NOT NULL DEFAULT 0 CHECK (test_certs IN (0, 1)),
	route_error       TEXT,
	acme_started_at   TEXT,                       -- add, resume, source switch, test -> production
	cert_error_code   TEXT,
	cert_error_detail TEXT,                       -- cleaned CA problem text, <= 300 chars
	cert_error_at     TEXT,
	cert_retry_after  TEXT,
	cert_obtained_at  TEXT,
	cert_fail_times   TEXT NOT NULL DEFAULT '[]', -- D10a: JSON array of the last 5 failure times
	acme_paused       INTEGER NOT NULL DEFAULT 0 CHECK (acme_paused IN (0, 1)),             -- applied pause; jobs and the restart budget only
	acme_pause_streak INTEGER NOT NULL DEFAULT 0 CHECK (acme_pause_streak >= 0),            -- D10a back-off: 1 h, 4 h, 24 h, 24 h ...
	acme_le_paused    INTEGER NOT NULL DEFAULT 0 CHECK (acme_le_paused IN (0, 1)),          -- Let's Encrypt paused the identifier; never auto-resumed
	paused_until      TEXT,
	cert_key_lost     INTEGER NOT NULL DEFAULT 0 CHECK (cert_key_lost IN (0, 1)),
	cert_put_refused  INTEGER NOT NULL DEFAULT 0 CHECK (cert_put_refused IN (0, 1)),
	dns_check_json    TEXT,
	dns_checked_at    TEXT,
	created_at        TEXT NOT NULL,
	certificate_id    INTEGER REFERENCES certificates(id) ON DELETE RESTRICT,
	redirect_to_id    INTEGER REFERENCES domains(id) ON DELETE SET NULL,
	redirect_permanent INTEGER NOT NULL DEFAULT 0 CHECK (redirect_permanent IN (0, 1)),
	zone_id           INTEGER REFERENCES dns_zones(id) ON DELETE RESTRICT,
	challenge         TEXT NOT NULL DEFAULT 'http'
		CHECK (challenge IN ('http', 'dns') AND (challenge = 'http' OR (zone_id IS NOT NULL AND kind = 'app'))),
	via               TEXT NOT NULL DEFAULT 'direct'
		CHECK (via IN ('direct', 'tunnel', 'moving') AND (via = 'direct' OR kind = 'app')),
	via_to            TEXT
		CHECK (via_to IN ('direct', 'tunnel') AND (via = 'moving') = (via_to IS NOT NULL)),
	proxied           INTEGER NOT NULL DEFAULT 0
		CHECK (proxied IN (0, 1) AND (proxied = 0 OR kind = 'app')),
	served_by_id      INTEGER REFERENCES domains(id) ON DELETE SET NULL
		CHECK (served_by_id IS NULL OR kind = 'app'),
	status_page_id    INTEGER REFERENCES status_pages(id) ON DELETE CASCADE,
	-- An app's name has a service, a status page's name its page, the panel's neither.
	CHECK ((kind = 'app') = (service_id IS NOT NULL)),
	CHECK ((kind = 'status') = (status_page_id IS NOT NULL)),
	CHECK (kind <> 'status' OR (zone_id IS NULL AND redirect_to_id IS NULL AND certificate_id IS NULL)),
	CHECK (kind = 'app' OR (cert_source = 'acme' AND test_certs = 0)),
	CHECK (cert_source = 'acme' OR (test_certs = 0 AND acme_paused = 0 AND acme_le_paused = 0)),
	CHECK (cert_source = 'upload' OR (cert_key_lost = 0 AND cert_put_refused = 0))
) STRICT;
INSERT INTO domains_new(id, name, kind, service_id, cert_source, test_certs, route_error, acme_started_at, cert_error_code, cert_error_detail, cert_error_at, cert_retry_after, cert_obtained_at, cert_fail_times, acme_paused, acme_pause_streak, acme_le_paused, paused_until, cert_key_lost, cert_put_refused, dns_check_json, dns_checked_at, created_at, certificate_id, redirect_to_id, redirect_permanent, zone_id, challenge, via, via_to, proxied, served_by_id)
	SELECT id, name, kind, service_id, cert_source, test_certs, route_error, acme_started_at, cert_error_code, cert_error_detail, cert_error_at, cert_retry_after, cert_obtained_at, cert_fail_times, acme_paused, acme_pause_streak, acme_le_paused, paused_until, cert_key_lost, cert_put_refused, dns_check_json, dns_checked_at, created_at, certificate_id, redirect_to_id, redirect_permanent, zone_id, challenge, via, via_to, proxied, served_by_id FROM domains;
-- The next id stays after every id ever used, so a removed domain's id is not used again.
INSERT INTO sqlite_sequence(name, seq) SELECT 'domains_new', 0 WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'domains_new');
UPDATE sqlite_sequence SET seq = max(seq, ifnull((SELECT seq FROM sqlite_sequence WHERE name = 'domains'), 0)) WHERE name = 'domains_new';
DROP TABLE domains;
ALTER TABLE domains_new RENAME TO domains;

-- 3. The indexes and triggers again, as before, and one index for the new column.
CREATE UNIQUE INDEX domains_one_panel ON domains(kind) WHERE kind = 'panel';
CREATE INDEX domains_service ON domains(service_id);
CREATE INDEX domains_certificate ON domains(certificate_id);
CREATE INDEX domains_redirect ON domains(redirect_to_id) WHERE redirect_to_id IS NOT NULL;
CREATE INDEX domains_zone ON domains(zone_id) WHERE zone_id IS NOT NULL;
CREATE INDEX domains_served_by ON domains(served_by_id) WHERE served_by_id IS NOT NULL;
CREATE UNIQUE INDEX domains_status_page ON domains(status_page_id) WHERE status_page_id IS NOT NULL;

CREATE TRIGGER domains_name_immutable BEFORE UPDATE OF name ON domains
BEGIN
	SELECT RAISE(ABORT, 'a domain name is never edited');
END;
CREATE TRIGGER domains_source_needs_no_certificate BEFORE UPDATE OF cert_source ON domains
WHEN NEW.cert_source <> 'upload' AND EXISTS (SELECT 1 FROM domain_certificates WHERE domain_id = OLD.id)
BEGIN
	SELECT RAISE(ABORT, 'delete the certificate in the same transaction before switching to automatic');
END;
CREATE TRIGGER domains_certificate_kind_ins BEFORE INSERT ON domains
WHEN NEW.certificate_id IS NOT NULL AND (NEW.kind <> 'app' OR NEW.cert_source <> 'upload')
BEGIN
	SELECT RAISE(ABORT, 'a stored certificate is only for an app domain');
END;
CREATE TRIGGER domains_certificate_kind_upd BEFORE UPDATE OF certificate_id, cert_source, kind ON domains
WHEN NEW.certificate_id IS NOT NULL AND (NEW.kind <> 'app' OR NEW.cert_source <> 'upload')
BEGIN
	SELECT RAISE(ABORT, 'a stored certificate is only for an app domain');
END;
CREATE TRIGGER domains_wildcard_ins BEFORE INSERT ON domains
WHEN substr(NEW.name, 1, 2) = '*.' AND (NEW.kind <> 'app' OR (NEW.challenge <> 'dns' AND NEW.via <> 'tunnel' AND NEW.cert_source <> 'upload'))
BEGIN SELECT RAISE(ABORT, 'a wildcard needs a DNS check, a tunnel or an uploaded certificate'); END;
CREATE TRIGGER domains_wildcard_upd BEFORE UPDATE OF challenge, via, cert_source ON domains
WHEN substr(NEW.name, 1, 2) = '*.' AND NEW.challenge <> 'dns' AND NEW.via <> 'tunnel' AND NEW.cert_source <> 'upload'
BEGIN SELECT RAISE(ABORT, 'a wildcard needs a DNS check, a tunnel or an uploaded certificate'); END;
CREATE TRIGGER domains_delete_queues_records BEFORE DELETE ON domains
BEGIN
	-- A changed record of a revoked server stays: it may still name the server's address, which
	-- the sweep then reads, and the alert stands for as long as it does.
	DELETE FROM dns_records WHERE domain_id = OLD.id AND state IN ('missing', 'changed_outside')
		AND NOT (state = 'changed_outside' AND ifnull(server_name, '') IN (SELECT name FROM servers WHERE state = 'revoked'));
	UPDATE dns_records SET state = 'delete_pending' WHERE domain_id = OLD.id;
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

CREATE TRIGGER domain_certificates_upload_only BEFORE INSERT ON domain_certificates
WHEN NOT EXISTS (SELECT 1 FROM domains WHERE id = NEW.domain_id AND kind = 'app' AND cert_source = 'upload')
BEGIN
	SELECT RAISE(ABORT, 'a certificate belongs to an app domain that uses an upload');
END;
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
CREATE TRIGGER services_ports_update BEFORE UPDATE OF public_port, container_port ON services
BEGIN
	SELECT RAISE(ABORT, 'the port is used by a port forward')
	WHERE NEW.public_port IS NOT NULL
		AND EXISTS (SELECT 1 FROM port_forwards WHERE proto = 'tcp' AND public_port = NEW.public_port);
	SELECT RAISE(ABORT, 'the web port of the service has a port forward')
	WHERE (NEW.public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains WHERE service_id = NEW.id))
		AND EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.id AND proto = 'tcp' AND mode = 'plain' AND container_port = NEW.container_port);
END;
