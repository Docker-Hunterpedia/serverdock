-- 0024: app protection, request logs, network data and Cloudflare lookups (plan 0040).
-- Never edited once merged. Times are INTEGER unix seconds (UTC).

-- The protection and log settings of one app. No row: everything off.
CREATE TABLE app_guard (
	service_id          INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
	version             INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),       -- compared by every write, reported by the agent
	enabled             INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),  -- 0: `shield off`; the settings stay
	-- The way in.
	cloudflare_only     INTEGER NOT NULL DEFAULT 0 CHECK (cloudflare_only IN (0, 1)),
	proxy_header        TEXT CHECK (proxy_header IS NULL OR proxy_header IN ('X-Forwarded-For', 'X-Real-IP')),
	proxy_cidrs_json    TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(proxy_cidrs_json)),
	-- Request IDs and the request log.
	request_id          TEXT NOT NULL DEFAULT 'off' CHECK (request_id IN ('off', 'separate', 'replace')),
	log_mode            TEXT NOT NULL DEFAULT 'off' CHECK (log_mode IN ('off', 'errors', 'all')),
	log_sample          INTEGER NOT NULL DEFAULT 1 CHECK (log_sample BETWEEN 1 AND 1000),
	log_days            INTEGER NOT NULL DEFAULT 7 CHECK (log_days BETWEEN 1 AND 30),
	log_address         TEXT NOT NULL DEFAULT 'full' CHECK (log_address IN ('full', 'short', 'none')),
	log_country         INTEGER NOT NULL DEFAULT 0 CHECK (log_country IN (0, 1)),
	log_show_uuids      INTEGER NOT NULL DEFAULT 0 CHECK (log_show_uuids IN (0, 1)),
	log_hide_json       TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(log_hide_json)),        -- on top of the built-in prefixes
	-- Limits. NULL: that limit is off. Path limits are rules (guard_rules).
	visitor_per_min     INTEGER CHECK (visitor_per_min IS NULL OR visitor_per_min BETWEEN 1 AND 100000),
	visitor_burst       INTEGER CHECK (visitor_burst IS NULL OR visitor_burst BETWEEN 1 AND 100000),
	app_per_min         INTEGER CHECK (app_per_min IS NULL OR app_per_min BETWEEN 1 AND 10000000),
	-- Probe pack and bans. *_watch_until: that one watches until then and enforces after. Two columns,
	-- so that switching bans on later does not put an enforcing probe pack back into watch.
	probes              TEXT NOT NULL DEFAULT 'off' CHECK (probes IN ('off', 'watch', 'on')),
	probes_watch_until  INTEGER,
	probes_skip_json    TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(probes_skip_json)),     -- pack paths switched off
	bans                TEXT NOT NULL DEFAULT 'off' CHECK (bans IN ('off', 'watch', 'on')),
	bans_watch_until    INTEGER,
	-- Sensitive paths and who is refused there.
	sensitive_json      TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(sensitive_json)),
	sensitive_tor       INTEGER NOT NULL DEFAULT 0 CHECK (sensitive_tor IN (0, 1)),
	sensitive_hosting   INTEGER NOT NULL DEFAULT 0 CHECK (sensitive_hosting IN (0, 1)),
	sensitive_tools     INTEGER NOT NULL DEFAULT 0 CHECK (sensitive_tools IN (0, 1)),
	signin_detect       INTEGER NOT NULL DEFAULT 0 CHECK (signin_detect IN (0, 1)),
	-- Browser check, and prefixes that never see it and never give a strike.
	browser_check       INTEGER NOT NULL DEFAULT 0 CHECK (browser_check IN (0, 1)),
	attack_until        INTEGER,
	excluded_json       TEXT NOT NULL DEFAULT '["/api/","/webhook","/hooks/"]' CHECK (json_valid(excluded_json)),
	-- Response headers: {"nosniff":true,"referrer":"…","frame":"…","permissions":"…","hsts_days":0}.
	headers_json        TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(headers_json)),
	created_at          INTEGER NOT NULL,
	updated_at          INTEGER NOT NULL,
	CHECK ((proxy_header IS NULL) = (proxy_cidrs_json = '[]')),
	CHECK ((visitor_per_min IS NULL) = (visitor_burst IS NULL))
) STRICT;

-- Rules of one app, or of all apps (service_id NULL; their version is guard_settings.version).
CREATE TABLE guard_rules (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id    INTEGER REFERENCES services(id) ON DELETE CASCADE,
	name          TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
	action        TEXT NOT NULL CHECK (action IN ('allow', 'only', 'block', 'limit', 'check')),
	state         TEXT NOT NULL DEFAULT 'on' CHECK (state IN ('on', 'watch', 'off')),
	match_json    TEXT NOT NULL CHECK (json_valid(match_json) AND length(match_json) <= 49152),
	limit_per_min INTEGER CHECK (limit_per_min IS NULL OR limit_per_min BETWEEN 1 AND 100000),
	until         INTEGER,                                   -- NULL: no end
	created_at    INTEGER NOT NULL,
	updated_at    INTEGER NOT NULL,
	CHECK ((action = 'limit') = (limit_per_min IS NOT NULL)),
	CHECK (action <> 'only' OR service_id IS NOT NULL)       -- "only these" is a decision about one app
) STRICT;
CREATE UNIQUE INDEX guard_rules_name ON guard_rules(ifnull(service_id, 0), name COLLATE NOCASE);

-- One row for the installation.
CREATE TABLE guard_settings (
	id               INTEGER PRIMARY KEY CHECK (id = 1),
	version          INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),              -- of policy 0: rules for all apps, log_mb
	enabled          INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),         -- of the rules for all apps
	log_mb           INTEGER NOT NULL DEFAULT 200 CHECK (log_mb BETWEEN 50 AND 2000), -- per server
	member_addresses INTEGER NOT NULL DEFAULT 0 CHECK (member_addresses IN (0, 1)),
	updated_at       INTEGER NOT NULL
) STRICT;
INSERT INTO guard_settings (id, updated_at) VALUES (1, CAST(strftime('%s', 'now') AS INTEGER));

-- Downloaded network data. The files are in DATA/netdata/.
CREATE TABLE netdata (
	kind        TEXT PRIMARY KEY CHECK (kind IN ('tor', 'country')),
	auto        INTEGER NOT NULL DEFAULT 0 CHECK (auto IN (0, 1)),
	list_date   TEXT,                                        -- as the source names it
	entries     INTEGER,
	sha256      TEXT CHECK (sha256 IS NULL OR length(sha256) = 64),
	fetched_at  INTEGER,
	tried_at    INTEGER,
	last_error  TEXT NOT NULL DEFAULT '',                    -- ServerDock's own words
	CHECK ((sha256 IS NULL) = (fetched_at IS NULL))
) STRICT;
INSERT INTO netdata (kind) VALUES ('tor'), ('country');

-- Cloudflare zones for lookups. token: secretbox AppColumns, AAD "cf_analytics/<id>/token". NULL
-- after `admin reset --forget-app-secrets`, and for a moment inside the insert's transaction.
CREATE TABLE cf_analytics (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	label        TEXT NOT NULL CHECK (length(label) BETWEEN 1 AND 64),
	zone_id      TEXT NOT NULL UNIQUE CHECK (length(zone_id) = 32),
	token        BLOB,
	limits_json  TEXT CHECK (limits_json IS NULL OR json_valid(limits_json)),       -- the settings node
	limits_at    INTEGER,
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL,
	last_used_at INTEGER,
	last_error   TEXT NOT NULL DEFAULT ''
) STRICT;
