-- 0030: previews, Railpack, builder servers, deploy webhooks for CI (docs/plans/0045).
-- Additive only. Never edited once merged: later changes get the next number.
-- Sealed columns (secretbox.AppColumns()):
--   preview_settings.env          AAD "preview_settings/<project_id>/env"
--   preview_settings.hook_secret  AAD "preview_settings/<hook_public_id>/hook_secret"
--   previews.compose_file         AAD "previews/<id>/compose_file"
--   image_hooks.secret            AAD "image_hooks/<public_id>/secret"
-- Times are TEXT, UTC, fixed width, as in 0004.

-- 1: work of a preview. Pick takes it only when nothing else is due.
ALTER TABLE jobs ADD COLUMN low_priority INTEGER NOT NULL DEFAULT 0 CHECK (low_priority IN (0, 1));

ALTER TABLE git_sources ADD COLUMN method TEXT NOT NULL DEFAULT 'dockerfile' CHECK (method IN ('dockerfile', 'railpack'));
-- Only on a preview's service: the full ref the commit is fetched from (refs/heads/x,
-- refs/pull/7/head). ServerDock writes it; no action takes it as input.
ALTER TABLE git_sources ADD COLUMN pinned_ref TEXT CHECK (pinned_ref IS NULL OR (substr(pinned_ref, 1, 5) = 'refs/' AND length(pinned_ref) <= 300));

-- History. builder_name: where it was built, NULL is the panel's server. No foreign key: a
-- build outlives its builder.
ALTER TABLE builds ADD COLUMN method TEXT NOT NULL DEFAULT 'dockerfile' CHECK (method IN ('dockerfile', 'railpack'));
ALTER TABLE builds ADD COLUMN builder_name TEXT COLLATE NOCASE;

-- A name that is served with a stored wildcard's certificate and never gets its own.
ALTER TABLE domains ADD COLUMN served_by_id INTEGER REFERENCES domains(id) ON DELETE SET NULL
	CHECK (served_by_id IS NULL OR kind = 'app');
CREATE INDEX domains_served_by ON domains(served_by_id) WHERE served_by_id IS NOT NULL;

-- Previews of one project. No row, no previews.
CREATE TABLE preview_settings (
	project_id           INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE, -- the project that is copied
	enabled              INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
	enabled_by           INTEGER REFERENCES users(id) ON DELETE SET NULL,  -- must still be an admin when a preview is made
	provider             TEXT NOT NULL CHECK (provider IN ('github', 'gitlab', 'gitea')),
	repo_url             TEXT NOT NULL,
	github_installation  INTEGER,
	github_repo          TEXT,                       -- owner/name, lowercase
	credential_id        INTEGER REFERENCES git_credentials(id) ON DELETE RESTRICT,  -- fetching, never for a fork
	status_credential_id INTEGER REFERENCES git_credentials(id) ON DELETE RESTRICT,  -- commit statuses
	compose_path         TEXT CHECK (compose_path IS NULL OR length(compose_path) BETWEEN 1 AND 255),
	server_name          TEXT COLLATE NOCASE REFERENCES servers(name) ON DELETE RESTRICT,  -- NULL: the panel's server
	base_domain          TEXT NOT NULL,              -- preview.example.com
	wildcard_id          INTEGER REFERENCES domains(id) ON DELETE SET NULL,  -- its certificate serves the names; NULL: one for each
	shared_site_ok       INTEGER NOT NULL DEFAULT 0 CHECK (shared_site_ok IN (0, 1)),  -- a person accepted shared cookies
	forks                INTEGER NOT NULL DEFAULT 0 CHECK (forks IN (0, 1)),
	max_open             INTEGER NOT NULL DEFAULT 3 CHECK (max_open BETWEEN 1 AND 20),
	max_age_days         INTEGER NOT NULL DEFAULT 7 CHECK (max_age_days BETWEEN 1 AND 90),
	memory_mb            INTEGER NOT NULL DEFAULT 512 CHECK (memory_mb BETWEEN 64 AND 65536),    -- most per container
	cpus_milli           INTEGER NOT NULL DEFAULT 500 CHECK (cpus_milli BETWEEN 50 AND 64000),   -- most per container
	env                  BLOB,                       -- sealed: {service: [{name, value, secret, build}]}
	env_names_json       TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(env_names_json)),          -- names only, for display
	seed_json            TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(seed_json) AND json_type(seed_json) = 'array'),  -- databases that start with the newest backup that was read back
	login_user           TEXT,                       -- the site login where the original has none
	login_hash           TEXT,                       -- proxyspec.HashPassword, as site_logins.password_hash
	hook_public_id       TEXT UNIQUE CHECK (hook_public_id IS NULL OR length(hook_public_id) = 24),
	hook_secret          BLOB,                       -- sealed; NULL for GitHub, and after admin reset
	hook_last_used_at    TEXT,
	created_at           TEXT NOT NULL,
	updated_at           TEXT NOT NULL,
	CHECK ((provider = 'github') = (github_installation IS NOT NULL AND github_repo IS NOT NULL)),
	CHECK (provider <> 'github' OR (credential_id IS NULL AND status_credential_id IS NULL AND hook_public_id IS NULL)),
	CHECK (forks = 0 OR (server_name IS NOT NULL AND shared_site_ok = 0)),
	CHECK (server_name IS NULL OR seed_json = '[]'),
	CHECK ((login_user IS NULL) = (login_hash IS NULL)),
	CHECK (hook_secret IS NULL OR hook_public_id IS NOT NULL)
) STRICT;
CREATE INDEX preview_settings_github ON preview_settings(github_repo) WHERE github_repo IS NOT NULL;

-- One row per pull request. It is there before the preview's project (approval) and after it
-- (the last status), so project_id is SET NULL and not CASCADE.
CREATE TABLE previews (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	base_project   TEXT NOT NULL COLLATE NOCASE,     -- a name, as projects.environment_of
	number         INTEGER NOT NULL CHECK (number BETWEEN 1 AND 999999999),
	project_id     INTEGER UNIQUE REFERENCES projects(id) ON DELETE SET NULL,
	state          TEXT NOT NULL CHECK (state IN ('waiting', 'limit', 'creating', 'active', 'failed', 'removing', 'closed')),
	reason_code    TEXT,                             -- removing and closed: closed | age | removed | restored | base_gone; removing only: reopened (starts again after the last delete)
	reason         TEXT CHECK (reason IS NULL OR length(reason) <= 512),
	fork           INTEGER NOT NULL CHECK (fork IN (0, 1)),  -- also a bot's; set by the first event, never changed
	head_ref       TEXT NOT NULL CHECK (length(head_ref) <= 255),   -- the branch, for display and refs/heads/
	head_sha       TEXT NOT NULL CHECK (length(head_sha) = 40),     -- the newest commit we were told of
	event_at       TEXT NOT NULL,                    -- the provider's updated_at of the event that counted last, in our fixed width
	approved_sha   TEXT CHECK (approved_sha IS NULL OR length(approved_sha) = 40),  -- a fork: the one commit a person allowed
	approved_by    INTEGER REFERENCES users(id) ON DELETE SET NULL,
	approved_at    TEXT,
	read_sha       TEXT,                             -- the commit compose_file is from
	compose_file   BLOB,                             -- sealed
	applied_sha    TEXT,                             -- the commit the preview's settings were made from
	applied_at     TEXT,
	applied_file   TEXT CHECK (applied_file IS NULL OR json_valid(applied_file)),  -- of the Compose file applied: its services, who waits for whom, what was left out; names only
	seeded_at      TEXT,                             -- the data of all chosen databases is in place; once per project
	login_pending  INTEGER NOT NULL DEFAULT 0,       -- a login changed and the proxy does not have it yet: counts the changes
	seed_started_at TEXT,                            -- set before the first copy: data may be there from then on
	seed_from      TEXT CHECK (seed_from IS NULL OR json_valid(seed_from)),  -- the backup each database's copy began with: a run after a cut one loads the same
	retries        INTEGER NOT NULL DEFAULT 0 CHECK (retries BETWEEN 0 AND 2),  -- starts of ServerDock after which cut steps ran again, per commit
	-- Where statuses go, frozen: changed settings cannot send them elsewhere.
	provider            TEXT NOT NULL CHECK (provider IN ('github', 'gitlab', 'gitea')),
	status_host         TEXT NOT NULL,
	status_repo         TEXT NOT NULL,
	status_installation INTEGER,
	status_sent         TEXT,                        -- "<sha>:<state>", the last one accepted
	status_error        TEXT CHECK (status_error IS NULL OR length(status_error) <= 512),  -- why the last status could not be sent
	expires_at     TEXT NOT NULL,                    -- the last push plus max_age_days
	created_at     TEXT NOT NULL,
	updated_at     TEXT NOT NULL,
	closed_at      TEXT,
	UNIQUE (base_project, number),
	CHECK ((state = 'closed') = (closed_at IS NOT NULL)),
	CHECK (fork = 0 OR project_id IS NULL OR approved_sha IS NOT NULL),  -- a fork has no project before an approval
	CHECK ((approved_sha IS NULL) = (approved_at IS NULL)),
	CHECK ((read_sha IS NULL) = (compose_file IS NULL)),
	CHECK ((applied_sha IS NULL) = (applied_at IS NULL))
) STRICT;
CREATE INDEX previews_due ON previews(expires_at) WHERE state NOT IN ('closed', 'removing');

-- A CI job names an image it pushed; ServerDock deploys it. One per service.
CREATE TABLE image_hooks (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	public_id    TEXT NOT NULL UNIQUE CHECK (length(public_id) = 24),
	service_id   INTEGER NOT NULL UNIQUE REFERENCES services(id) ON DELETE CASCADE,
	secret       BLOB NOT NULL,                      -- sealed HMAC key
	created_at   TEXT NOT NULL,
	last_used_at TEXT
) STRICT;
