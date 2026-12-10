-- 0010: Phase 1 completion track: passkeys (plan 0013, M4b), and the M8 and M9
-- tables below. The orchestrator renumbers this file at the merge. Never edited
-- once merged: later changes get the next number.
--
-- Additive only (no table rebuild). Times are INTEGER unix seconds (UTC).

-- Passkeys (plan 0013). Nothing here is secret: the public key is SPKI DER, the
-- credential id is chosen by the authenticator. rp_id is the panel domain the
-- passkey was registered on; a passkey for another rp_id is listed but never used.
CREATE TABLE passkeys (
	id              INTEGER PRIMARY KEY,
	user_id         INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	credential_id   BLOB    NOT NULL UNIQUE,
	public_key      BLOB    NOT NULL,                          -- SPKI DER
	algorithm       INTEGER NOT NULL CHECK (algorithm IN (-7, -8, -257)),
	sign_count      INTEGER NOT NULL DEFAULT 0,
	transports      TEXT    NOT NULL DEFAULT '',               -- comma-separated, known values only
	aaguid          BLOB    NOT NULL,
	backup_eligible INTEGER NOT NULL DEFAULT 0 CHECK (backup_eligible IN (0, 1)),
	user_handle     BLOB    NOT NULL,                          -- the WebAuthn user.id, random, the same for every passkey of the user
	name            TEXT    NOT NULL,
	rp_id           TEXT    NOT NULL,
	created_at      INTEGER NOT NULL,
	last_used_at    INTEGER
) STRICT;
CREATE INDEX passkeys_user ON passkeys(user_id, rp_id);
