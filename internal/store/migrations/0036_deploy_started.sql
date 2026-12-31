-- 0036: tell a channel that a deploy started (docs/plans/0067 Part 3). Never edited once merged.

-- Plan 0067 Part 3: a channel may ask to hear when a deploy starts and how it ends. Off
-- for every channel until an administrator turns it on.
ALTER TABLE notify_channels ADD COLUMN deploys INTEGER NOT NULL DEFAULT 0 CHECK (deploys IN (0, 1));
-- The channels (a JSON list of ids) that were told a deploy started and still await its end.
ALTER TABLE deploys ADD COLUMN start_told TEXT;
CREATE INDEX deploys_start_told ON deploys(id) WHERE start_told IS NOT NULL;
