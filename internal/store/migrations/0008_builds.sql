-- 0008: git builds and push-to-deploy (docs/plans/0007, M5 step 2). Never edited once
-- merged: later changes are 0009 and up (the runner checks this file's checksum).
--
-- Additive only. Sealed columns (secretbox, listed in secretbox.AppColumns()):
--   git_credentials.token        AAD "git_credentials/<id>/token"
--   webhooks.secret              AAD "webhooks/<public_id>/secret"
--   github_app.private_key       AAD "github_app/<app_id>/private_key"
--   github_app.webhook_secret    AAD "github_app/<app_id>/webhook_secret"
--   github_app.client_secret     AAD "github_app/<app_id>/client_secret"
-- A row's AAD inputs (id, public_id, app_id) are never edited.
--
-- jobs.kind gains 'build' (the column has no CHECK; jobs.NewJob.validate lists kinds).
-- Build settings live in meta keys build.memory_mb, build.cpus_milli, build.cache_mb,
-- build.concurrency and build.timeout_s (defaults in internal/build when absent).

CREATE TABLE git_credentials (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	name        TEXT NOT NULL UNIQUE COLLATE NOCASE,   -- a label the admin chose
	host        TEXT NOT NULL,                         -- the git host it is sent to, lowercase, with its port
	username    TEXT NOT NULL,                         -- x-access-token, oauth2, a GitLab deploy-token user...
	token       BLOB,                                  -- sealed; NULL after admin reset --forget-app-secrets
	created_at  TEXT NOT NULL,
	updated_at  TEXT NOT NULL
) STRICT;

CREATE TABLE git_sources (
	service_id          INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
	kind                TEXT NOT NULL CHECK (kind IN ('git', 'github')),
	repo_url            TEXT NOT NULL,                 -- https, validated (netpolicy.CheckHTTPSURL + build.ParseRepoURL)
	branch              TEXT NOT NULL,
	dockerfile          TEXT NOT NULL DEFAULT 'Dockerfile',
	context_dir         TEXT NOT NULL DEFAULT '',     -- a subdirectory of the repository; '' is the root
	credential_id       INTEGER REFERENCES git_credentials(id) ON DELETE RESTRICT,
	github_installation INTEGER,                       -- kind github: the app installation that can read the repository
	github_repo         TEXT,                          -- kind github: owner/name, lowercase
	auto_deploy         INTEGER NOT NULL DEFAULT 1 CHECK (auto_deploy IN (0, 1)),
	created_at          TEXT NOT NULL,
	updated_at          TEXT NOT NULL,
	CHECK ((kind = 'github') = (github_installation IS NOT NULL AND github_repo IS NOT NULL)),
	CHECK (kind = 'git' OR credential_id IS NULL)
) STRICT;
CREATE INDEX git_sources_github ON git_sources(github_repo) WHERE github_repo IS NOT NULL;

CREATE TABLE builds (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id    INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	number        INTEGER NOT NULL,                    -- per service
	job_id        INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	status        TEXT NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled', 'superseded')),
	stage         TEXT,                                -- precheck | builder | build | load | deploy
	reason_code   TEXT,
	reason        TEXT,                                -- at most 512 bytes, cleaned and redacted
	trigger       TEXT NOT NULL CHECK (trigger IN ('user', 'webhook', 'github')),
	ref           TEXT NOT NULL,                       -- the branch built
	commit_sha    TEXT,                                -- 40 hex when known (a push names it; a manual build learns nothing)
	image_tag     TEXT,                                -- serverdock.invalid/s<service>:b<number>
	image_id      TEXT,                                -- sha256:... after the load
	deploy_id     INTEGER REFERENCES deploys(id) ON DELETE SET NULL,
	status_repo   TEXT,                                -- github owner/name to send commit statuses to (github trigger only)
	status_installation INTEGER,
	status_sent   TEXT,                                -- the last commit state sent (pending, success, failure, error)
	actor_kind    TEXT NOT NULL,
	actor_id      TEXT NOT NULL,
	created_at    TEXT NOT NULL,
	started_at    TEXT,
	finished_at   TEXT,
	UNIQUE(service_id, number)
) STRICT;
CREATE INDEX builds_job ON builds(job_id) WHERE job_id IS NOT NULL;
CREATE INDEX builds_deploy ON builds(deploy_id) WHERE deploy_id IS NOT NULL;

CREATE TABLE build_logs (
	build_id   INTEGER PRIMARY KEY REFERENCES builds(id) ON DELETE CASCADE,
	log        TEXT NOT NULL,                          -- redacted, cleaned, at most 256 KiB (the tail)
	truncated  INTEGER NOT NULL DEFAULT 0 CHECK (truncated IN (0, 1))
) STRICT;

CREATE TABLE webhooks (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	public_id     TEXT NOT NULL UNIQUE,                -- 24 hex, in the URL; never edited
	service_id    INTEGER NOT NULL UNIQUE REFERENCES services(id) ON DELETE CASCADE,
	secret        BLOB NOT NULL,                       -- sealed HMAC key
	created_at    TEXT NOT NULL,
	last_used_at  TEXT
) STRICT;

CREATE TABLE github_app (
	id              INTEGER PRIMARY KEY CHECK (id = 1),
	app_id          INTEGER NOT NULL,
	slug            TEXT NOT NULL,
	html_url        TEXT NOT NULL,
	client_id       TEXT NOT NULL,
	private_key     BLOB NOT NULL,                     -- sealed PEM
	webhook_secret  BLOB NOT NULL,                     -- sealed
	client_secret   BLOB NOT NULL,                     -- sealed
	created_at      TEXT NOT NULL
) STRICT;

-- Delivery ids already seen (webhook replay protection, plan 0007): kept in the
-- database so a restart forgets nothing, pruned lazily on insert (no timer), with a
-- quota per source (one generic webhook, or GitHub) so no source can crowd out another.
CREATE TABLE webhook_deliveries (
	source      TEXT NOT NULL,                         -- "github" or "hook:<public id>"
	delivery    TEXT NOT NULL,
	expires_at  TEXT NOT NULL,
	PRIMARY KEY (source, delivery)
) STRICT;
CREATE INDEX webhook_deliveries_expiry ON webhook_deliveries(source, expires_at);

-- The manifest flow's one-time state (at most one pending; ten minutes).
CREATE TABLE github_manifest_state (
	id          INTEGER PRIMARY KEY CHECK (id = 1),
	state_hash  TEXT NOT NULL,                         -- sha256 hex of the state sent to GitHub
	expires_at  TEXT NOT NULL
) STRICT;
