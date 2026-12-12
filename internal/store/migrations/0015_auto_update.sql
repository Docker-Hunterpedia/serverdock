-- 0015: auto-update policies for registry-image services (plan 0021, ADR 0024). Never
-- edited once merged: later changes get the next number.
--
-- Two parts. First the table of policies (additive). Then the backups table is rebuilt
-- so its kind list accepts 'pre_update' (a STRICT table's CHECK changes only by a
-- rebuild; the 0007 pattern). The runner applies a migration with foreign keys off and
-- runs foreign_key_check before the commit, so restores.backup_id and
-- restores.pre_backup_id (which refer to backups by name) keep pointing at the same ids.
--
-- Times are INTEGER unix seconds (UTC), like the newer tables. A policy row exists only
-- once an admin turned auto-update on: no row means off. Turning it off keeps the row
-- (enabled = 0) so its last result stays visible.

CREATE TABLE auto_update_policies (
	service_id               INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
	enabled                  INTEGER NOT NULL CHECK (enabled IN (0, 1)),
	level                    TEXT    NOT NULL CHECK (level IN ('patch', 'minor')),
	window_start             INTEGER CHECK (window_start BETWEEN 0 AND 1439),   -- minutes after midnight
	window_end               INTEGER CHECK (window_end BETWEEN 0 AND 1439),
	window_tz                TEXT    NOT NULL DEFAULT 'UTC' CHECK (length(window_tz) BETWEEN 1 AND 64),
	notify                   TEXT    NOT NULL DEFAULT 'quiet' CHECK (notify IN ('quiet', 'loud')),
	approved_repo            TEXT    NOT NULL CHECK (length(approved_repo) BETWEEN 1 AND 512),
	set_by_kind              TEXT    NOT NULL,
	set_by_id                TEXT    NOT NULL,
	set_at                   INTEGER NOT NULL,
	off_reason               TEXT    CHECK (off_reason IS NULL OR length(off_reason) <= 512),
	paused_at                INTEGER,
	paused_reason            TEXT    CHECK (paused_reason IS NULL OR length(paused_reason) <= 512),
	skip_digest              TEXT,
	candidate_ref            TEXT,
	candidate_digest         TEXT,
	candidate_base_deploy_id INTEGER REFERENCES deploys(id) ON DELETE SET NULL,
	candidate_base_digest    TEXT,
	candidate_seen_at        INTEGER,
	candidate_checked_at     INTEGER,
	candidate_detail         TEXT    CHECK (candidate_detail IS NULL OR length(candidate_detail) <= 256),
	last_at                  INTEGER,
	last_from                TEXT,
	last_to                  TEXT,
	last_outcome             TEXT    CHECK (last_outcome IS NULL OR last_outcome IN
	                           ('running', 'succeeded', 'rolled_back', 'failed', 'held', 'skipped', 'superseded', 'cancelled')),
	last_detail              TEXT    CHECK (last_detail IS NULL OR length(last_detail) <= 512),
	last_deploy_id           INTEGER REFERENCES deploys(id) ON DELETE SET NULL,
	CHECK ((window_start IS NULL) = (window_end IS NULL)),
	CHECK (window_start IS NULL OR window_start <> window_end),
	CHECK ((candidate_ref IS NULL) = (candidate_digest IS NULL))
) STRICT;
CREATE INDEX auto_update_running ON auto_update_policies(last_outcome) WHERE last_outcome = 'running';

-- The backups rebuild: every column with its id; the new kind 'pre_update'.
CREATE TABLE backups_new (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id   INTEGER REFERENCES services(id) ON DELETE SET NULL,  -- kept as history when the database is deleted
	service_ref  TEXT NOT NULL,
	engine       TEXT NOT NULL CHECK (engine IN ('postgres', 'mysql', 'redis')),
	kind         TEXT NOT NULL CHECK (kind IN ('scheduled', 'manual', 'pre_restore', 'pre_update')),
	state        TEXT NOT NULL CHECK (state IN ('running', 'verified', 'failed', 'deleted')),
	object_key   TEXT NOT NULL UNIQUE,
	dump_bytes   INTEGER,
	dump_sha256  TEXT,
	raw_bytes    INTEGER,
	stored_bytes INTEGER,
	error        TEXT,
	job_id       INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	started_at   TEXT NOT NULL,
	finished_at  TEXT
) STRICT;
INSERT INTO backups_new (id, service_id, service_ref, engine, kind, state, object_key, dump_bytes, dump_sha256, raw_bytes, stored_bytes, error, job_id, started_at, finished_at)
SELECT id, service_id, service_ref, engine, kind, state, object_key, dump_bytes, dump_sha256, raw_bytes, stored_bytes, error, job_id, started_at, finished_at FROM backups;
-- AUTOINCREMENT keeps its counter in sqlite_sequence: carry the old table's counter
-- over (it can be above the largest id when rows were deleted), so a new backup never
-- reuses the id of an old one (a restore row may still name it).
DELETE FROM sqlite_sequence WHERE name = 'backups_new';
INSERT INTO sqlite_sequence (name, seq) SELECT 'backups_new', seq FROM sqlite_sequence WHERE name = 'backups';
DROP TABLE backups;
ALTER TABLE backups_new RENAME TO backups;
CREATE INDEX backups_service ON backups(service_id, id);

-- A policy's marker never stays 'running' (plan 0021 D11). A deploy that ends without the
-- runner (a queued one superseded by a human's deploy, cancelled, or cancelled by a
-- service delete) settles it in the same transaction, wherever it was ended. The runner's
-- own end of a deploy is settled by the outcome recorder; its compare-and-swap on
-- last_outcome = 'running' makes the two idempotent.
CREATE TRIGGER auto_update_ended AFTER UPDATE OF status ON deploys
	WHEN NEW.kind = 'auto_update' AND NEW.status IN ('superseded', 'cancelled')
BEGIN
	UPDATE auto_update_policies
		SET last_outcome = NEW.status, last_at = MAX(CAST(strftime('%s', 'now') AS INTEGER), COALESCE(candidate_checked_at, 0)),
			last_detail = CASE NEW.status WHEN 'superseded' THEN 'a deploy of your own replaced it' ELSE 'it was cancelled' END
		WHERE last_deploy_id = NEW.id AND last_outcome = 'running';
END;
