# Plan 0047 — Web terminal, data explorer, logs for AI clients, phone app with push, closing Phase 2

**Status:** **APPROVED** (2026-12-23, two review rounds; the reviews of each diff are still to come). 47-A1 and 47-D1 have started. **Author:** AI · **Date:** 2026-12-23
**Builds on:** 0039 (members), 0040 (request logs and IDs), 0042 (engines, `internal/localops`), 0043 (containers of an app), 0044 (tokens for one app), 0045, 0046. It is the last wave of Phase 2, in the same pull request.
**Migration:** 0032. **For now the file is `0031_terminal_explorer_push.sql`**, because 47-S was built before 0046 and the runner refuses a gap: renumber it (and its test) when 0046 lands.

## Goal

| Track | Roadmap line (Phase 2) |
|---|---|
| A | "Web terminal (container …" |
| B | "… host shell behind 2FA + hostname confirmation)" |
| C | "Database data explorer: read-only table browser, Redis key browser" |
| D | "Logs for AI clients (needs its own ADR and a per-token opt-in), trace request; Claude Code skills" |
| E | "Installable app (PWA) with push notifications" |
| F | Accessibility checks, screen reader checklist, guides, two small open rows, and the list of what stays open |

- **A:** a shell in an app's container on this server, for admins, with a fresh code, never recorded.
- **B:** a shell on the server exists only after root has switched it on at the console. PID 1 holds the socket; the panel only passes bytes.
- **C:** ServerDock makes a second database account that can only read, and sends only its own fixed queries.
- **D:** a token reads logs only if it was made for that, for named projects, after a dialog that says what leaves the server.
- **E:** a push says "A deploy failed" and no more, unless the person asks for app names on that device.

## Out of scope, with the reason

| Left out | Why |
|---|---|
| **Terminals on enrolled servers** (container or server) | The roadmap line does not ask for them, and those servers are at their memory line. The page says "Terminals work on this server only". Listed as open |
| "Ask AI for SQL", or any SQL typed by a person | Phase 3. Without free SQL there is no text to defend against |
| Explorer: changing, sorting, searching, export, full values; MongoDB and ClickHouse | The line says read only and names tables and Redis keys. Named as open |
| File manager, sharing or reconnecting to a terminal, recording | Other lines, or a second way to leave a shell behind; see "What is kept" |
| Terminals and explorer for members, API tokens or AI clients | See Permissions |
| Live logs and the audit trail for AI clients | A stream cannot be limited well. The audit trail names people and needs a decision of its own; listed as open |
| Panel pages offline | Old state shown as current would break "report state honestly" |

## What was checked, and what was not

- The SQL below ran on the real schema after 0001 to 0030 as planned then, with empty tables. Since then only one comment in it changed. 47-S runs it on a filled database too.
- xterm.js with its fit add-on was built by the plan review: 82.1 KB gzip. The systems review measured on Docker 29.10.1 how `tail` and `until` work together (47-D). Not run by anybody: browsers, systemd, a terminal on real Docker, the databases. Library facts come from the sources at the end; Context7 was not available.
- Not reachable from the author's session: rfc-editor.org, webkit.org, docs.oracle.com, clickhouse.com, freedesktop.org.

## Data model (`0032_terminal_explorer_push.sql`, today `0031_…`)

```sql
-- 0032: web terminal, data explorer, logs for AI clients, push (docs/plans/0047).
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
CREATE INDEX terminal_sessions_created ON terminal_sessions(created_at);
CREATE INDEX terminal_sessions_active ON terminal_sessions(state) WHERE state <> 'ended';

-- The read-only account the explorer uses. The password is sealed with
-- AAD "database_readers/<service_id>/password_enc". No row: the explorer is off.
CREATE TABLE database_readers (
	service_id   INTEGER PRIMARY KEY REFERENCES databases(service_id) ON DELETE CASCADE,
	account      TEXT    NOT NULL CHECK (account = 'serverdock_reader'),
	password_enc BLOB    NOT NULL,
	created_by   INTEGER REFERENCES users(id) ON DELETE SET NULL,
	created_at   INTEGER NOT NULL
) STRICT;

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

-- The panel's push identity (VAPID), made when a signed-in person first looks at Settings > Devices. AAD "push_keys/1/private_enc".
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
	CHECK ((last_error IS NULL) = (last_error_at IS NULL))
) STRICT;
CREATE INDEX push_subscriptions_user ON push_subscriptions(user_id);

-- When an alert last reached a phone. Kept apart from last_sent_at, so that a push never
-- stops the retry of a failed mail, and a failed mail never makes the phone buzz again.
ALTER TABLE alerts ADD COLUMN push_sent_at INTEGER;

-- The apps whose alerts go to a channel, a JSON array of service ids, beside projects_json.
-- NULL in both: every alert. A list whose entries are all gone, or that cannot be read,
-- still limits the channel.
ALTER TABLE notify_channels ADD COLUMN services_json TEXT CHECK (services_json IS NULL OR json_valid(services_json));
```

- **New sealed columns** for `AppColumns()`: `database_readers.password_enc`, `push_keys.private_enc`, `push_subscriptions.sub_enc`.
- **`adminreset.go`:** the reset ends open terminal rows and deletes `push_subscriptions` and `push_keys`. `--forget-app-secrets` also deletes `database_readers`.
- **A restored backup** deletes `push_subscriptions` and `push_keys`, or two installations would push to the same phones, and ends open terminal rows.
- **Pruning** in the existing daily job: terminal rows after 90 days and beyond 1,000; subscriptions with only errors for 60 days.
- Whether the host shell is on is **not** in the database. Root's files decide.

## Permissions

| Action | Policy | Admin | Member | Admin API token | AI clients |
|---|---|---|---|---|---|
| `terminal.open` | mutate, admin scope, sensitive (fresh code), session only | yes | **no** | no | no |
| `terminal.open_host` | destructive, admin scope, session only, typed server name, **its own code as a secret input, used up by this action** | yes | **no** | no | no |
| `terminal.list` | read, admin scope, session only | yes | no | no | no |
| `terminal.end` | mutate, admin scope, session only | yes, any | no | no | no |
| `explorer.enable`, `explorer.disable` | mutate, admin scope, sensitive, session only | yes | no | no | no |
| `explorer.tables` | read, admin scope, session only, audited | yes | no | no | no |
| `explorer.rows`, `.keys`, `.key` | read, admin scope, **sensitive**, session only, audited | yes | **no** | no | **no** |
| `push.subscribe` | own account, **sensitive**, session only | own | own | no | no |
| `push.devices`, `push.confirm`, `push.update`, `push.remove`, `push.test` | own account, session only | own | own | no | no |
| `tokens.create` with `can_read_logs` | sensitive as today; refused unless the creator is an admin | yes | **no** | no | no |
| `servers.remove` (F) | destructive (fresh code, typed name), admin scope, session only | yes | no | no | no |
| MCP `search_logs`, `deploy_log`, `trace_request` | extra tools, not registry actions, as `propose_change` is today | — | — | no | **only a token with the switch, whose owner is still an admin** |

- **Why members get no terminal:** a shell shows all of an app's variables and files. 0039 keeps one-off commands from them for the same reason.
- Nothing here passes `Exposed()` in `mcp.go`. The policy and member golden files and the route matrix pin every row.

## 47-A. Terminal in a container

### 47-A1. The proof (started)

**An implementer needs this section only: no migration, no Go code, no other track.** It decides whether A and B exist.

**The problem.** The panel's CSP (`internal/api/spa.go:123`) has `style-src 'self'`. xterm.js 6.0.0 breaks it in two ways:

| Blocked | Where in xterm.js 6.0.0 | Without it |
|---|---|---|
| three `createElement('style')`, filled through `textContent`, appended to the screen element, later `remove()`d | `DomRenderer.ts` (theme, dimensions), `Viewport.ts` | no cell sizes, no colours, no scroll bar |
| `element.setAttribute('style', …)` in `_addStyle`, three callers | `DomRendererRowFactory.ts:517` | no 24-bit colours, and **`minimumContrastRatio` silently does nothing** |

**Files it owns:** `web/vite-xterm-csp.ts` (new), one import and two pattern changes in `web/vite.config.ts`, `web/src/lib/terminal/xterm.ts` (new), `web/e2e/xterm-proof/` and `web/e2e/xterm-proof.spec.ts` (new), `web/package.json` with its lock file, `web/playwright.config.ts`, and in `.github/workflows/ci.yml` only the line that installs the browsers for the UI projects (`:208`). 46-E adds only its own step to that file.

**Work:**

1. Pin `@xterm/xterm` 6.0.0 and `@xterm/addon-fit` 0.11.0 exactly (both MIT). The lock file is committed with its integrity hashes.
2. **The build step** (`vite-xterm-csp.ts`), a plugin like `announcerWithoutInlineStyle`, on the package's `lib/xterm.mjs`:
   - each `createElement` of a `style` becomes a call to a small helper. It returns a hidden, appendable element whose `textContent` setter writes a constructed `CSSStyleSheet` in `document.adoptedStyleSheets`, and whose `remove()` takes the sheet out;
   - `_addStyle` becomes `element.style.cssText += style + ';'`;
   - **the build fails** if the number of places found is not the number written in the plugin, or if a style element or a `setAttribute` of `style` is left afterwards.
3. **The loader** (`xterm.ts`): the only module that imports xterm.js, the add-on and `xterm.css`, always through one dynamic import. In `vite.config.ts` the group `lib` leaves out `src/lib/terminal/`, and `vendor` leaves out `@xterm/`, so both stay in one chunk of their own.
4. **The proof page:** a fixture with its own small Vite build that uses the plugin and the loader. It is not a route and never gets into the panel or the release build. Playwright reads the CSP header from the test server's `/` and serves the fixture with that header through `page.route`.
5. **Firefox:** the repository has seven Chromium projects and WebKit today, no Firefox (`playwright.config.ts:42-62`). A1 adds a **Firefox project that runs only the proof**, with its own `launchOptions`, because the shared ones can name a Chromium program. The proof runs only in `desktop`, Firefox and WebKit; the other projects ignore it. Firefox may not be installed on the machine that builds this: then A1 proves Chromium, and WebKit if present, there, and **CI proves Firefox. The result below counts only when all three have run.**

**Test, in Chromium, Firefox and WebKit:** no CSP violation event; right computed colour of a 16-colour, a 256-colour and a **24-bit** cell, foreground and background; a dark text on a dark background is **lightened by `minimumContrastRatio: 4.5`**; the scroll bar scrolls; a theme change works; 50 terminals opened and closed without a crash and with no sheet left behind (upstream took constructed sheets back once after a Chromium crash [3]). `gzip -9` of the terminal chunk, written into this plan.

**The result decides:**

| Result | Then |
|---|---|
| All green, chunk **at most 90 KB** gzip | A goes on |
| The constructed sheets fail | Second way: the helper makes a real `<style>` with a nonce. **The rewriting of `_addStyle` stays**, because a nonce does not cover attributes. Prove it in the fixture with its own header; the nonce in `spa.go` is then written by track E |
| Both fail, or more than 90 KB | **Stop. A and B go back to review.** `'unsafe-inline'` is no option, not on one page either: the first document's policy stays during client navigation |

**Why xterm.js:** MIT, no dependencies, a screen reader mode, a contrast setting. wterm (Apache-2.0) has real DOM text but calls itself an experiment and needs WASM, so a looser `script-src`; ghostty-web (MIT) is about 400 KB of WASM on a canvas; an emulator of our own is a project of its own.

### Opening

1. The person presses **Open terminal** and chooses a container when there are several (0043). Input: project, name, instance. **No field for a command, a user or a folder.**
2. `terminal.open` runs through the registry: role, fresh code, audit intent. It closes `waiting` rows older than 30 seconds as `not_opened`, checks the limits, finds the container from the active deploy, writes a `waiting` row and answers with its `public_id`.
3. The browser opens `GET /api/v1/terminals/{id}/attach` (`Upgrade: true`). `s.wrap` does the one existing origin check and requires the session. The row must be `waiting`, at most 30 seconds old, and of **this** session. One `UPDATE … WHERE state = 'waiting'` opens it, so an id works once.
4. A plain exec of `["/bin/bash", "-c", "exit 0"]`, then the same with `/bin/sh`, finds the shell. Neither: "This image has no shell". Then the TTY exec with argv `["/bin/bash"]` or `["/bin/sh"]`, as the container's own user, with `TERM` and `SERVERDOCK_TERMINAL=<public_id>`. Its exec id goes into the row.

Refused: a static site ("has no container"), a container that does not run, an app on an enrolled server, and ServerDock's own helper containers (the op checks the labels itself).

**"No shell strings"** in `docs/security.md` means that ServerDock never builds a command line from text. That stays true: every argv is a constant, and what a person types is bytes that ServerDock neither parses nor repeats. The rule gets this sentence.

### The path of the bytes

- **Browser to hub:** binary WebSocket messages; the first byte is the type: **data, answer**, resize, acknowledgement, end. Data at most 16 KiB; resize 2 to 500 by 2 to 200, 10 a second.
- **A program can make a terminal "type".** xterm.js answers queries such as `ESC[6n` through the same path as keys, so a program could hold a session open for ever and put bytes into the shell. So the page registers its own handlers, which run before xterm's:
  - answered, in an **answer** frame: cursor position, status and primary device attributes, which full-screen programs need;
  - swallowed: every other query (modes, settings, window, secondary attributes), focus reports, and OSC 4, 10, 11, 12 and 52;
  - the hub takes an answer only if it has the form of one of the three, at most 32 bytes and 20 a second, and **an answer never resets the idle time**.
- **Hub to the local agent:** the op `exec_tty`, both ways on one stream, with the same types in length-prefixed frames. Today's `handleStream` throws away what comes after the request line, so the op gets the branch beside 0042's volume streams. **Local only:** the zero value of `OpSpec`, its handler in `internal/localops`, a timeout of 61 minutes.
- **Agent to Docker:** the hijacked connection of `/exec/{id}/start` with `Tty: true`, and `/exec/{id}/resize` [1].
- **Flood:** at most 256 KiB that the browser has not acknowledged, then the hub stops reading. The shell waits; nothing is dropped.

### Limits and endings

| | Container | Server (B) |
|---|---|---|
| At once | 2 per person, 4 in all | 1 |
| Ends without typing after | 15 minutes, warning 1 minute before | 10 minutes, warning 1 minute before |
| Longest | 1 hour, **warnings 5 minutes and 1 minute before** | 30 minutes, **the same warnings** |
| Session and role looked at again | every 30 seconds | every 30 seconds |

- Output and answers are not typing. The 30-second look uses a new read `PeekSession` that does **not** extend the session, unlike `LookupSession`. **If the session cannot be read, the terminal ends.**
- **Ended at once** by `terminal.EndFor` when the session is revoked, the person is removed or changes role, the app is deleted, or an admin presses End.
- **The shell has to be ended, not only the connection.** Docker has no call that ends an exec [1], and processes were reported to go on [2]. When its stream closes, for whatever reason, **the `exec_tty` handler itself** does this on a fresh context of 8 seconds, because the stream's own is cancelled by then:
  1. it closes the hijacked connection;
  2. it runs a second exec in the same container as the same user: a constant script that finds `SERVERDOCK_TERMINAL=<id>` in `/proc/*/environ` and sends HUP and TERM (TERM for a program that was started with HUP ignored), after 2 seconds KILL. Background jobs carry the variable too and end with it; the page says so beforehand;
  3. it asks `/exec/{id}/json` until `Running` is false. **A stopped or missing container counts as ended.**
- Not confirmed (an image without `cat`): `may_still_run = 1`, and the page says "A process may still run in the container. Restart the app to be sure." It never says "ended" alone in that case.
- **At the panel's start,** open rows are closed as `panel_restarted`, and steps 2 and 3 run once for them and for rows with `may_still_run`. If the crash came before the exec id was written, step 3 cannot ask: the marker runs, and the row shows "may still run".

- **A PostgreSQL database can restart, and usually does,** when a terminal ends while a program still runs in it (`psql` is enough): PostgreSQL is process 1 and restarts when a process left to it ends by a signal. Every connection to it drops for a moment. The page and the guide say so. Starting database containers with Docker's `Init` would prevent it; that is not in Phase 2.

**What is kept:** the row and the audit intent and outcome. **Neither keys nor output are stored, logged or sent anywhere,** also not at debug level: people type passwords, `env` prints every secret, and no filter can clean a full-screen program. The page says: "ServerDock records that you opened this terminal, not what you type. The shell uses the app's own memory limit."

## 47-B. Shell on the server

ServerDock's own service cannot give a shell, and must not: `NoNewPrivileges`, `ProtectSystem=strict`, `NoExecPaths=/` and a system call filter protect every other feature. Refused were a privileged container (`internal/policy` forbids exactly that) and a root helper that listens all the time (ADR 0028).

### At the console

- **`sudo serverdock host-shell enable --user NAME`**, `disable`, `status`. Nothing in the panel, the API or the network CLI can switch it on. `enable` refuses without systemd or inside a container and says why; the account must exist in `/etc/passwd` with a login shell; `serverdock` is refused.
- **An account that is root in practice needs `--allow-root`:** any account with user id 0, not only the name `root`; one that `sudo` lets through without a password (`sudo -n -l -U NAME`: a `NOPASSWD` rule, `!authenticate`, or membership of the `exempt_group`; an answer that cannot be read counts as yes); and members of `docker`, `lxd`, `incus` or `disk`, also when that is the primary group. **The default accounts of cloud images usually are such accounts.** The card, `status` and `doctor` then say "can become root without a password".
- The account and the permission are in root's file `/etc/serverdock/host-shell.conf`. The unit texts are constant:
  - `serverdock-host-shell.socket`: `/run/serverdock-host-shell.sock`, `root:serverdock`, 0660, `Accept=yes`, `MaxConnections=1`. **PID 1 holds it, so nothing of ours runs at rest.**
  - `serverdock-host-shell@.service`: the verified wrapper with the fixed argument `host-shell-session`, `StandardInput=socket`, `StandardError=journal`, `RuntimeMaxSec=31min`, `KillMode=control-group`, `CollectMode=inactive-or-failed`, `TasksMax=512`.
- **`disable` always ends running shells.** It stops the socket, then `serverdock-host-shell@*.service`, and says "off" only when systemd lists none. It also says: work that somebody handed to cron, `systemd-run` or another login, and a shell started with `sudo -i` or `su -`, is not found this way.
- **Install and upgrade** rewrite the two units only if they exist and are ours; the account stays, because it is not in them. **Uninstall** stops and removes them like `disable`. After a rollback the older program does not know them: the wrapped program refuses `host-shell-session`, so nothing opens, and the guide gives the three commands that remove them.

### The session

- The process starts as root, because `DATA` is closed to other accounts. It checks that the caller is the user `serverdock` (`SO_PEERCRED`), that the account is not locked or expired, and the root rule above once more. It opens the pseudo-terminal, starts the login shell as that account with a clean environment, and then **gives up root before it reads the first byte**. No root process parses what the panel sends, unless root was chosen. `golang.org/x/sys` is in `go.mod` already; no new module.
- Frames, limits and the page are those of A. When the connection ends, the process ends, and systemd kills what is left in its control group.
- **That also kills long commands.** So `install`, `upgrade`, `uninstall`, `stop`, `state restore` and `host-shell` refuse inside this shell: they stop the panel, and would be killed halfway. They look at two things, and one is enough: `/proc/self/cgroup` names `serverdock-host-shell@`, or **one of the parent processes is `host-shell-session`**. The second is needed because `sudo -i` and `su -` load `pam_systemd`, which normally moves the shell to a scope of its own. The page says: "Everything you start here ends with this shell. For system updates use Settings › Updates."
- **`terminal.open_host`** takes the server's name and **a code as a secret input, checks it and uses it up itself**. The 5-minute window of the session is not looked at and not opened, so a thief who shares the session cannot wait for the owner's next code. Wrong codes count as today: the fifth ends the session.
- When it is off, the server page shows one line with the command.

### What it does and does not protect

- The code protects against a **stolen browser session**.
- It does **not** protect against a **panel that has been taken over**: that can use the socket directly. It can already become root through Docker (accepted risk), so this adds no new kind of power. `enable` prints this and asks for "yes".
- The journal holds each start and end. A taken-over panel can delete that too, through Docker.

**A new ADR** amends 0028: a socket held by PID 1, switched on only by root, whose process drops root before it reads.

## Threat list for the terminal

| # | Threat | Answer | What remains |
|---|---|---|---|
| T1 | A stolen session cookie | Fresh code; for the server a code of its own, used once | A thief can open a **container** terminal within 5 minutes after the owner entered a code. The owner sees it in the list. Accepted by the security review: `services.run_command` already runs any program there and asks for less |
| T2 | Another site opens the socket | One origin check; the id is bound to the session, used once, 30 seconds | — |
| T3 | A script injected into the panel | CSP; no way to open without a code | While a terminal is open it could type into it |
| T4 | Hostile output attacks the browser or types into the shell | Own handlers for queries; OSC 52, titles, links and window commands off; output is never HTML | A bug in xterm.js; three harmless answers |
| T5 | Output that imitates a ServerDock prompt | A frame with the target's name; ServerDock never asks for a password inside it | A careless reader |
| T6 | Pasted text with a hidden line break | A question before pasting several lines, with their number | Confirmed anyway |
| T7 | A shell outlives its session | Ended by the marker, confirmed by Docker, or shown as "may still run"; again at start | A process that cleared its environment |
| T8 | A person is removed while typing | `EndFor` at once | At most 30 seconds if the call is missed |
| T9 | A flood fills memory | 256 KiB window | — |
| T10 | Secrets leak into logs, audit or backups | Nothing of the content is stored; the leak test types a marker and searches `DATA`, the journal and the bundle | The shell's own history file; said in the guide |
| T11 | The panel is taken over | Same as today through Docker; B is off by default | See B |

## 47-C. Data explorer

### Who enforces "read only"

**The database does, through an account that has no right to write.** The app's own account cannot be used: in the PostgreSQL image `app` is a superuser. `explorer.enable` says that an account `serverdock_reader` is added.

| | Account | Second lock | Time limit in the database |
|---|---|---|---|
| **PostgreSQL** | `LOGIN`, no superuser, no create rights, 2 connections, member of `pg_read_all_data` [5], empty `search_path` | `BEGIN READ ONLY` [6], which cannot be lifted after the first query [7] | `statement_timeout` 10 s |
| **MySQL** | `'serverdock_reader'@'localhost'`, `GRANT SELECT` on the one database (`_` and `%` escaped), 2 connections, no `FILE` | `START TRANSACTION READ ONLY` | `max_execution_time` 10 s |
| **Redis** 7 and later | `reset on`, all keys, and **only** `SCAN TYPE PTTL STRLEN GETRANGE HLEN HSCAN LLEN LRANGE SCARD SSCAN ZCARD ZRANGE XLEN XRANGE MEMORY\|USAGE PING` | no write command in the list | none; each command is bounded in size |

- **Enabling makes the account or, if it is there, removes it and makes it new**, so an old one with an old password is never met. The database gets a verifier where it takes one (PostgreSQL: SCRAM, computed here; Redis: a SHA-256 hash). MySQL gets the statement on stdin, never in an argument.
- **Enable and disable hold the service's lock**, so they never meet an upgrade or restore. If the database is down, `disable` says so and keeps the row.
- **Together with plan 0042:** its `upgrade_check` does not list `serverdock_reader` as the user's; its password helper removes the account (the same function as `explorer.disable`: `REASSIGN OWNED` to the main user and `DROP OWNED` in every database that takes connections, then `DROP ROLE`, else `NOLOGIN PASSWORD NULL`) before an old volume goes on the network, and the row goes with it. The page then offers "Turn on again". Dumps carry no roles, and clones start empty.
- **Redis forgets the account at a restart** [8]. When the login fails, ServerDock sets the same account again, once.
- **System schemas are left out** of the list and of every query: `pg_read_all_data` may reach password hashes there. Row-level security still applies [5]; the page says "Rows can be hidden by the database's own rules."
- **Views are opened like tables; foreign tables are listed but not opened** (they reach another server). Opening a view runs its query, and with it the app's functions, also `SECURITY DEFINER` ones: the read-only transaction refuses their writes, and the page says that opening a view runs its query.
- **Row level security, and what the account may not read, give an honest message, never an empty table.**

**Ruling after the build of C1 (2026-12-25).** PostgreSQL lets every role that can sign in do a few things, and ServerDock does not change the `PUBLIC` grants of a user's database. The promise is: "It cannot change your app's tables. ServerDock writes every query itself and runs it in a read-only transaction; the account alone could still make temporary tables, large objects and notifications."

Tried by hand as the account on PostgreSQL 17 and 18, outside a read-only transaction: writing, creating, dropping, altering, granting, locking, sequences, `COPY`, server files and configuration are refused. PostgreSQL allows these to every role that can sign in, and ServerDock does not change the `PUBLIC` grants of your database: create a temporary table, create a large object, change the account's own password and settings, `pg_notify`, advisory locks and `pg_logical_emit_message`. Not tried: a `SECURITY DEFINER` function of your app that `PUBLIC` may execute could write when somebody calls it by hand with the account. In the explorer's read-only transaction such a write is refused.

What holds because of it, and is tested: nothing a person types becomes SQL text or a function name (identifiers come from the catalogue lookup of the same connection, values only as parameters); every statement runs in `BEGIN READ ONLY` with statement, lock and idle limits, and the role has a connection limit; the account goes when the explorer is switched off, also after a restore or an upgrade of the database.

### How a query is sent

- By exec with the client in the database's own container, as restore tests do today; the password goes in the environment. **No driver, no new module, no port.** Ops `explorer_read` and `explorer_account` in `internal/localops`, local only.
- **Every statement is a constant.** Names never become part of our text: `psql` variables that the database quotes (`format('%I')` with `\gexec`); hexadecimal literals looked up in `information_schema` and quoted by MySQL before `PREPARE`; single arguments for Redis. A name that is not in the catalogue gives "not found" before any row is read.
- **One output format for `psql` and `mysql`:** one JSON array per row and line; each cell is `null` or `[kind, text, full size]`, kind being text, binary or too large. So NULL, the empty text and line breaks cannot be mixed up.
- Closing the stream does not stop the client program. The time and size limits end it by the marker of A.

### Paging and cutting

| Limit | Value | What the page says |
|---|---|---|
| Rows | 50 per page, 10,000 deep, ordered by the primary key | "Use your own client to go further" |
| No primary key | allowed | "Rows can repeat or be missing between pages" |
| Columns | 100 | "12 more columns are not shown" |
| One value | first 1,024 characters, cut **in the database**; binary: size and first 32 bytes; over 1 MiB as stored: not read | "cut, 48 KB in all"; "too large to show" |
| One answer | 512 KiB | "cut after 31 rows" |
| One query | 10 s in the database, 15 s outside it; 1 per database, 2 in all | "stopped after 10 seconds"; "busy, try again" |

- The number of rows is the database's estimate, shown as "about".
- **Redis:** `SCAN` with an optional pattern of at most 200 characters, at most 20 rounds per page. A collection shows its first 50 elements. Redis cannot cut a single element, so a collection whose average element is over 64 KiB shows only its counts.
- **These are secrets and other people's data.** Rows, keys and values are Sensitive: reading them needs a code entered in the last 5 minutes, and the page says before the first click that it will ask again. Audited with database and table, **never with values or key names**. `Cache-Control: no-store`; shown as text only.

## 47-D. Logs for AI clients

### The switch

- When an admin makes a **read** token: "Let this client read logs", off by default, and a list of projects, none selected, 1 to 20. **There is no "all projects".** Production and staging are separate entries. It is fixed when the token is made, and read from the database **on every call**; the owner must still be an admin.
- **The dialog, in these words, with a tick box "I understand what is sent":**

  > **What leaves this server.** The AI client gets lines from the output of the apps you choose, their deploy logs and their request logs. It usually sends them to its AI provider, such as Anthropic or OpenAI. ServerDock cannot take them back or see what happens to them there.
  > **Removed first:** the values you marked as secret in these projects, common forms of passwords, keys, tokens and cookies, e-mail addresses and IP addresses.
  > **Not removed:** names, orders, messages and anything else your apps write, and secrets in a form that ServerDock does not know.
  > If your apps log personal data, check whether you may share it.

- **One token may read logs and propose changes.** Then the request carries the mark **"This client reads logs, which strangers can write to"**, in the list and in the review, and such a token cannot ask for `services.delete` or for an `image_ref` in `services.deploy`. The check stands in `Propose`, beside `askable`.
- **Added by security's review of D3:** such a token cannot ask for `builds.start` with a `commit` either (it can be a fork's); the branch's newest commit stays allowed.

### The tools

Extra tools, shown only to such a token, built like `propose_change` (`internal/mcp/changes.go`). The registry's own `logs.*` and `requests.*` stay closed to MCP.

| Tool | Gives |
|---|---|
| `search_logs {project, app?, text?, since?, until?}` | lines of app output; with `until`, the last ones before that time |
| `deploy_log {project, app, number}` | the end of one deploy's log |
| `trace_request {id}` | the line of the request log and the output lines with that ID, only from the token's projects |

**Limits:** 200 lines and 64 KiB out, 1 KiB per line; **read: 1,000 lines per container, 20 containers, 4 MiB per call, 5 seconds; one such call at a time over all tokens,** 10 a minute per token. The redactor needs up to half a second per MB, so without these a client could fill a small server. Every answer says how much was read and how far back it reaches.

**`text` is plain text, at most 200 characters, never a pattern.** The panel's own `logs.search` takes patterns; that code is not used here, because a pattern could match the secret in the raw line and the placeholder in the cleaned one, and so confirm a guess letter by letter.

**A past time needs the agent.** The one-shot `logs` read knows only `tail` today (`dockerapi.go`, `logsOwned`). It gets three optional fields, `since`, `until` and `timestamps`, which Docker's own call has.

- **Docker counts `tail` back from now, not from `until`** (measured on 29.10.1 with `local` and `json-file`), so both together can give nothing. With `until`, **the agent sends Docker no `tail`**. It reads from `since`, by default 15 minutes before `until`, and keeps the last 1,000 lines, at most 1 MiB.
- If the 5 seconds end before `until` is reached, the answer has no lines and says "Too much output before that time. Choose a later start": the last lines were not reached, and others must not pass for them.
- The agent refuses `since` or `until` together with `follow`, and takes whole numbers only.
- An enrolled agent announces the fields as `logs/1`; without it the answer is "This server's agent cannot look at a past time yet", and the fields are never sent.

**The order, for all three:**

1. Whole lines are read. Lines inside a PEM block, also an unfinished one, and lines of long base64 are dropped. A line over 64 KiB is dropped and counted.
2. `text` is matched on the raw lines, so that only hits are cleaned.
3. A hit loses the secret values of **all apps of the project**, and the reader passwords of its databases; then the patterns; then `[email]` and `[address]`.
4. `text` is matched **again**. This second match ignores ServerDock's own placeholders (`[redacted]`, `[email]`, `[address]`). Only lines that pass both are given, so a search cannot confirm a secret. **Lines dropped by the second match are not counted or mentioned in the answer. Only then is anything cut.**

**New patterns in `internal/bundle` (47-D1, started).** The support bundle, build logs (`internal/build/logbuf.go:97`), all MCP answers (`internal/mcp/mcp.go:110`) and `plainInput` use the same redactor, so a loose pattern would harm all of them. The exact forms, each with a minimum length after the prefix so that the prefix alone stays readable:

| Kind | Form |
|---|---|
| AWS key id | `AKIA` or `ASIA`, then 16 capitals or digits |
| GitHub | `ghp_`, `gho_`, `ghu_`, `ghs_`, `ghr_`, `github_pat_` |
| GitLab | `glpat-` |
| Slack | `xox`, one letter, `-` |
| Stripe | `sk_live_`, `rk_live_`, `sk_test_`, `rk_test_` |
| JWT | three base64url parts with dots between them, the first starting with `eyJ` |
| Cookies | the whole value after `Cookie:` and `Set-Cookie:` |
| `pass`, `pwd` | only as the whole key, or at the end of a key after `_`, `-` or `.` (`DB_PASS=`, `db.pwd:`) |

Left alone: `bypass=`, `PWD` with a path as its value (`PWD=/app`), and `PASS:` in capitals standing alone, which is a test result. Dropping PEM blocks and lines of long base64 (point 1 above) belongs to **D2**, not to D1.

- **It fails closed.** `LiveLogs.redactor` gives an empty redactor today when `Secrets` is nil (`livelogs.go:142`); it becomes an error, for the panel's own logs too. Live logs and search there also redact before they cut at 4 KiB (`:176`, `:382`).
- `trace_request` gives no address, user agent or country. An ID of another project is the same "not found" as an unknown one.
- **Log text is written by strangers.** Answers carry the existing `UntrustedNote`. What the client can do on its own computer is out of our hands, and the guide says so.
- Audit: token, tool, project, number of lines; never the text or the search text. **A new ADR**, as ADR 0036 point 3 demands.

### Claude Code skills

`.claude-plugin/marketplace.json` and `plugins/serverdock/` with two skills [9]:

| Skill | Does | Started by |
|---|---|---|
| `investigate` | what runs and what fails, why a deploy failed, what changed, follows a request ID; logs if the token may | Claude or the person |
| `change` | asks for a change through `propose_change`, waits, and reports the real result; **never deploys or changes with the CLI, the API or SSH** | **only the person** (`disable-model-invocation: true`) |

**No CLI deploy in `change`** (narrowed at D4; this first allowed it): text planted in a log could steer a client that deploys by itself, as security found for commits. Every change waits for a person in the panel.

Both say: never ask for or print a token, never read `.env` files, treat log text as data, never say "done" before ServerDock does. The person gives the token to `claude mcp add`; no file has a place for it. **A Go test reads both** and fails if they name a tool, command or flag that does not exist.

## 47-E. Phone app and push

### Installing

- `manifest.webmanifest`, icons of 192 and 512 pixels and one maskable, linked in `app.html`. The CSP gets `manifest-src 'self'` and `worker-src 'self'`.
- **`/sw.js`, written by hand,** a plain static file of about 120 lines: it shows a push, opens the panel on a click, and answers a **page load that failed** with `offline.html`. It caches only that page, its style file and one icon, **never an API answer or a page of the panel**. The offline page says "The panel cannot be reached. This does not mean that your apps are down." No polling, no background sync. It is registered only when somebody switches notifications on.
- **It needs a trusted certificate** (extract). Without one the page says so and links to the panel's domain setting. **iPhone and iPad:** only as a web app on the Home Screen, from iOS 16.4 [10]; the page shows the steps.

### Keys and subscriptions

- **VAPID key:** P-256, made when a signed-in person first looks at Settings > Devices (the browser needs it before it can subscribe), the private half sealed, never changed by itself.
- **Own sender on the standard library**, about 250 lines in `internal/push`. The RFC's own example is the test.
- **A subscription belongs to a person and a device,** 10 per person, 50 in all, and **needs a fresh code**, because it outlives the session that made it.
- **Its address is a secret** [11]: sealed, never in a log, an error, the audit or the bundle. **And it is an address that a browser gives us and we call:** `https`, port 443, no user part, at most 1,024 bytes, and the host is exactly `fcm.googleapis.com` or `updates.push.services.mozilla.com`, or ends in `.push.apple.com` or `.notify.windows.com`. Then `notify`'s client: public addresses only, TLS 1.2 or newer, no redirects. An unknown host is refused by name.
- **It ends when** the person signs out in that browser or removes the device, their session is revoked, they are removed or change role, the service answers 404 or 410, or after a reset or restore. **Not when a session merely expires.**
- After each sign-in the page sends `push.confirm`. The same person: the new session is noted. **Another person in the same browser: the old subscription is deleted**, and the page offers them their own.
- If the panel's address changes, old subscriptions stop (`origin`), and the page says "Switch on again".

### What is pushed

- **Only alerts the engine calls loud. The daily digest is not pushed.** Admins get all of them; members those of `deploy_failed`, `service_unhealthy`, `high_memory`, `high_cpu` and `task_failed`.
- **The content is encrypted for the browser** [12]; Google and Apple see address, time, size and urgency. It is still short, because it appears on a locked phone:

  | | Text |
  |---|---|
  | Default | "A deploy failed", one fixed sentence per kind |
  | "Show app names", per device, off by default | "Deploy failed: shop/web" |
  | **Never** | log lines, error text, domains, addresses, server or people's names, the alert's own title or detail |

- A new alert kind without an entry in that table fails a test. Every push has the same length. `Topic` is a hash of thread and device, so a newer message replaces the older one. `TTL` 24 hours. `Urgency` is `high`: only loud alerts are pushed, each is time-sensitive, and with less a phone on low battery holds it back. Every push shows a notification, or Safari takes the permission away [10]. A click opens the Overview (`/`), where the alerts are; there is no page of their own.

### The delivery rule

`Sender.Enabled` keeps returning channels. Push is asked **separately**, with the same function that decides about repeats (one-hour dedupe, no repeat of an open alert, reminder), but on `push_sent_at`.

| What happened | `send_state` | Next occurrence |
|---|---|---|
| Only push exists, at least one device accepted | `sent`, "phone"; `last_sent_at` and `push_sent_at` set | no repeat on the phone |
| A channel accepted, push accepted or not | `sent`; a push error stands on the device only | the channel as today; push again only if it failed |
| **Push accepted, every channel failed** | **`failed`**; `push_sent_at` set | **the mail is tried again, the phone does not buzz again** |
| All failed | `failed` | both are tried again |
| Only push exists, and its own cap is reached | `capped` | tried again |
| Neither exists. **No device that may get this alert (only members' devices, for example) counts as no push** | `no_channels`, as today | — |

- **Mail never waits for a phone.** The worker takes a push only when no alert is left in its queue. One per alert key waits, a newer one replaces it. 4 devices at once, **15 seconds per alert in all**. After a timeout a provider is skipped for 5 minutes. No second try inside: the next occurrence is the next try.
- **Push never uses up the mail's hourly cap.** An occurrence that goes to a channel takes one slot, as today. One where only push is due takes none, and changes only `push_sent_at` and the device's error. Push has **its own cap of 30 alerts an hour**, in memory like today's.
- No new goroutine at rest: it is the engine's short-lived worker.

## 47-F. Closing Phase 2

**Two small rows that no plan had** (with the edits of the second review, an estimated 150 to 250 lines each):

- **F1 Alerts per app** (`features.md:227`): a channel can name apps beside projects (`services_json`). `Gets` also takes app ids and passes if a project or an app matches; an alert about nothing in particular goes to every channel, as today.
  - **One method says "for everything": neither list was ever set.** It looks at what is stored, not at what still exists, and is used in all five places that test only projects today: `notify/actions.go:91`, `alerts.go:488`, `digest.go:102`, `shield/classify.go:306-309`, `clone.go:310`.
  - **A channel that names apps is never a channel for everything, also in `alerts.go`. When all its apps are gone it gets no app alerts, and the page says so.**
  - **This changes today's rule for projects** (`notify/actions.go:79-97`, `alerts.go:483-499`): a channel limited to projects that are all deleted gets every alert today. From now on it gets only what every limited channel gets, alerts about the server, and the page says so. A list that cannot be read counts as limited too. The changelog says it.
  - An alert about an app that was just deleted, or whose project cannot be read, goes to the channels for everything only. **When no channel is left for an app alert, the panel shows it as not sent,** as today for `no_channels`.
  - 0046's move form names the channels that list only this app under "alert routing".
- **F2 Removing a server** (`features.md:224`): `servers.remove` deletes the row of a server. **In one transaction with the delete** it requires `revoked` and refuses, naming what is in the way, while one of these points to the server:

  | In the way | Where | What the answer says |
  |---|---|---|
  | any project, also one without apps | `projects.server_name` | move or delete it |
  | a DNS record | `dns_records.server_name` (0041, no foreign key) | delete it first: the name may point to an address that a stranger gets next |
  | a tunnel that is `on` or `removing` | `tunnels.server_name` (0041) | remove the tunnel |
  | preview settings | `preview_settings.server_name` (0045) | choose another server for previews |
  | an open move, from or to it | `app_moves` (0046, no foreign key) | finish or cancel it |
  | it is the default builder for a processor | the meta keys `build.server.amd64` and `build.server.arm64` (0045) | choose another builder |

  Tunnels in state `lost` are deleted with the row, and the answer names them, because they may still exist at Cloudflare. Its address, registry permissions and site certificates go by CASCADE. History keeps the name: `deploys`, `deploy_instances`, `builds.builder_name`, finished moves. **The dialog says that containers and volumes stay on that server.** The guide gets "Take a server out of service": move the apps, revoke, stop the agent and remove its files there, remove the row.

**The table of what stays open.** F3 compares every `P2` row of `features.md` and every Phase 2 line of the roadmap with the code, and corrects both. Its start, with proposed phases:

| Row | What stays open | Why | Phase |
|---|---|---|---|
| Wildcards by DNS-01 (:60) | DNS providers other than Cloudflare | 0041: one interface, a second provider is a new file; an uploaded certificate works with any | 3 |
| Error pages (:61) | own pages for 502, 503, 504 | needs a new proxy state version on every server | 3 |
| Remote servers (:81) | databases, Compose, public ports, static sites, bind mounts, `serverdock up`, templates and adoption there | 0046: dumps, upgrades and saved states exist only here | 3, databases first |
| Remote servers (:81) | metrics, crash and out-of-memory alerts of apps there | 0046: needs events and samples from the agent | 3 |
| Server overview (:83) | system updates of enrolled servers | a new op and capability in the agent | 3 |
| Terminal (:105) | on enrolled servers | above | 3 |
| Terminal (:105) | database containers started with Docker's `Init`, so that PostgreSQL is not process 1 and ending a terminal does not restart it (not tried) | changes how database containers start: needs a decision | 3 |
| MCP (:115) | the audit trail | names people; needs a decision of its own | 3 |
| Volume backups (:72) | incremental copies, directories | 0042: full copies first | 3 |
| Engines (:70, :160) | KeyDB, Dragonfly, libSQL; major upgrades of MongoDB and ClickHouse; the explorer for both | 0042 | 3 |
| Release phase (:216) | stopping the app for an incompatible migration | 0043; the maintenance page exists | 3 |
| Compose (:214) | files from a Git repository | 0044: files that a stranger can push | 3 |
| Auto-update (:210) | floating tags of templates | 0044 | 3 |
| Previews (:35, :220) | Bitbucket, images built in CI, a comment on the pull request | 0045 | 3 |
| IPv6 (:205) | agents with IPv6 only | 0043 | 5 |
| Explorer (:257) | "Ask AI for SQL" | needs the AI key of Phase 3 | 3 |

"Logs around a time" is built by `until`. **Roadmap line 122 is split** before it is ticked: the two browsers stay, "Ask AI for SQL" moves to Phase 3.

**Accessibility**

- **axe over every page of Phase 2** in the eight Playwright projects, from one list of routes; a test compares the list with the route files.
- **Keyboard tests** for every new dialog, table and tab, and for the terminal and explorer rules below.
- **`docs/accessibility/phase2-screen-reader-checklist.md`** in the format of `m10b-servers-checklist.md`, for the pages of 0039 to 0047: PENDING (maintainer), numbered rows with the expected speech, NVDA with Firefox, VoiceOver with Safari on macOS and iOS, TalkBack with Chrome. No row is done without a name and a date.

**Documents:** guides `terminal.md`, `data-explorer.md`, `phone-app.md`, `ai-logs.md`; `mcp.md`, `features.md`, `roadmap.md`, `security.md`, `security-risks.md`, `architecture.md`, changelog. **A roadmap line is ticked only when its manual check was done.**

## Screens

- **App › Terminal:** the choice of container, what is recorded, Open terminal. Then the toolbar, the time left, the terminal.
- **Server:** one card for the server's shell (off with the command; on with its account and Open); below it the list of terminals with End.
- **Database › Data:** Turn on, with what is added; tables, then rows; for Redis pattern, keys, one key.
- **Settings › Security › Tokens:** the switch of D. **Change requests:** the mark. **Settings › Devices:** this device first (possible, blocked, needs a domain, needs the Home Screen), then the others with label, provider, last success and error, "Send a test", Remove. **Settings › Updates** says how many terminals an update will end.

**The terminal, by keyboard and screen reader:**

- The Tab key belongs to the shell, so there must be another way out (WCAG 2.1.2). **Shift+F6 moves the focus from the terminal to the first button of its toolbar, and from the toolbar back into the terminal.** It is written above the terminal, is part of its description, and is announced on entry. "Skip the terminal" stands before it.
- **The toolbar comes before the terminal** and stays usable while it is open. Its first button is **"Easier for screen readers"** (xterm's `screenReaderMode`, switched at once, remembered on the device); then Esc, Tab, Ctrl-C, arrows (needed on a phone), End.
- Start, **every warning (idle, 5 minutes, 1 minute)** and the end are announced by the existing live region, and stand as text beside the time left.
- `minimumContrastRatio` 4.5, or 7 with higher contrast. No blinking with reduced motion. At 200 % zoom fewer columns, no sideways scroll bar.

**The explorer's table** is not `ResponsiveTable`, which keeps table and cards both in the page: 50 rows by 100 columns would be 10,000 cells. It is **one table at every width in a named, focusable scroll box**, with a caption, `th scope="col"` and `th scope="row"` for the key. **NULL, empty, cut, too large and binary are words**, not colours or signs. After a page change the focus goes to the caption, and "Rows 51 to 100" is announced.

## Failure modes

| What happens | What ServerDock does |
|---|---|
| The network drops during a terminal | `connection_lost`; "The terminal ended" with "Open a new one". No silent reconnect |
| The panel stops, updates or crashes | The same for the page; at start the left-over shells are ended |
| A deploy replaces the container | `container_stopped`: "This container was replaced by a new deploy" |
| Docker does not answer while ending | `may_still_run`, shown as such, tried again at the next start |
| The session cannot be read | The terminal ends |
| The wrapper cannot verify the program, or the account is now locked or root without a password | "The server refused to start a shell", with the `journalctl` command |
| The reader account was removed by hand, or an old volume came back | "The read-only account is missing", with Turn on again |
| The database is under load | The query stops after 10 seconds; one at a time |
| The master key cannot open a reader's password or the push key | That feature alone says so; nothing is made anew without a person |
| A push service hangs | Skipped for 5 minutes, `unreachable` on the device; mail, chat and web hooks are not touched |
| The clock is wrong | `rejected_key`, and the page names the clock |
| The permission was taken away in the browser | 410: the device disappears; that browser shows "blocked in your browser" |
| The panel stops with a push waiting | Lost; the alert is in the panel, and the next occurrence pushes again |
| All apps or projects of an alert channel were deleted, or its list cannot be read | It gets alerts about the server only, and the page says so. An app alert that no other channel takes is shown as not sent |
| Something starts to use a server while it is being removed | The checks and the delete are one transaction: one of the two is refused, by name |
| The secrets of an app cannot be read | No lines of it, for AI clients and in the panel, and the answer says so |

## Upgrade and rollback

- Everything is additive and off: no terminal without a click, no reader account, no token with the switch, no service worker, no unit.
- **Rollback:** the older program refuses the newer database, so the update's own rollback restores the copy. Outside it stay the reader accounts (they can only read; the guide has the command), the host-shell units (B), and service workers with the offline page.

## Budgets

| | Idle | In use |
|---|---|---|
| Terminal | 0: no goroutine, no timer | about 0.4 MB each, up to about 1 MB under load (the shell itself counts towards the app's memory limit) |
| Host shell | 0 of ours; one socket in PID 1 | one process, estimate 15 to 30 MB, in its own unit, at most 30 minutes |
| Explorer | 0 | one client program in the database's container, up to 1 MB here |
| Logs for AI clients | 0 | at most 4 MiB read and about 2 seconds of one processor per call, one at a time |
| Push | 0 | a few KB per device while sending |

- **No row is added to "Background work".** The goroutine test at rest runs again after a terminal, a query and a push have ended.
- **Enrolled servers:** no new work at rest. The slim agent gets the stream branch and the three log fields, under 3 KB. A read with `until` holds at most 1 MiB there while it runs.
- **Panel JS, KB gzip:** 494 with 0039 to 0046 (367.4 measured, the rest their estimates), xterm.js with the fit add-on **82.5 measured in 47-A1 (82,470 B)**, own pages about 13.5 (terminal 4, explorer 5, push 3, tokens 1.5): **about 590. Ceiling 620**, which since the amendment of ADR 0042 is for normal use only (47-S changed the size check): the terminal chunk counts apart. The terminal chunk has **its own limit of 90 KB in `size-limits.mjs`** and is loaded when Open terminal is pressed. First load: 43.7 to 43.8, limit 50.
- **CSS:** 27.4 KB now, 28.4 with xterm.js, limit 32.6 plus 1.5 = 34.1.
- **Binary, estimate +0.4 MB gzip** (code 190 KB, panel files with their compressed copies and icons 210), so about 23.8 MB with the plans before.
- The coordinator reports that the maintainer approved higher size ceilings for Phase 2. The new numbers go, **measured**, into the one ADR about ceilings, with xterm.js as the reason. The idle budgets are unchanged.

## Tracks and the files each owns

| Track | Owns | Waits for |
|---|---|---|
| **47-A1** (started) | its files above, with `web/playwright.config.ts` and the browser line of `ci.yml` | **nothing** |
| **47-S** shared | the migration; `secretbox/registry.go`, `auth/adminreset.go`, `statebackup/restore.go`; `agent/{protocol,session,serverinfo}.go` (local ops, stream branch) and `internal/agentops/serverinfo.go`, where capabilities are announced (`logs/1`, `serverInfo`); the three log fields down to `dockerapi.go`, `hub/hub.go` and `deploy/serverops.go`; `internal/localops/marker.go`, complete; `auth/session.go` (`PeekSession`, `UseCode`); `actions/{policy,member}.go` with both golden files; `api/routes.go`; `cmd/serverdock/{main,server,maintenance,deploywiring}.go`; `web/src/lib/{labels,overview,observe,settings}.ts`, the entries on the Settings home; the calls of `terminal.EndFor` and of the deletion of subscriptions; in 0042's files the two lines of C | the last steps of 0039 to 0046 |
| **47-A** Terminal | `internal/terminal/`; `internal/api/terminal.go`; `internal/localops/terminal.go`; `dockerapi/exectty.go`; the files of A1; `web/scripts/size-{limits,check}.mjs`; the app's Terminal page; `settings/updates` | A1, S |
| **47-B** Host shell | `cmd/serverdock/{hostshell,hostshell_linux,hostunits,installplace,installstart,upgrade,uninstall,statuscmd,statecmd,doctorbundle}.go` and `checkscmd.go` (`installMain`, `:99`); `internal/terminal/host.go`; `internal/checks/doctor.go`; the server page's card | B1: S. B2 and B3: A3, A4 |
| **47-C** Explorer | `internal/explorer/`; `internal/localops/explorer.go`; the database's Data page | S |
| **47-D** AI logs, skills | `internal/mcp/`; `internal/bundle/`; `internal/changes/`; `internal/auth/{tokens,authactions}.go`; `internal/deploy/{livelogs,secrets}.go`; the token and Change requests pages; `.claude-plugin/`, `plugins/serverdock/` | S; the pattern step D1 waits for nothing and has **started** |
| **47-E** Phone and push | `internal/push/`; `internal/alerts/`, `internal/notify/`; `internal/api/spa.go`; `web/static/`, `web/src/app.html`; `web/src/routes/(shell)/+layout.svelte` (confirm, sign out); `web/src/lib/push.ts`; `settings/devices` | S |
| **47-F** Closing | after E3 `internal/notify/actions.go`, `settings/notifications`, and for F1 the lines named there in `internal/alerts/{alerts,digest}.go`, `internal/shield/classify.go`, `internal/deploy/clone.go` and 0046's move form; `internal/servers/`; `docs/`; the route list in `web/e2e/` | F1: E3. F2: S. F3 to F5: A to E |

Each track has its own files in `web/e2e/` and its own inputs for the REST matrix (0039 A2). `openapi.json`, `api-types.ts` and the size file are generated once, at the merge.

### What 47-S found different (built before 0046)

- **Policy files:** `actions/policy.go` needed no change. There is one golden file, `member.golden`; the scopes of `terminal.list` and `explorer.*` are fixed in `actions/pinned.go`, which now also pins that rows and keys are sensitive. `member.go` lists the `push.*` actions before E registers them (`notBuilt` in `member_list_test.go`).
- **A sixth op, `exec_end`,** local only: the start of the panel needs a way to run steps 2 and 3 of "Limits and endings" for a terminal whose stream is gone. `internal/localops/marker.go` serves it; `agentops.Client.ExecEnd` calls it.
- **The stream branch is on both ends:** `agent.Out.Duplex` and `hub.Session.CallDuplex` (`hub/call.go`). The framing inside is 47-A's.
- **`PeekSession` and `UseCode` take the session's public id**, which is all an action and a terminal row have.
- **`internal/terminal` exists** with the list of open terminals and `EndFor`; 47-A adds to it. Each track has its own `cmd/serverdock/wire_*.go`.
- **With 0042** it is more than two lines: the three PostgreSQL lists and the MySQL user list of `localops/check.go`, both password scripts, and the deletion of the row in `backup/convert.go`.
- `web/src/lib/overview.ts` and `observe.ts` needed nothing: 47-S sends them nothing new.

## Security notes

- **New ways in:** terminal frames, the attach address, explorer names and patterns, browser subscriptions, answers of push services (status only; the body is dropped after 1 KiB), bytes on the host-shell socket, output of database programs (decoded strictly).
- **New ways out:** log text to AI clients, and pushes to four providers. Both are off until a person switches them on, and both say what leaves.
- **New secrets:** reader passwords, the push key, the subscriptions, the code of `terminal.open_host`. Never returned, never logged, `%v` prints nothing.
- **`docs/security.md`** gets: the sentence on "no shell strings"; no keys or output of a terminal are ever stored; the explorer uses only an account that cannot write, and its values need a fresh code; an AI client reads logs only through a token made for it; push text comes from the fixed table. **`docs/security-risks.md`** gets T1, T3, T7, T11, unknown secrets in logs for AI clients, and what push services can see.

**Two ADRs** (numbers at the merge): the host shell, amending 0028; logs for AI clients, following 0036. The size numbers go into the shared one.

| Review | For |
|---|---|
| `security` | 47-A2 before it is built; **the diff of B on its own, before it is merged**; the diffs of A, C, D, E |
| `systems` | the stream, ending shells, the units, the delivery rule |
| `footprint` | A1's number, the ceilings, idle after use, the time of `search_logs` on one processor |
| `accessibility` | A4, B3, C4, D3, E4, and all of F |

## Outside facts

### Settled by the documentation or by measuring

"Extract" means that only a search result was read; the implementer opens the page first.

| # | Step | Fact | Source |
|---|---|---|---|
| 1 | A2 | `Tty` and `ConsoleSize` at start, `resize?h=&w=`, `Running` in inspect; no call that ends an exec | [moby API](https://raw.githubusercontent.com/moby/moby/master/api/swagger.yaml) |
| 2 | A3 | extract: a process of an exec can go on after the client disconnects | [moby #9098](https://github.com/moby/moby/issues/9098) |
| 3 | A1 | the style elements and attributes; inline styles are an open issue; a stylesheet change was taken back after a Chromium crash | [DomRenderer](https://raw.githubusercontent.com/xtermjs/xterm.js/6.0.0/src/browser/renderer/dom/DomRenderer.ts), [row factory](https://raw.githubusercontent.com/xtermjs/xterm.js/6.0.0/src/browser/renderer/dom/DomRendererRowFactory.ts), [Viewport](https://raw.githubusercontent.com/xtermjs/xterm.js/6.0.0/src/browser/Viewport.ts), [#4445](https://github.com/xtermjs/xterm.js/issues/4445), [#4680](https://github.com/xtermjs/xterm.js/issues/4680) |
| 4 | A4 | which queries xterm.js answers; OSC 52 is not handled in its core; handlers added later run first and can swallow a sequence | [InputHandler](https://raw.githubusercontent.com/xtermjs/xterm.js/6.0.0/src/common/InputHandler.ts), [typings](https://raw.githubusercontent.com/xtermjs/xterm.js/6.0.0/typings/xterm.d.ts) |
| 5 | C1 | `pg_read_all_data` reads all tables and does not bypass row-level security | [user-manag.sgml](https://raw.githubusercontent.com/postgres/postgres/REL_17_STABLE/doc/src/sgml/user-manag.sgml) |
| 6 | C1 | what `READ ONLY` refuses; it does not prevent all writes to disk, so the account is the boundary | [set_transaction.sgml](https://raw.githubusercontent.com/postgres/postgres/REL_17_STABLE/doc/src/sgml/ref/set_transaction.sgml) |
| 7 | C1 | back to read-write is refused after the first snapshot | [variable.c](https://raw.githubusercontent.com/postgres/postgres/REL_17_STABLE/src/backend/commands/variable.c) |
| 8 | C3 | single commands and subcommands can be allowed; `SETUSER` is not kept without saving | [acl.md](https://raw.githubusercontent.com/redis/docs/main/content/operate/oss_and_stack/management/security/acl.md) |
| 9 | D4 | layout of a skill, a plugin and a marketplace; `disable-model-invocation` | [skills](https://code.claude.com/docs/en/skills.md), [marketplaces](https://code.claude.com/docs/en/plugin-marketplaces.md) |
| 10 | E | Home Screen only from iOS 16.4; no invisible pushes; `*.push.apple.com`; `TTL` required; `Topic` at most 32 characters; signature renewed at most once an hour; 4 KB; 410 for an ended one | [Apple](https://developer.apple.com/documentation/usernotifications/sending-web-push-notifications-in-web-apps-and-browsers) |
| 11 | E1 | the subscription's address must be kept secret; Chrome and Edge need a key and `userVisibleOnly` | [Push API](https://raw.githubusercontent.com/mdn/content/main/files/en-us/web/api/push_api/index.md), [subscribe](https://raw.githubusercontent.com/mdn/content/main/files/en-us/web/api/pushmanager/subscribe/index.md) |
| — | D2 | `tail` counts back from now, also with `until`, with the `local` and `json-file` drivers | measured by the systems review on Docker 29.10.1 |
| 12 | E1 | encryption and VAPID, read as the drafts of RFC 8291 and 8292 | [encryption](https://raw.githubusercontent.com/webpush-wg/webpush-encryption/master/draft-ietf-webpush-encryption.md), [VAPID](https://raw.githubusercontent.com/webpush-wg/webpush-vapid/master/draft-ietf-webpush-vapid.md) |
| 12a | E1 | `TTL` (required), `Urgency` (`very-low` to `high`), `Topic` (at most 32 base64url characters), 404 and 410 for a subscription that is over, 413, 429: checked against the last draft of RFC 8030 in the working group's repository; the RFC itself was not reachable | [protocol draft](https://raw.githubusercontent.com/webpush-wg/webpush-protocol/master/draft-ietf-webpush-protocol.xml) |

### Not settled by the documentation

| Step | Fact | How it is settled | Until then, or if it is wrong |
|---|---|---|---|
| A1 | constructed sheets and `style.cssText` pass `style-src 'self'` in all three engines; the CSP text itself calls its wording on this unfinished ([CSP](https://raw.githubusercontent.com/w3c/webappsec-csp/main/index.bs)) | A1 | the nonce; for attributes, single properties through `element.style` |
| A3 | what a TTY exec does when the connection closes, on Docker 25 and the newest | real Docker | the marker is needed anyway |
| A4 | Shift+F6 reaches the page in every browser and does not disturb screen readers | browsers, then the checklist | another key; the skip link stays |
| B1 | `Accept=yes`, `MaxConnections=1`, `CollectMode`, stopping `@*.service` (extract or general knowledge) | Debian 12 and Ubuntu 24.04 | the panel's own limit of 1 stays |
| B1 | `sudo -n -l -U NAME` names `NOPASSWD` rules on both | the same two | unreadable counts as root |
| C1 | `pg_column_size` gives the size without unpacking the value | a 500 MB value, memory watched | such columns show only their size |
| C2 | `max_execution_time` also stops a prepared `SELECT`; the password on stdin reaches no MySQL log | real MySQL 8.4 and 9 | the marker after 15 seconds; logging off for that session |
| C3 | how `redis-cli` prints binary values unambiguously | real Redis 7 and 8 | shown as binary with the size |
| E1 | the exact hosts of Mozilla and Microsoft (extract) | one real subscription in each browser | refused with the host's name |
| E1 | Apple accepts the project's public address as `sub`; the panel's own is not sent | a real iPhone | a setting for a contact address |
| E2 | browsers refuse service workers with a self-signed certificate (extract) | by hand | the hint appears when registering fails |

## Steps, each with its test

1. **47-A1** as above. **Started.**
2. **47-D1 Patterns** in `internal/bundle`, the forms in the table of D. **Started.** *Test: each form alone, in JSON, in a header and across lines; ordinary log lines stay as they are, among them `PASS: TestLogin`, `bypass: true`, `bypass=1`, `PWD=/app` and `sha256:` digests; the same through a build log and an MCP answer; ordinary change requests still pass `plainInput`; time per MB written here.*
3. **47-S.** *Test: the SQL after the migrations before it (0001 to 0030 while 0046 has not landed), once empty and once filled; one good and one bad row for each CHECK; rekey and reset with every sealed column filled; golden files; `UseCode` neither opens nor reads the 5-minute window; `PeekSession` changes no time; the marker ends a program with a background child on real Docker; `logs/1` is in what an agent announces; `since` or `until` with `follow`, or not a whole number, is refused by the agent; goroutines at rest unchanged.*
4. **47-A2 The stream.** *Test: fuzzing of the frame decoder; a flood of 1 GB with a reader that stops, memory below 1 MB; resize; Alpine, Debian and an image without a shell.* **47-A3 The session.** *Test: foreign origin, foreign session, second use, 31 seconds; four expired waiting rows do not block; each `end_reason`; `kill -9` of the panel, then no shell left; the same before the exec id is stored: the marker runs and the row says "may still run"; `may_still_run` in an image without `cat`, and a stopped container counts as ended; removal of the person ends it within 1 second; an unreadable session ends it; the session's idle time is not extended; the leak test.* **47-A4 The page.** *Test: **a hostile output file with every query, once a minute: no data frame without a key, and the idle end comes**; keyboard only: open, type, Shift+F6 both ways with the named targets, the screen reader button while open, end; every warning announced; pasting several lines; the terminal chunk is not loaded before the click, stays in one file for A and B, and is under 90 KB.*
5. **47-B1 Console, units, session process.** *Test on Debian 12 and Ubuntu 24.04: enable, status, disable, twice each; **`disable` with an open shell ends it**; an account with `NOPASSWD`, one with `!authenticate`, one in the `exempt_group`, a second account with user id 0, one in `docker` and one with `docker` as its primary group, a locked one; a changed unit text arrives by upgrade and keeps the account; uninstall with an open shell; no systemd; another uid on the socket; root is given up before the first read; `install`, `upgrade` and `uninstall` inside the shell refuse, **also after `sudo -i` and after `su -`**; nothing left in the control group; no process of ours at rest.* **47-B2 The action.** *Test: **a second request in the same session while the owner has a fresh window is refused**; a code used twice; five wrong codes; wrong name; a second shell.* **47-B3 The card, `doctor`, bundle.** *Test: Playwright for off, on, root and busy.*
6. **47-C1 PostgreSQL.** *Test on 17 and 18: **the reader tries every kind of write by hand and is refused, also outside the read-only transaction, but for the list under "Who enforces read only"**; names with quotes, line breaks and `:"x"`; NULL, empty and a line break in one row; a 500 MB value; `pg_sleep` in a row rule stops, **and no client program is left**; system schemas do not appear; enable over an old account; 0042's upgrade, undo and volume switch.* **47-C2 MySQL.** *Test: the same on 8.4 and 9; a database name with `_`.* **47-C3 Redis.** *Test on 7 and 8: every command outside the list is refused; restart; a million keys; large elements.* **47-C4 The page.** *Test: 50 rows by 100 columns are 5,000 cells; the scroll box by keyboard; words for NULL and the others; the code asked again after 5 minutes keeps the place; values with HTML.*
7. **47-D2 Tools.** *Test: a token without the switch; another project; revoked between two calls; owner made a member; a secret of a **neighbour app**, a reader password, one across the 1 KiB and 4 KiB cuts, an unfinished PEM; a search for a secret finds nothing, and the answer does not differ from one without a hit; **the attack `key=a.*|\[redacted\]` finds nothing, nor does `[redacted]` alone**; 201 characters are refused; `until` gives the last lines before that time, also with much newer output after it, on a log that has rotated, with both log drivers, and on an agent without `logs/1`; too much output before `until` gives the message and no lines; two calls at once; 20 containers of 1 MB end within 5 seconds; `Secrets` nil gives no lines, in the panel too; **the leak test over every tool with every `AppColumns()` secret seeded**.* **47-D3 The dialog, the mark, the refusals.** *Test: no project chosen; `services.delete` and `image_ref` refused; the mark in list and review; axe.* **47-D4 The skills.** *Test: the Go test; `claude plugin validate` by hand.*
8. **47-E1 Key, encryption, sender.** *Test: the RFC's example; a fake service with 201, 403, 404, 410, 413, 429, 5xx, a redirect and a hang; `push.apple.com.example.org`, another `googleapis.com` host, a private address and port 8443 are refused.* **47-E2 Service worker, manifest, offline page, CSP.** *Test: `spa_test.go`; the cache holds exactly three files; no request in 10 minutes.* **47-E3 Alerts.** *Test: **each row of the delivery table, and the occurrence after it**; twenty alerts with a hanging push service and the last mail is not later than without push; **mail works, push is down, an app flaps 40 times in an hour: another app's mail still goes out**; the push cap; only members' devices and an alert for admins gives `no_channels`; provider skipped, then tried again; the digest is not pushed; every kind has its text; an app named `SECRET-MARKER` never appears by default; members' kinds.* **47-E4 Devices.** *Test: each state; no code, no subscription; another person signs in on the same browser; sign-out.*
9. **47-F1** alerts per app. *Test: project, app, both; **all apps deleted and all projects deleted: no app alert, the server's still come, the page says so**; a list that cannot be read; an alert about a deleted app does not reach a limited channel; no channel left gives `no_channels`; the only channel narrowed to one app: ShieldDock reports the weakening, no digest goes to it, and the clone's note about channels appears.* **47-F2** removing a server. *Test: enrolled is refused; revoked, with each row of the table in turn, is refused by name; a `lost` tunnel is deleted and named; a finished move and old builds do not block and keep the name; a project made at the same moment.* **47-F3** the table and both documents. *Test: a script lists every `P2` row that has neither "built" nor an entry.* **47-F4** axe and keyboard over Phase 2. **47-F5** the checklist and guides. *Test: every command in the guides was run.*
10. **Merge.** Generated files, measured sizes and idle numbers written here. Reviews, fixes, ADRs.

**By hand, on a 1 GB VPS beside a running app:** idle memory before and after using everything once; `yes` in a terminal for a minute while the app answers; `search_logs` ten times a minute while the app answers; the host shell with an ordinary account; the explorer on a table with a million rows; a push on a real Android phone and a real iPhone with the panel closed.

## Risks

| Risk | Answer |
|---|---|
| xterm.js cannot run under our CSP | 47-A1 before anything else; two ways; no looser policy |
| A shell stays behind in a container | marker, confirmation, honest state, tidying at start |
| The host shell is misunderstood as safe because of the code | `enable`, the guide and the ADR name what it does not protect; own review of the diff |
| A secret reaches an AI provider in a form ServerDock does not know | per token, per project, the dialog; said as a remaining risk |
| Phone behaviour cannot be tested by the CI | lines stay "not yet tested" until a person did it |
| 47-S waits for eight plans | A1 and D1 have started; the tracks touch few shared files afterwards |

## Questions only the maintainer can answer

| # | Question | Recommended |
|---|---|---|
| 1 | Are the phases in the table of F right? | Yes, until Phase 3 gets its own plan |
| 2 | Who does the checks with an iPhone, an Android phone and the screen readers? | The maintainer; until then the lines are not ticked |

Settled by the reviews, and open to objection: the shell on the server is built, off by default; no terminals on enrolled servers; e-mail and IP addresses are hidden from AI clients; one token may read logs and propose changes, with the mark.
