-- 0025: Cloudflare DNS, wildcard domains and tunnels (docs/plans/0041). Never edited once merged.

-- One Cloudflare zone and its token. token: secretbox AppColumns, AAD "dns_zones/<id>/token".
-- NULL after `admin reset --forget-app-secrets`, and for a moment inside the insert's own
-- transaction (the AAD needs the id).
CREATE TABLE dns_zones (
	id                INTEGER PRIMARY KEY AUTOINCREMENT,
	provider          TEXT NOT NULL DEFAULT 'cloudflare',
	name              TEXT NOT NULL UNIQUE,          -- ASCII, lowercase
	cf_zone_id        TEXT NOT NULL,                 -- Cloudflare's id
	cf_account_id     TEXT NOT NULL,
	token             BLOB,
	token_hint        TEXT NOT NULL DEFAULT '',      -- last 4 characters
	token_expires_at  TEXT,                          -- NULL: not known, or no end date
	can_read_settings INTEGER NOT NULL DEFAULT 0 CHECK (can_read_settings IN (0, 1)),
	state             TEXT NOT NULL CHECK (state IN ('ok', 'refused', 'unreachable')),
	state_detail      TEXT NOT NULL DEFAULT '',      -- ServerDock's own words, never Cloudflare's text
	ssl_mode          TEXT,
	checked_at        TEXT,
	created_at        TEXT NOT NULL,
	updated_at        TEXT NOT NULL,
	CHECK (token IS NOT NULL OR state = 'refused')
) STRICT;

-- Every record ServerDock made or is about to make. The row is written BEFORE the call.
CREATE TABLE dns_records (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	zone_id      INTEGER NOT NULL REFERENCES dns_zones(id) ON DELETE RESTRICT,
	domain_id    INTEGER REFERENCES domains(id) ON DELETE SET NULL,
	kind         TEXT NOT NULL CHECK (kind IN ('address', 'tunnel', 'challenge')),
	server_name  TEXT COLLATE NOCASE,                -- NULL: this server. No foreign key: a record outlives its server
	cf_record_id TEXT,                               -- NULL until Cloudflare returned it
	type         TEXT NOT NULL CHECK (type IN ('A', 'AAAA', 'CNAME', 'TXT')),
	name         TEXT NOT NULL,
	content      TEXT NOT NULL,
	proxied      INTEGER NOT NULL DEFAULT 0 CHECK (proxied IN (0, 1)),
	state        TEXT NOT NULL CHECK (state IN ('creating', 'ok', 'missing', 'changed_outside', 'delete_pending')),
	detail       TEXT NOT NULL DEFAULT '',
	created_at   TEXT NOT NULL,
	updated_at   TEXT NOT NULL,
	CHECK ((kind = 'challenge') = (type = 'TXT')),
	CHECK ((kind = 'tunnel') = (type = 'CNAME')),
	CHECK (state <> 'ok' OR cf_record_id IS NOT NULL)
) STRICT;
CREATE UNIQUE INDEX dns_records_one ON dns_records(zone_id, name, type) WHERE kind <> 'challenge';
CREATE UNIQUE INDEX dns_records_challenge ON dns_records(zone_id, name, content) WHERE kind = 'challenge';
CREATE INDEX dns_records_domain ON dns_records(domain_id) WHERE domain_id IS NOT NULL;

-- The public address of a server, entered by an admin. server_name NULL: this server.
CREATE TABLE server_addresses (
	server_name TEXT COLLATE NOCASE REFERENCES servers(name) ON DELETE CASCADE,
	ipv4        TEXT,
	ipv6        TEXT,
	updated_at  TEXT NOT NULL,
	CHECK (ipv4 IS NOT NULL OR ipv6 IS NOT NULL)
) STRICT;
CREATE UNIQUE INDEX server_addresses_server ON server_addresses(ifnull(server_name, '') COLLATE NOCASE);

-- One tunnel a server. secret: secretbox AppColumns, AAD "tunnels/<id>/secret". A row with state
-- 'lost' keeps the id, so the page can say which tunnel to delete at Cloudflare.
CREATE TABLE tunnels (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	server_name   TEXT COLLATE NOCASE REFERENCES servers(name) ON DELETE RESTRICT,
	cf_account_id TEXT NOT NULL,
	cf_tunnel_id  TEXT NOT NULL UNIQUE,
	name          TEXT NOT NULL,
	secret        BLOB,
	state         TEXT NOT NULL CHECK (state IN ('on', 'removing', 'lost')),
	created_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL,
	CHECK (secret IS NOT NULL OR state = 'lost')
) STRICT;
CREATE UNIQUE INDEX tunnels_server ON tunnels(ifnull(server_name, '') COLLATE NOCASE) WHERE state <> 'lost';

ALTER TABLE domains ADD COLUMN zone_id   INTEGER REFERENCES dns_zones(id) ON DELETE RESTRICT;
ALTER TABLE domains ADD COLUMN challenge TEXT NOT NULL DEFAULT 'http'
	CHECK (challenge IN ('http', 'dns') AND (challenge = 'http' OR (zone_id IS NOT NULL AND kind = 'app')));
ALTER TABLE domains ADD COLUMN via       TEXT NOT NULL DEFAULT 'direct'
	CHECK (via IN ('direct', 'tunnel', 'moving') AND (via = 'direct' OR kind = 'app'));
ALTER TABLE domains ADD COLUMN via_to    TEXT
	CHECK (via_to IN ('direct', 'tunnel') AND (via = 'moving') = (via_to IS NOT NULL));
ALTER TABLE domains ADD COLUMN proxied   INTEGER NOT NULL DEFAULT 0
	CHECK (proxied IN (0, 1) AND (proxied = 0 OR kind = 'app'));
CREATE INDEX domains_zone ON domains(zone_id) WHERE zone_id IS NOT NULL;

-- A wildcard needs a way to be served. The test is cert_source, not certificate_id: `admin reset
-- --forget-app-secrets` clears certificate_id and keeps the domain.
CREATE TRIGGER domains_wildcard_ins BEFORE INSERT ON domains
WHEN substr(NEW.name, 1, 2) = '*.' AND (NEW.kind <> 'app' OR (NEW.challenge <> 'dns' AND NEW.via <> 'tunnel' AND NEW.cert_source <> 'upload'))
BEGIN SELECT RAISE(ABORT, 'a wildcard needs a DNS check, a tunnel or an uploaded certificate'); END;
CREATE TRIGGER domains_wildcard_upd BEFORE UPDATE OF challenge, via, cert_source ON domains
WHEN substr(NEW.name, 1, 2) = '*.' AND NEW.challenge <> 'dns' AND NEW.via <> 'tunnel' AND NEW.cert_source <> 'upload'
BEGIN SELECT RAISE(ABORT, 'a wildcard needs a DNS check, a tunnel or an uploaded certificate'); END;

-- Whatever deletes a domain (its own action, a service or project delete by cascade), its records
-- are queued for deletion. "Keep the records" deletes the rows first, in the same transaction.
CREATE TRIGGER domains_delete_queues_records BEFORE DELETE ON domains
BEGIN
	-- A changed record of a revoked server stays: it may still name the server's address, which
	-- the sweep then reads, and the alert stands for as long as it does.
	DELETE FROM dns_records WHERE domain_id = OLD.id AND state IN ('missing', 'changed_outside')
		AND NOT (state = 'changed_outside' AND ifnull(server_name, '') IN (SELECT name FROM servers WHERE state = 'revoked'));
	UPDATE dns_records SET state = 'delete_pending' WHERE domain_id = OLD.id;
END;
