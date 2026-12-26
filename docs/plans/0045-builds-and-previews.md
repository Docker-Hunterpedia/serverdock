# Plan 0045 — Builds and previews: a preview per pull request, Railpack, builder servers, GitHub Actions, arm64

Status: **APPROVED** (2026-12-23) after two review rounds (reviewer, security, systems). The reviews of each diff are still to come. Author: planner. Migration **0030**.
Builds on 0039 (0023), 0040 (0024), 0041 (0025), 0042 with its step **B7** (0026, 0028), 0043 (0027), 0044 (0029). Plan 0046 (0031) builds on track 45-C.

## Goal

| Track | Roadmap, Phase 2 | `features.md` |
|---|---|---|
| 45-A, 45-B | "PR previews incl. Compose; Compose diff review"; "Preview lifecycle (auto-delete, cap, DB seed, fork approval)" | "PR preview deployments", "Compose change review", "Preview lifecycle" |
| 45-C | "Builder servers"; "Build for target architecture (arm64)"; Git builds for enrolled servers | "Dedicated builder server", "Build for the target server's CPU architecture" |
| 45-D | "Railpack zero-config builds" | "Railpack auto-build" |
| 45-E | "CI build mode (generated GitHub Actions)" | "Build in CI" |
| 45-G | "templates tested on arm64" | the second half of the same line |

**In one paragraph.** A preview is an environment of plan 0039, made and deleted by ServerDock. It gets its own variables, never production's. Code from a fork runs only on a server that holds nothing but previews, after an admin approved that one commit. Builds gain a second method (Railpack) and two more places to run (an enrolled server, or GitHub). A build always runs on a machine with the processor of the app's server.

## Out of scope

| Left out | Why | What stays open |
|---|---|---|
| A comment on the pull request | A commit status can carry the link; a comment needs wider rights and three API clients | `features.md` "PR comment is open" |
| Previews from images built in CI | A fork's workflow gets no secrets and a read-only token [1] | that part of "Preview lifecycle" |
| **Previews for Bitbucket** | Its payloads and refs could not be confirmed | "PR preview deployments" names Bitbucket as open |
| Fork and bot pull requests of private repositories | Fetching them needs a token, and the server for forks never gets one | said on the page |
| Previews on an enrolled server for a project with a database | Databases run only on the panel's server (0042) | said on the page |
| Compose files from Git for ordinary stacks | Here the file is read for a preview only | "Compose with repo-relative files" |
| Emulated builds (QEMU) | BuildKit's page advises against it for compiling [2]; it needs a privileged container | nothing: a missing builder is refused by name |
| Several builds at once; our own registry; a shared build cache; a builder per app | One long job at a time is today's rule. One default builder per processor is enough | "Registry cache" (P3) |
| Railpack inside the workflow; workflows for other providers | Any CI can call the same deploy webhook | named in the guide |
| `SD_PR` | `SD_ENV` is already `pr-12` | the word in the P1 line |

## What the code decides already

| Fact | Where | What follows |
|---|---|---|
| Only push events act; every GitHub delivery takes one place of a shared quota before its type is read | `github.go:503-525` | Pull requests get a quota of their own |
| The boot pass fails every interrupted job and starts nothing again | `deploy/interrupted.go` | `previews.settle` |
| The system cannot queue builds, deploys or deletes, except automatic updates | `jobs.ErrSystemActor`, `jobs/build.go` (`NewBuild.validate`), `autoupdate_record.go` (`runSystemDeploy`) | One narrow path for previews |
| Long jobs share one slot, first come first served | `jobs/store.go` (`Pick`) | Preview jobs sort last |
| Registry passwords are chosen by host alone | `deploy/registries.go:277` | Previews get a rule of their own |
| A Dockerfile can read the fetch token (G18) | `build/argv.go` | A preview's source is fetched in a separate run |
| An enrolled agent starts only images in its own list | `agentops/handlers.go` (`pulled.has`), `pulled.go` | `image_in` adds to that list |
| The image archive is checked by an allow-list; `MaxCaps` is 32; images are recorded per server | `build/imagetar.go`, `agent/serverinfo.go`, 0023 | Done already; this plan builds on it |

## Data model (`0030_builds_previews.sql`)

Revision 2 ran on the real schema after 0001 to 0028, before plan 0044 took 0029; since then only comments changed. Step S1 runs it again on an empty and on a filled database.

```sql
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
	reason_code    TEXT,                             -- removing and closed: closed | age | removed | base_gone; removing only: reopened (starts again after the last delete)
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
	seeded_at      TEXT,                             -- the data of all chosen databases is in place; once per project
	login_pending  INTEGER NOT NULL DEFAULT 0,       -- a login changed and the proxy does not have it yet
	seed_started_at TEXT,                            -- set before the first copy: the login guards ask for it
	seed_from      TEXT,                             -- the backup each database's copy began with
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
```

- **Meta keys:** `build.server.amd64` and `build.server.arm64`, the default builder for a processor.
- **`admin reset --forget-app-secrets`**, in the same step as `AppColumns()`: `preview_settings` → `env`, `hook_secret` = NULL, `enabled = 0`; `previews` → `compose_file`, `read_sha` = NULL; `image_hooks` rows deleted, as `webhooks` is.
- **0039's copy test:** `method` copied; `pinned_ref` reset; `image_hooks` and `served_by_id` left out with a note.
- `project_id` is SET NULL where 0039 expected CASCADE, because a preview waits for approval before it has a project. Closed rows go after 30 days, in the daily job.

## Who may do what

"Admin" is a signed-in admin. Every row is pinned in `rest_test.go`. A new flag `WebhookOnly` in `internal/actions` means: only a webhook actor bound to that target; everybody else gets 404.

| Action | Risk, scope | Admin | Member | API token | AI clients |
|---|---|---|---|---|---|
| `previews.list` `{project?}`: number, state, fork, commit, address | read, read | yes | yes | any | **yes** (joins `remoteTextActions`: a branch name is a stranger's text) |
| `previews.compose_diff` `{project, number}` | read, **write** | yes | yes | write, admin | no |
| `previews.settings_get` (names, never values) | read, admin | yes | no | admin | no |
| `previews.settings_set`, `previews.hook_reset` | mutate, sensitive, session only | fresh code | no | no | no |
| `previews.approve` `{project, number, sha}` | mutate, sensitive, session only | fresh code | no | no | no |
| `previews.rebuild` `{project, number}` | mutate, write | yes | yes | write, admin | no |
| `previews.remove` `{project, number}` | destructive, admin | confirmation and fresh code; nothing to type, a preview's data is throwaway | no | no | no |
| `previews.event` | mutate, `WebhookOnly`, target = the project | no | no | no | no |
| `jobs.run_preview_step` | mutate, system only | — | — | — | no |
| `previews.remove_closed` | **destructive, system only** | — | — | — | no |
| `services.set_git_source` with `method` | as today: sensitive | fresh code | no | no | no |
| `builds.set_builders` `{server_amd64?, server_arm64?}` (the default builders: they are sent every app's source, Git token and build variables) | mutate, sensitive, session only | fresh code | no | no | no |
| `image_hooks.get`, `ci.workflow` | read, admin | yes | no | admin | no |
| `image_hooks.create`, `image_hooks.delete` | as `webhooks.create`, `.delete` | as there | no | as there | no |
| `services.deploy_image` `{service, digest, commit}` | mutate, `WebhookOnly`, target = the service | no | no | no | no |

No action here can be asked for as a change request.

### Whose job it is

| Job | Actor stored | Checked when it runs |
|---|---|---|
| Every build, deploy, delete, `preview_read`, `preview_seed` of a preview, whoever pressed the button | **system** | the service's project is the `project_id` of an open row in `previews`; for a build, commit and approval; for a delete, the three facts under "Removing" |
| A deploy asked for by `services.deploy_image` | `imagehook:<public id>`, bound to the service | `refreshWebhook` gets a branch: the row in `image_hooks` still exists and belongs to that service |

- **One narrow system path**, `internal/jobs/preview.go`, beside `autoupdate.go`: it queues only for services of a project in `previews`, checks that in its own transaction, and sets `low_priority`. The runner refuses a system job that is neither this nor an automatic update.
- The written reason, for `docs/security.md`: "An admin switched previews on; the job touches only a project that ServerDock made for one pull request."
- It refuses to build or deploy when `enabled_by` is no longer an admin (ADR 0024). Removing still works.

## Names compared with the merged code (step S0)

Compared on 2026-12-25 with 0039 to 0043, 0044's shared part, A and B, and the open branches of 0044-C, 0044-E and 0042 B7. No decision changed here. Run again after 0044-C, 0044-E, 0042 B7 and the 0043 deltas were merged (rows marked "merged"); 0044-D is still not built.

| The plan says | The code has | Who acts |
|---|---|---|
| Preview project through `createEnvironment` with `secrets: names` | It also copies the values and files that are not secret, and puts the copy on the original's server | 45-B replaces them and sets `server_name` in the same transaction |
| `serverdock.toml`, `[deploy] before`, `after`, `compose_stacks` | As named. `compose_stacks` also has `template` and `account`, and a copy starts `unclaimed` | 45-B; see the open point below |
| Refusals on a preview's services and projects | 0044 adds targets the text does not name: `templates.install`, `templates.update`, `templates.claimed` (0044-E), `databases.register`, the upload route and `builds.upload_info` (0044-C), adoption (0044-D, not built) | S3's list and its test |
| "Uploads" are refused | The upload is an HTTP route with upload-only tokens, not an action | S3 and 45-B |
| `compose.Apply` is not used; its comparison is | The comparison is unexported (`compare.go`) | 45-B's `compose/preview.go` is in the same package |
| Volume ops of 0042 | B7 makes `volume_out` and `volume_in` `EnrolledOK` with `volume_stream/1`; none moves a volume to another server | `forkServer` in S3 |
| `server_info` with Docker's id | Not there yet; capabilities up to `run/1` | S3 |
| Merged: who may upload | An upload-only token is an actor flag (`actions.Actor.UploadOnly`) with its own action list (`actions/upload.go`) | The preview actions are not on that list; S3 adds none |
| Merged: enrolled volume copies | `server_info` announces `volume_stream/1`; `container_inspect` takes `InspectArgs` | S3 adds `build/1` and `image/1` beside them only when the ops exist |
| Merged: end of a job | `BuildEngine.DeployDone` sweeps uploads after every job; `queueBuilt` takes the built static folder | Nothing for previews |
| Merged: templates | A template's end is seen through `RunnerConfig.OnFinished`; `templates.guard` holds an unclaimed project by action name | 45-B; see the open point below |
| A system job's runner | Builds do not pass `deploy.Runner`; they go to `BuildEngine.Run` | S2 routes every system job of the four preview kinds to the runner |

**Template ruling.** A project from a template has no previews, refused by `compose_stacks.source = 'template'` (`previews.FromTemplate`): when the settings are saved (45-A) and in `settle`'s transaction (45-B). `templates.install` into a project with previews on is refused (S). A copy starts with an empty database, so its first visitor could claim the template's first account. The previews form recommends a site login (45-F).

**Built in step S3, where it differs from the text below.**
- `docker_id` is asked for and announced with a new capability `docker_id/1`: an agent without it refuses the argument, and a hub without it refuses the field.
- `build_run`, `image_in` and `built_images_remove` are in the protocol with their request types and no handler; `build/1` and `image/1` are defined and not announced (45-C).
- The refusals are a guard of their own (`deploy/previewguard.go`) over every changing action that names a service or a project; a test fails for one without a decision. Allowed on a preview's services: delete, restart, redeploy (not while `removing` or `limit`), commands, cron, logins (but the last one with a database copy), redirects, resources and the like, and for own branches environment variables and files; a saved setting answers that the next commit overwrites it. Refused: `domains.add` (`settle` makes the addresses), `services.deploy`, variables and files on a fork's preview, and `previews.*` changes, `image_hooks.create`, `services.deploy_image`, `ci.workflow` and adoption.
- The registry credential is withheld where the deploy asks for it (`rundeploy.go`), not in `registries.go`.
- The preview path's enqueues take `tx` and return what to run after the commit (`EnqueuePreview…Tx`); a second read or seed of a preview is `ErrPreviewQueued`; a preview's delete also stops its read and seed. **`settle` queues a database's delete only once no job of `preview:<id>` runs.**
- `BuildRecorded`'s `next` is a value (`jobs.BuildNext`) in the build job's payload. A fork's work never runs on the panel's own server.

## 45-A. Settings and events

### Turning previews on

Project › Previews. One form: provider and repository (prefilled from a Git service), addresses, server, forks, limits, database data, login, variables.

- **Variables are a list of their own.** The form shows the *names* the project uses today and an empty field beside each. **No value is copied, not even one that is not marked secret**, because people put passwords into unmarked variables. Names left empty are listed on each preview as "not set". A secret variable reaches a **build** only when it is ticked "also for builds".
- **`{{db.POSTGRES_PASSWORD}}`** stands for that variable of the preview's own service `db`, since each preview has a new password. Only database services can be named; anything else is refused on save.
- **Config files (0038) are not copied** and are listed by path: they often hold credentials.
- The form multiplies: "3 previews × 2 services × 512 MB: up to 3 GB. This server has 1 GB." It warns and does not forbid.
- **Refused on save, by name:** an environment or preview as the project; another repository while previews are open, because pull request numbers would collide; **on an enrolled server, each database of the project, and each service whose image was built from another repository or an upload**, because neither can be there.
- **Switching previews off** builds nothing new. Open previews run until close or age, and "Remove all" is offered. Close events still count. A server for forks stays reserved until the last fork's preview there is gone.

### Events

GitHub's arrive at the App's address, the others at the preview webhook of the project (`/api/v1/hooks/<hook_public_id>`), beside the one for pushes. **The two never do each other's work.**

| | Header | Open or new commit | Closed | A fork is |
|---|---|---|---|---|
| GitHub [3][4] | `pull_request` | `opened`, `reopened`, `synchronize` | `closed` | `head.repo` is null or another repository than `base.repo` |
| GitLab [5] | `Merge Request Hook` | `open`, `reopen`, `update` with `oldrev` | `close`, `merge` | `source_project_id` ≠ `target_project_id` |
| Gitea [6][7][8] | `X-Gitea-Event: pull_request` | `opened`, `reopened`, `synchronized` | `closed` | `head.repo` missing or `repo_id` differs |
| Forgejo | as Gitea; **not confirmed** | | | |

- **A bot's pull request counts as a fork.** GitHub says so (`user.type` is `Bot` [15]). GitLab names no such field [5], so there and on Gitea the rule is: a branch under `dependabot/` or `renovate/`, or an author whose name ends in `bot` or is that of a GitLab access token's user (`project_<id>_bot…`, `group_<id>_bot…`). The form says that a bot with an ordinary name is not recognised.
- **"Not a fork" is never believed.** Such a commit is fetched from `refs/heads/<branch>` of the project's own repository, with the commit as checksum. If the branch is not there or has moved, nothing is built.
- **A fork's commit** is fetched from `refs/pull/<n>/head` (GitHub, Gitea) or `refs/merge-requests/<n>/head` (GitLab [10]), also with the checksum. BuildKit takes `?ref=…&checksum=…` [11] and compares after the fetch [12]. Commits must have 40 characters.
- **Order** follows the provider's own time (`updated_at`), stored as `event_at` in the fixed width of 0004 before anything is compared, since GitLab writes times differently: an older event is ignored, and at the same time a close wins. A preview closed at the provider comes back only by a reopen. One that ended by age also comes back with a new commit or Rebuild; one removed by the button only by a reopen or Rebuild.
- **Quota and writes:** proof first, then the body. `pull_request` has its own quota (5,000 per 72 h), so it can never use up the one for pushes, and forks have a quota apart from the own branches'. **Nothing is written**, not even to the audit log, for an action that is not in the table, for what the settings refuse (previews or forks off) or for a delivery already received. A close of an open preview still counts when they are off. Forks switched off later: a fork's row does not start again, and a row of an own branch never takes a fork's event. At most 20 rows per project wait; the page says when more were left out.
- GitHub events match by installation **and** repository, as `Push` does. The event carries the repository (and installation) its proof was for, and is compared with the settings again in the write's transaction. A time more than an hour ahead is refused.
- Another repository or provider gets a new webhook secret: whoever runs the old host knows the old one.
- **Follow-up, not in this plan:** accept GitLab's signing token (HMAC with `webhook-id` and `webhook-signature`) as an option for the push and the preview webhook together. Once one is stored, a missing or wrong signature is refused and the plain token never used instead. Until then the form asks for an `https` address with certificate checks on, because the token travels in every delivery.
- `previews.event` writes the delivery id and the row in **one** transaction and then calls `settle`. No later step reads the payload.

**The GitHub App** asks for `pull_requests: read` and the event `pull_request` from now on. Owners of existing apps have to change them on GitHub [13], and each installation has to accept [14]. The page explains both steps and says "No pull request event has arrived yet" until one has.

## 45-B. The life of a preview

### States

```text
event ──► waiting (fork) ──approve──► creating ──► active ──close / age / button──► removing ──► closed
      ├─► limit (maximum reached)        │  ▲          │ new commit                                │
      └─► creating                       ▼  └──────────┘                                  reopened ─┘
                                       failed
```

- **A new commit of a fork** goes back to `waiting`. The approved version keeps running: "Running 3f2a91c. 9c01d2e waits for approval."
- **The approval names one commit** and is refused when it is no longer the newest. The dialog links to the changes at the provider and says what the code can reach: the plain preview variables, the internet, **this server's local network and its metadata address (169.254.169.254)**, processor and memory. It adds: "You also approve whatever this commit downloads while it builds and runs. Rebuild downloads it again."
- **The approval is checked** when the build is queued, when it runs, and in the transaction that queues its deploy. Each time, the person who gave it must still be an admin.
- **Limits:** `max_open` per project and **10 per server**, counted in the transaction that makes the project. The next one gets the state `limit` and says which are open. It starts by itself when a place is free (a preview is closed, or `max_open` is raised), the one that has waited longest first.
- **Age** counts from the last push and is checked by the daily housekeeping job, without a new timer.

### `previews.settle(id)`: the one function that moves a preview

| Condition for 45-B (security review of 45-S) |
|---|
| `settle` queues nothing for a fork's row while `forks = 0` or `enabled = 0`; a row in `creating` says why |
| An approver or enabler who was deleted (`approved_by`, `enabled_by` NULL) counts as no longer an admin |
| `settle` asks whether an adoption holds the project before it copies it or its data |
| `settle` sets `previews.project_id` in the transaction that creates the project, and never adopts an existing project named `…-pr-N` |
| `BeforeBuild` clears `req.Username` and `req.Token` for a fork, and `[build] secrets` stops a fork's build (they are added after the hook: wrap `req.Config.Use`). Better: the GitHub token is not requested for a fork at all |
| The login is checked again right before the seed; `settle` writes `auto_deploy = 0` |
| The fork-domain rule is checked again in the transaction that inserts a preview's domain |
| `settle` compares the commit that is **live** with the wanted one, not whether a deploy was once queued, and also starts from the end of a person's redeploy, whose payload names no preview |
| Docker's id: equal ids may refuse a server, different or missing ids prove nothing; a server for forks without an id is refused. A cloned machine shares the id: the refusal says so |

It compares row, services and jobs, **in one write transaction**, queues what is missing and sets the state. It can run at any time and any number of times.

0. **`closed`:** nothing. **Settings row gone:** set `removing`, `base_gone`. **`limit`:** count again; still full: the reason as it is now; free: `creating`, and go on.
1. **`removing`:** queue a delete for each service that has none queued or running, databases last. When the last service is gone, clear `applied_*`, `read_sha`, `compose_file`, `seeded_at` and `retries`, and set `closed`. **A reopen during `removing`** is only noted in `reason_code`. The last delete also clears `approved_sha`, `approved_by` and `approved_at`: **an approval ends with its preview**. After it the row becomes `creating` (a fork: always `waiting`) instead of `closed`. A fork's preview that is reopened or rebuilt after it was closed waits for an approval too.
2. **Which commit:** a fork's `approved_sha`, otherwise `head_sha`. None approved: `waiting`, and nothing more happens. A newer commit that waits shows as `waiting` but does not stop the approved one.
3. **Not applied yet:** count the limits. With a Compose file, queue `preview_read` unless `read_sha` is that commit. Then make or change the project and set `applied_sha` and `applied_at`.
4. **Databases** that are not live: queue their deploys. Then one `preview_seed` for all chosen databases, if `seeded_at` is empty. If one of them fails, `seeded_at` stays empty.
5. **All other services** without a good deploy of that commit since `applied_at`: a build for each Git service (its deploy follows as today), a deploy for each other one. A service named in `depends_on` comes first.
6. Everything live at that commit: `active`. A step that failed: `failed`, with its reason.

- **What keeps it from looping.** A service with any queued or running job is left alone. A step of this commit that ended after `applied_at` in any way but `interrupted` or `superseded` is not repeated; the newest try counts. A step that ended `superseded` counts as not done. The same holds for the newest `preview_read` of a commit. A delete that failed is tried again at boot, daily or by the button, not from `OnDone`.
- **Only one read or copy of data runs at a time** for a preview: `settle` waits for its end before it queues another.
- **With B7, the seed job writes `seeded_at` itself** at its good end, only while `project_id` is still the project it filled.
- **After the base project is deleted**, its previews run until the next daily run or start: no job end leads to them.
- A service added to the project later does not reach a preview that exists, also not with Rebuild.
- **Rebuild** clears `applied_sha`, `applied_at` and `retries`, and queues a failed `preview_read` anew. A new commit (for a fork, its approval) sets `retries` to 0.
- **Every preview job carries the preview's id and the commit in its payload**, also the deploy that follows a build. `OnDone` uses that id, because after the last delete there is no service or project to look up, and `preview_read` never had one.
- **Called** after an event or a button; from the scheduler's `OnDone` for every preview job; after a queued preview job was cancelled, since `OnDone` never runs for it; once at boot, after the boot pass, **for every row that is not `closed`**; and daily.
- **A step that ended `interrupted` is queued again, after at most two starts of ServerDock per commit** (`retries`, counted once per start and not per job). So a build that takes the server down cannot do it for ever.
- `preview_read` stores its result only while the row still waits for that commit.
- **0044's `job_waits` is not used.** It ends all followers at boot, only deploys move them, and it would have to learn about builds. Here the next step does not exist before the one before it succeeded.
- **Queue:** `Pick` sorts `low_priority` after everything else, restore tests included, and preview work never stops a running restore test. Only builds, `preview_read` and `preview_seed` use the long slot. **Waiting, limit and close are plain writes, no jobs.** What remains is one build or deploy that already runs; the page says "A push to production can wait for one running preview build or deploy."

### What is in a preview

The project is made through 0039's `createEnvironment` with `secrets: names`: project `shop-pr-12`, environment `pr-12`. A base name that would pass 30 characters is cut and gets the base project's id.

| Service in the project | In the preview |
|---|---|
| From Git, the pull request's repository | built from the commit |
| From Git, another repository; from an upload | the image that the project runs now, by id (panel's server only) |
| An image | the same digest |
| A database | same version, new password, own empty volume |

- Variables are replaced by the preview list. Files, cron jobs, domains, ports and backup schedules are left out. Every process keeps one replica; memory and processor are capped.
- **At most two services more than the original has; for a fork, not one more.**
- **Protection is copied:** site logins, and the settings and rules of plan 0040 (without the request log). A rule that cannot work there leaves the preview closed, with the reason. Where the original has no login, the preview login of the settings is used. **Without either the page and the list say: "Open to everyone who knows the address."**
- Settings changed by hand in a preview are overwritten by the next commit; the page says so.
- **Nothing but `settle` creates a service, database, stack or volume in a preview's project.** So `services.create`, `databases.create`, `compose.deploy`, clones, promotions and moves into it are refused, for admins and admin tokens too: anything else in there would run beside a stranger's code and be deleted with the pull request.
- **Refused on a preview's services:** a source, a build by hand, webhooks, image hooks, uploads, ports, promote away from it, clone, `environments.*`, and removing the last login while it holds a database copy.
- Both are one list; a test walks every action that has a service **or a project** as target and fails for one without a decision.
- Its images are never the "same program" (0039), checked by project. No alerts and no digest, except for a removal that fails.

### Images and disk

Each preview keeps **one** version. After a good deploy, after a failed one and when a service is deleted, its other built images go at once: here through Docker, on an enrolled server through `built_images_remove`. On a delete this happens **before** the service's row goes, so nothing is forgotten; if it fails, the delete is tried again.

### Which registry password

| | Own branch | Fork or bot, **and every preview on a server for forks** |
|---|---|---|
| An image that the project already runs, by repository | the stored credential | **none** |
| Any other image | none | none |

- **`checkImage` runs on every image of a preview's Compose file**, so `serverdock.invalid` and refused hosts stay refused.
- An app with an image that needs a stored credential cannot be previewed on a server for forks: refused on save, by name.

### Addresses

A service gets one when its original has a domain: `pr-12-web-shop` plus `base_domain`, cut to 63 characters with a short hash when longer.

- **With `wildcard_id`** (a stored `*.preview.example.com` of 0041, on the preview's server) the wildcard's certificate serves it. The row has `served_by_id`; it is a route and **never in `automate`** or in the other five places of 0041's one helper.
- **Without it,** the person has a DNS wildcard record, and each name gets its own certificate. That counts toward Let's Encrypt's weekly limit; the form says so. The same happens when the wildcard is removed; that dialog says for how many names.
- All count in the 200 names per install.

**Cookies.** A site can set and read cookies for every name under the same registrable domain (`example.com`, `example.co.uk`). If `base_domain` shares it with the panel or any app:

- **with forks: refused.** Checked on save and at each approval. A wildcard of `base_domain` counts too: it belongs to an app, so forks and `use_wildcard` cannot be had together, and own branches with a wildcard need the tick. The other way round, `domains.add` and `panel.set_domain` refuse a name under that registrable domain while a fork's preview runs there: "Remove the preview of pull request 12 first";
- **own branches only:** a separate tick (`shared_site_ok`): "Code in a preview can read and set cookies of shop.example.com. Use a domain of its own to avoid this."

The registrable domain comes from `golang.org/x/net/publicsuffix`, part of a module that is already used.

### Own branches and forks

| | Branch of the own repository | Fork or bot, approved |
|---|---|---|
| Server | the panel's or an enrolled one | **only an enrolled one that holds nothing but previews** |
| Built | by the rule of 45-C | **on that same server** |
| Build cache | one per project | **empty, thrown away after the build** |
| Fetching | with the stored credential, which never reaches the Dockerfile | **without any credential** |
| Variables marked secret | yes; in a build only when ticked | **never**; listed as missing |
| `serverdock.toml` (0044) | `[build] secrets` name ticked variables; others stop the build with a sentence | any `[build] secrets` stops the build |
| `[deploy] before`, `after` | yes | yes: the app's own container runs that code anyway |
| Database copy | yes, behind a password | never: no database can be there |

**The server for forks.** `settings_set` accepts it only when it is enrolled, `builder on`, has `build/1`, `image/1` and `proxy/1`, holds no other project, is not a default builder, and is not the machine of the panel or of another agent. For that last check `server_info` reports Docker's own id; two servers with the same id are one machine.

- **One function answers for everybody: `forkServer(tx, name)`** in `deploy/previewhooks.go`. It is true while any settings row with `forks = 1` names the server, previews on or off, **or any fork's row that is not `closed` has a project there.**
- **Who asks it:** `services.create`, `compose.deploy`, clones, environments and promotions, the default builder, every action of 0042 that puts a volume or an app on a server, and 0046's `moves.plan`, `moves.copy` and `moves.move`. Only a preview's project gets past it.
- **`settle` checks before each fork build and deploy** that the server still holds nothing but previews.
- It never gets a Git token, a build secret or a registry credential: **an own branch that runs there is built elsewhere and sent.**
- The form says that own-branch previews there stand beside forks' code, and: "ServerDock cannot see containers on that server that it did not start. A stranger's code would run beside them."

### Database copy

- **Empty** is the default; the app's command before a deploy (0037) creates the tables.
- **"Start with the newest backup that was read back"**, per database, on the panel's server only. The dialog says: "Everyone who can push a branch can read this data. The app may write to real customers, for example by e-mail."
- **It needs a password.** Saving is refused unless every service with an address has a site login or the preview login is set, and it is checked again when the project is made.
- **A preview's database gets at least what its engine needs**, whatever the previews' limit: MySQL and MongoDB 1024 MB, Redis what its data needs, the others a restore test's value. The settings show what one preview may use in all; a server with less than that plus 400 MB gets no copy, with that reason.
- `preview_seed` uses 0042's `backup/restore.go` with another container as target. It first needs free disk of three times the backup's size. **No such backup fails the preview by name; it never becomes an empty database without a word.**
- After it, the preview's own password must work and the old one must not.
- Once per preview, not on every commit. "Start again with fresh data" is remove and rebuild.

### Compose previews

- `preview_read` reads the file at `compose_path` (0044's small BuildKit run). It goes through the one reader, with the preview variables as the only values.
- **`build:` is accepted here and only here**, with `context` and `dockerfile`, for a service whose original is a Git service of the same repository. Host ports are left out with a note; bind mounts stay refused.
- The result is written straight into the new project. `compose.Apply` is not used; its comparison is.
- **A service that a new commit no longer lists** stays as it is, as in `compose.deploy`, counts toward the limit of services, and is named on the page: "`worker` is no longer in the file." It goes with the preview.
- **What changed:** `previews.compose_diff` compares the project's applied state (0044's `compose_stacks`, or the settings) with the file at the commit: services added, removed, changed; image, command, ports, volumes, limits, health check with old and new value. **For variables only names**, and "the value differs". Host ports and mounts that production would get are marked. The same view is on 0044's page before `compose.deploy`. That closes "Compose change review".

### Telling the provider

One commit status per commit, context `ServerDock preview`, linked to the preview's address. The build's own status is not sent for previews.

| State | Status |
|---|---|
| `waiting` | pending, "Waiting for approval in ServerDock" |
| `limit` | failure, "3 of 3 previews are open" |
| `creating` | pending |
| `active`: **every** deploy passed its health check | success, "Preview is ready" |
| `failed` | failure, "web: the build failed". Never a log line |

It is sent after `settle` has committed, within 10 s. `status_sent` is written after the provider accepted it, so a crash sends it again. One that cannot be sent does not fail the preview; the page shows the reason. The panel's address is in no status.

### Removing

- After a close event, by age, by the button, or when the base project is gone. `previews.remove_closed` joins "Unattended destructive actions".
- **What it may delete:** the project whose id is in this row, **and** whose `environment` is `pr-<number>`, **and** whose `environment_of` is `base_project`. All three are read again inside each service's delete transaction. Otherwise it stops and raises an alert.
- It runs the code of `services.delete` with the volumes. `closed` comes only when the last service is gone. While an enrolled server is offline the row stays `removing`, the daily job tries again, and the page says so.

## 45-C. Building elsewhere, and for arm64

### Where a build runs

A fork's build runs on its preview server, always. For everything else the first match counts:

1. the default builder for the processor of the app's server;
2. this server, when it has that processor;
3. otherwise **refused before anything starts**: "web-arm needs an arm64 build. Choose an arm64 builder in Settings › Builds, or build in GitHub Actions."

Also refused before the build: the builder or the app's server is away, or its agent is too old ("update the agent on X"). A builder that is offline **fails the build; it does not fall back to this server**, whose memory the person wanted to spare.

### Builder servers

An enrolled server becomes a builder **on its own console**: `serverdock-agent builder on --memory 4096 --cpus 2000 --cache 10240` (root). ADR 0030 lets no agent take from the hub what it can decide itself, and a builder runs a container without seccomp (G16). Off by default; `builder off` removes containers, network and caches.

**Its limits are its own.** Default: half of its memory and processors, 5 GB cache. The settings on the panel count for the panel's server only; the page shows the limits in force for each.

### The image goes straight to its server

**Conditions for C2** (security review of 45-S): `image_in` and `built_images_remove`.

| # | Condition |
|---|---|
| 1 | The archive is checked on the panel and again on the agent: `relayImage`'s allow-list, with `ref` as the only name. Unpacking layers to compare `diff_ids` is the panel's alone ([ADR 0044](../decisions/0044-slim-agent-does-not-unpack.md)) |
| 2 | Every blob named by `manifest.json`, `index.json` and the manifest they lead to is in this archive, with the stated size and a SHA-256 computed while streaming; otherwise the load is broken before the archive ends |
| 3 | `manifest.json` and `index.json` describe the same config and layers. One image manifest: no nested index, no attestation, no foreign layers or urls. If manifests come first, hold the needed set and compare at the end |
| 4 | Manifest and config at most 1 MB each, at most 127 layers |
| 5 | A `ref` that exists and is not in the agent's list is refused. One `image_in` at a time per agent; this check and the load under one lock, which `built_images_remove` also takes |
| 6 | The name is saved before the load (a failed save refuses it); the id is added after it, only from the agent's own inspect of `ref` |
| 7 | Names have their own bounded list (`pulled.go` keeps 256 ids only): a name pushes out no id of a running app, and a dropped entry leaves no image nobody can remove |
| 8 | The panel records the id this agent reports, never the builder's |
| 9 | A reserved label or a wrong processor in the archive's config refuses it before Docker sees a manifest. After the load the image is inspected: a reserved label, a wrong processor or an id that is not this archive's fails it; `ref` is removed by name, never by id and never forced, and stays in the list if that fails. Another name on the same image is no reason to fail. Startable only after these checks |
| 10 | The agent enforces 10 GB, 60 minutes in all and 60 s without a byte until the last byte; the protocol's 2 h 10 min is only the outer bound |
| 11 | The disk is watched until Docker answers, at 5 % of the disk (at least 1 GB, at most 5 GB), for Docker's data root **and** containerd's directory; a test shows that cancelling stops unpacking (containerd store; what was unpacked stays under a lease: up to 8 hours from Docker 29.9, where the message names `docker image prune`, which frees it, and up to 24 hours before; the older store goes on, so the panel's unpacked limit, from the target's free space, is what protects its disk) |
| 12 | The same limits and checks when the target is the panel's own server |
| 13 | A cut link or a cancel never ends as a valid archive: no closing blocks after an error |
| 14 | `built_images_remove` matches the parsed name exactly (`s1` is not `s12`), only names in the agent's list, never forced, never one a container uses; an image with a foreign name loses only our tag |
| 15 | From a builder only cleaned, redacted log text and an archive that passes are believed; the panel sets commit, tag, service and limits itself |

A blob that no manifest names is not refused (accepted after C3's measurements): the archive's limit of 4,096 entries and its byte limit bound what such blobs can cost.

Tests to require: a missing blob while another app's image holds that layer; the same with the layer nowhere; wrong bytes under a right name; manifests that disagree; a small layer that unpacks to a huge size; an agent restart in the middle of a load. The missing-blob tests run on real Docker with the containerd image store in C1.

| New op | Class | What it does |
|---|---|---|
| `build_run` | EnrolledOK, `build/1` | Runs `internal/build` there and streams log lines and then **BuildKit's image archive, never loaded there**. Also the short read of files (0044, `preview_read`). A heartbeat every 15 s while it runs. Closing the stream ends the build. One at a time; a new one waits up to 90 s for the old one to end, then says "busy" |
| `image_in` `{ref}` | EnrolledOK, `image/1` | Loads one archive and answers with the id **that** Docker reports. `ref` must match `serverdock.invalid/s<n>:b<n>` exactly. The name goes into the agent's own list (`pulled.go`) after the checks and before the load, the id after it, so an image whose load was cut off can still be removed |
| `built_images_remove` `{service, keep}` | EnrolledOK, `image/1` | Removes images `serverdock.invalid/s<service>:*` that are in this agent's own list, by id or by name, and not in `keep`. Never forced |

- **The path:** builder → panel → app server, checked by `relayImage` on the panel and again by the receiving agent; nothing is stored on the panel. When the app runs on the panel's server, the archive goes into Docker here, as today. A build on the panel for an enrolled server is sent in the same way. **No registry is needed.**
- **Limits of `image_in`:** 10 GB; 60 minutes; 60 s without a byte, **until the last byte**, and after that only the 60 minutes, because Docker unpacks then and reports nothing; and it stops when less than 5 % of the disk (at least 1 GB, at most 5 GB) would be left. **The disk is watched until Docker has answered.**
- **The same limits and refusals apply to a load on this server**, whose disk holds the database and every app here.
- The job's own time limit grows by those 60 minutes. With the longest build setting that is 11,520 s, so `jobs.MaxBuildTimeoutS` goes from three to four hours (45-S).
- **Refused:** a `ref` that already exists there and is not in the agent's own list; an archive that lacks a blob named by `manifest.json`, `index.json` or the manifest they point to, because Docker could fill it from another app's image; a reserved label (the image is removed again).
- **A cut link fails the build.** Building again uses the cache and sends the image again. Nothing is left on the builder except its cache.
- **Said on the page:** "The image travels through this server. At 20 Mbit/s, 1 GB takes about 7 minutes, and other long jobs wait." The log ends with "sent 412 MB in 2 min 50 s".
- **Git services on enrolled servers** open with this: the refusal in `deploy/services.go` asks for `image/1` instead. Docker there keeps the last versions; if a rollback's image is gone: "Build this commit again". `buildrun.go` writes every built image to `managed_images`; from now on only those for the panel's server.
- **What a builder is sent:** repository, commit, the fetch token and named build secrets, all in `opSecrets`, so no log line or error holds them. The page says: "Root on this server can read them, and **controls every image it builds**."
- **What the panel believes from a builder:** log text, cleaned and redacted again here, and an archive that passes the checks.
- Rule 10's address check runs on the builder, where the fetch happens.

### Building an app again for another server (used by 0046)

One call, `deploy.BuildRecorded(app A, commit, new app N, next)`: **build this recorded commit of A for the server of N, under N's name.** No image is read out of a Docker.

- A move creates the new app N on the target first, with A's source. The call then queues **an ordinary build of N, as a job of its own**, named `serverdock.invalid/s<N>:b<n>`. The rule under "Where a build runs" picks the place, for the processor of N's server. A runs on meanwhile.
- **`next`** is what the transaction that ends a good build queues: a deploy, or the move's `data_deploy`. After a failed, cancelled or interrupted build nothing is queued, and the caller is told.
- Such a build sends no commit status.
- **The same checks can be asked without starting anything**, for `moves.plan`: no builder for that processor, a server away, an agent too old, a server for forks, no recorded commit. A commit that is gone from the repository fails the build with that reason.

### BuildKit on a small server

- **Memory and settings stay as they are** (1024 MB). New is only `OomScoreAdj` 1000, so that when the server runs out of memory the kernel takes the build and not an app. C5 checks that the `RUN` steps inherit it.
- The message of an out-of-memory build names the two ways out: a builder server, GitHub Actions.
- **Caches are kept apart.** Production keeps its volume. Each project's previews get one (2 GB, or the build cache size of Settings when that is smaller), and at most two of them are kept: the one made first goes. The daily job, and nothing sooner, removes those of projects with no open preview (45-B); a build that waits meanwhile can be cancelled. A fork's build gets a fresh volume and container, both removed at the end. One BuildKit container runs at a time; changing over replaces it. `Sweep`, "Clear build cache" and the disk page cover all of them by label.
- **The source of a preview is fetched in a run of its own**, with our constant Dockerfile and the repository as a named context, and exported into a fresh folder of the BuildKit container: at most 1 GB, deleted on every way out and by `Sweep`. The build then uses that folder and gets no token. Railpack uses the same run.

### A wrong processor at deploy time

After the pull or load, the image's processor is compared with the server's. A mismatch fails the deploy with `wrong_arch` before the old version is touched: "This image is for amd64; web-arm is arm64." It covers CI images, templates and Compose alike.

## 45-D. Railpack (last track)

- **What it is:** a program that reads a repository and writes a build plan, plus a BuildKit frontend that builds from it [16][17]. MIT [18]. Version 0.46.2 was current on 22 December [19]. The frontend reads only a local folder [20], so it starts from the source export of 45-C:

| Run | What |
|---|---|
| `plan` | Our fixed Dockerfile on the pinned frontend image, whose entry point is the same `/railpack` program [21]: `RUN ["/railpack", "prepare", "/app", "--plan-out", …, "--info-out", …]` |
| `build` | `--frontend gateway.v0 --opt source=<pinned image> --local context=… --local dockerfile=… --opt build-arg:cache-key=s<service>` [17], image to standard output as today |

- **Both runs use one image, pinned by digest,** because plan and frontend should have the same version [16]. **One deadline covers both; the failure names the run.** A repository's code never runs outside a BuildKit step.
- `prepare` ends with 75 for a passing fault [16]: tried once more. With 1 the build fails with the text of the info file, cleaned.
- **Secrets:** `plan` gets only the **names** in `[build] secrets`. `build` gets the values as BuildKit secrets, with `secrets-hash` as an HMAC under the install's key. The option `github-token` is not used: anyone who can build can read it [17].
- **Port:** Railpack's images expect `PORT`. Switching to Railpack adds that plain variable with the container port, unless there is one.
- **In the form:** "Dockerfile" or "Railpack (no Dockerfile needed)", never chosen silently; when no Dockerfile is found, the failure suggests it. A static folder (0043) and Railpack exclude each other.

## 45-E. GitHub Actions

`ci.workflow` `{service, branch, dockerfile, context}` (the image is the app's own repository; `dockerfile` is inside the context, as for Git apps) returns the text of a file and the names of two secrets. **ServerDock writes nothing to GitHub.**

```yaml
name: ServerDock deploy
on:
  push:
    branches: ["main"]
permissions:
  contents: read
  packages: write
concurrency:
  group: serverdock-shop.web
  cancel-in-progress: true
jobs:
  deploy:
    runs-on: ubuntu-24.04-arm          # the processor of the app's server
    timeout-minutes: 30
    environment: serverdock-shop.web   # one per app; holds both secrets; limit it to the branch "main"
    steps:
      - uses: actions/checkout@<full commit id>
        with:
          persist-credentials: false
      - name: Build and push
        env:
          GH_TOKEN: ${{ github.token }}
        run: |
          echo "$GH_TOKEN" | docker login ghcr.io -u "$GITHUB_ACTOR" --password-stdin
          docker buildx build --push --metadata-file meta.json \
            -t "ghcr.io/acme/shop-web:$GITHUB_SHA" -f "Dockerfile" "."
          echo "DIGEST=$(jq -r '."containerimage.digest"' meta.json)" >> "$GITHUB_ENV"
      - name: Queue the deploy
        env:
          HOOK_URL: ${{ secrets.SERVERDOCK_HOOK_URL }}
          HOOK_SECRET: ${{ secrets.SERVERDOCK_HOOK_SECRET }}
        run: |
          body="{\"image\":\"ghcr.io/acme/shop-web@$DIGEST\",\"commit\":\"$GITHUB_SHA\"}"
          ts=$(date +%s); id="gh-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT"
          sig=$(printf '%s.%s.%s' "$ts" "$id" "$body" | openssl dgst -sha256 -hmac "$HOOK_SECRET" | sed 's/^.*= //')
          curl -sS --fail-with-body --max-time 30 --retry 3 -X POST "$HOOK_URL" -H "Content-Type: application/json" \
            -H "X-ServerDock-Timestamp: $ts" -H "X-ServerDock-Delivery: $id" \
            -H "X-ServerDock-Signature: sha256=$sig" --data "$body"
          echo "Queued. The result is in ServerDock."
```

- **Both secrets belong in the environment, limited to the deploy branch.** Otherwise anyone who can push any branch can read them from a workflow of their own. The environment is named after the app, so two apps of one repository do not overwrite each other's secrets. Such limits exist for public repositories, and for private ones from GitHub Pro or Team on [9]. The page gives the steps and says: "**Without this limit, everyone who can push to the repository can deploy.** ServerDock cannot see whether it is set."
- **No value is in the file**, not even the panel's address. The secret is shown once. A test puts marker values into every stored secret and searches the text.
- The only foreign action is `actions/checkout`, by full commit id [22]. `GITHUB_TOKEN` may push packages with `packages: write` [23]. The arm64 runner label exists for public and private repositories [24].
- Branch, paths and image may hold only letters, digits and `._/-`. Anything else is refused, not quoted.
- **The deploy webhook** `/api/v1/hooks/<public id>` uses today's generic signature. The image must be a digest of **exactly the repository of the service's image**. It runs `services.deploy_image`, which queues an ordinary deploy with health gate and rollback, and sends a notice for each.
- **Answers:** a repeat of an accepted delivery gets 202 "already received", so a retry is not an error. The live digest gets 202 and nothing happens. **A digest that was live earlier is refused:** going back belongs in the panel. Re-running an old workflow builds the old commit anew and deploys it; the page says so.
- **As built (45-E, after its security review):** the image comes from `docker build`, `push` and `inspect`; the app is `serverdock-<project>.<service>`; the job log masks the panel's host and prints only `accepted`, `ignored`, `status` and `deploy`; one hook takes 30 deliveries in 10 minutes; `PruneDeploys` also keeps the newest 200 rows that were live, so a flood of made-up digests removes neither rollback targets nor the refusal of an earlier one.
- A private package needs a registry credential here [23]; the page checks and says so. Switching from Git to CI goes through `services.set_source`.

## Failure modes

| What happens | What is seen | What keeps running |
|---|---|---|
| A close event is lost | Removed by age | everything |
| A push event is lost (ServerDock was down) | The preview shows the commit before; push again, or send the delivery again at the Git host. An event that could not be recorded is answered 503 | the version before |
| A reopen and a newer push arrive swapped, or two pushes of the same second | The one taken last wins (not repaired: what each provider sends for a closed pull request was not checked); the next push repairs it | the version that was taken |
| The preview's server is not connected yet after a restart | Looked at again when the server has been synced | the version before |
| The preview's server is revoked | The removal forgets the rows; containers and volumes stay on that server | everything else |
| Two pushes within seconds | The first build ends "the branch moved on"; the second replaces it | the version before |
| Their events arrive in the wrong order | The older one is ignored | — |
| The provider refuses statuses | Reason on the preview's page | the preview |
| Builder offline before or during a build, or the transfer is cut | `builder_offline` or `transfer_failed`, with the server's name; build again | the live version |
| Disk full on builder or app server | `disk_full`, with the server's name | the live version |
| Railpack's downloads fail | One retry, then its own words | the live version |
| The wildcard's certificate is not there yet | "The address works when the certificate of `*.preview…` is there" | — |
| `state restore` of an older copy | Containers of previews it does not know are removed as orphans. **Their volumes stay and may hold production data**; the Docker page lists them, and the guide says to check | production |
| Webhook secret leaked | Previews of own branches can be opened, previews can be closed; new secret with one button | production |

## Crash points

ServerDock is killed with `SIGKILL` against real Docker, and started again. **Interrupted jobs fail; `settle` at boot queues what is missing.**

| # | Between | After the start | Test |
|---|---|---|---|
| 1 | event received / stored | Neither the delivery id nor the row is there, so a resend counts | `TestPreviewEventIsOneTransaction` |
| 2 | row stored / `settle`, for a new preview and for a new commit of an `active` one | The preview is made or changed | `TestSettleAtBoot` |
| 3 | during `preview_read` | Read again; no project yet | `TestReadInterrupted` |
| 4 | project made / jobs queued | Cannot happen: one transaction | `TestSettleQueuesWithProject` |
| 5 | during the seed | The seed starts again and loads **the same** backup (its id is recorded before anything is loaded) over what is there: PostgreSQL in one transaction, MySQL table by table, MongoDB after a drop, Redis by replacing its file. When that backup is gone, nothing is loaded and the preview fails: removing it empties the volumes. The backup is unchanged | `TestSeedLoadsTheSameBackup`, `TestIntegrationPreviewDatabaseCopy` |
| 6 | during a build, or built / deploy queued | The step that was cut runs again; after the second time `failed` | `TestSettleRetriesAreBounded` |
| 7 | between two deploys | Only what is missing is deployed | `TestSettleQueuesWhatIsMissing` |
| 8 | new fork commit during the build of the old one | The approved one may finish; the new one never starts | `TestForkBuildNeedsItsOwnApproval` |
| 9 | between two deletes; last delete / `closed` | The rest is deleted, nothing else is, then `closed` | `TestRemovalResumes`, `TestRemovalRefusesAnotherProject` |
| 10 | good deploy / old image removed | It goes with the next deploy or the daily run | `TestOldPreviewImageGoes` |
| 11 | half an image received; or loaded / id in the agent's list | Docker keeps no name, or the next clean-up finds it by name; the build failed | `TestHalfTransferLeavesNoImage` |
| 12 | agent on the builder killed | `Sweep` removes containers, fork volumes and folders; the hub sees the stream end | `TestBuilderAgentCrash` |
| 13 | status accepted / `status_sent` | Sent once more, same content | `TestStatusSentTwiceIsHarmless` |

## Budgets

- **Idle memory and CPU: no change, on both kinds of server.** No timer, poller, goroutine or container at rest. BuildKit stops five minutes after a build, as today. Expiry and leftovers are tasks of the daily job; "Background work" in `docs/architecture.md` gets their row.
- **Two lines, measured in step C1 before anything else is built:** the full agent with proxy (50 MB; 48.8 measured, and it links `internal/build` already) and the slim agent (20 MB; about 13 measured, new code). **If either passes its line, work stops and the coordinator decides.**
- **While building on a 1 GB server:** the limits of today, and the kernel takes the build first. C6 measures an app's answer times during a build. An image that passes through the panel costs its buffers, about 1 MB (estimate).
- **Running previews are apps, not idle cost**, and the form counts them.

| Size, gzip | Now | Estimate |
|---|---|---|
| Main binary | 21.67 MB (after 0038) | +230 KB: previews 95, public suffix list 50, builder and transfer 35, Railpack 20, CI 20, events 10 |
| Slim agent | 4,008,947 B | +85 KB: `internal/build` and three ops |
| Panel JS | 367.4 KB | +16 KB in lazy chunks |

Reason for the growth: five open lines of Phase 2. No new module in `go.mod`. Step G5 writes the measured figures here.

**Disk:** at most two preview caches of 2 GB each at their caps (less with a smaller build cache size), and one fork's while it builds (a fork build that was cancelled or replaced leaves its cache until the next fork build, the daily job or a restart); the Railpack images, measured in D3 and shown in the form.

## Tracks and the files each owns

One owner per file. **45-S writes every call into a shared file once, as a call to a stub**, and then hands the file to the owner named here.

| Track | Owns | Waits for | Lines without tests (estimate) |
|---|---|---|---|
| **45-S** shared | `0030_*.sql`; `secretbox/registry.go`, `auth/{adminreset,jobactor}.go`; `jobs/{jobs,store,build}.go`, `jobs/preview.go` (new); `actions/{actions,policy}.go`; `agent/{protocol,serverinfo}.go`, `agentops/{types,handlers,remote,client,serverinfo}.go`, `agentcmd/agentcmd.go`; `sources/webhook/{webhook,providers}.go`, `api/hooks.go`; `deploy/{interrupted,runner,clone,environments,promote,delete,registries,domainactions,panelactions,siteactions}.go`, `dockerapi/dockerapi.go`, `deploy/previewhooks.go` (new); `cmd/serverdock/` wiring | 0039 to 0044 merged, 0042 B7 included | 1,000 |
| **45-A** settings, events | `internal/previews/{settings,event,hook,site}.go`; `sources/webhook/pulls.go` (new); `sources/github/` | S | 750 |
| **45-B** life | `internal/previews/{settle,vars,names,read,seed,remove,status,compose,diff}.go`; `compose/preview.go` (new); `domainstore/`, `deploy/{domainroutes,housekeeping}.go`; `alerts/` and `notify/` filter; one new entry in `backup/restore.go` | S, A2; from B3 on also C5 | 1,450 |
| **45-C** builders, processor | `build/{argv,builder,run,settings,imagetar}.go`, `build/{export,remote,transfer}.go` (new); `agentops/pulled.go`, `agentops/{build,imagein}.go` (new); `dockerapi/{builder,images}.go`; `agentcmd/builder.go` (new); `deploy/{services,builds,buildrun,rundeploy,keepset}.go`, `deploy/buildplace.go` (new: choice of place, `BuildRecorded`) | S | 1,100 |
| **45-D** Railpack | `build/railpack.go`, `deploy/railpack.go` (new) | C5, and all other tracks: **last** | 350 |
| **45-E** CI | `internal/ciworkflow/`, `sources/webhook/image.go`, `deploy/imagehook.go` (new) | S | 450 |
| **45-F** panel | Project › Previews; Settings › Builds; Servers; the source form; the "What changed" view; `web/e2e/` | the types of each track | 1,750 |
| **45-G** CLI, CI, guides | `appcli/previews.go`; `.github/workflows/`; `docs/` | F | 450 |

**The interfaces that S fixes:**

- `deploy.PreviewHooks`, a struct like 0042's `DataHooks`; an empty function does nothing. B fills it: may this build run and with which cache and secrets (called from `buildrun.go`), which registry credential (`registries.go`), after a deploy (`rundeploy.go`), before a service's row goes (`delete.go`), job done.
- `previews.Settle(ctx, id)`, a stub that B fills, so that A2 can call it.
- `build.Method`, which D fills, and `build.Place` and `deploy.BuildRecorded`, which C fills and 0046 calls.
- `webhook.ImageHook`, the lookup that E fills, and `webhook.Pulls`, which A fills.

**Order:** S → **A, C and E side by side** → B → D. B1 (a proof) can start after S, and the steps of B can merge one by one. 46-S waits for S, B and C, and takes over the files it names then; D may merge after 0046. `openapi.json`, `api-types.ts` and the size entries are made once, at the merge.

## Screens

- **Project › Previews:** the list (number, branch, state in words, commit, address, open or behind a login, age, Approve, Rebuild, Remove) and the settings. Empty state: what a preview is, and one button.
- **A preview's project** has a line at the top: "Preview of shop, pull request 12, from a fork. Deleted on 30 December." with links to the pull request, the original and **What changed**.
- **Approve** shows the commit, the link to the changes and what the code can reach. The typed code is the confirmation.
- **What changed:** a table per service, with the words added, removed, changed; never by colour alone.
- **Settings › Builds:** the default builder for each processor, and the limits in force. **Servers:** processor, "Builder: on / off", its limits and the command; "Previews with forks only".
- **Service › Source:** method, or "Build in GitHub Actions" with its steps: make the hook, make the environment and limit it, add two secrets, save the file.
- **CLI:** `serverdock app previews <project>`, `… rebuild`. Approving stays in the panel.
- States are announced once, not on each log line. All pages at 360 px wide, by keyboard, with axe.

## Security notes

| New input | Who controls it | What holds |
|---|---|---|
| Pull request events | the provider; for forks anybody | Proof before reading; strict forms; own quota; one row, no job for a fork |
| Code of a fork or bot | a stranger | Off by default; a server of its own; one approval per commit by an admin; no credential, secret or production data; no kept cache |
| Code of an own branch | everyone who can push | The preview list of variables only; no token in its build; own network; own cache |
| Compose file and `serverdock.toml` of a commit | the same | One reader, `checkImage`, one create check; no bind mounts, no host ports |
| Images from a builder | a server that may be taken over | The archive check, twice; name, label and processor. **It controls what is in them** |
| The hub, seen from a builder or app server | — | Building is off until root turns it on; `image_in` and `built_images_remove` touch only names `serverdock.invalid/s<n>:b<n>` in the agent's own list |
| Deploy webhook | whoever has the secret | One repository, new digests only, health gate, a notice |

- **"Previews must never see production secrets" is one function and one test.** `previews.vars` builds a preview's variables from the preview list only and has no access to the original's. The test fills every variable, file, database password and credential of a project with markers, makes a preview of a branch and of a fork, and searches containers, environment, build arguments, logs, database rows, statuses, API answers and audit rows.
- **What isolation does not give:** a preview is an ordinary container. A kernel fault reaches its server, and it reaches the internet, the local network and the metadata address. That is why forks get a server of their own.
- **AI clients** get `previews.list` only. No file, comparison, log or variable of a preview goes there.
- G17 (an address that changes between check and fetch) stays as it is, on builders too.
- `docs/security.md`: A8 is rewritten for previews; `jobs.run_preview_step` and `previews.remove_closed` join the list in `docs/security-unattended.md`; rule 8 gets its "as built" text; `image_in` goes under A3.

## Upgrade and rollback

- Upgrading changes nothing until someone switches previews on or picks a builder, except BuildKit's OOM preference. The release notes say so.
- An older agent lacks `build/1` and `image/1`; the panel names it instead of failing in the middle.
- **Going back to an older ServerDock** restores the database from before. Its reconciler removes the containers of previews it does not know; **their volumes stay**. The guide says: remove previews first.
- Services on enrolled servers that were built from Git go on running; the older panel cannot build them.

## Steps

Each is one session and ends with its tests green.

**45-S**
- **S0** Compare every name taken from 0042 to 0044 with the merged code; correct this plan. Test: none; a list of differences in the pull request.
- **S1** Migration, sealed columns, reset, copy test. Test: on an empty and on a filled 0029 database; every CHECK with one bad row; `foreign_key_check`.
- **S2** Queue: `low_priority` in `Pick`, `jobs/preview.go`, the runner, both actor rules, boot rules of the two new kinds. Test: a hotfix, a backup and a restore test pass ten queued preview builds; the system path refuses a service of an ordinary project; a build with the longest time limit is accepted.
- **S3** `WebhookOnly`, ops, capabilities, interfaces with stubs, Docker's id in `server_info`, `forkServer`, the list of refusals. Test: the policy matrix; `forkServer` with forks off, previews off, another server chosen and the base project deleted, each with a fork's preview still there; every action with a service or a project as target; `TestEnrolledAllowlistPinned`; `server_info` with every capability of 0039 to 0046; today's goldens unchanged.

**45-C**
- **C1 (proof)** `build_run` → panel → `image_in` between two agents in Docker, 500 MB image. **Memory of the linked full and slim agent, idle and busy.** Whether BuildKit's archive says its blobs before or after the manifests.
- **C2** `image_in`, `built_images_remove`, `pulled.go`. **After the security review of C1's design.** Test: hostile hub (a foreign ref that exists, every other form of `ref`, a missing blob, another service), cut stream, full disk, trickle; **a load whose unpacking takes longer than 60 s succeeds**; crash point 11; agent restart, then redeploy; fuzzing.
- **C3** `builder on/off` with its limits, `build_run`. Test: hostile builder (foreign names, labels, small layers that unpack to a huge size, 11 GB), **with an enrolled server and with the panel's server as target**; crash point 12; settings here do not change a builder.
- **C4** Choice of place, Git services on enrolled servers, `wrong_arch`, `BuildRecorded`. Test: each rule; builder or target away before the start; the daily clean-up, then a rollback of a built app there; a recorded commit built under another app's name: `next` is queued once after a good build and never after another end, no status is sent, a commit that is gone is named.
  - Added by the C3 reviews, each with a test: the failure codes `builder_offline` and `transfer_failed` (and `disk_full`), with the server's name for a person signed in and never in a commit status; a `built_gone` row of a revoked server that never comes back ends after 90 days, with one sentence in the docs that says what then stays on such a machine (a re-enrolled one included); `buildJobTimeout` adds the transfer's time when the builder **or** the app is elsewhere, not only the app.
  - Changed by the reviews of C3 and C4: every build's job has the load's, the transfer's and the wait's time, wherever it runs (`BuildJobTimeout`); `wrong_arch` refuses only what the server has never run for the app (32-bit beside 64-bit and a version that runs through emulation go on, with a warning); a queued build or deploy names the build it waits for.
  - What C4 keeps (systems): (1) `checkTarget`, then `place`, both before the build, and no fallback to this server when a builder fails; (2) the builder's lease for the whole build, the target's only for the sending; (3) the panel's own limit on the builder ends at the first byte, after which the sending's limits hold; (4) the archive ends only after the builder said that the archive is whole; (5) images on other servers never go into `managed_images`; (6) commit statuses carry only fixed texts for delivery and builder faults.
- **C5** `OomScoreAdj`, caches, source export. Test: a `RUN` step has the score; a cache mount written by a preview is not seen by production, by another project or by the next fork; the token is nowhere in the build; `Sweep` and "Clear build cache" with all volumes.
- **C6** Measurements: idle memory again; answer times on 1 GB.

**45-A**
- **A1** Settings with sealed variables, placeholders, login, hook, every refusal on save. Test: no answer holds a value; a project with a database on an enrolled server; a shared registrable domain, `co.uk` included.
- **A2** Three readers and `previews.event`. Test: recorded or schema-built payloads for each provider and action; **late, equal and repeated events in every order**; bots; the quota is full and pushes still arrive; nothing written with forks off; fuzz.
- **A3** GitHub App: manifest, event, page text for existing apps. Test: a fake GitHub; an old app keeps working.

**45-B**
- **B1 (proof)** Fetch `refs/pull/N/head` with a checksum without a credential on GitHub and a Gitea container, and `refs/heads/x` of a private repository. Send a status on a fork's commit. If one fails, that provider's forks are refused and this plan is corrected.
  - **Seen (B1, in a build session):** GitHub serves `refs/pull/89/head` of this repository, and a shallow `git fetch` of that ref gives the pull request's head commit. Nothing failed, and **the proof is not complete**: the session's proxy adds a credential to requests to GitHub (the API answered with the signed-in rate limit), so a fetch without one was not shown; pull request 89 is of the repository itself, not of a fork; BuildKit's own `checksum` comparison was not run.
  - **Still to do, by CI or a person, before forks are offered:** (1) BuildKit fetches `refs/pull/N/head` of a fork's pull request with `checksum`, from a machine with no GitHub credential, and refuses a wrong one; (2) the same on a Gitea container, and `refs/merge-requests/N/head` on GitLab; (3) `refs/heads/x` of a private repository with its token; (4) a status on a fork's commit is accepted by GitHub, Gitea and GitLab.
- **B2** `settle` with variables, names, limits, protection. Test: every state against every job outcome as a table; the marker test; crash points 2, 4, 6, 7; a close during `creating` and during `preview_read`; **a build, a read, a seed and a delete that fail each run once and not in a loop**; Rebuild of the same commit; a new commit while the old one builds; a queued job that is cancelled; the base project deleted; an approver who is no longer an admin.
- **B3** Builds, approval, registry rule, images. Test: crash points 8, 10; ten pushes leave one image, here and on an enrolled server; a private image in a branch's and a fork's Compose file.
- **B4** `served_by_id`. Test: the name is served by the wildcard and never in `automate`; all six places of 0041.
- **B5** Removal by event, age, button, missing base. Test: crash point 9; a server that is offline and comes back; a project that is not a preview; `closed` follows the last delete at once; a reopen at the same commit, during and after the removal, makes a new project and seeds it again.
- **B6** Statuses. Test: crash point 13; success only when every deploy passed.
- **B7** Database copy. Test: Postgres and MySQL with real Docker; no read-back backup; no login; crash point 5.
- **B8** Compose: `preview_read`, `build:`, comparison. Test: crash point 3; added, removed, changed; too many services; no variable value in the answer.

**45-E**
- **E1** The generator. Test: golden file, `actionlint`, refused characters, marker search. Once by hand in a real repository, with a second branch that tries to read the secrets.
- **E2** Hook and `services.deploy_image`. Test: another repository, a tag, an old timestamp, a repeat, an earlier digest; hook deleted while its deploy waits.

**45-F** **F1** list, approval, preview line. **F2** settings. **F3** What changed, also on 0044's page. **F4** builders, source form, CI steps. Test: Playwright with axe on each.

**45-D**
- **D1 (proof)** Both runs in the rootless container with a Node and a Python repository; pin the digest; is every image it names pinned by digest too; sizes and peak memory.
- **D2** Method, `PORT`, failures 1 and 75, one deadline. Test: a repository that cannot be planned; the exported folder is swept after a kill.
- **D3** A CI job with five small repositories (Node, Python, Go, PHP, static) on both processors.

**45-G**
- **G1** CLI. **G2** The build and preview tests on `ubuntu-24.04-arm`, beside 0044's nightly template run, which closes "templates tested on arm64". **G3** The failed start of the arm64 benchmark noted in the roadmap; no arm64 memory figure is published before. **G4** Guides, `security.md`, `architecture.md`, `features.md`, `roadmap.md`, changelog, two ADRs (previews; builder servers, which amends 0021 and 0030). **G5** Sizes and figures into this file. **G6** Reviews and fixes.

## Test plan

- **Unit:** as named in the steps.
- **Real Docker:** the 13 crash points; a preview of a two-service project with Postgres, and of a Compose file; a fork from approval to removal, against a Gitea container and a fake GitHub; panel, builder and app server as three agents.
- **Browser:** approve, refusal of a commit that changed, limit reached, an open preview, removal, What changed, builder choice, workflow page.
- **By hand:** a real GitHub App update on an existing installation; one merge request on GitLab; a 1 GB VPS that serves an app while it builds, and while a builder builds for it; a real arm64 server with an amd64 panel, once with an arm64 builder and once with GitHub.
- **CI time (estimate):** 8 min more, as a job of its own; Railpack 10 min per processor, nightly and when its files change.

## Reviews required

| Review | What |
|---|---|
| `security` | **Before building:** `image_in` and `built_images_remove`. Then the policy table, the system path, fork rules, variables, removal, both webhooks, the generated file |
| `systems` | `settle`, the queue, crash points, transfer, choice of place |
| `footprint` | C1, C6, D1, G5 |
| `accessibility` | F1 to F4 |
| `reviewer` | This plan, then every diff |

## Risks

| Risk | What the plan does |
|---|---|
| Few people have a second server for forks | Own branches work without one; the page says why forks need it |
| The automatic removal deletes the wrong project | Three facts checked in each delete transaction, and a test that tries |
| A provider's refs or statuses behave differently | B1 before anything is built on it |
| An agent passes its memory line | C1 first; then stop and ask |
| Large images on slow lines hold the long slot | Limits, the time on the page; GitHub Actions as the other way |
| Railpack changes often | One pinned image for both runs, D3 before each update, last track |

## Questions for the maintainer

| # | Question | Default |
|---|---|---|
| 1 | Preview variables start empty, with only the names shown? | Yes |
| 2 | Forks and bots only on an enrolled server that holds nothing but previews, so not for projects with a database? | Yes |
| 3 | Who may approve a fork's commit? | Admins only, with a fresh code |
| 4 | Forks get no secret variables, even after approval? | Yes, no switch |
| 5 | A preview with a database copy always needs a password? | Yes |
| 6 | Limits: 3 open per project, 10 per server, 7 days after the last push? | Yes |
| 7 | A builder must be turned on at that server's console, and an offline one fails the build? | Yes |
| 8 | Commit status with a link, no comment? | Yes; the comment line stays open |

## Not confirmed

- **Docker:** that it unpacks an image only after the last byte (C2), and that its own id differs between machines and is the same for two agents on one (S3), are from general knowledge.
- **Railpack:** its website could not be reached; everything is from its repository. Not known: whether `prepare` runs inside the frontend image, image digests and sizes, memory needs. D1.
- **GitHub:** that `pull_requests: read` is enough comes from a secondary source; that a status on a fork's commit is accepted in the target repository, and that `refs/pull/N/head` can be fetched without a login in public repositories, are from general knowledge. B1, A3.
- **GitLab:** a status on a commit of a fork. B1.
- **Forgejo:** its source could not be reached; assumed to match Gitea. Gitea's `refs/pull/N/head` was seen only in secondary sources. B1.
- **BuildKit:** that `RUN` steps inherit the OOM score (C5); the order of entries in its archive (C1).
- **GitHub Actions:** that `docker buildx build --push` with the runner's default driver writes `containerimage.digest`. E1.
- All sizes, times, memory and line counts that are not marked as measured.

## Sources

1. https://docs.github.com/en/actions/reference/security/securely-using-pull_request_target (read as a search extract)
2. `docs/multi-platform.md` — https://github.com/moby/buildkit/blob/v0.34.2/docs/multi-platform.md
3. `pull_request/synchronize.schema.json` — https://github.com/octokit/webhooks/tree/main/payload-schemas/api.github.com
4. `common/pull-request.schema.json` (`updated_at`, `user`, `head`) — same tree
5. `doc/user/project/integrations/webhook_events.md` — https://github.com/gitlabhq/gitlabhq
6. `modules/structs/hook.go` — https://github.com/go-gitea/gitea
7. `modules/structs/pull.go` — same repository
8. `modules/webhook/type.go`, `services/webhook/deliver.go` — same repository
9. `content/actions/reference/workflows-and-actions/deployments-and-environments.md` — https://github.com/github/docs
10. https://docs.gitlab.com/user/project/merge_requests/merge_request_troubleshooting/ (read as a search extract)
11. `frontend/dockerfile/dfgitutil/git_ref.go` — https://github.com/moby/buildkit/tree/v0.34.2
12. `source/git/source.go` — same tree
13. `modifying-a-github-app-registration.md` — https://github.com/github/docs/tree/main/content/apps
14. `approving-updated-permissions-for-a-github-app.md` — same tree
15. `common/user.schema.json` (`type`: `Bot`, `User`, `Organization`) — https://github.com/octokit/webhooks/tree/main/payload-schemas/api.github.com
16. `docs/src/content/docs/platforms/running-railpack-in-production.mdx` — https://github.com/railwayapp/railpack
17. `docs/src/content/docs/platforms/buildkit-frontend.md` — same repository
18. Repository page — same repository
19. https://github.com/railwayapp/railpack/releases/latest
20. `buildkit/frontend.go`, `buildkit/convert.go` — same repository
21. `images/alpine/frontend/goreleaser.Dockerfile`, `.goreleaser.yml` — same repository
22. `content/actions/reference/security/secure-use.md` — https://github.com/github/docs
23. `publishing-and-installing-a-package-with-github-actions.md` — https://github.com/github/docs
24. `data/reusables/actions/supported-github-runners.md` — https://github.com/github/docs
