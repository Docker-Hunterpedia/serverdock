-- 0028: a database that was seen to accept a wrong password over the network (plan 0042, D).
-- Its own column, like env_lost: needs_attention holds one safety flag at a time, and neither
-- may hide the other. Never edited once merged.
ALTER TABLE services ADD COLUMN database_open INTEGER NOT NULL DEFAULT 0 CHECK (database_open IN (0, 1));
