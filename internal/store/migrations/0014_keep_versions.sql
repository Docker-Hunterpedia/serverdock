-- 0014: versions kept for rollback (plan 0019 D2). Never edited once merged: later
-- changes get the next number.
--
-- Additive only (no table rebuild). Times are INTEGER unix seconds (UTC).

-- How many older versions (images) of a service cleanup keeps besides the live one.
-- 10 is what cleanup kept before this setting existed.
ALTER TABLE services ADD COLUMN keep_versions INTEGER NOT NULL DEFAULT 10 CHECK (keep_versions BETWEEN 1 AND 10);

-- Set when ServerDock removed the deploy's image (cleanup or a version delete): the
-- rollback to that deploy is then honestly "pull again" or "unavailable".
ALTER TABLE deploys ADD COLUMN image_removed_at INTEGER;

CREATE INDEX deploys_image ON deploys(image_id) WHERE image_id IS NOT NULL;

-- A later deploy that brings the same image back (a rollback that pulled it again by
-- digest) makes the older rows honest again. The trigger does not update image_id, and
-- recursive triggers are off, so it cannot loop.
CREATE TRIGGER deploys_image_back AFTER UPDATE OF image_id ON deploys
	WHEN NEW.image_id IS NOT NULL
BEGIN
	UPDATE deploys SET image_removed_at = NULL WHERE image_id = NEW.image_id AND image_removed_at IS NOT NULL;
END;

-- Images that cleanup removed before this migration (their managed_images row is gone).
UPDATE deploys SET image_removed_at = CAST(strftime('%s', 'now') AS INTEGER)
	WHERE image_id LIKE 'sha256:%' AND image_id NOT IN (SELECT image_id FROM managed_images);
