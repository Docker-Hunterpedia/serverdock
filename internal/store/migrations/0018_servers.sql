-- 0018: servers enrolled as remote agents (docs/plans/0028, ADR 0027). Never edited once
-- merged: later changes are 0019 and up (the runner checks this file's checksum).
--
-- One row per server name. A name is unique without case (NOCASE), so "web1" and "WEB1" are
-- one server. enroll_hash is the SHA-256 of a one-time enrollment token (the token itself is
-- never stored); cert_serial and cert_sha256 name the one client certificate the hub accepts
-- for the server. Revoking clears both, so the registry, not a CRL, is the source of truth.

CREATE TABLE servers (
	name              TEXT NOT NULL PRIMARY KEY COLLATE NOCASE
	                  CHECK (length(name) BETWEEN 1 AND 64 AND lower(name) <> 'local'),
	state             TEXT NOT NULL CHECK (state IN ('pending', 'enrolled', 'revoked')),
	enroll_hash       BLOB,
	enroll_expires_at TEXT,
	cert_serial       TEXT,
	cert_sha256       TEXT,
	cert_not_after    TEXT,
	enrolled_at       TEXT,
	enrolled_from     TEXT,
	created_at        TEXT NOT NULL,
	updated_at        TEXT NOT NULL,
	CHECK ((enroll_hash IS NULL) = (enroll_expires_at IS NULL)),
	CHECK ((state = 'enrolled') = (cert_serial IS NOT NULL)),
	CHECK ((cert_serial IS NULL) = (cert_sha256 IS NULL))
) WITHOUT ROWID;

CREATE UNIQUE INDEX servers_enroll_hash ON servers(enroll_hash) WHERE enroll_hash IS NOT NULL;
CREATE UNIQUE INDEX servers_cert_serial ON servers(cert_serial) WHERE cert_serial IS NOT NULL;
