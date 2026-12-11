-- 0012: alert delivery shown in Settings > Notifications (real-host findings B5): what
-- became of each alert's last send, and when each channel was last tried. Written only
-- when an alert is raised or a channel is tested: no new background work. Never edited
-- once merged: later changes get the next number.
--
-- Additive only (no table rebuild). Times are INTEGER unix seconds (UTC).

-- When a send on the channel was last tried, whatever the outcome (last_sent_at stays
-- the last success, last_error the last failure's fixed text).
ALTER TABLE notify_channels ADD COLUMN last_attempt_at INTEGER;

-- The outcome of the alert's last delivery decision. NULL: not known (rows from before
-- this migration, or deduplicated since: the earlier outcome stands).
--   sent         at least one channel accepted it (sent_to names them, last_sent_at says when)
--   no_channels  no enabled channel when it happened
--   failed       every channel refused it (send_error: "<channel>: <fixed text>; ...")
--   capped       the hourly cap of 30 notifications held it back
--   digest       held for the daily digest (a handled alert; reserved for plan 0018)
ALTER TABLE alerts ADD COLUMN send_state TEXT CHECK (send_state IN ('sent', 'no_channels', 'failed', 'capped', 'digest'));
ALTER TABLE alerts ADD COLUMN sent_to TEXT;                -- channel names, comma-separated (names only, never a secret)
ALTER TABLE alerts ADD COLUMN send_error TEXT;             -- the channels' fixed error texts: never a URL, token or server reply
