-- 0033: uptime checks (plan 0063, S1). Never edited once merged.
--
-- address and word are secretbox ciphertext (AAD "uptime_checks/<id>/address" and
-- ".../word"): an address may hold a token. address is NULL only after `admin reset
-- --forget-app-secrets`, when the key is lost. Times are unix seconds.

CREATE TABLE uptime_checks (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	name          TEXT NOT NULL UNIQUE COLLATE NOCASE,
	project_id    INTEGER REFERENCES projects(id) ON DELETE SET NULL,
	kind          TEXT NOT NULL CHECK (kind IN ('http', 'tcp')),
	address       BLOB,
	word          BLOB,
	status_min    INTEGER NOT NULL DEFAULT 200,
	status_max    INTEGER NOT NULL DEFAULT 399,
	interval_s    INTEGER NOT NULL CHECK (interval_s IN (30, 60, 300, 600, 1800)),
	fail_after    INTEGER NOT NULL DEFAULT 3,
	server_name   TEXT,                -- NULL: the panel's own server
	allow_private INTEGER NOT NULL DEFAULT 0 CHECK (allow_private IN (0, 1)),
	paused        INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1)),
	linked_domain TEXT,                -- the app domain the address had when it was saved
	state         TEXT NOT NULL DEFAULT 'unknown' CHECK (state IN ('unknown', 'up', 'down')),
	state_since   INTEGER NOT NULL,
	reason        TEXT NOT NULL DEFAULT '',
	fails         INTEGER NOT NULL DEFAULT 0,
	goods         INTEGER NOT NULL DEFAULT 0,
	first_fail    INTEGER NOT NULL DEFAULT 0,
	alerted       INTEGER NOT NULL DEFAULT 0 CHECK (alerted IN (0, 1)),
	cert_level    INTEGER NOT NULL DEFAULT 0,
	cert_end      INTEGER NOT NULL DEFAULT 0,
	last_ms       INTEGER NOT NULL DEFAULT 0,
	last_at       INTEGER NOT NULL DEFAULT 0,
	created_at    INTEGER NOT NULL
) STRICT;

-- Half hours, for the last day.
CREATE TABLE uptime_slots (
	check_id INTEGER NOT NULL REFERENCES uptime_checks(id) ON DELETE CASCADE,
	slot     INTEGER NOT NULL,         -- start of the half hour
	good     INTEGER NOT NULL,
	failed   INTEGER NOT NULL,
	unknown  INTEGER NOT NULL,
	ms_sum   INTEGER NOT NULL,         -- of the good answers
	ms_max   INTEGER NOT NULL,
	PRIMARY KEY (check_id, slot)
) STRICT, WITHOUT ROWID;

-- Days (UTC), for 90 days.
CREATE TABLE uptime_days (
	check_id INTEGER NOT NULL REFERENCES uptime_checks(id) ON DELETE CASCADE,
	day      TEXT NOT NULL,            -- 2026-01-31
	good     INTEGER NOT NULL,
	failed   INTEGER NOT NULL,
	unknown  INTEGER NOT NULL,
	down_s   INTEGER NOT NULL,
	planned  INTEGER NOT NULL DEFAULT 0 CHECK (planned IN (0, 1)),
	PRIMARY KEY (check_id, day)
) STRICT, WITHOUT ROWID;

CREATE TABLE uptime_outages (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	check_id INTEGER NOT NULL REFERENCES uptime_checks(id) ON DELETE CASCADE,
	started  INTEGER NOT NULL,
	ended    INTEGER,
	reason   TEXT NOT NULL
) STRICT;
CREATE INDEX uptime_outages_check ON uptime_outages(check_id, started);

-- last_round, and "checker:<server>" while one alert stands for all of a server's checks.
CREATE TABLE uptime_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) STRICT, WITHOUT ROWID;
