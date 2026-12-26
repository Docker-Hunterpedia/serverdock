-- TEMPORARY NUMBER: plan 0047 names this file 0032. 0031 is reserved for plan 0046 and the runner refuses a gap: RENUMBER AT THE MERGE.
-- 0031 (plan: 0032): web terminal, data explorer, logs for AI clients, push (docs/plans/0047).
-- Never edited once merged. Times are INTEGER unix seconds, as in 0003 and 0023.

-- One row per terminal. It is the trail: who, where, when, how it ended. Neither what was
-- typed nor what was shown is stored anywhere, because both contain secrets.
CREATE TABLE terminal_sessions (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	public_id     TEXT    NOT NULL UNIQUE CHECK (length(public_id) = 24),
	kind          TEXT    NOT NULL CHECK (kind IN ('container', 'host')),
	user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	session_ref   TEXT    NOT NULL,                        -- sessions.public_id; the session may be gone
	service_id    INTEGER REFERENCES services(id) ON DELETE SET NULL,
	target        TEXT    NOT NULL CHECK (length(target) BETWEEN 1 AND 200),  -- "shop/web", or the server account
	instance      TEXT    NOT NULL DEFAULT '',             -- plan 0043: "2", "worker.1"
	container_id  TEXT    NOT NULL DEFAULT '',
	exec_id       TEXT    NOT NULL DEFAULT '',             -- Docker's id, to ask whether the shell is gone
	state         TEXT    NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting', 'open', 'ended')),
	created_at    INTEGER NOT NULL,
	opened_at     INTEGER,
	ended_at      INTEGER,
	end_reason    TEXT CHECK (end_reason IN ('closed', 'exited', 'idle', 'time_limit', 'signed_out',
		'ended_by_admin', 'not_opened', 'container_stopped', 'connection_lost', 'panel_restarted', 'failed')),
	-- 1: ServerDock could not confirm that the shell in the container is gone.
	may_still_run INTEGER NOT NULL DEFAULT 0 CHECK (may_still_run IN (0, 1)),
	CHECK ((state = 'ended') = (ended_at IS NOT NULL)),
	CHECK ((state = 'ended') = (end_reason IS NOT NULL)),
	CHECK (state <> 'open' OR opened_at IS NOT NULL),
	CHECK (kind = 'container' OR (service_id IS NULL AND container_id = '' AND exec_id = '' AND may_still_run = 0))
) STRICT;

-- The read-only account the explorer uses. The password is sealed with
-- AAD "database_readers/<service_id>/password_enc". No row: the explorer is off.
CREATE TABLE database_readers (
	service_id   INTEGER PRIMARY KEY REFERENCES databases(service_id) ON DELETE CASCADE,
	account      TEXT    NOT NULL CHECK (account = 'serverdock_reader'),
	password_enc BLOB    NOT NULL,
	created_by   INTEGER REFERENCES users(id) ON DELETE SET NULL,
	created_at   INTEGER NOT NULL
) STRICT;

-- 1: the account could only be shut (it can no longer sign in), not removed: the page
-- says so until the account is made anew or removed.
ALTER TABLE databases ADD COLUMN reader_kept INTEGER NOT NULL DEFAULT 0 CHECK (reader_kept IN (0, 1));

-- Logs for AI clients: a read token, made for it, for named projects only. No row in
-- token_log_projects means that the token reads no logs.
ALTER TABLE api_tokens ADD COLUMN can_read_logs INTEGER NOT NULL DEFAULT 0
	CHECK (can_read_logs IN (0, 1) AND (can_read_logs = 0 OR scope = 'read'));
CREATE TABLE token_log_projects (
	token_id   INTEGER NOT NULL REFERENCES api_tokens(id) ON DELETE CASCADE,
	project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	PRIMARY KEY (token_id, project_id)
) STRICT, WITHOUT ROWID;
CREATE INDEX token_log_projects_project ON token_log_projects(project_id);
-- 1: the token that asked could read logs. Kept with the request, because its row goes.
ALTER TABLE change_requests ADD COLUMN reads_logs INTEGER NOT NULL DEFAULT 0 CHECK (reads_logs IN (0, 1));

-- The panel's push identity (VAPID), made at the first subscription. AAD "push_keys/1/private_enc".
CREATE TABLE push_keys (
	id          INTEGER PRIMARY KEY CHECK (id = 1),
	public_key  BLOB    NOT NULL CHECK (length(public_key) = 65),
	private_enc BLOB    NOT NULL,
	created_at  INTEGER NOT NULL
) STRICT;

-- One browser on one device. sub_enc holds the address and both keys of the subscription,
-- because whoever has the address can use it. AAD "push_subscriptions/<public_id>/sub_enc".
CREATE TABLE push_subscriptions (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	public_id     TEXT    NOT NULL UNIQUE CHECK (length(public_id) = 24),
	user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	session_ref   TEXT    NOT NULL,                        -- the session that last confirmed it
	endpoint_hash BLOB    NOT NULL UNIQUE CHECK (length(endpoint_hash) = 32),
	sub_enc       BLOB    NOT NULL,
	provider      TEXT    NOT NULL CHECK (provider IN ('google', 'apple', 'mozilla', 'microsoft')),
	origin        TEXT    NOT NULL,                        -- the panel address it was made on
	label         TEXT    NOT NULL CHECK (length(label) BETWEEN 1 AND 60),
	show_names    INTEGER NOT NULL DEFAULT 0 CHECK (show_names IN (0, 1)),
	created_at    INTEGER NOT NULL,
	last_ok_at    INTEGER,
	last_error    TEXT CHECK (last_error IN ('unreachable', 'refused', 'busy', 'rejected_key')),
	last_error_at INTEGER,
	-- Since when nothing but errors: set by the first error after a success, cleared by a
	-- success. The daily run deletes by it.
	failing_since INTEGER,
	CHECK ((last_error IS NULL) = (last_error_at IS NULL)),
	CHECK ((last_error IS NULL) = (failing_since IS NULL))
) STRICT;
CREATE INDEX push_subscriptions_user ON push_subscriptions(user_id);

-- When an alert last reached a phone. Kept apart from last_sent_at, so that a push never
-- stops the retry of a failed mail, and a failed mail never makes the phone buzz again.
ALTER TABLE alerts ADD COLUMN push_sent_at INTEGER;

-- The apps whose alerts go to a channel, a JSON array of service ids, beside projects_json.
-- NULL in both: every alert. A list whose entries are all gone, or that cannot be read,
-- still limits the channel.
ALTER TABLE notify_channels ADD COLUMN services_json TEXT CHECK (services_json IS NULL OR json_valid(services_json));
