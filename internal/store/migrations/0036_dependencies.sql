-- Plan 0061: the dependency check of an app. A row exists only while the check is switched
-- on; it is in the state backup, because "on" is a decision.
CREATE TABLE dependency_checks (
	service_id    INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
	enabled_by    TEXT NOT NULL,
	enabled_at    TEXT NOT NULL,
	repo_url      TEXT NOT NULL,              -- the decision is about this repository
	never_send    TEXT NOT NULL DEFAULT '',   -- beginnings of names that stay here, space separated
	waiting       TEXT NOT NULL DEFAULT '' CHECK (waiting IN ('', 'restored')),
	commit_sha    TEXT NOT NULL DEFAULT '',   -- the commit the stored list was read at
	folder        TEXT NOT NULL DEFAULT '',   -- and the folder of the repository
	deploy_number INTEGER NOT NULL DEFAULT 0, -- the deploy of that commit
	file          TEXT NOT NULL DEFAULT '',
	whole_repo    INTEGER NOT NULL DEFAULT 0 CHECK (whole_repo IN (0, 1)),
	packages      BLOB,                       -- gzip JSON
	package_count INTEGER NOT NULL DEFAULT 0,
	left_out      INTEGER NOT NULL DEFAULT 0,
	read_at       TEXT,
	result_deploy INTEGER NOT NULL DEFAULT 0, -- the deploy the findings are for
	result_count  INTEGER NOT NULL DEFAULT 0, -- the packages that were asked about
	result_commit     TEXT NOT NULL DEFAULT '',   -- what the findings are of: written only with them
	result_folder     TEXT NOT NULL DEFAULT '',
	result_file       TEXT NOT NULL DEFAULT '',
	result_whole      INTEGER NOT NULL DEFAULT 0 CHECK (result_whole IN (0, 1)),
	result_left_out   INTEGER NOT NULL DEFAULT 0,
	result_incomplete TEXT NOT NULL DEFAULT '',
	partial           INTEGER NOT NULL DEFAULT 0 CHECK (partial IN (0, 1)), -- not every question was answered
	asked_at      TEXT,                       -- the last time every question was answered
	incomplete    TEXT NOT NULL DEFAULT '',   -- the files of the list that could not be read
	problem       TEXT NOT NULL DEFAULT '',   -- why the last run failed, in fixed words
	problem_sha    TEXT NOT NULL DEFAULT '',  -- the commit and folder whose file could not be read:
	problem_folder TEXT NOT NULL DEFAULT ''   -- not tried again by itself
) STRICT;

CREATE TABLE dependency_findings (
	service_id INTEGER NOT NULL REFERENCES dependency_checks(service_id) ON DELETE CASCADE,
	osv_id     TEXT NOT NULL,
	package    TEXT NOT NULL,
	version    TEXT NOT NULL,
	ecosystem  TEXT NOT NULL,
	dev        INTEGER NOT NULL DEFAULT 0 CHECK (dev IN (0, 1)),
	first_seen TEXT NOT NULL,
	PRIMARY KEY (service_id, osv_id, ecosystem, package, version)
) STRICT;

CREATE TABLE osv_records (
	osv_id   TEXT PRIMARY KEY,
	modified TEXT NOT NULL,
	cve      TEXT NOT NULL DEFAULT '',
	summary  TEXT NOT NULL DEFAULT '' CHECK (length(summary) <= 300),
	severity TEXT NOT NULL DEFAULT '',
	withdrawn INTEGER NOT NULL DEFAULT 0 CHECK (withdrawn IN (0, 1)),
	fixed    TEXT NOT NULL DEFAULT '{}'       -- JSON: "ecosystem name" -> fixed versions
) STRICT;
