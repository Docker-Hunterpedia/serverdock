-- 0017: stored certificates (docs/plans/0027, D6; ADR 0026). Never edited once merged:
-- later changes are 0018 and up (the runner checks this file's checksum).
--
-- Schema only. It moves no data, because the SQL migration runs before the master key is
-- loaded: the Go start-up step domainstore.MoveLegacyCertificates re-seals each uploaded key
-- from the AAD "domain_certificates/<domain>/key" to "certificates/<id>/key" and sets
-- domains.certificate_id. The old table domain_certificates stays until the next minor
-- release drops it (follow-up F1), so one release can run with the old rows present.
--
-- certificates.key_ciphertext is secretbox ciphertext in secretbox.AppColumns(), so the
-- start and `admin reset` refusal counts these keys too. AUTOINCREMENT: an id is never
-- reused, and it is in the AAD.
--
-- Two triggers instead of a CHECK, so that `domains` (foreign keys, the name-immutable trigger
-- and its CHECKs) is not rebuilt.

CREATE TABLE certificates (
	id                INTEGER PRIMARY KEY AUTOINCREMENT,
	name              TEXT NOT NULL UNIQUE,
	chain_pem         TEXT NOT NULL,
	key_ciphertext    BLOB NOT NULL,              -- secretbox AppColumns, AAD "certificates/<id>/key"
	sha256            TEXT NOT NULL,
	issuer            TEXT NOT NULL,
	sans_json         TEXT NOT NULL,
	not_before        TEXT NOT NULL,
	not_after         TEXT NOT NULL,
	cloudflare_origin INTEGER NOT NULL CHECK (cloudflare_origin IN (0, 1)),
	moved_from        TEXT,                       -- the domain a migrated upload came from; NULL for new ones
	actor_kind        TEXT NOT NULL,
	actor_id          TEXT NOT NULL,
	uploaded_at       TEXT NOT NULL
) STRICT;

ALTER TABLE domains ADD COLUMN certificate_id INTEGER REFERENCES certificates(id) ON DELETE RESTRICT;
CREATE INDEX domains_certificate ON domains(certificate_id);

-- A stored certificate is only for an app domain whose source is 'upload' (the value keeps its name).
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
