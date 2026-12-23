-- 0023: environments and members (docs/plans/0039), images per server and the source of a build (end of file). Never edited once merged: later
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

-- managed_images is what this server's Docker holds: disk cleanup removes unused images
-- it lists. The triggers of 0011 and 0014 also took the images of enrolled servers, so
-- cleanup could remove an image here that ServerDock never pulled, and marked the enrolled
-- app's images as gone. Images are now recorded and compared per server.
DROP TRIGGER deploys_image_managed;
CREATE TRIGGER deploys_image_managed AFTER UPDATE OF image_id ON deploys
	WHEN NEW.server_name IS NULL AND NEW.image_id IS NOT NULL AND NEW.image_id LIKE 'sha256:%'
BEGIN
	INSERT OR IGNORE INTO managed_images (image_id, ref, first_seen)
		VALUES (NEW.image_id, COALESCE(json_extract(NEW.snapshot_json, '$.image_ref'), ''), CAST(strftime('%s', 'now') AS INTEGER));
END;
DROP TRIGGER deploys_image_back;
CREATE TRIGGER deploys_image_back AFTER UPDATE OF image_id ON deploys
	WHEN NEW.image_id IS NOT NULL
BEGIN
	UPDATE deploys SET image_removed_at = NULL WHERE image_id = NEW.image_id AND image_removed_at IS NOT NULL
		AND ifnull(server_name, '') = ifnull(NEW.server_name, '') COLLATE NOCASE;
END;
-- Once an install had another server, a row without a deploy here can be an image that only
-- an app there used, also one that is deleted by now: it is no longer this server's to
-- remove. Images built here carry a name nobody else can have. At worst an unused image
-- stays on the disk.
DELETE FROM managed_images WHERE EXISTS (SELECT 1 FROM servers)
	AND ref NOT LIKE 'serverdock.invalid/%'
	AND image_id NOT IN (SELECT image_id FROM deploys WHERE server_name IS NULL AND image_id IS NOT NULL);
-- Cleanup never removed anything there.
UPDATE deploys SET image_removed_at = NULL WHERE server_name IS NOT NULL AND image_removed_at IS NOT NULL;

-- The git source a build was built from, written when the build reads it. NULL: a build from
-- before this migration. An image built here may run on another environment without an
-- administrator only when these match that service's source (internal/deploy/sameprogram.go).
ALTER TABLE builds ADD COLUMN source_repo TEXT;
ALTER TABLE builds ADD COLUMN source_dockerfile TEXT;
ALTER TABLE builds ADD COLUMN source_dir TEXT;
