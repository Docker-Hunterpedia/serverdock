-- One person's lost login (plan 0055, A14). A row is the code that `serverdock admin
-- reset-login` printed: only its SHA-256. A spent row stays (used_at), so that a request file
-- which could not be removed never brings a used code back.
CREATE TABLE login_resets (
	user_id         INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	token_hash      BLOB    NOT NULL UNIQUE,
	expires_at      INTEGER NOT NULL,
	enrollment_hash BLOB,
	pending_seed    BLOB,               -- secretbox, AAD login_resets/<user_id>/pending_seed
	requested_at    INTEGER NOT NULL,   -- unix nanoseconds of the console's request
	used_at         INTEGER
) STRICT;
