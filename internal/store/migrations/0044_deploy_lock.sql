-- 0044: lock the deploys of a service (docs/plans/0074). Never edited once merged.

-- locked_at is set while nothing may queue a build or a deploy for the service. lock_reason is a
-- person's words (one line, at most 200 characters; checked again by the action) and locked_by
-- the user who set it. What an administrator locked, only an administrator lifts.
ALTER TABLE services ADD COLUMN locked_at TEXT;
ALTER TABLE services ADD COLUMN lock_reason TEXT CHECK (length(lock_reason) <= 200);
ALTER TABLE services ADD COLUMN locked_by TEXT;
ALTER TABLE services ADD COLUMN locked_by_admin INTEGER NOT NULL DEFAULT 0 CHECK (locked_by_admin IN (0, 1));
-- A push that started nothing because the service was locked (refused_push_reason has a CHECK
-- for held and moved only, and stays NULL for a lock).
ALTER TABLE services ADD COLUMN refused_push_locked INTEGER NOT NULL DEFAULT 0 CHECK (refused_push_locked IN (0, 1));
