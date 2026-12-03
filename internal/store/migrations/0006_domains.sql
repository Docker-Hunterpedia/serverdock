-- 0006: domains and automatic HTTPS (docs/plans/0006, M4a step 2). Never edited once
-- merged: later changes are 0007 and up (the runner checks this file's checksum).
--
-- Additive only (no table rebuild). domains.name is the ASCII form, lowercase, no
-- trailing dot, and is never edited, so the AAD "domain_certificates/<name>/key" of an
-- uploaded key stays valid for the row's life. The panel domain is one row of kind
-- 'panel' with no service.
--
-- domain_certificates.key_ciphertext is secretbox ciphertext in secretbox.AppColumns(),
-- so the start and `admin reset` refusal counts uploaded keys too.
--
-- acme_restart_log is keyed by the ASCII name and has NO foreign key to domains
-- (plan 0006 Revision 5, final fixes item 5): removing a domain or switching its source
-- never clears a name's restart budget. Only the applier's pre-load transaction writes
-- it. It is pruned to the window W (70 minutes) by that same transaction.

CREATE TABLE domains (
	id                INTEGER PRIMARY KEY AUTOINCREMENT,
	name              TEXT NOT NULL UNIQUE,       -- ASCII form, lowercase, no trailing dot; never edited
	kind              TEXT NOT NULL CHECK (kind IN ('app', 'panel')),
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
	CHECK ((kind = 'panel') = (service_id IS NULL)),
	CHECK (kind = 'app' OR (cert_source = 'acme' AND test_certs = 0)),
	CHECK (cert_source = 'acme' OR (test_certs = 0 AND acme_paused = 0 AND acme_le_paused = 0)),
	CHECK (cert_source = 'upload' OR (cert_key_lost = 0 AND cert_put_refused = 0))
) STRICT;
CREATE UNIQUE INDEX domains_one_panel ON domains(kind) WHERE kind = 'panel';
CREATE INDEX domains_service ON domains(service_id);

CREATE TABLE domain_certificates (
	domain_id         INTEGER PRIMARY KEY REFERENCES domains(id) ON DELETE CASCADE,
	chain_pem         TEXT NOT NULL,
	key_ciphertext    BLOB NOT NULL,              -- secretbox AppColumns, AAD "domain_certificates/<domain name>/key"
	sha256            TEXT NOT NULL,
	issuer            TEXT NOT NULL,
	sans_json         TEXT NOT NULL,
	not_before        TEXT NOT NULL,
	not_after         TEXT NOT NULL,
	cloudflare_origin INTEGER NOT NULL CHECK (cloudflare_origin IN (0, 1)),
	actor_kind        TEXT NOT NULL,
	actor_id          TEXT NOT NULL,
	uploaded_at       TEXT NOT NULL
) STRICT;

-- D10a restart budget: keyed by ASCII name, no foreign key, so removing a domain or
-- switching its source never clears it. Pruned to W (70 min) by the same transaction.
-- The sealed key's AAD contains domains.name, so the name must never change.
CREATE TRIGGER domains_name_immutable BEFORE UPDATE OF name ON domains
BEGIN
	SELECT RAISE(ABORT, 'a domain name is never edited');
END;
-- A certificate row exists only for an app domain that uses an upload. The switch to
-- automatic must delete the row in the same transaction, before it changes cert_source.
CREATE TRIGGER domain_certificates_upload_only BEFORE INSERT ON domain_certificates
WHEN NOT EXISTS (SELECT 1 FROM domains WHERE id = NEW.domain_id AND kind = 'app' AND cert_source = 'upload')
BEGIN
	SELECT RAISE(ABORT, 'a certificate belongs to an app domain that uses an upload');
END;
CREATE TRIGGER domains_source_needs_no_certificate BEFORE UPDATE OF cert_source ON domains
WHEN NEW.cert_source <> 'upload' AND EXISTS (SELECT 1 FROM domain_certificates WHERE domain_id = OLD.id)
BEGIN
	SELECT RAISE(ABORT, 'delete the certificate in the same transaction before switching to automatic');
END;

CREATE TABLE acme_restart_log (
	name              TEXT NOT NULL,              -- ASCII form, lowercase, no trailing dot (same normaliser as domains.name)
	at                TEXT NOT NULL               -- load time
) STRICT;
CREATE INDEX acme_restart_log_name_at ON acme_restart_log(name, at);
