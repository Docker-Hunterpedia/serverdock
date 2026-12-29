-- Plan 0061: the dependency check of an app. A row exists only while the check is switched
-- on; it is in the state backup, because "on" is a decision.
CREATE TABLE dependency_checks (
	service_id    INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
	enabled_by    TEXT NOT NULL,
	enabled_at    TEXT NOT NULL,
	repo_url      TEXT NOT NULL,              -- the decision is about this repository
	waiting       TEXT NOT NULL DEFAULT '' CHECK (waiting IN ('', 'restored')),
	commit_sha    TEXT NOT NULL DEFAULT '',   -- the commit the stored list was read at
	deploy_number INTEGER NOT NULL DEFAULT 0, -- the deploy of that commit
	file          TEXT NOT NULL DEFAULT '',
	whole_repo    INTEGER NOT NULL DEFAULT 0 CHECK (whole_repo IN (0, 1)),
	packages      BLOB,                       -- gzip JSON
	package_count INTEGER NOT NULL DEFAULT 0,
	left_out      INTEGER NOT NULL DEFAULT 0,
	read_at       TEXT,
	result_deploy INTEGER NOT NULL DEFAULT 0, -- the deploy the findings are for
	result_count  INTEGER NOT NULL DEFAULT 0, -- the packages that were asked about
	asked_at      TEXT,                       -- the last time every question was answered
	incomplete    TEXT NOT NULL DEFAULT '',   -- what is missing from the results
	problem       TEXT NOT NULL DEFAULT '',   -- why the last run failed, in fixed words
	problem_sha   TEXT NOT NULL DEFAULT ''    -- the commit whose file could not be read: not tried again by itself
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
