-- 0023: environments and members (docs/plans/0039). Never edited once merged: later
-- changes are 0024 and up (the runner checks this file's checksum).
--
-- An environment is a project row. environment_of holds the production project's NAME, not
-- its id: a project's row goes with its last service, and staging has to outlive that. A
-- project that stands alone is 'production', and only such a project is. That an
-- environment is never the parent of another one is checked in the write transaction
-- (internal/deploy/environments.go), because a CHECK cannot look at other rows.
ALTER TABLE projects ADD COLUMN environment TEXT NOT NULL DEFAULT 'production';
ALTER TABLE projects ADD COLUMN environment_of TEXT COLLATE NOCASE
	CHECK ((environment_of IS NULL) = (environment = 'production'))
	CHECK (environment_of IS NULL OR environment_of <> name);
CREATE UNIQUE INDEX projects_environment ON projects(environment_of, environment) WHERE environment_of IS NOT NULL;

-- users.scope is the role: 'admin' is an administrator, 'write' a member. A removed person
-- keeps the row, so the id in the audit log never means somebody else.
ALTER TABLE users ADD COLUMN removed_at INTEGER;
ALTER TABLE users ADD COLUMN removed_name TEXT
	CHECK ((removed_name IS NULL) = (removed_at IS NULL));

-- An invitation always makes a member. Times are INTEGER unix seconds, as in 0003.
CREATE TABLE member_invites (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	username        TEXT    NOT NULL UNIQUE COLLATE NOCASE,
	token_hash      BLOB    NOT NULL UNIQUE,              -- SHA-256 of the link's token
	expires_at      INTEGER NOT NULL,
	enrollment_hash BLOB,                                 -- SHA-256 of the enrollment_id
	pending_seed    BLOB,                                 -- secretbox, AAD member_invites/<id>/pending_seed
	invited_by      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at      INTEGER NOT NULL
) STRICT;
