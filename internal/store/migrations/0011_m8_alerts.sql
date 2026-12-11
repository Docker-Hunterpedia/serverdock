-- 0011: Phase 1 completion track M8 (plan 0011 steps 2 to 4): notification channels,
-- alerts, the images ServerDock pulled (for disk cleanup) and the "update available"
-- results. The orchestrator renumbers this file at the merge. Never edited once merged:
-- later changes get the next number.
--
-- Additive only (no table rebuild). Times are INTEGER unix seconds (UTC).

-- Notification channels. config_json holds the public settings only (the webhook's host,
-- the Telegram chat, the SMTP server, sender and recipients). secret is secretbox
-- ciphertext (AAD "notify_channels/<name>") of a JSON object with the kind's secret
-- fields: the webhook URL and signing key, the Telegram bot token, the SMTP password.
-- It is never returned, logged or audited. NULL: no secret is stored (the master key was
-- lost and `admin reset --forget-app-secrets` cleared it): the channel cannot send.
CREATE TABLE notify_channels (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	name        TEXT    NOT NULL UNIQUE,
	kind        TEXT    NOT NULL CHECK (kind IN ('webhook', 'telegram', 'email')),
	enabled     INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	config_json TEXT    NOT NULL,
	secret      BLOB,
	created_at  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL,
	last_sent_at  INTEGER,
	last_error    TEXT                                         -- a fixed, cleaned text: never a URL, token or server reply
) STRICT;

-- Alerts: one row per alert key ("deploy_failed:12", "disk_low:data"). It is the
-- dedupe record (at most one notification per key per hour, survives a restart) and
-- the list the panel shows. Rows untouched for 30 days are pruned by housekeeping.
CREATE TABLE alerts (
	key          TEXT    PRIMARY KEY,
	kind         TEXT    NOT NULL,
	service_id   INTEGER REFERENCES services(id) ON DELETE CASCADE,
	title        TEXT    NOT NULL,                             -- fixed text with names only, never a secret
	detail       TEXT    NOT NULL DEFAULT '',
	first_at     INTEGER NOT NULL,
	last_at      INTEGER NOT NULL,
	count        INTEGER NOT NULL DEFAULT 1,
	last_sent_at INTEGER,                                      -- NULL: never sent (no channel, rate limited)
	suppressed   INTEGER NOT NULL DEFAULT 0,                   -- occurrences not sent (dedupe or the hourly cap)
	resolved_at  INTEGER                                       -- set when the condition cleared; a new occurrence clears it
) STRICT, WITHOUT ROWID;
CREATE INDEX alerts_last ON alerts(last_at);

-- Every image a deploy of this install resolved, kept after the deploy row or the
-- service is gone, so disk cleanup only ever removes images ServerDock pulled (never an
-- image of something else on the host). Filled by the trigger below; a row goes when
-- cleanup removed the image or found it gone.
CREATE TABLE managed_images (
	image_id   TEXT    PRIMARY KEY,                            -- sha256:<64 hex>
	ref        TEXT    NOT NULL,                               -- the reference it was pulled as (for the preview)
	first_seen INTEGER NOT NULL
) STRICT, WITHOUT ROWID;
CREATE TRIGGER deploys_image_managed AFTER UPDATE OF image_id ON deploys
	WHEN NEW.image_id IS NOT NULL AND NEW.image_id LIKE 'sha256:%'
BEGIN
	INSERT OR IGNORE INTO managed_images (image_id, ref, first_seen)
		VALUES (NEW.image_id, COALESCE(json_extract(NEW.snapshot_json, '$.image_ref'), ''), CAST(strftime('%s', 'now') AS INTEGER));
END;
-- The images of deploys that exist already.
INSERT OR IGNORE INTO managed_images (image_id, ref, first_seen)
	SELECT image_id, COALESCE(json_extract(snapshot_json, '$.image_ref'), ''), CAST(strftime('%s', 'now') AS INTEGER)
	FROM deploys WHERE image_id LIKE 'sha256:%';

-- "Update available" (plan 0011 step 4): the last digest check of each service's image.
-- Never acted on: ServerDock never updates an app by itself.
CREATE TABLE image_updates (
	service_id     INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
	image_ref      TEXT    NOT NULL,                           -- the reference checked
	checked_at     INTEGER NOT NULL,
	state          TEXT    NOT NULL CHECK (state IN ('up_to_date', 'available', 'pinned', 'unknown')),
	remote_digest  TEXT,
	detail         TEXT    NOT NULL DEFAULT ''
) STRICT;
