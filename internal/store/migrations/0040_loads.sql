-- Plan 0057: a dump or an archive a person uploaded, and what was done with it. The file is
-- DATA/loads/<id>; the row never holds any of its content.
CREATE TABLE loads (
	id            TEXT PRIMARY KEY,
	service_id    INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	kind          TEXT NOT NULL CHECK (kind IN ('database', 'volume')),
	volume        TEXT NOT NULL DEFAULT '',
	name          TEXT NOT NULL,                  -- the file's name, cleaned
	bytes         INTEGER NOT NULL,
	sha256        TEXT NOT NULL DEFAULT '',
	charset       TEXT NOT NULL DEFAULT '',       -- MySQL's, read before the database is dropped
	format        TEXT NOT NULL DEFAULT '',
	findings_json TEXT CHECK (findings_json IS NULL OR json_valid(findings_json)),  -- names and numbers only
	was_empty     INTEGER NOT NULL DEFAULT 0,     -- as the press saw it
	code_asked    INTEGER NOT NULL DEFAULT 0,
	stage         TEXT NOT NULL DEFAULT '',       -- written before each step that changes something
	stopped_json  TEXT CHECK (stopped_json IS NULL OR json_valid(stopped_json)),
	outside_json  TEXT CHECK (outside_json IS NULL OR json_valid(outside_json)),
	result_json   TEXT CHECK (result_json IS NULL OR json_valid(result_json)),
	state         TEXT NOT NULL CHECK (state IN ('waiting', 'arriving', 'ready', 'running', 'done', 'incomplete', 'failed')),
	error         TEXT,
	job_id        INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	pre_backup_id INTEGER REFERENCES backups(id) ON DELETE SET NULL,
	created_by    TEXT NOT NULL,
	session_id    TEXT NOT NULL,
	created_at    TEXT NOT NULL,
	finished_at   TEXT
) STRICT;
CREATE INDEX loads_service ON loads(service_id, created_at);
-- One upload or load in the whole install.
CREATE UNIQUE INDEX loads_one_live ON loads((1)) WHERE state IN ('waiting', 'arriving', 'ready', 'running');

-- A volume waits for one switch at a time, whether a copy or a file filled it.
DROP INDEX spare_volumes_one_restore;
CREATE UNIQUE INDEX spare_volumes_one_restore ON spare_volumes(service_id, volume)
	WHERE state IN ('filling', 'ready') AND reason IN ('restore', 'load');
