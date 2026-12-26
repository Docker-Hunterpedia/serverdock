# Plan 0044 — `serverdock.toml`, adopting what already runs, `serverdock up`, the Compose test suite, and templates

Status: **APPROVED** (2026-12-23) after two review rounds (reviewer, security, systems). The reviews of each diff are still to come. Migration **0029**. Built after 0039 (0023), 0040 (0024), 0041 (0025), 0042 (0026, 0028) and 0043 (0027).

## Goal

| Track | Roadmap, Phase 2 | `features.md` |
|---|---|---|
| A | "Per-repo `serverdock.toml`" | "Per-repo config as code" |
| B | "Compose conformance test suite" | "behave like `docker compose`" |
| C | "Deploy from a local folder (`serverdock up`)" | "Deploy from a local folder / upload" |
| D | "adopt existing Compose stacks/containers" | "Adopt existing Compose stacks/containers" |
| E | "Template catalog with CI-tested templates"; "templates tested on arm64" | §10, all but the P3 import |

**Phase 2 closes with "template CI green".** Proposed meaning (question 1): on the release commit, every template in the catalog was installed, passed its check and was upgraded from its older version, on amd64 **and** arm64.

## Out of scope

| Left out | Why |
|---|---|
| Compose files from a Git repository; reading `env_file` from a disk (B6 takes its lines pasted), `extends`, `include`, `configs`, `secrets` in Compose | Needs its own rules for files a stranger can push. The `features.md` line stays open |
| `serverdock up` for a Compose folder | `compose.deploy` is refused to every token. The command names the panel page |
| Cron jobs, domains, volumes, bind mounts, public ports, protection and logins in `serverdock.toml` | They reach outside the app's container, and everyone who can push writes that file |
| Settings per environment inside `serverdock.toml` | An environment (0039) has its own branch and variables |
| Opening a TCP/UDP port or a database to the outside from a file, Compose, a template or an adoption | A person does it on the Ports card (0043) |
| Adoption on enrolled servers, of Swarm, Kubernetes, or another ServerDock's containers; adoption without a copy | See D |
| Start, stop and restart for foreign containers | Adoption does not need them |
| Coolify or Dokploy templates, remote catalogs, logos | Phase 3; trademarks and weight |
| Building for another processor | The other half of the arm64 roadmap line; stays open |
| Floating tags (`follow`) for templates | `features.md:210` calls them "later"; stays open |
| PR previews, Compose diff review | The previews plan decides what a fork's file may do |

## What the code does today

| Fact | Where | What follows |
|---|---|---|
| A second `compose.deploy` replaces variables, command, volumes and limits in full | `compose/actions.go:346` | B compares first |
| A stack's deploys are queued one by one, and nothing waits | `compose/actions.go:277-287` | `job_waits` |
| BuildKit fetches the repository; there is no checkout on the server | ADR 0021 | The file is read through BuildKit |
| An action's input is at most 64 KiB | `actions.MaxInputBytes` | An upload needs its own route |
| An exec takes at most 64 arguments, and 8 variables of 4,096 bytes | `dockerapi/builder.go:178-182` | At most 16 build arguments and 6 build secrets |
| At most two jobs run, one of them long | `jobs.go:71`, `store.go:480-501` | Adoption's deploys run on the other worker |
| Work on a service is known only by `lock_key = service:<id>` | `resync.go:446-449` | Adoption needs a hold of its own |
| A deploy with `PinDigest` refuses every new major version | `rundeploy.go:975-994` | Templates of apps need `major_ok` |
| A plain read at read scope becomes a tool for AI clients | `mcp.go:114` | The policy table says so for each read |
| A snapshot with an unknown field is refused | `ParseSnapshot` | An older ServerDock never deploys without the file |

## Migration `0029_config_adopt_templates.sql`

Revision 2 ran on the real schema after 0001 to 0027. Since then one index was dropped and the column `adoption_containers.gone` added; **that change has not been run**. Step 0.1 runs the file on an empty and on a filled 0027 database.

```sql
-- 0029: serverdock.toml, uploads, waiting jobs, applied Compose state, templates and
-- adoption (plan 0044). Additive only. Never edited once merged.
-- Sealed columns (secretbox.AppColumns()):
--   service_config_files.body   AAD "service_config_files/<service_id>/<sha256>/body"
--   compose_stacks.applied      AAD "compose_stacks/<project_id>/applied"

-- What a container is started with besides its command: entrypoint, user, working
-- directory, init, shared memory, Docker health check. NULL: the image's own.
ALTER TABLE services ADD COLUMN run_json TEXT CHECK (run_json IS NULL OR (json_valid(run_json) AND length(run_json) <= 16384));

-- Where serverdock.toml is, from the root of the repository. NULL: the file is not read;
-- so it is for every source that exists today. '' is serverdock.toml in the context folder;
-- the code writes it for a new Git source.
ALTER TABLE git_sources ADD COLUMN config_path TEXT CHECK (config_path IS NULL OR length(config_path) <= 255);

-- The files as builds read them. Immutable except that a lost master key empties the body.
CREATE TABLE service_config_files (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id  INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	sha256      TEXT NOT NULL CHECK (length(sha256) = 64),
	body        BLOB,                       -- sealed; NULL after admin reset --forget-app-secrets
	created_at  TEXT NOT NULL,
	UNIQUE (service_id, sha256)
) STRICT;

ALTER TABLE builds ADD COLUMN source TEXT NOT NULL DEFAULT 'git' CHECK (source IN ('git', 'upload'));
ALTER TABLE builds ADD COLUMN upload_id TEXT CHECK (upload_id IS NULL OR (source = 'upload' AND length(upload_id) = 32));
ALTER TABLE builds ADD COLUMN upload_sha256 TEXT;
ALTER TABLE builds ADD COLUMN upload_bytes INTEGER;
ALTER TABLE builds ADD COLUMN config_file_id INTEGER REFERENCES service_config_files(id) ON DELETE SET NULL;
CREATE INDEX builds_config_file ON builds(config_file_id) WHERE config_file_id IS NOT NULL;

-- A token that may only upload to one app. upload_only stays when the app is deleted, so
-- the token never becomes an ordinary write token. SET NULL, never CASCADE: 0039 keeps the
-- highest api_tokens row so that its id is not given out twice.
ALTER TABLE api_tokens ADD COLUMN upload_only INTEGER NOT NULL DEFAULT 0
	CHECK (upload_only IN (0, 1) AND (upload_only = 0 OR scope = 'write'));
ALTER TABLE api_tokens ADD COLUMN upload_service_id INTEGER REFERENCES services(id) ON DELETE SET NULL
	CHECK (upload_service_id IS NULL OR upload_only = 1);
-- A later rebuild of services must make this trigger again.
CREATE TRIGGER api_tokens_upload_revoke BEFORE DELETE ON services
BEGIN
	UPDATE api_tokens SET revoked_at = unixepoch() WHERE upload_service_id = OLD.id AND revoked_at IS NULL;
END;

-- A queued job that starts only after others succeeded (depends_on). A succeeded job that
-- is pruned takes its rows along; a job that ends otherwise ends its followers first.
CREATE TABLE job_waits (
	job_id       INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
	after_job_id INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
	PRIMARY KEY (job_id, after_job_id),
	CHECK (job_id <> after_job_id)
) STRICT, WITHOUT ROWID;
CREATE INDEX job_waits_after ON job_waits(after_job_id);

-- What the file said when a stack was last applied, one entry per service: the base of the
-- three-way comparison. account: whether a template's first account is claimed.
CREATE TABLE compose_stacks (
	project_id       INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
	applied          BLOB,                  -- sealed JSON; NULL: unknown, the next apply asks
	source           TEXT NOT NULL CHECK (source IN ('file', 'template', 'adopted')),
	template         TEXT,
	template_version TEXT,
	account          TEXT CHECK (account IS NULL OR (account IN ('unclaimed', 'claimed') AND source = 'template')),
	applied_at       TEXT NOT NULL,
	CHECK ((source = 'template') = (template IS NOT NULL AND template_version IS NOT NULL))
) STRICT;

CREATE TABLE adoptions (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id   INTEGER REFERENCES projects(id) ON DELETE SET NULL,
	project_name TEXT NOT NULL,
	source_name  TEXT NOT NULL,             -- the Compose project or container name, cleaned
	digest       TEXT NOT NULL,             -- of the plan the admin confirmed
	choices_json TEXT NOT NULL CHECK (json_valid(choices_json)),  -- names, ports, confirmations; never a value
	limit_min    INTEGER NOT NULL DEFAULT 30 CHECK (limit_min BETWEEN 1 AND 360),  -- from the first stop to 'adopted'
	state        TEXT NOT NULL CHECK (state IN ('queued', 'creating', 'stopping', 'copying', 'starting',
	                                            'adopted', 'returning', 'returned', 'attention', 'closed')),
	job_id       INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	step_job_id  INTEGER REFERENCES jobs(id) ON DELETE SET NULL,  -- the one deploy that may run now
	reason_code  TEXT,
	reason       TEXT CHECK (reason IS NULL OR length(reason) <= 512),
	stopped_at   TEXT,                      -- when the first old container was stopped
	created_at   TEXT NOT NULL,
	finished_at  TEXT
) STRICT;

-- The old containers, with what "go back" needs. Written BEFORE each one is touched.
CREATE TABLE adoption_containers (
	adoption_id     INTEGER NOT NULL REFERENCES adoptions(id) ON DELETE CASCADE,
	container_id    TEXT NOT NULL CHECK (length(container_id) = 64),
	container_name  TEXT NOT NULL,
	created         TEXT NOT NULL,          -- Docker's creation time: part of the identity check
	started_at      TEXT NOT NULL,          -- Docker's StartedAt: a changed one means it ran again
	position        INTEGER NOT NULL,       -- start order
	service_id      INTEGER REFERENCES services(id) ON DELETE SET NULL,
	image_id        TEXT NOT NULL,
	image_digest    TEXT NOT NULL,          -- repo@sha256:...
	was_running     INTEGER NOT NULL CHECK (was_running IN (0, 1)),
	restart_name    TEXT NOT NULL,
	restart_max     INTEGER NOT NULL DEFAULT 0,
	policy_touched  INTEGER NOT NULL DEFAULT 0 CHECK (policy_touched IN (0, 1)),
	stop_touched    INTEGER NOT NULL DEFAULT 0 CHECK (stop_touched IN (0, 1)),
	gone            INTEGER NOT NULL DEFAULT 0 CHECK (gone IN (0, 1)),  -- not found when going back: skipped
	PRIMARY KEY (adoption_id, container_id)
) STRICT;
CREATE INDEX adoption_containers_service ON adoption_containers(service_id);

CREATE TABLE adoption_mounts (
	adoption_id   INTEGER NOT NULL,
	container_id  TEXT NOT NULL,
	target        TEXT NOT NULL,
	kind          TEXT NOT NULL CHECK (kind IN ('volume', 'folder', 'file')),
	source        TEXT NOT NULL,            -- volume name or resolved host path; shown to admins only
	new_name      TEXT,                     -- the new volume's short name; NULL for a file
	state         TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'copying', 'checked')),
	entries       INTEGER,
	bytes         INTEGER,
	PRIMARY KEY (adoption_id, container_id, target),
	FOREIGN KEY (adoption_id, container_id) REFERENCES adoption_containers(adoption_id, container_id) ON DELETE CASCADE
) STRICT;
```

- **New snapshot fields:** `run`, `config_file_id`, `major_ok`.
- **0039's copy test:** `run_json`, `config_path` and `compose_stacks` are **copied** (the last sealed again; `account` back to `unclaimed` where it was set). `service_config_files`, builds, `job_waits`, the token columns and adoptions are **left out**.

## A. `serverdock.toml`

### The file

```toml
version = 1

[app]
port       = 3000
command    = ["node", "server.js"]
replicas   = 2
strategy   = "blue_green"      # or "stop_first"
stop_grace = "30s"
drain      = "10s"
memory     = "512MB"
cpus       = 0.5

[health]                       # the main process only
path    = "/healthz"
timeout = "60s"
passes  = 3

[processes.worker]             # must exist on the Processes card
command  = ["node", "worker.js"]
replicas = 1

[deploy]
before = { command = ["node", "migrate.js"], timeout = "5m" }
after  = { command = ["node", "warm.js"], timeout = "1m" }

[env]
LOG_LEVEL = "info"

[build]
dockerfile = "docker/Dockerfile"
args       = { NODE_ENV = "production" }
secrets    = ["NPM_TOKEN"]     # names of the app's secret variables, never values

[require]
env = ["DATABASE_URL"]         # the deploy is refused while one of these is missing
```

A static site uses `[static]` with `dir` and `spa` instead of `[app]`, `[health]` and `[processes]`. `dir` is a folder in the image, or in the repository when `git_sources.static_folder` is 1.

Every key is optional except `version`. **An unknown key stops the build**, with its line. All values go through 0043's `Validate()`. What this plan shares with 0043 is fixed in [its seam section](0043-app-shapes.md#the-seam-with-plan-0044).

### What wins

| Case | Result |
|---|---|
| The file names a setting | The file wins for deploys of that commit. The panel's value stays saved and counts again when the key leaves the file |
| `memory`, `cpus`, every `replicas` | **The smaller of the two.** The deploy page says when a number was lowered |
| A variable in `[env]` and in the panel | **The panel wins.** The file gives defaults |
| `[env]` | Reaches the app, its processes, cron jobs and one-off commands: always the file of the live version |
| A process only in the file | Refused: "Add `worker` on the Processes card first" |
| `[static]` on a service that is not static | Refused. A service becomes static only when it is created |
| A writable volume | `stop_first`, and one replica, whatever the file says |
| **Rollback** | The target's file, **without `[deploy]`**: a rollback runs no command |
| **Redeploy, rollback, promotion** | Obey the switch of the service they run on. Switched off there: no file |
| **A service without a Git source** | Has no switch. It counts as **on for versions built from an upload**, its own or promoted from another service without a Git source, and as off for all others |
| Promotion | A Git target with the file on needs the same `config_path` ('' for an uploaded version), otherwise it is refused. Where the file is off, the version runs without it, and the confirm page lists what then does not apply |
| No file, or switched off | Exactly as today |

- The file is laid over the settings when the snapshot is made (`appconfig.Overlay`). `services` columns are never written from it.
- **The switch:** existing apps start **off**, new apps from Git start **on**.
- **The file's port:** a push may change which port of its own container receives visitors. That is accepted, because the pusher controls the container anyway. A rollback compares with the port that is live, not with the saved one.

### Never a secret

- The file has no key for a secret value. `secrets` and `require` hold names.
- Refused in `[env]` and `[build.args]`: a name that is a **secret** variable in the panel; a name with a part such as `PASSWORD`, `SECRET`, `TOKEN`, `PRIVATE_KEY`, `API_KEY`; a URL with a password; known shapes (`ghp_`, `AKIA`, a PEM header). **This cannot find every secret, and the guide says so.** An error names key and line, never the value.
- The text is sealed and shown to admins only.
- **`build.secrets`** reach BuildKit as `--secret id=NAME,env=SD_BUILD_SECRET_<n>` [2]: the environment name is fixed, never the variable's own. At most 6, each up to 4,000 bytes. They join the list of words blanked in the log; **a log that cannot be blanked is not kept.**
- **`build.args`:** at most 16; one more is refused with its line. They end up in the image's history [3], which is why secrets are refused there.

### Reading it

- **Git:** a small BuildKit run with our constant Dockerfile (`FROM scratch`, `COPY --from=repo`), the repository as a named context, and `--output type=tar` to standard output [4][5][6]. `config_path` is a **build argument** with a fixed character set, never Dockerfile text.
- **The proof is step C1 of plan 0043**; A1 uses its result and adds two cases: a file that is missing, and a commit that is pinned. If one is not told apart cleanly, A stops and the plan comes back.
- **The build that follows is pinned to the commit of that run**, so file and code belong together.
- **Upload:** from the checked archive, at the service's `config_path`, or in the context folder for a service without a Git source. A Git service that is switched off ignores it.
- At most 64 KiB, a regular file, valid UTF-8. A new build stage `config` comes before `build`: a wrong file ends the build there and the live app is not touched.

Whoever can push to a deployed branch already decides what the container runs and reads its variables. The file gives that person nothing outside the container. `security` confirmed that `[build] secrets` adds no reach under the rules above.

### Panel and API

- **Settings:** a setting from the file shows "from `serverdock.toml` in 3f2a91c" beside its saved value. A card shows the file, its path and the switch. **Deploy page:** what came from the file, and what was lowered.
- **API:** `services.set_config_file`, `services.config_file`.

## B. Compose

### The second apply

Each setting is compared three ways: **L**, the **file's** value when it was last applied; **F**, the file now; **P**, the app now. **"Absent" is a value** in all three.

| Situation | What happens |
|---|---|
| P = L, or P = F | F is taken |
| P ≠ L, F = L | **The app's value stays.** It was changed in the panel, and the file asks for nothing new |
| All three differ | **Conflict.** `compose.deploy` refuses until the person chooses "keep" or "use the file" for each |
| L is unknown (a stack from before 0029, a lost key, a service made in the panel) | Every difference is a conflict, once |
| A service in L that is missing in the app | **Conflict:** "create again, empty" or "leave out" |
| A service missing from the file | Left alone, as today |
| A service built from Git or an upload | Conflict without "use the file" |

- **L is always what the file said, also after "keep".** So the next apply of the same file asks nothing and overwrites nothing. For an adopted stack L is what the old containers had, with the image's **tag**, not `repo@digest`.
- **L is saved after each service**, and for the settings already saved when one fails in between.
- `compose.check` returns a digest of what it saw. `compose.deploy` takes it and refuses when an app changed since: "Check again".
- A volume keeps its name through a restore or upgrade (0042), so neither shows up here.
- When the app runs a newer version of the same repository (ADR 0024), the newer one stays.
- A secret is never shown: "the value differs".
- A test walks the fields of `compose.Service` and fails for one that has no row in the comparison.

### Waiting for the database

A deploy job gets rows in `job_waits` **only for the services it names in `depends_on`**. An unrelated failure stops nothing.

- **`Pick`** skips a job while one of its predecessors has not `succeeded`.
- **Queuing** looks at the predecessor in its own transaction: succeeded, no row; queued or running, a row; replaced, the service's newest deploy; ended otherwise, no deploy, and the result says "not started: shop/db failed".
- **`supersede()`** moves the followers of queued **and** running jobs to the new job in the same transaction. So a running job that later ends `cancelled` has none left.
- **Any other end** (failed, cancelled, deleted, boot) ends the followers, and theirs in turn, in the same transaction, with the reason. One function, called from `finish`, `cancelTx` and the boot pass.
- `compose.Apply` passes the predecessor in process. **It is not in the input of any action.**
- `service_started` and `service_healthy` both mean "its deploy passed its health gate". `service_completed_successfully` is refused, with a pointer to the command before a deploy. No new timer.

### New keys

| Key | Becomes |
|---|---|
| `healthcheck` | Docker's own check, and a new health kind `container`: the gate waits for "healthy". **Main process only.** Interval at least 10 s |
| `entrypoint`, `user`, `working_dir`, `init`, `shm_size` | `run_json`. `user` and `working_dir` also apply to extra processes, cron jobs and one-off commands. Those tasks ignore `entrypoint`, which they use for their own command (`tasks.go:142`) |
| `deploy.replicas` | `replicas`. On an existing service never above the panel's number; the check says so |
| Volume names with `_` or capitals | `db_data` becomes `db-data`, with a note; two names that meet are refused |
| `labels`, `container_name`, `logging`, `pull_policy` | **Noted, without effect.** `serverdock.*` labels stay refused |
| A volume without a name | Named from the service and the path, the same at every apply, with a note; two names that meet are refused |
| `hostname` equal to the service's name, `stdin_open`, `tty` | Noted, without effect. Another `hostname` is refused |
| `restart: "no"`, `on-failure` | Noted with what really happens: ServerDock starts the service again when it ends. The note says that a one-time task belongs into the command before a deploy or a scheduled job |

**Ports.** One published TCP port is the web port, as today. With several, it is the first one listed; the check shows it and the person can pick another. Every other one, UDP included, is **a suggestion with its exact address and port** that a person opens on the Ports card. `22:22` and others below 1024 are named as not possible, with a free port suggested. `app_protocol` stays accepted without effect.

- **Nothing is dropped without a note.** `build:` stays refused: "deploy it from Git as its own service".
- `$(NAME)` is also filled in in `entrypoint` and in the list form of a health check, so a secret never has to be written there. In a `CMD-SHELL` check the shell would run `$(NAME)` as a command, so the page offers the list form.
- `services.set_run_options` sets the same fields from the panel and the API. **It calls `bindGate`**, as `services.set_command` does.
- `privileged`, capabilities, devices and host namespaces stay refused for everyone. The create checks compare the new fields exactly.

### The suite

`internal/compose/conformance/testdata/<key>/<case>/` holds a Compose file and the result: works, noted, or refused with these words.

1. **No key can be forgotten.** The Compose schema is stored at a pinned commit (Apache-2.0 [1]). A test fails for each key without a case.
2. **Same reading as Docker.** For each case that works, CI compares our result with `docker compose config --format json`.
3. **Same effect, for six cases** that cover command, variables, mounts, limits, user and health check: started by us, read back with `inspect`.
4. **Real files.** `docker/awesome-compose` (CC0 [7]) at a pinned commit: how many load unchanged, counted after B3.
   - That sample: **4 of 35** without any variable. 27 of the 31 others build an image.
   - A second sample, Compose files of 29 ready-made self-hosted apps from their own repositories, as people paste them: **3 of 29** without any variable, **4 of 29** once variables are filled. Named most: a project folder mounted (18), a variable without a value (16), `env_file` (14), a command as one string with quotes (7), a volume shared by two services (6). A network of the file's own: 4 (not built; security decides).

**`docs/compose-support.md` is made from the cases.** CI fails when it is out of date, and the website shows it.

### B6. Real files

**Aim:** a file as people paste it loads more often, with no rule given up. Nothing is read from a disk or fetched, nothing is dropped without a word, and `privileged`, host paths, the Docker socket, external things and `build:` stay refused. **Order:** rows 1, 3 and 4a are built (`5c95d64b`); `security` reviews that code, because row 1 takes in secrets, row 3 decides what reaches a command, and 4a takes mount targets that were refused before. Rows 2, 4b and 6 are built after the reviewer and `security` approve this text.

#### Row 1. `env_file` is pasted, never read

- `compose.check` lists each file the stack names, with its services and whether it is required. The person pastes its lines; the page reads them with the environment import's reader, and an API caller sends them as name, value, secret (`env_files`). Words: "Paste the lines of `.env` (used by web, worker)".
- They become variables of exactly the services that name the file and are never used for `${...}`. A later file wins over an earlier one; `environment` wins over every file. A `$` in a pasted value is kept as written, with a note (Compose would fill it in).
- **Secrecy is never taken away.** A file does not take secrecy away, pasted or typed. Where the app has a value, the app decides: a secret one stays secret, and a plain one, made or kept plain by a person, stays plain. Where it has none (empty and plain, absent, or a deleted service) the record decides: what the file said last and the names it keeps as secret, also while the value is empty or the variable is left out. The check says which it was; a new value of under 8 characters for a secret is refused, never made plain. Making it plain is a step on the service page. A service that leaves the file takes its marks with it: when it returns, the file's flags count, and a value the app still holds as secret stays secret.
- The secret box starts ticked by name (`PWD` included) and by value: a URL with a password in it, `ghp_`, `AKIA`, a PEM header. The name rule is one table that the Go test and the web test both read.
- Names are checked before the audit row is written, and a bad one is never echoed. Values are kept out of the audit row; names are recorded.
- A required file not pasted is a problem for a new service. For an app that exists, what it has is kept, with the choice to remove it: "`.env` was not pasted; the app keeps its own". `required: false` asks for nothing. `format` and remote paths stay refused.
- Tests: precedence against `docker compose config`; a second apply without the paste; a second paste without the flag stays secret; no secret in check, audit or notes; only the naming services get them.

#### Row 2. A project folder as a new volume

A mount whose source is a relative folder of the file's project (`./data:/data`, short or long form, judged after variables are filled in and the source is cleaned) is refused until the person says, per mount, that it holds only data.

- **What the app has at a target always stays.** If the source differs from the record, nothing is asked; a note says that the app keeps its volume and the new folder is not used. Where a volume of that name is already kept, the words say that its old data comes back. Every mount that stays gets a note ("the app keeps its own; the file's folder is not used"); when the file says `:ro` and the app has it writable, the app's setting stays and the note says so. A config file at that target counts too: it stays, and the note says the file's own copy is not used. For a new stack the refusal of a mounted file says: take the line out, apply, then add the config file.
- **The order:**
  1. A mount whose target the app already has stays, also when it is read-only, looks like a file or is shared. A config file at that target counts too: it stays, and the note says the file's own copy is not used.
  2. Every other mount is checked against **all** mounts of the file, including those that stay: the same folder, or one inside another (a source that holds the project, `..`, holds every folder of it), is refused like a shared volume, whether two services mount it, one service at two targets, or one twice.
  3. Then what is **never offered**: a read-only mount; the project folder itself (`.`, `./`); a source that leaves it (`..`, `~`, an absolute path, also after variables: `${HOME}/x`, `./a/../../x`); and a mount whose **source or target looks like a file**: its last part has a dot in it (`Caddyfile.json`, `.htpasswd`, also `conf.d`) or is `Caddyfile`, `Dockerfile`, `Makefile`, `htpasswd`, `passwd` or `crontab`. Words: "this looks like a file: put its contents in a config file on the service page; if it is a folder, name a volume for it in the file". `bind:` options stay refused.
  4. Then the question.
- **The words:** "`web`: `./data` at `/data`. A new volume. It starts with what the image has at that path, and with nothing from your folder. Settings and password files in it will be missing, and the app may start with its defaults."
- **A volume of that name the app has at another target** moves here with its data, and the words say so: only where the file takes it away there. Where it stays there, the mount is refused; where the person chooses about that target, the words say so and answers that would leave the volume at two targets are refused.
- **The answer** is a choice `{service, setting: "volume:/data", use: "empty"}` that the check lists with service, source and target; the page's box is never pre-set. `empty` is accepted only for this question, and `keep` and `file` are refused there. `compose.deploy` refuses without it, also for a new project, and needs the check's digest once such a choice is sent. A template can never answer it.
- The volume is named as one without a name. The record keeps the source, so that a changed one is said.
- Tests: refused without the choice; a table of sources and targets for "looks like a file"; every "never offered" and "refused" case; a second apply; a changed source; a template; an adopted stack followed by its own file; an adopted stack where `web` has `./data` and the file adds `worker` with `./data` (refused); an adopted stack with a mounted single file, then its own Compose file.

#### Row 3. A command written as one string

Split as Compose splits it: quotes and backslashes as POSIX words, `\n` and `\t` as Compose reads them, variables filled in before. No shell is involved. Unquoted `;`, `&`, `|`, `<`, `>`, `#` at the start of a word, backquotes and parentheses other than `$(NAME)` are refused ("this needs a shell: write the command as a list"), and so is an open quote. Tests: strings compared with `docker compose config`; secrets still refused.

#### Row 4a. Small forms, noted or cleaned

The mount options `z`, `Z` are not applied; a mount target with a trailing slash or `//`, `.` or `..` is cleaned and then passes the usual checks (still refused: `/`, `/proc`, `/sys`, `/dev`); **a second mount at the same cleaned target is refused**; an `environment:` with nothing in it is no variables (noted although Compose 5.8 refuses it: the one form we take and it does not); a `healthcheck` without a `test` leaves the image's own check as it is and a deploy does not wait for it. Each has a note and a conformance case.

#### Row 4b. Forms that change nothing

Judged after variables are filled in. Each is noted.

- `driver: local` on a volume without `driver_opts`: what a volume is without it.
- `external: false` on a volume or a network: not external. Only `true` or `false` is read, so `external: {name: x}` stays refused, and so does `name:`. A network with it must still pass the next rule.
- **Exactly one network of the file's own**, with no option, driver, `internal` or alias, **joined by every service and only it**. A service without `networks:` is on the default network, so it is outside and the file is refused; so are a service in `default` and the named one, and a second network that is declared and unused. Words: "`app`: every service joins it, so it is the stack's own private network: every app of this project reaches every other".
- Tests: the three near misses above, `driver_opts`, another driver, `external: true`, every network option.

#### Row 6. A network that separates stays refused

"Networks that keep services apart are not supported: every app of this project reaches every other. If every service may reach every other, remove `networks:` from the file." `internal: true` cuts a network off from the internet and keeps no services apart, so it has its own words: "a network without internet access is not supported". Tests: two networks; `internal: true`.

#### Still refused

A service name with `_` or capitals (other services reach it by that name, and a stack has no second name for a service: the message says to rename it and every place that names it), `secrets:`, `configs:`, `profiles`, `links`, `service_completed_successfully`, `build:`, and everything on the safety list.

**A volume shared by two services is not built.** Two services cannot mount one volume today: a Docker volume's name holds the service's id (`policy.VolumeDockerName`), the create policy lets a container mount only its own service's volumes, and the reader refuses a second user. Sharing would change what a volume of 0042 is:

- **Backups** are per service and volume. A shared one needs one owner, or two schedules would copy the same data.
- **Stop copies** stop one app. Every service that writes the volume would have to stop, and start again in order.
- **Restore and switch** move one service's pointer to a new volume (`spare_volumes`). All users would have to move in one step, or they read different data.
- **Delete and clean-up** remove a service's volumes with it. A shared one needs a count of users.
- **Writers:** a writable volume allows one copy of a service today for the same reason two services would need rules.

It is a plan of its own.

#### Footprint and counts

Nothing of B6 runs when the server is idle: no loop, cache, table or dependency. Panel JavaScript: under 2 KB gzip for the paste fields and the choices.

**Expected after all rows: 8 of the 29 ready apps and 5 of the 35 samples**, with variables filled, the env files pasted and "only data" answered where it may be asked. Counted by making the changes of rows 2 and 4b by hand in the files and loading them with the built reader, so it is an upper bound. The shared volumes that are not built stop 6 of the 29. Counted again with rows 2 and 4b built, the refusals of a new project's folders included: **8 of the 29 ready apps; 4 of the 35 samples in real use, 5 as the upper bound** (prometheus-grafana loads only if its two configuration folders are called data). Without variables filled: 6 and 4.

## C. `serverdock up`

```text
$ serverdock up
shop/web on https://panel.example.com
  214 files, 3.1 MB. Left out: .git, node_modules (.dockerignore), .env (may hold secrets)
Deploy this folder to shop/web? [y/N]
```

### On the laptop

- `serverdock up [FOLDER] --service shop/web`, with `--create`, `--port`, `--yes`, `--dry-run`, `--include-env` and `--include <path>` (a file or a folder; it must exist). **`--yes` needs `--service`.** It follows build and deploy with the exit codes of `serverdock app`.
- **The target is never read from the folder.** The first answer is kept in the person's own `cli.json` directory, by folder path.
- **It never follows a link**: a link goes as a link. One that is absolute or leaves the folder stops the command, with its name.
- Files are chosen as BuildKit chooses them: `<Dockerfile>.dockerignore` beside the Dockerfile, else `.dockerignore`, with Docker's matcher (`moby/patternmatcher`, Apache-2.0 [8]). The Dockerfile and the config file always go. `.git` never goes. Names that keys and passwords have (`.env` and its near forms, private keys, `.pem`, key stores, `.npmrc`, `.netrc`, copies ending in `.bak`, `.old`, `.orig`, `~`, …) do not go, are all listed by name first, and can be included one by one (`--include`); templates such as `.env.example` go.

### On the server

1. **`builds.upload_begin`** `{service, bytes, unpacked_bytes}` checks rights, sweeps old files, and gives an id for ten minutes. Free space must hold **twice the unpacked size** plus `MinFreeBytes`. Two uploads at a time, one per service.
2. **`PUT /api/v1/uploads/{id}`**, a gzip tar. It is read **while it streams** and written again as a **plain tar** to `DATA/uploads/<id>.tar` (0600). Free space is checked every 64 MiB.
3. **`builds.start_upload`** `{service, upload, sha256}` queues a build with `source = 'upload'`.
4. The build feeds the plain tar **through the standard input of an exec** (`ExecCreateStdin`) to `tar`, which runs as the builder's user in a fresh folder outside its cache, then builds with `--local`.

**0042's rules for archives hold here too: never a compressed archive to Docker, and never Docker's archive call into a running container.**

| | |
|---|---|
| **Kept** | Regular files, folders, and relative links that stay inside the folder. No owners, no setuid bits |
| **Refused** | Absolute names, `..`, devices, hard links, any other link, a link whose target passes through another link, an entry below a link, names that are not UTF-8, a second entry for a path |
| **Refused** | A context folder, Dockerfile, config file or static folder with a **link in any part of its path** |
| **Limits** | 100 MB packed, 512 MB unpacked or what was announced, 50,000 entries, 60 s without a byte, 30 minutes |

- **One sweep cleans up**, at the start and at each `upload_begin`: every file that no queued or running build and no live upload id names. **An upload that is still arriving counts as live**, also after its ten minutes. An upload build first empties the builder's upload folder; only one build runs at a time.
- **The route:** in the route matrix; CSRF check for sessions; the id belongs to the credential that asked for it, anything else is 404; the larger body is allowed only after sign-in and the id check.
- **Refused:** a service that is a database.
- **A static folder** builds with 43-C1's step, as from Git. If that proof failed, both are refused by name.
- A service from `up --create` starts with the placeholder image of a new Git service. On a Git service the CLI warns: "the next push replaces this".
- An uploaded build is always "another program" for `sameProgram` (0039).
- An upload cannot be built again later; the page says "run `serverdock up` again".

### A token for this alone

"May only upload to one app": scope `write` plus `upload_only` and `upload_service_id`. `authorize` allows it exactly:

- `builds.upload_begin`, the PUT and `builds.start_upload` for its app;
- `builds.list`, `.get`, `.log` and `deploys.list`, `.get`, `.log` of its app;
- the job-only runs of the build and the deploy that it queued.

The check compares the **service id resolved from the input**, not the audit target (`deploys.get` has `shop/web#7`). An action without a service is refused.

`RefreshJobActor` reads both columns again. Deleting the app revokes the token; the flag stays, so it never becomes wider. The form says what the token can and cannot do. Admin tokens may upload too. **An app with a bind mount takes no upload from any token**, and from a session only with a fresh code (`bindGate`).

## D. Adopting what already runs

Built last. No other track waits for it.

### What is read, changed and never touched

| | |
|---|---|
| **Read by the dry run** | The whole `Config` and `HostConfig` of the chosen containers, mounts, networks, state, Compose labels [9], **names** of variables, number of files changed outside mounts. **The values of variables and the single mounted files** are read too, to be checked as a deploy checks them; they stay in the server's memory and are never part of an answer |
| **Read only when adopting** | The contents of folders and volumes |
| **Changed on the old containers** | Stopped, and the restart policy set to `no` |
| **Never** | Removed, renamed or edited in any other way. **ServerDock has no code path that deletes an old container, volume, folder, image or network during an adoption** |

ADR 0025 says that values are never read. A new ADR amends it for adoption only (`adopt.plan` and `adopt.start`).

**Why a copy:** on the old volume ServerDock would run on data that it does not own, and "go back" would hand the old app data that the new one had changed. The price is disk space and an outage as long as the copy. Both are on the page before anyone confirms.

### The dry run: `adopt.plan`

It starts from the list on the Docker page (`docker.inventory`): the chosen containers and the rest of their Compose project. Each becomes the same `compose.Service` that a file gives and passes the same checks.

**The agent compares every field of `Config` and `HostConfig` with Docker's default.** A field with a value and no mapping is **refused**, also one this version does not know. A short list in the code is **shown instead, and ticked one by one**, because the new container works without it: `cap_drop`, a read-only root, security profiles, host name, log options, labels. The page says "The new container will not have this protection". Log options and labels are shown by name only, because their values can hold tokens.

Also refused, with a reason:

- a container that is already in an adoption that is not `returned` or `closed`;
- `--rm` containers, more than one copy of a service, an image host that our rules refuse;
- **an image that its registry does not give**, asked by digest: "Built on this server. Deploy it from Git or with `serverdock up`". A missing repo digest is not enough (D1: Docker's containerd image store gives a locally built image one);
- **a folder** that, after links are resolved, is equal to, above or below a path in `BindRules`' denied set (DATA, Docker's folder, `/etc`, `/root`, …) or cannot be resolved; a volume with driver options, because it can point anywhere;
- **a volume or folder shared**: another container can write to it (one that mounts a folder above it included), or mounts exactly the same source or one below it. A **read-only** mount of a folder **above** it (Docker reports `RW: false`), by a container **outside** the adoption, is instead a line to tick: "These read this folder and will only see the old data. If one of them makes your backups, change it". A container whose folder cannot be resolved is a line to tick too: it cannot be checked whether it uses the data;
- known sizes that do not fit, and settings that together make a stack over the reader's 64 KiB ("too many settings together: leave some containers alone");
- an image variable that the container removed.

A bind of `/etc/localtime` or `/etc/timezone` (matched on the source **as written**, and only onto the same path) is left out, as a line to tick: scheduled work inside the app will run at another hour. It is not counted as shared data.

A **stopped** container that the person chose can be adopted, with a note. One that only comes along with its Compose project is left alone, reason "it is stopped".

The registry is asked **only for a container that nothing else refuses**. In a command, every value of a variable is replaced by the variable's name (also percent-encoded, trimmed, and the password of a URL), and what looks like a secret (the password in `scheme://user:pass@`; the value of a flag or `NAME=` holding pass, secret, token, key or auth) is hidden, with "move to a variable" suggested. A command is shown whole or refused. The **digest** holds a format number, the project, the limit, the containers left alone, each service's name and pinned image and everything read of the containers.

The page asks, without choosing:

- a name for the new project, and for services whose name is not valid here;
- for each published port: a web address of this app, or not public. **Default: not public.** Others are shown as suggestions for the Ports card. No plain port is suggested for a known database image. A port that was bound to 127.0.0.1 gets a warning: "Only this server could reach it";
- **each command, entrypoint and health check**: "contains no secret", or "move this value to a variable", which writes `$(NAME)`. **`adopt.start` names container, field, argument position and variable name, never the value**; the server takes the value from the container. For a part of an argument the text is marked `sd:"secret"`, so it stays out of the audit log;
- which containers to leave alone, and who will not reach them any more;
- **the longest outage**: 30 minutes, 1 to 360.

It shows sizes ("not known" for a folder), what is not carried over, and **the commands that bring the old app back by hand**.

### Adopting: `adopt.start`

Typed name and a fresh code. One job `adopt` in `LongKinds`, with lock key `adopt`: one adoption at a time. It checks the digest of the plan first.

| # | Step | If it fails |
|---|---|---|
| 1 | Create project, services, sealed variables, empty volumes. Write a row for each old container in the transaction that makes its service, so the service is held from its first moment | Old app still running; go back only cleans up |
| 2 | For each old container in reverse order: mark the row, set the policy, mark it, stop it | Go back |
| 3 | Resolve each folder again and check it again. Copy each mount; entries below another folder or volume mount of the same container are skipped and not counted, and the empty mount point stays. Count entries and bytes **as the stream delivers them**, walk the copy | Go back |
| 4 | **Each old container is still stopped and its `StartedAt` is unchanged.** Then one deploy at a time, in order | Go back |
| 5 | The same check once more, then state `adopted` | Go back |
| 6 | Domains and the web port, through their own actions | The page lists what is still closed, with a button |

**No visitor reaches the new app before step 6**, so going back before it loses no visitor's data.

**The deploys (step 4)** are ordinary queued jobs, never inline:

- `adopt` holds one worker and the lock `adopt`, never a service's lock. It queues one deploy, waits for the scheduler's end-of-job signal, then queues the next. The signal also comes before a retry, so `adopt` reads the job's state. That deploy takes `service:<id>` as always and runs on the other worker.
- **The one check:** `jobs.Held(tx, service, job)` in `internal/jobs/held.go` says that a service belongs to an adoption, unless `job` is that adoption's own `job_id` or `step_job_id`. It holds in every state but `adopted` and `closed`. In `returned` one thing passes: deleting the service. Queuing sets `step_job_id` in its own transaction.
- **It is asked by** `Pick`, every queuing function, the resync's `finishLocked`, `compose.Apply`, writes of a service's settings, cron jobs, one-off commands, and the actions that open an address or port. The resync neither starts nor removes anything of a held service.
- **`Pick` takes a return job first, then a step deploy**, then today's order, so other apps' deploys do not lengthen the outage.
- The image is the old container's **image id, never pulled**. The service's image is saved as **`repo@digest`** until a person changes it. So a later deploy never pulls a moved tag onto the adopted data.

**The copy:**

- Data is read out of the old, stopped container through Docker's archive call, which mounts its volumes [11], and written into the new volume through 0042's never-started helper, as plain tar. **Step D1 proves it for folders.** Not carried over: ACLs, most extended attributes, sockets (the stream leaves them out without a word). A sparse file arrives at full size, so a known size is a minimum: the page says "at least", and the check of free space during the copy protects the disk.
- Free space is checked every 64 MiB, as in 0042. 60 s without a byte ends the copy. The outage limit runs from the first stop to `adopted`.
- A single mounted file of up to 32 KiB becomes a **secret** config file (0038); a larger one is refused.
- **Nothing is found out after the outage that could be known before it** (ruled 2026-12-25). A single file mounted inside another mount is refused by the dry run, with both paths: "put the file into that folder or volume itself, remove the mount of the file, then check again". The clock file inside a mount is refused the same way. The dry run builds the service, its variables and its config files as they will be deployed and runs the checks of a deploy and of `files.set` on them (`deploy.CheckAdopted`, `deploy.CheckFiles`, the server's memory and CPUs); `adopt.start` runs them again with the answers and what it reads then, before the first stop.
- **Every variable is stored as a secret.** One whose name **and value** equal the image's own is left out. One under 8 characters cannot be a secret here: the plan names it, and the admin chooses "store it in plain text" or "leave it out".

**The restart policy** becomes `no` for every old container that has another one. Docker starts `always` again with the daemon [10]; D1 tests `on-failure` too.

### Going back

**The working states** are `queued`, `creating`, `stopping`, `copying`, `starting` and `returning`.

**There is one way into `returning`: `jobs.ReturnTx`.** In one transaction it sets the state, clears `step_job_id`, cancels the queued jobs of all services of the adoption, flags their running ones and inserts the job `adopt_return`. It is called

- **when a job `adopt` ends in a working state**, however it ends: an error, the outage limit, a panic, a cancel while queued. `finish` and `cancelTx` do this, as `endDeployTx` does for deploys;
- at the start, by the boot transaction (`interrupted.go`), before the scheduler runs, for every working state, even when all deploys had succeeded;
- by `adopt.go_back`.

**The job `adopt_return`:**

1. Close the new project's domains and ports, and switch off its cron jobs.
2. **Take each service's lock, one at a time**, then remove its containers. A deploy past its switch cannot be cancelled, so this waits for it.
3. Set the old policies and start, in order, the old containers **that ran**. Ten seconds later they must run. **One that no longer exists is recorded (`gone`), named on the page and skipped.**
4. **If no new container ever started** (no deploy of these services reached the stage `start`), delete the volumes that this adoption made. Otherwise keep them.

- It has the lock key `adopt` too. It is not a long kind, so no build blocks it. Doing it twice is harmless, and once it runs neither a cancel nor the outage limit stops it.
- **It tries up to ten times.** If it ends without success, `finish` sets `attention`, and the page shows the commands to run by hand. The services stay held. The boot rule does not run `attention` by itself.
- **`returned` stays held**, so no queued deploy or automatic update can start the new app beside the old one. The project can only be deleted, and must be before adopting again under the same name.
- **A ServerDock update waits:** before `Pause()`, and once more after it, `selfupdate.go` defers while an adoption is in a working state. Otherwise the paused scheduler would never run the step deploy, or the update would start with the old app down.
- **After a state restore** (0039), adoptions in a working state become `attention`, so that an old archive never restarts an old app by itself.

### Afterwards

- "Adopted on 3 March. The old containers are stopped and kept." with **Go back** and **Finish**.
- **`adopt.go_back`** says: "The old app continues with its data of 3 March, 14:02. What was written since then stays in the new volumes."
- **`adopt.close`** ends the record and deletes nothing. It works in `adopted`, and in `attention` with typed name and fresh code, so nothing stays stuck. There it says: "The new apps become ordinary apps, and one may start beside the old one. Delete what should not run."
- **Until `closed` or `returned`, `docker.prune` itself refuses** the adoption's containers and the volume names in `adoption_mounts`, whoever asks, asked right before each removal and not only in the preview. The page does not offer them. Images and networks need no rule of their own: the agent already keeps any that a container in any state uses.
- `compose_stacks` is filled with source `adopted`, so the person's own Compose file can be applied later and is compared.
- **`databases.register`** makes an adopted or template database one that ServerDock can dump, test and upgrade, when it knows the image family, variables and data path. **Refused while the service has a port forward, a public port, more than one container or an extra process.**

### Conditions for D3, D4 and D5

From the security and systems reviews of D2. Each is done when the test named with it fails without it. **Order:** D3 with D5, M2, M5, SHOULD 1 and SHOULD 5; then D4 with M1, M3, M4 and the rest. **`adopt.start` stays unregistered until the return job exists** (D4).

#### Stop and copy (D3)

| # | Condition | Test that proves it |
|---|---|---|
| D3-1 | `adopt.start`: typed name, fresh code, session only, refused for members. The job computes the plan again and compares the digest before the first stop. The job row and `job_id` are inserted in one transaction. It **refuses instead of queuing** (SHOULD 1), checked in the transaction that inserts the job, which is what lets the fresh code still count when the job runs | the policy table of the action; a changed container between plan and run stops the job with nothing stopped |
| D3-2 | `adopt_policy`, `adopt_stop`, `adopt_start`, `adopt_copy`, `adopt_file`: local only, full id **and creation time**, refuse any `serverdock.*` label. Not in the enrolled list | a table over every op: wrong time, our label; the op table test |
| D3-3 | No code path removes or renames an old container, or deletes its volume, folder, image or network | every Docker request of a full run is recorded; none of them does |
| D3-4 | The row is written before the thing is touched: old policy, `was_running` and `StartedAt`, then the change | the fake Docker reads the row when the call arrives |
| D3-5 | `Outside` right before the copy and again after it; the resolved path, device and inode are compared, and mode and modification time with what the archive call reports for the mount. A folder with a parent writable by "other" is refused. Any difference goes back and deletes the copy | a link swapped during the copy; a folder replaced; a world-writable parent |
| D3-6 | Sharing is checked again after the stops and after the copies, with a fresh list | a container started on the folder during the copy |
| D3-7 | Values are read on the server side only and sealed at once; never in job input, `choices_json`, logs, errors, audit or the digest; an error names the variable only | a marker value, searched in the whole database and the log |
| D3-8 | The real command is taken from the container again. Only a variable's **whole, exact** value becomes `$(NAME)`, never the value, even after "no secret". Any other form, and any overlap, counts as a hidden part and gets a variable of its own. If the person leaves out a short variable that a command uses, refuse, since `$(NAME)` would point to nothing. In a shell health line `"$NAME"` or a refusal. An original `$(` is escaped | a table of commands and health lines through to the stored service, with a URL's password, a percent-encoded and a trimmed value, two that overlap, and a short variable left out |
| D3-9 | A choice names container, field, argument position, **part number** and variable; `adopt.plan` gives each hidden part with the name in front of it (`B_SECRET`). Parts are counted from the positions found, not from the shown text: a container's own argument may literally contain `[hidden]`. Unknown, out of range and missing answers are refused. A hidden part is answered by itself and is always moved to a variable, so it is stored sealed; it cannot be left in the command (ruled 2026-12-25). One under 8 characters becomes a plain variable, by a tick that says so | a table of choices; one argument with two hidden parts |
| D3-10 | Copy only into a new, empty volume of this adoption, through 0042's never-started helper. Only relative names without `..`; no device nodes; a hard link only inside the same copy; nested folder and volume mounts left out; expanded sparse files counted against free space every 64 MiB; sockets are not copied (Docker's archive stream leaves them out, so they are not counted) | hostile archives from a fake; a real copy with a nested mount, a socket and a sparse file |
| D3-11 | A single file is read through the archive call, regular, at most 32 KiB, stored as a secret | a link and a large file in its place |
| D3-12 | The outage limit, 60 s without a byte and cancel all end in going back; a cut stream is never a finished copy | each, with a fake that stalls and one that cuts |
| D3-13 | D5 lands together with D3 | `docker.prune` asked for each protected thing directly |
| D3-14 | Warn when another container mounts the Docker socket: it can restart or replace the old containers | a plan with such a container |
| M2 | A stop that was sent is waited for, on a context that cancel does not reach, limited to grace + 30 s. In the return, a container with `stop_touched = 1` that still runs with its old `StartedAt` is looked at again after its own stop time + 10 s, and started if it went down | first proven on 25, 27 and 29: a stop goes on after its caller is gone; then a kill during a long stop: still running a minute later |
| M5 | One function, after the stops, after the copies, before each deploy and before `adopted`: the old id exists, is stopped, has the same `StartedAt` and policy `no`; and by **the plan's own sharing rule** nobody else has its data. Readers that were ticked and containers left alone by id are allowed (also one left alone that carries the same Compose project and service). Anything new, or anything that can now write, goes back, and the person is told if such a new container runs. `StartedAt` is written again **after** the stop | `docker compose up -d` with a changed file during the copy; a restart between step 1 and the stop; a ticked reader of `/` and a running copy left alone do not send it back, the same reader made writable does |
| SHOULD 1 | `adopt.start` refuses while another adoption is under way, or a long job or an update job is running, or queued and due (`run_after` not after now). Checked in the transaction that inserts the adoption job. A job that becomes due during the adoption waits as every long job does | each case; a job that becomes due during an adoption waits |
| SHOULD 5 | The by-hand commands (names only) are written to a file in DATA before the first stop and deleted at `closed` or `returned`; `state restore` prints it if it exists | the file before the first Docker change; a restore with it |

#### Deploys and going back (D4)

| # | Condition | Test that proves it |
|---|---|---|
| D4-1 | Before the first deploy, between deploys and before `adopted`: M5 holds (it covers "each old container still stopped, same `StartedAt`, policy `no`") | M5's |
| D4-2 | Only `step_job_id` passes the hold; set in the queuing transaction, cleared by `ReturnTx` | a second deploy, cron, one-off command, resync, webhook and automatic update in every state |
| D4-3 | The old image id for the first deploy, never a pull; `repo@digest` is saved, without weakening `compose.Record`'s tag rule for others | the pull is not called; the stored image |
| D4-4 | The normal policy check on every deploy; an adopted database gets no public port; `databases.register` keeps its checks | a table |
| D4-5 | Nothing is reachable before `adopted`: no domain, port or forward; afterwards through their own actions, with their own confirmation and code | each action while the adoption is open |
| D4-6 | One way back, `jobs.ReturnTx`, in the transaction of the job's end: failure, limit, panic, cancel, boot | each |
| D4-7 | Going back removes only containers with this install's label and a service of this adoption. All new ones are **stopped** before an old one starts (M3): two never run on one port. A new one that cannot even be stopped still blocks the old ones, and it ends in `attention` | Docker's events; a new one that cannot be removed |
| D4-8 | Volumes are deleted only if listed in `adoption_mounts` and no container of the adoption ever started; in doubt they stay | a started and a never started deploy; unknown |
| D4-9 | Old containers: same id and creation time, else `gone`. Start only `was_running = 1`; policy and retry count exactly | a stopped one stays stopped |
| D4-10 | `adopt_return` can run twice, survives a kill at every step, cannot be cancelled once it runs, works through internal code and not `Registry.Invoke`; after ten tries `attention`, still held, with the commands | run twice; the crash table |
| D4-11 | `go_back` needs typed name and fresh code and names the time from which data stays behind; `close` in `attention` the same | the policy table |
| D4-12 | After a state restore nothing starts an old container by itself | a restored archive |
| D4-13 | Every stop, start, policy change and removal is audited with container name and adoption id; the system-run return is listed in `docs/security.md` under unattended actions | the audit rows; the document test |
| D4-14 | Kill tests: old and new never run together | the crash table, which hits every different state once. Decided 2026-12-25: a kill after every single row and call is left out. A new state added while building gets its own row in the table |
| M1 | Every state write of `adopt` names its job and the state it expects (`WHERE id = ? AND job_id = ? AND state = ?`); no row changed: stop at once and touch nothing more | `go_back` at the moment `adopt` writes `adopted` |
| M3 | The return: ports closed before old containers start, domains and DNS best effort; all new containers (found by label, helpers and one-off ones included, not by deploy rows) stopped before an old one starts, one that cannot be removed is reported; every old one is tried, then it fails with the list | one old container that cannot start; the DNS provider unreachable |
| M4 | Each try of the return first waits for Docker to answer, up to an hour | Docker away for 15 minutes: not `attention` |
| SHOULD 2 | A deploy asks `jobs.Held` again after it has the service's lock | a deploy picked just before going back |
| SHOULD 3 | Before `adopted` every new container still runs; each service is resynced afterwards | one that died while a later one was deployed |
| SHOULD 4 | If the end of `adopt` or `adopt_return` cannot be written, it is tried until it is | a failing database write |
| SHOULD 6 | `attention` raises an alert | the alert |
| SHOULD 7 | `go_back` from `adopted` looks at the old containers first and names missing ones in the confirmation, before the running app is removed | a removed old container |

A step deploy has **one attempt**: its end signal then always means the end, and the outage is shorter.

#### Can be left out without losing safety

Retries of a step deploy; waiting adoptions (SHOULD 1); own rules for images and networks in D5; a kill after every single row and call, in favour of the table below (see D4-14).

#### Crash points the tests must hit

After each: the old app runs with its old policy, its volumes have the same checksums, and old and new never ran together (watch Docker's events).

| # | Kill or event | Also check |
|---|---|---|
| 1 | Project and rows made, nothing touched | Old app never restarted |
| 2 | Policy row written, policy not changed | Policy is right |
| 3 | Policy `no`, not stopped | Policy restored, no outage |
| 4 | **During a stop with a long grace time** | Still running a minute later (M2) |
| 5 | First of two containers stopped | Both run |
| 6 | Half a volume copied | New volumes and helper gone |
| 7 | Step deploy queued | It never runs |
| 7b | Step deploy: container **created, not started** | Removed; the new volumes may be deleted |
| 8 | Step deploy: container started, not committed; **kill twice, before and after the stage `start` is written**. The stage is written **before** Docker is asked to start, or "no container ever started" is wrong and volumes with data are deleted | Container gone, volumes kept |
| 9 | Between two step deploys; after the last, before `adopted` | Goes back |
| 10 | After `adopted`, before the domains | New app stays, old one stays stopped |
| 10b | `go_back` **from `adopted`**, with a domain open; repeat rows 11 and 12 from there | **The new volumes are kept**, since they hold data written after the adoption |
| 10c | Return: first of two **new** containers stopped, the second still running | No old one starts before both are stopped |
| 11 | Return: new ones removed, no old one started | |
| 12 | Return: policy restored, not started; first of two started | |
| 12b | Return: all old ones run, new volumes half deleted, `returned` not written | The second run restarts no old one, and a missing volume is no error |
| 13 | Docker restarted during the copy, during a step deploy, during the return, **and once after `adopted`** | The old containers stay down after `adopted` |
| 14 | Docker away for 15 minutes during the return | Not `attention` (M4) |

Not kills, and needed: `go_back` at the moment `adopt` writes `adopted` (M1); `docker compose up -d` with a changed file during the copy (M5); one old container that cannot start while the others can (M3); DNS provider unreachable during the return (M3); a failed database write at the job's end; a host reboot, simulated in docker-in-docker, at 5 and 11.

## E. Templates

### Format

`templates/<name>/compose.yaml` is an ordinary Compose file that also runs with `docker compose`. `templates/<name>/template.toml`:

```toml
name     = "Umami"
version  = "1"                 # of the template
summary  = "Website statistics without cookies"
homepage = "https://umami.is"
source   = "https://github.com/umami-software/umami"
licence  = "MIT"
docs     = ["https://github.com/umami-software/umami/blob/master/docker-compose.yml"]
web      = { service = "umami", port = 3000 }
needs    = { https = false }

[first_account]                # required
kind = "default"               # generated | setup | default
note = "Sign in as admin with the password umami, then change it."

[[first_account.then]]         # optional: what happens when the account is claimed
effect   = "close_signup"
service  = "app"
variable = "SIGNUPS_ALLOWED"

[[database]]
service = "db"
engine  = "postgres"

[[variable]]
name     = "APP_SECRET"
generate = 32                  # made by ServerDock, stored as a secret

[check]
path   = "/api/heartbeat"
status = 200

[test]
from = { umami = "…older version…" }
```

`[[process]]` (`service`, `name`, `command`, `replicas`) may create processes, because the installer confirms them.

| `first_account.then` effect | Meaning |
|---|---|
| `close_signup` | The named variable of the named service, `"true"` until then, is set to `"false"` and the service is deployed again: nobody else can make an account |

A template names a variable for an effect and never a value. The reader refuses any other effect, a variable that is not `"true"`, and `then` on a `generated` account.

- Embedded in the binary, read only when the page is opened. **No remote catalog.** Otherwise the reader is the Compose reader: **a template can do nothing else a pasted file cannot.**
- **`templates/images.lock`** holds the digest that CI tested for every tag, and CI fails when tag and lock do not match. **Install and update deploy that digest** (`PinDigest`). `image_ref` stays a tag, so ADR 0024's automatic updates work. A later ordinary deploy pulls the tag, as for every app. A nightly check reports a tag that was moved.

### The first account

| Kind | Meaning | Before the admin confirms |
|---|---|---|
| `generated` | ServerDock makes the password, sealed; the page reveals it | Nothing held back |
| `setup` | The first visitor makes the account | **No domain and no port, unless a site login of ServerDock is in front** |
| `default` | The app starts with a known login | The same |

For `setup` and `default` the install makes that site login first and opens the domain behind it. The admin claims the account and presses **"The account is claimed"** (`templates.claimed`). Until then `services.remove_login` for the last login, and a domain or web port without a login, are refused. **While unclaimed, `ports.set` is refused for every service of the project, login or not**, because a raw TCP port goes past the login, **and `compose.deploy` on it is refused**, because an ordinary stack has no such mark. CI rejects a template without `first_account`.

### Actions

- `templates.list`, `templates.get`; `templates.install` `{template, project, values, domain?, deploy}`; `templates.claimed` `{project}`; `templates.update` `{project}`.
- An update runs B's comparison, so changed settings stay. It shows both versions and offers a backup first when there is a database.
- **`templates.update` refuses a new major version of a database** and points to `databases.upgrade`. For the app's own image a template may move to a new major version: the snapshot says `major_ok`.
- **`major_ok`** is never set for a database, whether named in `[[database]]` or registered. `Validate()` accepts it only with `PinDigest`, `pinned()` clears both (`deployactions.go:299`), and no action input carries it. `settingsMatchLive` ignores it, like the image fields (`autoupdate_run.go:657`); otherwise a template update would stop automatic updates for good.
- Applying one's own Compose file to such a project, once claimed, turns it into an ordinary stack; the page says so before.

### The first eight

| Template | Image | Licence | amd64 + arm64 | First account | Why |
|---|---|---|---|---|---|
| Uptime Kuma | `louislam/uptime-kuma` | MIT | yes, for its base images | setup | One container, one volume |
| Vaultwarden | `vaultwarden/server` | AGPL-3.0 | yes | setup; sign-up is open upstream, and E2 decides how the template closes it | HTTPS, its own address in a variable |
| Gitea | `gitea/gitea`, `-rootless` tags | MIT | yes | E2 decides | Runs as a user; SSH as a port suggestion |
| WordPress | `wordpress` (Docker official) | see WordPress | yes | setup | MySQL |
| Umami | `ghcr.io/umami-software/umami` | MIT | yes | default (`admin`/`umami`) | Postgres, `init`, health check |
| listmonk | `listmonk/listmonk` | AGPL-3.0 | yes | E2 decides | Postgres, own command that also upgrades |
| ntfy | `binwiederhier/ntfy` | Apache-2.0 / GPL-2.0 | yes | generated; anonymous access is open upstream, so the template denies it | Own command, two volumes |
| Actual | `actualbudget/actual-server` | MIT | yes | E2 decides | One container, health check from its image |

- Written by us from each project's own README, Compose file and licence, not from another product's catalog. `template.toml` holds the links, and the page shows them.
- "E2 decides" is treated as `setup` until the project's own documentation says otherwise.
- **Exact versions and digests are chosen in E2.** Memory figures come from CI.

### CI

`.github/workflows/templates.yml`, with the real binary and real Docker, for each template:

1. install the older version from `[test] from`, with generated values;
2. wait for the health gate, call `[check]`, write a marker file into each volume;
3. for `setup` and `default`: a request without the site login must not reach the app;
4. update through `templates.update`;
5. check again: health, `[check]`, markers, no restart within 60 s, the same volumes;
6. record memory after 60 s and the size of the images.

| When | What |
|---|---|
| Pull request that changes a template, the Compose reader or the installer | Changed templates, or all; amd64 |
| Every night | All, amd64 and arm64 (`ubuntu-24.04-arm` [12], which the nightly bench uses already) |
| Release | The nightly result must be green for the release commit |

- **Updates:** Dependabot reads Compose files [13] and opens one pull request per image; the job decides, and a person merges with the new lock.
- A template that stays red for 30 days, or whose project is abandoned or changes to a closed licence, leaves the catalog. Installed copies go on running, and the page says that no more updates come.
- **Contributions:** the two files, a source link for each setting, a licence, an exact tag for both processors, `first_account`, and a green run.

## Who may do what

"Fresh code" is a signed-in admin with a fresh second factor. No name is added to `member.go`, so members are refused everything here; **a build that a member starts still gets the file of its commit.** No webhook and no change request may call a row.

| Action | Risk, scope | Admin | Admin token | Write token | One-app token | Member | AI client |
|---|---|---|---|---|---|---|---|
| `services.set_config_file`, `services.set_run_options` | mutate, admin | yes; bind mount: fresh code | yes; never with a bind mount | no | no | no | no |
| `services.config_file` | read, admin, audited | yes | yes | no | no | no | no |
| `compose.check` | read, admin | yes | yes | no | no | no | no |
| `compose.deploy` (as today) | mutate, sensitive | fresh code | no | no | no | no | no |
| `builds.upload_begin`, `builds.start_upload`, PUT | mutate, write | yes; bind mount: fresh code | yes; never with a bind mount | **no** | its app; never with a bind mount | no | no |
| `builds.list`, `.get`, `deploys.list`, `.get` | read, read | as today | as today | as today | its app | as 0039 | as today |
| `builds.log`, `deploys.log` | read, write | as today | as today | as today | its app | as 0039 | no |
| `templates.list`, `templates.get` | read, read | yes | yes | yes | no | no | **yes**: our own public text |
| `templates.install`, `templates.update` | mutate, sensitive | fresh code | no | no | no | no | no |
| `templates.claimed`, `databases.register` | mutate, sensitive | fresh code | no | no | no | no | no |
| `adopt.status` | read, admin | yes | yes | no | no | no | no |
| `adopt.plan` | read, session only, **audited** | yes | no | no | no | no | no |
| `adopt.start`, `adopt.go_back` | destructive | typed name, fresh code | no | no | no | no | no |
| `adopt.close` | mutate, session only | yes; in `attention` typed name, fresh code | no | no | no | no | no |

`adopt.status` gives names and states only, never a command.

**Rows that only the job runner may call**

| Action | Runs as | Checked when it runs | Session revoked meanwhile |
|---|---|---|---|
| `jobs.run_build` with an upload | who queued it; a token with its `upload_only` | app still there, not a database; with a bind mount **who** queued it, not the fresh code again, because a build can outlast it (0039) | the build is cancelled |
| `jobs.run_adopt` | the admin | still an admin; password and authenticator unchanged; the fresh code still counts, otherwise refused before anything is touched; digest of the plan | **it goes back**; before the first stop that only cleans up |
| `jobs.run_deploy` of an adoption | the admin | is it `step_job_id`? | cancelled, and the adoption goes back |
| `jobs.run_adopt_return`, asked for by a person | the admin | as `run_adopt` | while it still waits for its first run it ends, and the adoption has its earlier state again; once it runs, **it finishes** |
| `jobs.run_adopt_return`, after a failure or a restart | system | state `returning`; only rows of that adoption | no session involved |

Signing out or letting a session expire stops nothing, as today. The last row goes into "Unattended destructive actions" in `docs/security.md`: it removes containers that ServerDock made for this adoption, deletes their volumes only if none of them ever started, and starts the old ones.

## Agents

- **New ops, local only:** `adopt_read`, `adopt_policy`, `adopt_stop`, `adopt_start`, `adopt_copy`, `adopt_file`. Each takes the full id **and creation time**, and refuses a container with any `serverdock.*` label. The allowlist for enrolled servers does not change.
- **An older agent on an enrolled server** does not know the `run` fields. The agent reports `run/1`; without it a deploy that needs them is refused before anything starts: "update the agent on X".
- Compose, builds, uploads, templates and adoption are not available on enrolled servers. That is so today for the first two.

## Footprint budget

- **Idle memory and CPU: no change.** No timer, poller, goroutine or container.
- A Docker health check runs a program in the person's own container at each interval. Never the default, and the form says so.
- **While working (estimates):** an upload about 1 MB of buffers; an adoption copy about 10 MB, 0042's figure; one short BuildKit run more per Git build with the file on.
- **Binary, estimate +250 KB** gzip on 21.67 MB (measured after 0038): TOML reader 55, adoption 65, Compose and comparison 45, uploads and CLI 40, templates 35, matcher 10. **Measured for the first two, with their callers not yet built (linux/amd64 without `-tags spa`, gzip): TOML reader 86 KB, matcher and archive writer 18 KB**, not 55 and 10. The estimates were guesses at the libraries before there was code; the figures include our own reader and writer and what the libraries pull in.
- **Panel JS, estimate +20 KB** gzip on 367.4 KB, in lazy chunks.
- Two new modules: `BurntSushi/toml` (MIT; it lists keys that nobody read [14]) and `moby/patternmatcher`.
- The coordinator reports that the maintainer approved higher size ceilings for Phase 2. Step 7 replaces the estimates and writes the reason in the ADR.

## Security notes

| New input | Who controls it | What holds |
|---|---|---|
| `serverdock.toml` | anyone who can push | 64 KiB, known keys only, nothing outside the container, limits only downwards |
| Upload | a token on a laptop or in CI | Written new as plain tar, unpacked as the builder's user, one app per token, never with bind mounts |
| A cloned folder | a stranger | Never names its target; links are not followed |
| Compose file, template | the person; our repository | The one reader, the one create check |
| Old containers | whoever started them | Every field judged; id and creation time in every op |
| Contents of old mounts | the old app | Never interpreted: a stream from one container into a new volume |

- **Values of old variables** go from the agent to the sealed column. They are in no plan, log, audit row or error; a test plants a marker in a variable, a command and a health check, and searches them all.
- **Commands** are stored in the clear and `services.get` shows them at read scope, to AI clients too. That is why adoption asks about each one.
- The sealed columns are in `AppColumns()`, so re-key and `admin reset` cover them. A deploy that needs a lost file is refused: "build again".
- Rows of `service_config_files` that no kept deploy or build uses go with the old builds.

## Rolling ServerDock back

- An older ServerDock refuses the newer database, so the update's own rollback puts the copy from before back.
- **Going back by hand after an adoption is dangerous, whether the adoption is open or closed:** the restored database does not know the new project, its containers count as orphans and are removed (`resync.go:190-195`), and the old ones are still stopped or gone. **The release notes and the guide say:** choose "Go back" first on open adoptions; for closed ones, take a volume backup first. The commands for the old containers are in the guide.
- Apps from uploads go on running; their next deploy needs a new upload.

## Tests

**Unit, by track**

- **0:** the migration on a filled 0027 database; existing sources get `config_path` NULL; a deleted app revokes its token and `upload_only` stays; `job_waits` with success, failure, cancel, replacing a queued and a running predecessor, a predecessor that failed **before** the follower was queued, an unrelated service that fails, boot, pruning; `Held` for each caller and state; **`adopt` ending by error, panic, limit and a cancel while queued always leaves a queued `adopt_return`**; a return that ends without success; a return while a deploy is past its switch, and with a deploy still queued; an update during an adoption, also with only the return queued; a restored archive; `major_ok` after a redeploy, a rollback and in `settingsMatchLive`; the copy test; every row of both policy tables, session revoked included.
- **A:** each key; "What wins" row by row, among them a rollback that runs no `[deploy]`, redeploy with the switch off, promotion with another path, **an uploaded app that keeps its file's port after a redeploy** and a promotion between two such apps; 17 build arguments, and 16 with 6 secrets and a Git token; a file with processes, replicas and `[static]` on an ordinary service; a process only in the file; `[env]` in a cron job; refused secrets; a fuzz test for the reader.
- **B:** the comparison over all fields; **keep, then the same file again**; the apply that failed at service 2, then the file taken back; a database deleted in the panel; an app changed between check and deploy; `22:22`, UDP and a second published port; the schema walk.
- **C:** each refused entry; a linked context folder; limits; more bytes than announced; a cut connection; another person's id; the one-app token on every other action; a database service; a killed CLI, then the sweep; the sweep during a slow upload.
- **D:** every `HostConfig` field with a value that is not the default; an unknown field; each denied path directly, through a link, and changed between plan and copy; shared folders with parent and child; no value in any output; "go back" twice, and with an old container removed by hand; `adopt.close` in every state; prune asked directly.
- **E:** a template without `first_account`; a lock that does not match; while unclaimed: remove the login, open a TCP port, apply a Compose file; a major database version; `databases.register` with an open forward and with two containers.

**A crash in the middle: `SIGKILL`, real Docker, started again**

| Where | What must be true afterwards |
|---|---|
| While the file is read, or during a build from an upload | The build failed, the live app runs, no upload file is left |
| While an upload arrives, or between PUT and `start_upload` | Nothing queued, file gone |
| Between two services of a Compose apply | The next check lists what is missing and keeps nothing by mistake |
| Between two deploys of a chain | The follower runs, or ends with its reason |
| Adoption: after each row, after the policy, after a stop, in a copy, between two deploys, after the last deploy, during "go back" | **The old app runs with its old policy, its volumes have the same checksums, and no new container ran beside it** |
| Between `adopted` and the domains | The new app runs; the page lists the closed addresses |
| During `templates.update` | The old or the new version runs, never neither |

**Integration with Docker:** a private repository with and without the file; `up` with odd names and links; adoption of a stack with Postgres, a folder, a single file and `always`, a daemon restart, then "go back"; adoption with a disk that fills up, a copy past its limit, an old container started by hand during the copy; two other apps deploying meanwhile.

**Playwright with axe**, all layouts: the marks in Settings, Compose conflicts, the catalog and an install up to "claimed", the adoption page with a refusal and the command questions, a running adoption, "go back".

**By hand on a 1 GB VPS:** adopt a real WordPress stack and go back; `up` over a slow line; install and update Umami; memory watched each time.

## Tracks and the files they own

One owner per file. Track 0 is finished before the others start; a file it hands over is named.

| Track | Owns | Starts after | Lines without tests, estimate |
|---|---|---|---|
| **0** | `0029_*.sql`, `secretbox/registry.go`, `internal/jobs`, `agent/protocol.go`, `internal/policy`, `dockerapi` create fields; `deploy/{resync,interrupted,deployactions,snapshot,spec,clone,services,domainactions,siteactions,ports}.go`, new `deploy/runoptions.go`; the line for `Held` in `deploy/{command,env,files,volumes,deploycommands,cronactions,oneoff}.go`; `statebackup/restore.go`; `cmd/serverdock/{server,deploywiring,selfupdate}.go`. Hands over to A: `rundeploy.go`, `tasks.go`, `cron.go` | 0043 | 1,500 |
| **A** | `internal/appconfig` (new), `build/{argv,run,builder,logbuf,readconfig}.go`, `deploy/{snapfreeze,promote,autoupdate_run,builds,buildrun}.go`, `loadEnv` in `rundeploy.go`, `tasks.go`, `cron.go`; the builds page and the marks in Settings | 0 | 1,200 |
| **B** | `internal/compose` with the suite, `docs/compose-support.md`, `site/src/docs.config.ts`, `ci.yml`, `ci-scope.sh`; the Compose page | 0 | 1,300 |
| **C** | `internal/uploads` (new), `build/uploadsource.go`, `api/{uploads,routes}.go`, `appcli/up.go`, `cmd/serverdock/main.go`, `internal/auth`, `actions/policy.go`; the token page | 0; **C3 after A3** | 1,100 |
| **E** | `templates/`, `internal/templates` (new), `databases/register.go`, `templates.yml`, `dependabot.yml`, `appcli/templates.go`; the catalog pages and the sidebar | B2 | 1,100 and eight templates |
| **D** | `internal/adopt` (new), `agentops/adopt.go`, `dockerapi/adopt.go`, `internal/dockerview`, `appcli/adopt.go`; the Docker and adoption pages | B2, E3; **last** | 1,900 |

**A, B, C1 and C2 run side by side.** A3 also makes A's files ready for uploads (the interface `build.Source`, the exec with standard input, and `queueBuilt` without the Git check at `buildrun.go:500-504` for `source = 'upload'`), so C3 edits none of A's files.

## Steps

Each is one session and ends with its tests green.

0. **0.1** migration, sealed columns, copy test. **0.2** `job_waits` in queue, `Pick`, `supersede`, end and boot. **0.3** run options from action to container, create check, health kind `container` for the main process and, as the image's own check, for extra processes (0043), `major_ok`, `run/1`. **0.4** `Held` and its callers; `ReturnTx` from `finish`, `cancelTx` and the boot pass; the update that waits; the state restore. All tested with rows made by hand. **0.5** interfaces and empty registrations: `build.Source`, `compose.Apply`, `adopt` and `templates` types, job kinds.
1. **A1** 43-C1's result for one file: missing file, pinned commit. **A2** reader and refusals. **A3** overlay, stage `config`, rollback, redeploy, promotion; the upload source. **A4** build arguments and secrets. **A5** screens.
2. **B1** the schema walk, today's cases, the table. **B2** the comparison and `compose.Apply`. **B3** new keys, notes, port suggestions, waiting; the count on real files. **B4** comparison with Docker in CI. **B5** screen. **B6** real files.
3. **C1** the archive writer with its fuzz test. **C2** route, actions, sweep. **C3** the build. **C4** CLI. **C5** token right and form.
4. **E1** format, reader, `list`, `install`, `first_account`. **E2** three templates with exact versions, the lock and the workflow on amd64. **E3** `databases.register`. **E4** `update`; the other five. **E5** arm64, the nightly run, Dependabot. **E6** screens, contribution guide.
5. **D1** the proof on the oldest supported Docker: folders and volumes out of a stopped container; the restart policy of a stopped container; `on-failure` after a daemon restart; what ServerDock's user can resolve in a private home folder. **D2** `adopt_read`, `adopt.plan`. **D3** stop, copy, limits. **D4** step deploys, go back, crash tests. **D5** prune protection. **D6** screens and CLI.
6. Merge. Regenerate `openapi.json`, `api-types.ts` and the size entries once.
7. Measure: size, idle memory before and after, an adoption of 5 GB, template memory. Write the figures here.
8. Reviews and fixes.
9. Guides, `security.md`, `architecture.md`, `features.md`, `roadmap.md`, changelog. ADRs with the next free numbers: the config file and what wins; adoption by copy, which amends 0025; templates, their first account and licence, which closes the question in 0001.

## Reviews required

| Review | What |
|---|---|
| `security` | Both policy tables, the config file, the archive writer, the one-app token, the field judge and paths of adoption, `first_account` |
| `systems` | `job_waits`, `Held`, `ReturnTx`, the comparison, adoption's steps and boot rule |
| `accessibility` | Every screen; long-running adoption states announced once |
| `footprint` | Step 7 |
| `reviewer` | Every diff |

## Risk

Many real containers may be refused by the strict field rule. The page names each field, and the list in the code can grow.

## Not confirmed

| Fact | Settled in |
|---|---|
| One file as a named Git context, with a private repository; an empty result for a missing file | **Proven** (43-C1 and A1: `internal/build/static_integration_test.go`; the call is in [0043, "C1: proven / not proven"](0043-app-shapes.md)). The path is given as a pattern (`serverdock.tom[l]`); a pinned commit reads that commit, not the branch head |
| The restart policy of a stopped container can be changed, and set back | **Proven** (D1, Engines 25.0.5, 27.5.1, 29.10.1): `POST /containers/{id}/update` to `no` and back, `MaximumRetryCount` too; a container started after that comes up again with the daemon. `--rm`: 409 for any policy but `no` |
| Whether Docker starts `on-failure` containers with the daemon | **Proven** (D1, same three, a clean restart and a killed daemon): yes, when it ran at the stop **and when it had been stopped by hand** (exit 137); not after exit 0 or with its tries used up. `always` starts again although stopped by hand; `unless-stopped` does not; `no` never. So the policy `no` is needed for every other one, as designed |
| Folders and volumes are read out of a stopped container | **Proven** (D1, same three): named, anonymous and folder mounts and a single file; numeric owners, set-id bits, hard links, FIFOs, links kept as links. `path=/x/.` gives names relative to the mount. Sockets are left out without a word; extended attributes are not carried; a sparse file arrives full size; **a mount inside the asked path is part of its stream** |
| Whether a stop goes on after its caller is gone (systems M2) | **Proven** (25.0.5, 27.5.1, 29.10.1): the stop request was given up after 2 s of a 12 s grace time; the container still ran, a `start` in between did nothing (same `StartedAt`), and it was down 16 s later (exit 137), with the policy `always`. So M2 is needed |
| Whether ServerDock's user can resolve folders in a private home | **Proven** (D1): no. A parent with mode 0700 or 0750 ends resolution (0711 does not). `PrivateTmp=yes` hides `/tmp` and `/var/tmp` as well. Such folders are refused |
| `tar` in the BuildKit image unpacks every entry that the writer keeps | C3 |
| First accounts of Gitea, listmonk and Actual; the ones named come from the security review, WordPress from general knowledge | E2 |
| Gitea's ports and variables; Uptime Kuma's final arm64 image; WordPress' licence text | E2 |
| The SQL with the last change (one column, one index less) | 0.1 |
| All sizes and memory figures not marked as measured | 7 |

## Questions for the maintainer

| # | Question | Default |
|---|---|---|
| 1 | What does "template CI green" mean for closing Phase 2? | All templates install, pass and upgrade on amd64 and arm64 on the release commit |
| 2 | Licence of `templates/`? (asked already) | MIT; the rest stays AGPL-3.0 |
| 3 | The first eight templates? | As listed |
| 4 | Adopt by copy only, although it needs the space twice and stops the app meanwhile? | Yes |
| 5 | Settings from the file win, but variables from the panel win? | Yes |
| 6 | Read the file by itself? | New apps from Git: yes. Existing apps: off until switched on |
| 7 | A token that may only upload to one app? | Yes |
| 8 | Start, stop and restart for foreign containers now? | No |

## Sources

1. Compose specification: `schema/compose-spec.json`, `workload_spec.md`, `LICENSE` — https://github.com/compose-spec/compose-spec
2. `cmd/buildctl/build/secret.go` — https://github.com/moby/buildkit/blob/v0.34.2/cmd/buildctl/build/secret.go
3. Dockerfile reference, `ARG` — https://github.com/moby/buildkit/blob/v0.34.2/frontend/dockerfile/docs/reference.md
4. `docs/reference/buildctl.md` and `frontend/dockerui/namedcontext.go` — https://github.com/moby/buildkit/tree/v0.34.2
5. BuildKit README, tar exporter — https://github.com/moby/buildkit/blob/v0.34.2/README.md
6. `AllowEmptyWildcard` in `frontend/dockerfile/dockerfile2llb/convert_copy.go` — same tree
7. https://github.com/docker/awesome-compose/blob/master/LICENSE
8. https://github.com/moby/patternmatcher/blob/main/LICENSE
9. `pkg/api/labels.go` — https://github.com/docker/compose
10. https://github.com/docker/docs/blob/main/content/manuals/engine/containers/start-containers-automatically.md
11. `daemon/archive_unix.go`, `daemon/containerfs_linux.go` — https://github.com/moby/moby
12. https://github.com/github/docs/blob/main/data/reusables/actions/supported-github-runners.md
13. https://github.com/github/docs/blob/main/data/reusables/dependabot/supported-package-managers.md
14. `meta.go`, `COPYING` — https://github.com/BurntSushi/toml
