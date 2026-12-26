# Plan 0046 — Moving apps between servers, Docker resources and certificates on enrolled servers

**Status:** **APPROVED**, revision 3, after two review rounds (reviewer, security, systems). The reviews of each diff are still to come. **46-E has started**, in a worktree of its own. **Author:** AI (planner) · **Date:** 2026-12-23

**Builds on:** [plan 0031](0031-m10b-remote-operations.md) and [ADR 0030](../decisions/0030-remote-servers-run-their-own-apps.md) (enrolled servers), [0033](0033-m10d-certificate-renewal.md) (renewal), [0039](0039-environments-and-members.md) (clone code, environments), [0040](0040-request-logs-and-app-protection.md) (protection), [0041](0041-dns-provider-wildcards-and-tunnel.md) (DNS, DNS-01, tunnel), [0042](0042-volume-backups-and-databases.md) step **B7** (volume streams), [0043](0043-app-shapes.md), [0044](0044-config-file-adopt-up-and-templates.md), and **[0045](0045-builds-and-previews.md) track C**, which owns all builds, also the one a move needs, and the op that loads an image on an enrolled server.
**Migration:** `0031_servers_and_moves.sql`, after 0030 of plan 0045.

## Goal

| Track | Roadmap, Phase 2 |
|---|---|
| 46-A | "Move/copy app between servers": one app at a time, no databases |
| 46-C | "Docker resources view per server … (incl. unmanaged), prune with preview". Unmanaged objects of an enrolled server only after its root switched that on |
| 46-D | Certificates of the admin's own CA on enrolled servers. The line stays partly open: a certificate that already has a key is not sent there |
| 46-E (**started**) | "M10d's closing reviews and the screen-reader pass" |
| 46-F | The screens |
| 46-G | "The internal CA for private names" (0033 D9). Last; it can be dropped alone |

There is no track B: Git apps on enrolled servers are 0045-C.

## Three limits of today that this plan runs into

| Limit | What the plan does |
|---|---|
| **No ServerDock key or backup credential reaches an enrolled server** | No private key is ever sent there. The server makes its key and hands out a signing request (D). (The one exception, a builder's fetch token, belongs to 0045) |
| **A compromised panel cannot see or touch what ServerDock did not create there** (`docs/security.md`, A3) | The Docker page shows only ServerDock's own objects until **root on that server** switches on more (C) |
| **"The hub never forwards data between agents"** (`docs/security.md:127`) | A move does exactly that. The rule is changed by an ADR, under conditions |

**The conditions of the new rule** (the ADR and one test each):

1. The panel connects two streams only for an open `app_moves` row, and only for that row's volumes. (Images from a builder follow 0045's own rule.)
2. Both machines are the ones the admin confirmed (pinned, see A).
3. A volume's tar is parsed and written again at the panel **and** at the receiver. No other text passes from one agent to another.
4. 0042 B7 has passed its own security review.

## Out of scope, with the reason

| Left out | Why |
|---|---|
| **Managed databases on enrolled servers** | Dumps, restores, restore tests, readiness, upgrades and the pooler run only on the panel's server (0042). Without dumps it would be half a product. Estimate 1,400 lines and a security review; the most useful next plan |
| **Metrics, crash and out-of-memory alerts of apps there** | Still open in `features.md`. They need events and samples from the agent. A moved app loses its graphs, and the form says so |
| **Public TCP/UDP ports and static sites there** | The panel could open listeners on that machine. It needs a port range set by its root, a saved state for reboots and its own review |
| **Bind mounts there** | A compromised panel could read files of that server by naming their paths |
| **Compose, uploads (`serverdock up`), templates, adoption there** | As 0043 and 0044 decided |
| **Moving out of an environment** (staging, a preview) | The new project would be `production`, with `SD_ENV=production`, and a staging app could then write to real customers. Refused with that reason |
| **Sending an existing image from one server to another** | It needs an op, a rewriter for Docker's export and a proof on two image stores. An app from Git is built again instead |
| **Several apps in one step** | One at a time into the same new project |
| **Moving without an outage; copying only what changed** | 0042's stream is a full tar. The outage is measured and limited instead |
| **Promoting between servers** | Refused today (`promote.go:66`) and it stays so |
| **Private network between servers** | Phase 5 |

## What was checked, and what was not

- **In the code:** what is said about today, with the file where it matters.
- **Already fixed on this branch, and built on here:** the strict check of image archives (`build/imagetar.go`), `MaxCaps` 32, `managed_images` and the removed marks per server (0023, `housekeeping.go`).
- **The SQL:** revision 2 ran on the real schema, together with the SQL of the plans before it (coordinator and two reviewers). **Revision 3 takes out one table and one CHECK and adds one column; it was not run again.**
- **0042 to 0045** are not built. S1 compares every name taken from them.

## Data model (`0031_servers_and_moves.sql`)

Additive: no table is rebuilt.

```sql
-- 0031: moving apps between servers, certificates whose key is made on the server that uses
-- them, and an internal CA (docs/plans/0046). Never edited once merged: later changes get the
-- next number.

-- One move or copy of an app to another server. These rows alone decide which of the apps may
-- run (internal/deploy/moves.go, mayRun). Server names have no foreign key: like deploys, the
-- row is history and outlives a forgotten server. NULL is the panel's server. instance and
-- cert_serial pin the machine the admin confirmed; only a renewal, or a new confirmation of the
-- same instance for Go back, changes the serial.
CREATE TABLE app_moves (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	mode             TEXT NOT NULL CHECK (mode IN ('move', 'copy')),
	from_service_id  INTEGER REFERENCES services(id) ON DELETE SET NULL,
	from_ref         TEXT NOT NULL,                 -- <project>/<service> at the start
	from_server      TEXT COLLATE NOCASE,
	from_instance    TEXT,
	from_cert_serial TEXT,
	from_deploy_id   INTEGER REFERENCES deploys(id) ON DELETE SET NULL,  -- the version Go back deploys
	to_service_id    INTEGER REFERENCES services(id) ON DELETE SET NULL,
	to_ref           TEXT NOT NULL,
	to_server        TEXT COLLATE NOCASE,
	to_instance      TEXT,
	to_cert_serial   TEXT,
	state            TEXT NOT NULL CHECK (state IN ('preparing', 'running', 'switched', 'returning', 'returned', 'done', 'failed')),
	step             TEXT NOT NULL DEFAULT '',      -- for the page only; nothing depends on it
	choices_json     TEXT NOT NULL CHECK (json_valid(choices_json)),  -- names, domains, jobs, limits; never a value
	swap_names       INTEGER NOT NULL DEFAULT 0 CHECK (swap_names IN (0, 1)),  -- wanted: the new project takes the old one's name
	swapped          INTEGER NOT NULL DEFAULT 0 CHECK (swapped IN (0, 1)),     -- this pair of projects is swapped now: set on all its switched rows together
	max_hold_min     INTEGER NOT NULL DEFAULT 30 CHECK (max_hold_min BETWEEN 1 AND 360),
	deploy_id        INTEGER REFERENCES deploys(id) ON DELETE SET NULL,
	job_id           INTEGER REFERENCES jobs(id) ON DELETE SET NULL,  -- the build first, if there is one, then the move
	raw_bytes        INTEGER,                       -- all volumes together
	copy_ms          INTEGER,
	stopped_at       TEXT,                          -- written BEFORE the old app is stopped
	up_at            TEXT,                          -- the new app passed its health check
	reason_code      TEXT,
	reason           TEXT CHECK (reason IS NULL OR length(reason) <= 512),
	actor_kind       TEXT NOT NULL,
	actor_id         TEXT NOT NULL,
	created_at       TEXT NOT NULL,
	finished_at      TEXT,
	CHECK (ifnull(from_server, '') <> ifnull(to_server, '') COLLATE NOCASE),
	CHECK ((from_server IS NULL) = (from_instance IS NULL) AND (from_server IS NULL) = (from_cert_serial IS NULL)),
	CHECK ((to_server IS NULL) = (to_instance IS NULL) AND (to_server IS NULL) = (to_cert_serial IS NULL)),
	CHECK (mode = 'move' OR (state IN ('preparing', 'running', 'done', 'failed') AND swap_names = 0))
) STRICT;
-- "Open" is preparing, running and returning. switched is not: the new app is then an ordinary app.
CREATE UNIQUE INDEX app_moves_open ON app_moves(from_service_id)
	WHERE from_service_id IS NOT NULL AND state IN ('preparing', 'running', 'returning');
CREATE INDEX app_moves_from ON app_moves(from_service_id) WHERE from_service_id IS NOT NULL;
CREATE UNIQUE INDEX app_moves_to ON app_moves(to_service_id) WHERE to_service_id IS NOT NULL;

-- Deleting either app, by whatever path, ends the way back.
CREATE TRIGGER app_moves_app_deleted BEFORE DELETE ON services
WHEN EXISTS (SELECT 1 FROM app_moves WHERE state IN ('switched', 'returned') AND (from_service_id = OLD.id OR to_service_id = OLD.id))
BEGIN
	UPDATE app_moves SET state = 'done', finished_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
	WHERE state IN ('switched', 'returned') AND (from_service_id = OLD.id OR to_service_id = OLD.id);
END;

-- 1 after a state restore, until the app's live container was seen running or a person confirmed.
-- Meanwhile its scheduled jobs, deploy hooks and automatic updates wait.
ALTER TABLE services ADD COLUMN restore_hold INTEGER NOT NULL DEFAULT 0 CHECK (restore_hold IN (0, 1));

-- The internal CA. The root's key is never stored: it signs one issuer and is thrown away.
-- issuer_key: secretbox AppColumns, AAD "internal_ca/<id>/issuer_key". A new row is written as
-- 'retired' and becomes 'active' in the same transaction, because the AAD needs the id.
CREATE TABLE internal_ca (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	name        TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
	zones_json  TEXT NOT NULL CHECK (json_valid(zones_json) AND json_type(zones_json) = 'array'),
	root_pem    TEXT NOT NULL,
	issuer_pem  TEXT NOT NULL,
	issuer_key  BLOB,
	state       TEXT NOT NULL CHECK (state IN ('active', 'retired', 'lost')),
	not_after   TEXT NOT NULL,                     -- of the root and of the issuer
	created_at  TEXT NOT NULL,
	CHECK ((state = 'active') = (issuer_key IS NOT NULL))
) STRICT;
CREATE UNIQUE INDEX internal_ca_one_active ON internal_ca(state) WHERE state = 'active';

-- A certificate whose private key was made on, and never leaves, the server that uses it.
-- Public data only. During a move a domain has one row for each of the two servers.
CREATE TABLE site_certificates (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	domain_id    INTEGER NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
	server_name  TEXT COLLATE NOCASE REFERENCES servers(name) ON DELETE CASCADE,  -- NULL: the panel's server
	source       TEXT NOT NULL CHECK (source IN ('own', 'internal')),  -- signed by the admin's CA, or by internal_ca
	ca_id        INTEGER REFERENCES internal_ca(id) ON DELETE RESTRICT,
	state        TEXT NOT NULL CHECK (state IN ('requested', 'installed', 'failed')),
	chain_pem    TEXT,                             -- the installed one; kept while a new one is requested
	sha256       TEXT,
	not_after    TEXT,
	reason       TEXT CHECK (reason IS NULL OR length(reason) <= 300),
	requested_at TEXT NOT NULL,
	installed_at TEXT,
	CHECK ((source = 'internal') = (ca_id IS NOT NULL)),
	CHECK (state <> 'installed' OR (chain_pem IS NOT NULL AND sha256 IS NOT NULL AND not_after IS NOT NULL))
) STRICT;
CREATE UNIQUE INDEX site_certificates_one ON site_certificates(domain_id, ifnull(server_name, '') COLLATE NOCASE);
CREATE INDEX site_certificates_ca ON site_certificates(ca_id) WHERE ca_id IS NOT NULL;
```

- **`domains.cert_source` keeps its two values.** A name with a site certificate has `upload` and no `certificate_id`. So the page looks at `site_certificates` before it says "the key was lost".
- **Sealed column:** `internal_ca.issuer_key` joins `secretbox.AppColumns()`. `admin reset --forget-app-secrets` sets it to NULL and the state to `lost`.
- **Re-enrolling a server** keeps its `site_certificates` rows: the same machine still has the keys and certificates. A new machine reports the names it holds no certificate for, and those rows become `failed` with a reason.
- **Meta key `restored_at`:** see "After a restore of an older state".
- **0039's copy test:** the new tables are "noted" for a clone and `restore_hold` is reset; nothing is copied.
- **If the internal CA is dropped before S1 is merged,** its table and `ca_id` go too. Afterwards an empty table stays.

## Permissions

**Members get nothing new, and AI clients see none of these**: MCP runs only read-scope actions, and every read here has admin scope. No action can be asked for as a change request.

| Action | Policy | Admin API token | Member | AI (MCP) |
|---|---|---|---|---|
| `moves.plan`, `moves.list`, `moves.get` | read, admin | yes | no | no |
| `moves.copy` | mutate, admin, Sensitive, session only: variables and data go to another server | no | no | no |
| `moves.move` | destructive, admin: typed app name, fresh code, session only | no | no | no |
| `moves.go_back` | as `moves.move` | no | no | no |
| `moves.cancel` | mutate, admin; only before the commit | yes | no | no |
| `services.confirm_restored` (one or several apps) | mutate, admin, Sensitive, session only | no | no | no |
| `docker.inventory`, `docker.volume_sizes`, `docker.prune_preview`, `housekeeping.disk`, `cleanup.preview`, `cleanup.run`, with a new input `server` | unchanged | as today | no | no |
| `docker.prune` with `server` | unchanged: destructive, typed count, fresh code | no | no | no |
| `certificates.site_request`, `certificates.site_install` | mutate, admin, Sensitive, session only | no | no | no |
| `internal_ca.get` (names, dates, the root to download) | read, admin | yes | no | no |
| `internal_ca.create`, `internal_ca.replace`, `domains.use_internal_ca` | mutate, admin, Sensitive, session only | no | no | no |
| `internal_ca.remove` | destructive, admin, typed name; refused while a name uses it | no | no | no |
| `internal_ca.confirm_server` | mutate, admin, Sensitive, session only | no | no | no |
| `certificates.renew_internal` | system only | no | no | no |

## 46-A. Move or copy an app

### The idea

**A move is a copy, a deploy and a switch.** A project's server is fixed by a trigger (`projects_server_fixed`). Volumes, networks and labels contain the app's id; only a container's name contains the project's and the app's name (`deploy/spec.go:54`). So the code that clones apps makes a **new app** in a new project on the other server.

**The transfer is a stage of the new app's first deploy**, as 0042 made a database upgrade a stage of a deploy. The job kind is 0042's `data_deploy`. Health check, commit, the clean-up of a failed candidate and the boot pass are the existing ones.

```
new app's rows → build or pull → check → [hold jobs, stop old] → transfer → start → health → commit = switch → routes, DNS → old container removed
└───────────── the old app runs ──────────────┘└──────────── the app is down ───────────┘
└ state "preparing" ─────────────┘└ "running" ───────────────────────────────────┘└ "switched"
```

**After the commit the old container is removed. Its volumes, variables, files and image stay.** That is the way back, and it has a second use: a ServerDock whose database was restored from before the move finds no old container that it could start on old data.

- The commit sets the old app's `active_deploy_id` to NULL and keeps the version in `from_deploy_id`. The resync's present rule, "a container of another version than the live one is removed" (`resync.go:504-553`), then does the rest. No new unattended action is needed.
- **Directly before the commit the new server is asked once more** (within 5 seconds: it answers, and the new containers run). If not, the move has failed and the old app starts: its data is untouched and nobody has used the new one. What that server does between the answer and the written commit cannot be known. Then the move ends `switched` and the app comes back with its server; this window cannot be closed.
- **When the job ends, by commit or failure, it releases both locks and then runs the per-service resync for both apps, each on its own server.** The reconnect is only the backstop. The locks go first, because `serviceResync` skips a locked service (`resync.go:288`). Today a job resyncs only its own service (`server.go:765-784`), so the old app would wait for a full sync, perhaps for weeks. Going back does the same.
- **While a row is `switched` or `returning`, `from_deploy_id` counts as live** in `versions.go` (`WhyNot`), `prune.go:23`, `env.go:553` and `files.go:556`, as `Live` in `keepSet`, and in the `keep` list of 0045's `built_images_remove`. Otherwise its image, its row or its variables could be cleaned up, and the way back with them.
- **Lists, CLI and API show the old app with the state `moved`,** not "not deployed", and offer no Rollback (`services.go:1103,1117`, `deployreads.go:219`).

**A built app is built again from the source it has now.** Where its repository, Dockerfile or folder differ from what the running version was built from, or there is no record of that, the plan names them and asks for a tick: it can be another program, and it gets the app's data.

### A copy

`moves.copy` makes the same new app and leaves the original as it is: nothing of it is stopped, refused or changed. Only the new app waits until the copy has ended.

- **Stays with the original:** domains, webhook and CI deploy hook, commit statuses, alert routing, API tokens limited to the app, automatic updates, backup schedules and public ports. Scheduled jobs are copied switched off; automatic deploys are off.
- **Always a tick:** the copy runs beside the original with the same variables and data, so its workers can work the same queues and send the same mail twice.
- Domains and public ports do not block a copy, as it gets none. Secret variables and files can be left out, as in a clone; with names only, whatever holds a managed database's password stays too (a variable, a file, a command), marked secret or not.
- **The plan names, never with a value,** the secrets that go and what stays, and that the volumes, the site logins and a Git app's saved Git access go along in full.
- **Volumes are read while the original runs**, so the plan of an app with volumes asks for a tick: files that change while they are copied may not fit together. There is no "stop for the copy".
- **A managed database is blocked**, by the rule of volume backups (plan 0042): a database's data folder is not copied while it runs. "Known" means what 0042 means, a row in `databases`; an app that runs a database image by hand is not blocked, but when its image says which database it carries (the check adoption uses) the tick says that this looks like, say, PostgreSQL and that a copy of its files made while it runs may not start or may be damaged. The way out is by hand (dump, load into the new one): managed databases exist on the panel's server only, and `backups.restore` takes only a database's own backups.
- The row goes `preparing`, `running`, then `done` or `failed`; there is no switch and no way back.

### The name stays

**When the last app of the old project has moved, the two projects swap their names** in the commit: three UPDATEs through a temporary name. Volumes, networks and labels use ids and do not notice.

- **The form has a tick, "Keep the name `shop`".** It is ticked when this is the last app of the project and all others moved to the same new project. A project with one app qualifies at once. The new project is called `shop-2` until then, and the old one afterwards.
- **Otherwise the form says:** "The app will be `shop-2/api`. When the last app of `shop` has moved there, `shop-2` can take the name `shop`."
- **Refused, with the reason:** while a job of either project other than the move is queued or running, because webhook jobs are bound to a name (`auth/jobactor.go:138-150`). So that none appears later, new jobs and turning on previews are refused for both projects **from the state `running` on**. The commit checks once more; if something is there after all, it switches without the swap and the page says so.
- **A change request made before a swap is refused afterwards:** it names an app that is now another one.
- **Environments follow by name** (`environment_of`): after the swap the staging project, still on the old server, belongs to `shop` on the new one. The form says so, and that promoting from it is refused because the servers differ.
- **Going back swaps again** when the pair is swapped, also when only one of several apps goes back. `swapped` means "this pair is swapped now": every swap sets or clears it on **every** `switched` row of the same two projects, in the same transaction.
- **`runtimeNameOK`** (`runtimeaction.go:82`) compares a container's name with the project's name. It will check the deploy id at the end of the name instead. 0039's sentence that names cannot change gets an amendment.

### What goes along

| Part | Move | Copy |
|---|---|---|
| Settings, limits, processes, commands, redirects, protection (0040), run options (0044) | copied | copied |
| Variables, secret variables, files | sealed again for the new app | the same; or names only, as in a clone |
| Volumes | contents, owners, modes, times, links (0042's rules) | the same, from the running or the stopped app |
| Image | the same digest, or a new build of the same commit, see below | the same |
| Site logins | copied | copied |
| Scheduled jobs | on there and off here, in the commit | copied, switched off |
| Webhook address, deploy hook of GitHub Actions (0045's `image_hooks`), automatic deploys, commit statuses | the rows move in the commit. Nothing has to be changed at GitHub or GitLab | not copied |
| Volume backup schedules | copied and on; old copies stay with the old app | not copied |
| Domains | switched, see below | none |

`clone.go` gets one more option, "for a move", instead of a second list. 0039's test makes every later setting choose.

### The image

- **With a registry digest:** the other server pulls the same digest. The registry's credentials must be allowed there; the refusal links to Settings › Registries. The move never allows them itself.
  - **A digest that an enrolled server reported is not proof** (`rundeploy.go:891`; later only the repository is compared, `snapshot.go:209`). It is accepted when the app was pinned to it, or when the panel's own question to the registry returns it for the tag. Otherwise the form needs a tick: "web1 reported this version. ServerDock could not confirm it."
- **An app from Git is built again from its recorded commit, for the target, while the old app runs.** The move creates the new app N and then calls 0045's `deploy.BuildRecorded(app A, commit, new app N, next)`: **an ordinary build of N**. 45-C's rule picks the place, so a move to another processor works too. The build sends no commit status.
  - The build is a job of its own, because one long job runs at a time. `next` is the move's `data_deploy`: the transaction that ends a good build queues it. `job_id` names the build first, then the move.
  - If the build fails, is cancelled or is interrupted: `failed`, the new app is deleted, and the old one was never stopped. When the commit is gone from the repository, the reason says that.
  - The form says: "web2 gets a new build of commit `a1b2c3d`. It can differ from the one that runs now, for example when a base image has changed since."
- **No Git source and no digest** (live version uploaded or promoted): refused, with the way out. To the panel's server: "Run `serverdock up` there as a new app." Otherwise: "Deploy it once from a Git repository or a registry, then move it." Uploads to enrolled servers (0044) and promoting between servers do not exist.
- **All of this happens while the old app runs.** The processor of a pulled image is compared then too.

### What cannot move, and is refused with the reason

- A managed database, a pooler, a Compose stack, a preview, an app in an environment, an app in an open adoption (0044).
- Towards an enrolled server: an app with a bind mount, a public port, a TCP or UDP port or static files.
- An app whose live version has neither a registry digest nor a Git source with a recorded commit.
- An app with a `found` volume (0042), until the person has chosen.
- **An app of a project with previews on, or with any preview that is not `closed`.** New previews would copy a stopped app, and switching previews off leaves the open ones behind.
- **Towards a server for forks:** 0045's `forkServer(tx, name)` (`deploy/previewhooks.go`) is asked in `moves.plan`, `moves.copy` and `moves.move`, and once more in the job.

**What stays behind, listed on the form:** deploy history, builds, logs, metrics, old backups, `kept` volumes, audit rows, alert routing, API tokens limited to this app, automatic update rules.

**Other apps of the project.** Apps find each other by name on the project's own network, and there is none between servers. The plan lists, by name only, the variables whose value contains a sibling's name, and the siblings that name this app. If there are any, the form needs a tick: "`DATABASE_URL` names `db`, which stays on web1. The app will not reach it there."

### `moves.plan`

It changes nothing. It answers what goes, what stays, blockers, warnings, each domain's row from the table below, the size of each volume, free space there, and the expected outage. `moves.copy` and `moves.move` check everything again, and the job once more.

- Both servers connected and synced. On each enrolled side: `volume_stream/1` and `server_ops/1` when there is a volume (its size needs the latter); `image/1` on an enrolled target when the app is built; and every capability the app's settings need. A missing one gives `server_agent_old` and names it. **Nothing starts with half of them.**
- For an app from Git, the checks of `BuildRecorded`, asked without starting anything: no builder for that processor, a server away, an agent too old, a server for forks, no recorded commit.
- Free space there: the volumes plus a margin that stays free, 5 % of that disk, at least 1 GB and at most 5 GB (decided; it replaces "1.2 times the volumes"); a size or free space that cannot be read blocks the move. While filling, 0042's watch applies.

### Both machines are pinned

A name is not a machine: web1 can be rebuilt and enrolled again. Its volumes would then be new and empty, pass a health check, and take the domains.

- The confirmation stores the instance id and the certificate serial of each enrolled side.
- They are compared before each step that talks to that server and inside the commit. A difference stops it: "web1 is not the machine you confirmed. It was enrolled again on 3 January."
- **Going back needs only the old server's pin,** before it starts and in its commit. Otherwise a taken-over new server could block the way back by reporting another instance id.
- **A server enrolled again is refused for Go back, also when it is the same machine** (same instance id, new serial). Confirming it anew is not in this version. The old app's volumes, variables, files and image stay on that server, untouched, for the admin to use by hand.
- A certificate renewal updates the stored serial in the transaction that promotes the new certificate (`servers/renewal.go`). Nothing else does, except that confirmation.

### An honest outage

| When | What the form says |
|---|---|
| This app was copied to that server before | "The last copy took 4 min 10 s for 3.2 GB. Expect about that, plus the start." |
| Never | "3.2 GB go from web1 to this server and on to web2. **We don't know how long that takes.** Make a copy first: the app keeps running, and you see the time." |
| An enrolled server is involved | "A server 100 ms away gets about 20 Mbit/s. Builds and backups wait meanwhile." |
| Always | "If it is not done after 30 minutes, ServerDock gives up and starts the app on web1 again, **once web1 is connected**." |
| Built from Git | "First web2 gets a new build. The app keeps running meanwhile." |
| No volume | "The old app runs until the new one is healthy." With a domain also: "After that, visitors see the maintenance page until DNS has changed." |

- While it runs: bytes, speed, time since the stop. Afterwards "Down for 5 min 2 s", from `stopped_at` and `up_at`, and per domain what is still open. **No domain is called moved before DNS answers with the new address.**
- **An app without a writable volume is not stopped first.** Queue workers then run twice for a short time; the form says so and offers "Stop first".

### Stopping, copying, comparing

1. **`Cron.Hold` for the old app, before `stopped_at` is written.** A scheduled job or one-off command has its own container on the same volume. If one runs, the move waits up to 10 minutes, with the app still up, then fails and names it. The hold ends only after the commit or after the failure is settled.
2. Maintenance page, `stopped_at`, ordinary `container_stop`.
3. For each volume: the new one must not have existed (`must_be_new`) and is recorded as `filling` first. `volume_out` on one server is connected to `volume_in` on the other, through 0042's reader. **Nothing is stored on the panel's server.** `volume_out` runs in the mode "keep running", so the agent does not start the app when the stream ends; the panel decides that.
4. **Compared:** entries, bytes and `tree_sha256` of what left and what arrived. The page says **"Arrived as it was read"**, not "Verified": Docker logs a file it cannot read and goes on (0042). So the size is also compared with the volume's measured size. Less than half stops the move before the new app starts, with both figures; a new try can accept it.
5. It is not read back, which would double the outage. The old volume is untouched.

- **Data from an enrolled server is data of a server that may be hostile.** It can only falsify its own app. When it moves to the panel's server it is then used by a container there, and the form says that.
- **A push, an update or a change during the move** is refused and stays visible, as in 0042: "A push at 14:02 was not deployed because the app was being moved", with a Deploy button.
- One long job runs at a time. Build and move are two jobs, one after the other; from the hold on, the move is one job and never waits for another one of its own.

### The commit

One transaction. Every change names the state it expects (`WHERE state = 'running'`), because the outcome of a commit can be unknown (`switch.go`, `committedUnknown`); then the row is read again and decides.

- `app_moves` → `switched`; the old app's `active_deploy_id` → NULL; the `filling` rows of the new volumes are cleared, or 0042's clean-up would remove the live volume.
- Domains, `webhooks`, `image_hooks`, automatic deploys, jobs and schedules change hands. The names swap.
- Checked inside: both machines, 0040's `CheckEdgeChange`, 0041's rule for names covered by DNS-01, and that the project has no open preview.
- Then the locks are released and both apps are resynced (see "The idea").

### Domains

Two lists from the row's `choices_json` make the switch short:

- **Arriving names:** the target serves them with the maintenance page before the switch, so their certificate can be ready.
- **Leaving names:** the old server answers them with the maintenance page (503, `Retry-After`) for up to 48 hours, or until the old app is deleted.

| The name's certificate | Before the stop | Gap after the switch |
|---|---|---|
| DNS-01 (0041) | ordered on the target as an arriving name | until DNS changed |
| Let's Encrypt over HTTP | **cannot be ordered**: Let's Encrypt still finds the old server | until DNS changed **and** the certificate is there. The form offers DNS-01 first |
| Stored certificate, target is the panel's server | ready at once | until DNS changed |
| Stored certificate, target is enrolled | needs a site certificate there first (D), or the name is left behind by choice | until DNS changed |
| Internal CA (G) | issued as an arriving name | until DNS changed |
| Tunnel (0041) | the target needs a tunnel in the same Cloudflare account | until the record changed |

- **DNS-01 on an enrolled server is a trust decision** (0041). An order as an arriving name happens before the commit, and a server that once got the certificate keeps it, even when the move fails. So **0041's check runs in `moves.move`**: it shows the list of names that the server could then get certificates for, and the same list has to be sent back; another list is a 409. **The hub repeats the check for every request** of an arriving name, and answers only for names of an open row.
- **DNS records:** ServerDock's own record is changed after the commit by 0041's functions, with the address entered for the target; without one the move is refused for such names. A foreign record is never touched: "Change the A record of shop.example.com from 203.0.113.7 to 198.51.100.4", with a Check button.
- `domains.move` for a single name stays refused across servers.

### Which app may run

One function, `mayRun(service)`. The resync, the boot pass, deploys, builds, restarts, jobs, one-off commands and automatic updates ask it through one new function in 0042's `deploy.DataHooks`. **It must hold for every row that names the app**, since an app can be the new one of one move and the old one of the next (web1 → web2 → web3).

| State | Old app | New app |
|---|---|---|
| `preparing` | yes | no, only the move's own build |
| `running`, before `stopped_at` | yes | only its candidate |
| `running`, after `stopped_at` | no | only its candidate |
| `switched` | **no** | **yes** |
| `returning` | only its candidate | no |
| `returned` | **yes** | **no** |
| `failed` | **yes** | it is deleted |
| `done` | yes | yes |

- **`preparing` can last as long as a queued build, so it blocks little:** only deploys, builds, volume changes and deletes of the moving app are refused, and everything on the new app except the move's own build. Restarts, scheduled jobs and all other apps go on. When `running` starts, the plan's refusals are checked again; one of them then ends the move with the old app still up.
- **`running` and `returning`:** every deploy, build, restart, volume action and delete of either app is refused with "is being moved". The job also takes both apps' locks, the lower id first.
- **`switched` is not open.** The new app is an ordinary app: it can be deployed, changed and moved on. Only its delete is refused while the old one is kept and it still has the domains. The old app can be deleted or gone back to, nothing else.
- **Deleting the middle app of a chain** (web1 → web2 → web3) ends the way back to web1. The delete dialog says so.
- **A failed move deletes the new app, its empty project and its `filling` volumes.** On a server that is away this happens at its next sync. A new try is a new move.

### The way back

`moves.go_back`, from `switched`. **It is an ordinary deploy of the old app's last version**, with `must_exist` on every volume, so a missing volume is an error and never a new empty one.

1. The old server's pin is checked. State `returning`; the new app's jobs are held; it is stopped.
2. The old version is deployed: image, start, health. A missing image is pulled again by its digest; a built one that somebody removed by hand is an error with that reason.
3. **Its commit** is the mirror of the switch: domains, `webhooks`, `image_hooks`, jobs and names go back, state `returned`, the new app's `active_deploy_id` → NULL. Both apps are resynced: the new one's container is removed; its volumes stay.

- **If the old version does not become healthy, nothing has changed hands:** state `switched`, the new app starts again.
- **The dialog says first:** "What people changed on web2 since 14:02 stays on web2 and is not in the old app." Who needs that data makes an ordinary move to the old server. There is no second "go back" in the other direction.
- **The new server cannot be reached, was revoked, was enrolled again or reports another instance id:** all handled alike. Allowed with a tick, "The app may still run on web2 until it is back", and nothing is sent to that server. If it comes back as the machine that was confirmed, its next sync removes the container.
- **Refused** when the new app has moved on: "It is on web3 now. Go back there first."
- ServerDock never deletes the old app by itself; the page shows its size and age. **It also says that web1 still holds the variables, the files and the data,** that copies can survive a delete, and that the secrets should be changed if web1 is not trusted. And: "No container uses this data any more. `docker volume prune -a` on web1 would delete it."

### After a restore of an older state

- The old app has its domains and a live version again in the database, but **no container**. The new app is unknown, and its container is removed as an orphan, as 0039 describes. **Its volumes stay.**
- **Its scheduled jobs and deploy hooks would still start on the old volume** (`cron.go:418` asks only for a live version). So they are held:
  - `state restore` writes the meta key `restored_at` into the extracted copy, beside 0039's track F, so a crash cannot lose it. The next start, **before the boot pass and the first resync**, sets `restore_hold` for every app with a live version and removes the key, in one transaction.
  - At the first sync of an app's server the hold ends by itself if the live version's container **runs**. That is the normal case after a restore on the same machine.
  - Otherwise it stays, also when the container is stopped: a move had stopped it, and its server was away since. The resync does not start such a container.
  - Held are scheduled jobs, webhooks, `image_hooks`, automatic updates and that start; `mayRun` answers for all of them. The page says: "ServerDock was restored to 14 December, and this app was not running. It may have been moved since." **`services.confirm_restored`** or a deploy by hand by a signed-in administrator ends the hold, for one app or for all that are listed. While it lasts, only such a session may queue anything that starts the app; every token, member and MCP client is refused when it asks.
- **A move that is open in the restored database** may have been finished after the archive was made. It ends as `failed` in that same transaction, but its new app is **not** deleted, and `filling` volumes become `found` (0042). Otherwise the clean-up could delete the only current data.
- An older release put back by hand has none of this; 0039's text on going back applies. The automatic rollback of an update returns to a moment before the new version was ready, so no move is lost.
- **The server page lists volumes with our label whose app is unknown**, on every server: name, size, when made. Nothing deletes them. The guide says how to get the data out.
- 0042's `found` handling covers volumes of apps that the database still knows.

### Crash points

ServerDock is killed with SIGKILL and started again. **In every row exactly one of the two apps runs afterwards, and no volume of the other has changed.** Each row is one case of `TestIntegrationMoveKillNine`.

| # | Killed | Afterwards |
|---|---|---|
| K1 | during the move's build | the build is interrupted, so `failed`; the old app never stopped; the new app is deleted |
| K2 | during the pull or 0045's `image_in`; or after the build, with the move queued | the same, and no half image in Docker; a queued move simply runs |
| K3 | jobs held, before `stopped_at` | the same; the jobs run again |
| K4 | after `stopped_at`, before the stop | `failed`; the old app still runs |
| K5 | after the stop, before the copy | `failed`; the resync starts the old app, then the jobs |
| K6 | in the middle of the copy | the same; the `filling` volume is removed |
| K7 | the new container runs, before the commit | the candidate is removed, the old app starts, **the names are as before** |
| K8 | in the commit, its outcome unknown | the row decides: the row of K7 or of K9 |
| K9 | just after the commit, before the routes | `switched`, names swapped; routes at the resync; the old container is removed, its volume is there |
| K10 | after the routes, before DNS | `switched`; the record's row is written before the call (0041); the page shows what is open |
| K11 | way back, before its commit | `switched`; the new app starts; "Going back did not happen: it was interrupted" |
| K12 | way back, after its commit | `returned`, names swapped back; the new app's container is removed |

**The same for connections and agents** (`TestIntegrationMoveServerGone`): the old server goes away after the stop and during the copy; the new one during the copy, the health check, and just after the commit; either is enrolled again in between.

- **The old server goes away while its app is stopped:** the app stays down until that server is back. The page says exactly that.
- **The new server goes away between health and commit:** the old app starts. The candidate that may still run there has no route and is removed at the next sync.

## 46-C. Docker resources of enrolled servers

### What the server's root decides

`serverdock agent --docker-page=own|view|clean`, default **own**. It is in the unit file; no op sets it and no upgrade touches it.

| Value | The panel sees | The panel can remove |
|---|---|---|
| `own` | ServerDock's own containers, volumes, networks and images there; disk use as totals only | ServerDock's own unused images |
| `view` | everything, with the fields of the panel server's page: never variables, commands, host paths or most labels | the same |
| `clean` | everything | also foreign unused objects |

- **Add server has a tick for `view`:** "Show everything Docker holds there". It only changes the printed command.
- **`clean` is not offered in the panel.** The guide explains it, and root sets it on that server. The typed count and the fresh code are checked by the panel alone, so the text says: **"A compromised ServerDock panel can then delete every stopped container and every unused volume on this server, without anybody confirming it."**
- A compromised panel could print a command with the flag; a person with root has to run it.

### Ops

- Six ops become EnrolledOK with `server_ops/1`: `docker_inventory`, `docker_volume_sizes`, `docker_prune_preview`, `docker_remove_foreign`, `disk_usage`, `image_remove`. `image_list` is not served (nothing asks an enrolled server for it), and `docker_prune_preview` is refused in `own`, where the panel offers no removal. The answer of `docker_inventory` gains `mode`, only when the request has `want_mode`.
- **The agent applies the mode in one place**, before it reads anything. In `own` it filters by its instance label, and images by its own list; `disk_usage` leaves out its list of images, which has every image's id. `docker_remove_foreign` is refused unless `clean`, and always refuses an image of the own list, because `managed_images` has no rows for enrolled servers.
- **`server_ops/1` is announced only once all six ops work** (end of C1), not with the stubs.
- **`image_remove` there** accepts only images this agent brought. An image that was there before a pull is not ServerDock's. The ids of images it pulled itself are in a second file, `own-images.json`. **Built images count as its own by their name:** since 0045 `pulled.go` also holds the names that `image_in` loaded, `serverdock.invalid/s<n>:b<n>`. The own list is both together, so nothing in `imagein.go` changes. 0045's `built_images_remove` stays as it is; this clean-up uses `image_remove`.

### The page and the clean-up

- `/docker?server=web1`: the same four tabs with a server select. `loadFacts` reads only that server's apps.
- **One cached answer for enrolled servers in total**, for 45 seconds. Choosing another server drops the last one. No polling.
- An offline server shows no old list: "web1 is not connected. Its Docker objects are not known now."
- **The daily clean-up covers connected enrolled servers** after the panel's own, at most 60 s each, inside the existing 10 minutes. Rules as today. `keepSet` takes a server instead of the constant `localServicesSQL`, and a removal is marked with that server's name. The entry of `cleanup.run` in the list of unattended actions learns "on each connected server".
- **Volumes whose app is unknown** (see A) are listed on the server page and here.

## 46-D. Certificates of the admin's own CA

**The key is made where it is used.** Agents do this for their own identity already. Two ops, EnrolledOK and local, capability `site_certs/1`, listed only with `proxy/1`; not in the slim agent:

- `site_cert_request {host}` makes a P-256 key, keeps it as `DATA/site-certs/<hash of the name>.next` (0600), and answers with a signing request for exactly that name.
- `site_cert_install {host, chain}` checks that the chain belongs to the waiting key, covers the name, is no CA certificate and passes `domains.CheckStructure`. It writes chain and key as one file and puts them into the certificate map. An empty chain removes the name.

**No op returns or accepts a key**, and `tls_cert_put` stays local only.

- **On the page of the domain, "Use my own certificate":** the signing request, with **the name ServerDock read out of it beside it**, so that nobody signs another name with the company's CA. Paste the certificate. Until then the present one stays. A new request warns when it replaces a waiting key. Expiry alerts as for stored ones. A wildcard needs exactly that wildcard.
- **After a reboot without the panel** the agent reads these files before it restores its routes. At most 256 names.
- `checkRemoteApply` accepts `Uploaded` only for a name with a site certificate on this agent. Such a state needs version 3 of `proxy-state.json`; the line goes into 0041's `needsNewNames()`.
- `DATA/site-certs` joins `datadir.SecretPaths()`. Archives and support bundles leave it out; after a restore the panel's server asks for new certificates.
- **The server keeps a working key** until the certificate ends, also after the name is moved, removed, or the server revoked. The dialogs say so.
- **Not possible, and said:** a certificate that was bought together with its key, or one for several servers.

## 46-G. The internal CA (last; may be dropped alone)

For names no public CA can certify, such as `wiki.corp.internal`.

- **`internal_ca.create {name, zones}`:** one to ten domains. A root signs one issuer, and **the root's key is thrown away**. The issuer's key is kept, sealed.
- **What the issuer can sign is limited in the certificates themselves, as critical limits:**
  - names only inside the zones; **all IP addresses, e-mail addresses and URI names excluded**;
  - purpose `serverAuth` only; path length 0, so it cannot make another CA.
- **Refused as a zone:** a public suffix (`com`, `co.uk`), the panel's domain and everything above it. The reverse is refused too: `panel.set_domain` for a name inside a zone.
- **Lifetimes:** root and issuer 5 years, a certificate 90 days, renewed at 30 days left by the existing daily run. A server that is away is tried each day, with an alert at 14 days. Another alert comes 90 days before the CA ends.
- **After a new enrollment of a server** its rows of the internal CA stay, but nothing is signed by itself for a certificate installed before that enrollment: an administrator confirms once per server (`internal_ca.confirm_server`). A stolen enrollment token must yield no certificate without a person.
- **`domains.use_internal_ca`** uses D's two ops. Private endings (`.internal`, `.home.arpa`, `.lan`, `.local`) are accepted only inside a zone and never enter `automate`. `domains.check` answers "private name: not checked from here".

**What the page says, in these words:**

- "Browsers accept these names only on devices where you installed the root. ServerDock cannot install it or see whether it is there." The state is never "Trusted".
- "Installing the root means trusting this panel as it was when the CA was made. Nobody can check afterwards that the root's key was really thrown away."
- "These certificates cannot be revoked. If this server was taken over, **remove the root from every device**. It is valid until 23 December 2031."

**Removing the old root from every device is a step** of `replace`, `remove` and the state `lost`, with the old fingerprint and a tick, "Removed everywhere". Replacing makes the new CA beside the old one: install the new root, switch the names with one button, remove the old root.

## 46-E. What is left of certificate renewal

**Started on 2026-12-23, in a worktree of its own.** This track waits for nothing. It needs only code that is on the branch today. 0033 names integration tests that no file contains; its unit and package tests exist (`hub/renewagent_test.go`, `servers/renewal_test.go`, `deploy/serverrenew_test.go`, `secretbox/rekey_test.go`). `docs/security-evidence.md` says that the security review "is still to be done".

### What exists, and the two helpers to add

- **The rig** is `cmd/serverdock/remote_rig_integration_test.go`: real hub, real agents, real Docker. `newRemoteRig(t, rigOpts{armed: true})`, `addAgent(name, false)`, `killAgent`, `startAgent`, `stopHub`, `startHub`, `waitSynced`, `scan` (reads the hub's database), `arm`/`waitPaused`/`release`, `r.admin.must(action, input)` and `r.admin.action` (status and answer).
- **An agent's identity** is `<a.data>/identity/`: `agent.key`, `agent.crt` and, during a renewal, `agent.key.next`, `agent.crt.next`.
- **Another address without a second machine:** the hub compares IP addresses only (`limits.ClientIP`). On Linux a connection can start from `127.0.0.2`. So a small TCP relay in the test listens on `127.0.0.1:0` and dials the hub with `net.Dialer{LocalAddr: 127.0.0.2}`; the agent gets the relay as `--server`. TLS passes through unchanged, and the hub's certificate already names 127.0.0.1. `freeze()` stops copying without closing either side, which looks like a dead connection.

**Test hooks**, new files `internal/deploy/renewhook_on.go` (`//go:build testhooks`) and `renewhook_off.go`, like `hooks_on.go`:

| Function | With `testhooks` | Shipped program |
|---|---|---|
| `renewStable() time.Duration` | `SERVERDOCK_TESTHOOK_RENEW_STABLE` (1 s to 10 min), else `RenewStable` | `RenewStable` |
| `renewPause(point string)` | calls `armedPause` when `SERVERDOCK_TESTHOOK_ARMED=1` | empty |

`serverrenew.go` changes in two places: the check of `RenewStable` (`:178-179`) calls `renewStable()`; `exchange` calls `renewPause("renew:installed")` after `IdentityInstall` succeeded and before `FinishRenew` (`:272`), so before the session is closed. **Do not call `pausePoint`**: `TestM10bMatrixCoversEveryPausePoint` wants a row for each of those.

**In the rig:** `rigOpts.renewStable` (into `hubEnv`, also without `armed`); `rigAgent.url`, used by `agentArgs` when set; and `withHubDB(func(*sql.DB))`, which stops the hub, opens the store, runs the function, closes it and starts the hub.

### Steps

| Step | Work | It passes when |
|---|---|---|
| **E1** | The two hooks, the rig's three additions, the relay. `TestIntegrationAgentRenews` in the new `cmd/serverdock/renew_integration_test.go`, with `renewStable` 15 s | see below |
| **E2** | `TestIntegrationRenewKillNine` | see below |
| **E3** | `TestIntegrationRenewHubRestored` | see below |
| **E4** | `TestIntegrationTwoAgentsOneIdentity` | see below |
| **E5** | `TestIntegrationRekeyResumeRealProgram`, with `cmd/serverdock/rekeyhook_on.go` (`testhooks`), which sets the existing `rekeyHook` from `SERVERDOCK_TESTHOOK_REKEY_PAUSE`. **`rekeyhook_on.go` writes `paused-<point>` into `SERVERDOCK_TESTHOOK_DIR`, then blocks until it is killed** | see below |
| **E6** | CI: one step, `-run` with the five names, `-timeout 20m`. **Only in `integration`, after "the M10b tests passed" and before the Docker restart step, with the same `SD_*` variables. The job stays at 50 minutes. If a run passes 40, the step becomes its own job.** `integration-rc` does not get it; the comment there that asks for equal steps (`ci.yml:767`) names this exception. A script `.github/scripts/pass-check.sh LOG NAME…` that wants a PASS line for each name and no SKIP | a test that is skipped turns the job red. No variable `SERVERDOCK_TESTHOOK_*` in `ci.yml`; `TestM10bSuiteIsListedInCI` checks that, and pins the job's 50 minutes (`m10b_matrix_test.go:254`); E owns that file |
| **E7** | The checklist file and two links (below) | the link check |
| **E8** | Security, systems and footprint review of the M10d code, after 0033's "Reviews required"; findings fixed; the sentence in `security-evidence.md` changed | names and dates are in that file |
| **E9** | By hand, by the maintainer: the four steps of 0033's "Manual" list; three servers, one behind NAT (the exit line of Phase 2) | names and dates |

**E1, `TestIntegrationAgentRenews`:**

1. Enroll `web-1`, wait until it is synced, keep a copy of its data folder, note `cert_serial`.
2. `servers.renew` at once: 409, "wait until it has been connected". After 15 s: `installed: true`.
3. The row has another `cert_serial` and a `renewed_at`; `servers.get` says connected; `agent.crt` on disk has the row's serial; no `.next` file is left; the log says "the renewed certificate is in use".
4. Start a second agent on the copy, through the relay: refused with "refused this server's certificate". **No alert yet.** With `withHubDB` set `replaced_at` back by 20 minutes and start the copy again: one alert `server_old_cert_in_use`, `renewal.state` is `paused`, `servers.renew` answers 409 and names the reason. (After a refusal an agent waits 10 minutes, so each try is a new process.)
5. The daily run, with a second server: set its `cert_not_after` to 100 days from now with `withHubDB`, wait until it is stable, `housekeeping.run_now`, and the serial changes. Other parts of that run may fail without internet; they are not looked at.

**E2, `TestIntegrationRenewKillNine`:**

- **After the new certificate is on disk, before it is used:** arm `renew:installed`; call `servers.renew` in a goroutine; wait for the pause; both `.next` files exist; `killAgent`; release; `startAgent`. It connects, the row is promoted, `.next` is gone.
- **Between the two renames:** renew normally; `killAgent`; make the state by hand: `agent.crt` → `agent.crt.next`, and the old `agent.crt` back in its place. `startAgent`: it connects and the files are in order.

**E3, `TestIntegrationRenewHubRestored`:** `stopHub`, copy `serverdock.db`, start.

- **The agent had not switched yet:** pause at `renew:installed`, kill the agent, release, `stopHub`, put the copy back (and delete `-wal` and `-shm`), start both. The agent connects with its **old** certificate; the log says "the hub did not know the renewed certificate"; `.next` is gone. (0033's `TestNextDeletedOnlyAfterCurrentAccepted` was not found by that name; this covers it.)
- **The agent had switched:** renew fully, then put the copy back. The agent is refused, its log names `agent enroll --force`, and its files are unchanged. A new token with that command brings it back.

**E4, `TestIntegrationTwoAgentsOneIdentity`:**

- **A copy of the key:** `web-1` runs directly; a second agent runs on a copy of its data folder, through the relay. One alert `server_session_takeover`; `renewal.state` is `paused`; `servers.renew` answers 409. Stop the copy: `web-1` is connected again.
- **One agent that changes its address,** in a rig of its own: it connects through the relay; `freeze()`; kill it; start it directly. It is connected within 30 s, `address_changed_at` is set, and there is **no** alert and no pause.

**E5, `TestIntegrationRekeyResumeRealProgram`** (server and command as real processes; no enrolled server):

1. Start the server as `killnine_integration_test.go` does, store a secret variable, stop it. Run `admin rekey-master --yes`. Copy `DATA/backups/pre-rekey-*.db` over `serverdock.db` and delete `-wal` and `-shm`.
2. The server ends with code 78 and names `--resume`.
3. Run `--resume` with the pause `before-commit`, wait for the file `paused-before-commit`, and kill it: the server still ends with 78. Run it again: it succeeds.
4. The same with the pause `committed`: the next `--resume` says there is nothing to do, or finishes, and ends with 0.
5. Each time the server starts and a deploy can read the secret variable. No output holds key bytes.

**Until E8 and E9 have names and dates, the roadmap line stays open.**

### Screen-reader checklist for the server pages

E7 publishes it as `docs/accessibility/servers-checklist.md`, in the format of `m10b-servers-checklist.md`, which nobody has run and which then holds only a link. **Part 1 is about pages that exist today** and can be tested now. 46-F adds Part 2 with its screens. Plan 0047 plans one checklist for all Phase 2 pages; that one should link here for the server pages.

The file starts with: "**Result: PENDING (maintainer). A row is done only with a tester's name and a date.** Write down what was really said when it differs."

**Before you start:** a panel with `web-1` connected, `web-2` stopped and enrolled before, and one app on each. Keyboard only; on phones the reader's gestures. **A** NVDA with Firefox (Windows), **B** VoiceOver with Safari (macOS), **C** VoiceOver with Safari (iPhone), **D** TalkBack with Chrome (Android).

**Part 1**

| # | Do this | You should hear |
|---|---|---|
| 1 | Open Servers | The heading "Servers", then the table (desktop) or the cards (phone). This server first. For each: its name, "Status" with a word, the counts |
| 2 | Move to `web-2` | "Offline" as a word. Nothing is told by colour or an icon alone |
| 3 | Add a server, type `bad name!`, choose "Make token…" | The field "Name", that it is invalid, and why. Focus is on the field |
| 4 | Add a server with a good name | The dialog "Enroll …", the group "How to install the agent" with its two choices, then the command. "Copy command" says that it copied |
| 5 | Tick "It serves domains (an edge server)" | The tick's state, and "The command now includes --proxy." once |
| 6 | "I have copied it" | Focus is on the button that opened the dialog |
| 7 | Open `web-1`, "Check now" | "Checking web-1…", then one result sentence. Focus stays on the button |
| 8 | "Check now" on `web-2` | One error: it was not checked, and why |
| 9 | Read the card "Status" of `web-1` | Pairs of name and value. "Certificate" with its end date, then the last renewal, then a note if there is one |
| 10 | "Renew certificate" within ten minutes of a reconnect | After the code dialog, one error that names the reason. Focus is on it |
| 11 | "Renew certificate" later | "Renewing the certificate of web-1…", then "A new certificate was installed on web-1 …" once |
| 12 | "Upgrade agent", when it is offered | The dialog's name and its three sentences; then "Upgrade accepted …". The reconnect is not announced again and again |
| 13 | "Re-enroll" | The dialog's name with the server; the box "Re-enroll" with the sentence that names the registries it clears |
| 14 | "Revoke", then cancel | How many projects and apps go on running unmanaged, before the button. Then "Cancelled. web-1 was not revoked." |
| 15 | New app: a new project, then the select "Server" | Its label, each server's state, and its hint. After choosing `web-1`: which settings are hidden and why |
| 16 | New app: type an existing project's name | "Server" as read-only, with the server's name |
| 17 | Open the app on `web-2` | The banner with the reason. Deploy and Restart as unavailable, with the reason |
| 18 | Settings › Registries › Servers of one host | The group's name; "This server" as ticked and unavailable |
| 19 | Overview, with `web-2` offline | One entry for the server, with a link "Open web-2" |
| 20 | Zoom to 400%, or 320 px wide | Nothing above needs scrolling in two directions, except a table's own area |

**Part 2** (with 46-F)

| # | Do this | You should hear |
|---|---|---|
| 21 | Add server: tick "Show everything Docker holds there" | The tick, its state, and the sentence that explains it |
| 22 | Docker page: change the server | The select's name; "Docker on web-1, 12 containers" once. Focus stays on the select |
| 23 | Docker page of a server on `own` | That only ServerDock's objects are shown, and how to see more |
| 24 | Docker page of `web-2` | "Not connected. Its Docker objects are not known now", not an empty table |
| 25 | Preview and remove unused images there | The count in the button, the field to type, the summary once |
| 26 | Move an app: read the plan | The headings "Goes along", "Stays behind", "Blocks the move", each with its list |
| 27 | Continue without a needed tick | The tick's text and "required". Focus goes to it |
| 28 | While it moves | The step when it changes, not every byte. The figures can be read on request |
| 29 | When it is done | One sentence with the time it was down; per domain what is still open |
| 30 | "Go back" | What stays on the other server, before the button |
| 31 | Use my own certificate | The signing request's field with its name, the domain read from it, Copy; the paste field's error belongs to the field |
| 32 | Internal CA, if built | That every device needs the root; the fingerprint in groups; the step "Remove the old root" |

**Results:** one row per combination and part: tester, date, result, notes. All start as PENDING.

## Agents and messages

| Op | For | Scope | Capability |
|---|---|---|---|
| the seven Docker ops | Docker page, clean-up | local → EnrolledOK, limited by `--docker-page` | `server_ops/1` |
| `site_cert_request`, `site_cert_install` | D, G | EnrolledOK and local | `site_certs/1` |
| `image_in` | the build of a move, sent by 45-C | 0045 | `image/1` |
| `volume_out`, `volume_in` | moves | 0042 B7 | `volume_stream/1` |

- **An older agent** is asked for none of this. The answer is `server_agent_old`, with the server and what is missing, and a link to Upgrade agent.
- **An agent rolled back while a move is `switched`:** going back needs `deploy/1`, and `volume_stream/1` when there is a volume, because only such an agent knows `must_exist`. Without it: "Upgrade the agent on web1 first."
- `TestEnrolledAllowlistPinned` changes twice, each with its reason.

## Failure modes

| Event | Result |
|---|---|
| The build for the new server fails or is cancelled | `failed`; the old app was never stopped, the new one is deleted; the reason and the last log lines stay on the row |
| The new app does not get healthy | `failed`; the old app starts, the new one is deleted; the reason and the last log lines stay on the row |
| The copy stops moving, or reaches `max_hold_min` | the same; the limit is named |
| The disk there fills up | the agent stops at its reserve; the new volume is removed |
| A scheduled job will not end | the move fails before the app was stopped, and names the job |
| Cloudflare does not answer | `switched`; the record is marked open; Fix it (0041) |
| The certificate is not issued after the switch | the app runs; the domain shows its error; Go back beside it |
| The server that keeps the old app is revoked | Go back is refused; "Forget" ends the row |
| It is enrolled again | Go back is refused with the reason, also for the same machine. The old data stays there |
| The new server is taken over, revoked or enrolled again | Go back works with the tick; nothing is sent there |
| A volume was removed by hand on the old server | Go back fails with its name and changes nothing |
| ServerDock is rolled back to an older release | the update's rollback restores the older database; see "After a restore of an older state" |

## Footprint budget

- **Idle memory and CPU: no change** on every server. No timer, poller, goroutine, container or standing stream. A site certificate costs what an uploaded one costs on the panel's server, a few KB.
- **While working (estimates):** a move about 2 MB on the panel's server and on each agent (64 KiB frames, 256 KiB on the way). A build costs what 0045 says. One classified Docker answer for 45 s.
- **`docker_volume_sizes` and `disk_usage` read up to 16 MiB**, while the slim agent has a soft limit of 20 MiB. C1 measures them with 500 containers and lowers the caps there if the peak passes 25 MB.
- **An edge agent has 1.2 MB left** below its line of 50 MB (48.8 MB, 2026-12-11), and 0045 uses some of it. Measured before S1 and after M1, for the full and the slim agent. **If a line is passed, the plan stops there and it is reported.**

| | Estimate, gzip | Reason |
|---|---|---|
| Release binary | +110 KB | moves 50, site certificates 15, internal CA 20, Docker per server 15, actions 10 |
| Slim agent | +21 KB (measured; the estimate was 6) | the mode gate on each op, the own list and its upkeep, filtering before the list cap, the checks on the agent's answers. No new dependency |
| Panel JS | +14 KB, lazy | moves 7, certificates and CA 5, Docker select 2. First load 0 |

The coordinator reports that the maintainer approved higher size ceilings for Phase 2. With 0039 to 0045 the panel's JS comes close to 500 KB (0047 counts about 463 without 0045 and 0046). M1 replaces the estimates.

## Security notes

- **`docs/security.md`, A3.** With an unchanged server, a compromised panel gains: listing and removing ServerDock's own images there. No op reads an image out. Through 0042 B7 it can read and write ServerDock's volumes there. With `view` it sees every Docker object; with `clean` it can delete the unused ones.
- **`docs/security.md:127`** gets the new rule with its conditions; ADR 0030 is amended, ADR 0025 for the modes.
- **A hostile enrolled server** can falsify its own app's data. A move carries no image from it to another server: a Git app is built again from the commit in the panel's records. It can report the digest of another version from the same repository, for example an old one with a known hole. That is accepted only when the app was pinned to it, the registry confirms it to the panel, or a person ticks that it is unconfirmed. It gets an app's variables only when a person puts the app there: "web2 will hold this app's 14 variables, 5 of them secret, and its files."
- **New secret at rest:** the CA issuer's key. New keys on the servers' disks: `DATA/site-certs`.
- **New inputs:** signing requests from agents (size, one name, signature and key type are checked; the panel decides every field), pasted chains.
- **Audit:** start, switch, end and way back with both apps, servers, bytes and seconds, and the names of domains. Never a value.

## Tracks, owners and order

Every file has one owner. **46-S writes all lines in shared files once, with stubs that answer as today.**

| Track | Owns | Waits for | Lines without tests (estimate) |
|---|---|---|---|
| **46-E** renewal, checklist (**started**) | `cmd/serverdock/{renew,rekeyresume}_integration_test.go`, `remote_rig_integration_test.go`, `m10b_matrix_test.go`, `rekeyhook_on.go`; `deploy/renewhook_{on,off}.go`, two lines in `deploy/serverrenew.go`; one step and one comment in `ci.yml`, `.github/scripts/pass-check.sh`; `docs/accessibility/{servers,m10b-servers}-checklist.md`; the M10d part of `docs/security-evidence.md` | **nothing** | 60, and 700 of tests |
| **46-S** shared | `0031_*.sql`; `secretbox/registry.go`; `auth/adminreset.go`; `agent/{protocol,serverinfo}.go`; `agentops/{types,handlers,client,serverinfo,proxyapply,domainspec,remote}.go`; `agentcmd/agentcmd.go`; `deploy/{clone,datahooks,resync,delete,domainroutes,serversync,dns01,services,runtimeaction,prune,env,files,deployreads,cron}.go`; `servers/{servers,renewal}.go`; `datadir/datadir.go`; `statebackup/restore.go`; `cmd/serverdock/{server,deploywiring}.go`; the lines for `from_deploy_id` in `deploy/{keepset,versions}.go`, before C starts | 0039 to 0044 merged; 0042 B7 with its security review; **45-S, 45-B and 45-C merged** | 850 |
| **46-A** moves | `deploy/{moves,moveplan,moverun,moveback,movedomains,movenames}.go`, all new | S; C1 for the size of volumes on enrolled servers; D1 for one row of the domain table | 1,400 |
| **46-C** Docker | `internal/dockerview/`; `agentops/{dockerinv,dockerremove,dockerprune,housekeeping}.go`, `agentops/ownimages.go` (new); `deploy/{housekeeping,keepset,diskuse,versions}.go` | S | 700 |
| **46-D** own certificates | `agentops/sitecerts.go`, `deploy/sitecerts.go`, `domainstore/sitecerts.go` (new); `deploy/certactions.go`; `agent/proxy/uploads.go` | S | 600 |
| **46-F** screens | `web/src/routes/(shell)/{docker,servers}/`, `services/[project]/[name]/move/` (new), the certificate pages, `web/e2e/` | each track's types; **45-F**, which owns the Servers pages and `web/e2e/` before it; E7 for Part 2 | 1,500 |
| **46-G** internal CA | `internal/internalca/`, `deploy/internalca.go` (new) | D | 500 |

- **A, C and D run side by side after S. G is last.**
- 0045 keeps `agentops/{imagein,pulled}.go`, `build/{imagetar,run,builder}.go`, `deploy/buildplace.go` (`BuildRecorded`) and `deploy/previewhooks.go` (`forkServer`). This plan only calls and reads them.
- `openapi.json`, `api-types.ts` and the size file are generated once, at the merge. 0047 comes after this plan.

## Screens

- **App › Settings › Move or copy:** server, project name with the tick "Keep the name", mode; then the plan with "Goes along", "Stays behind", "Blocks the move"; then the confirmation with the outage line. A page of its own while it runs, which can be left and opened again.
- **App page:** a card on the old app ("Moved to web2 on 23 December. Stopped, 3.2 GB kept here") with Go back and Delete, and one on the new app.
- **Docker:** the server select, the `own` note, the offline state. **Server page:** the mode, open moves, volumes whose app is unknown.
- **Domain › Certificate:** the signing request and the paste field. **Settings › Certificates:** the internal CA.

## Steps

Each is one session, ends with its tests green and can be merged alone. E1 to E9 are in 46-E.

| Step | Work | Test |
|---|---|---|
| **S1** | The migration; every name taken from 0039 to 0045 compared with the code | on an empty and on a filled 0030 database; each CHECK with a bad row; each unique index; the trigger by delete of either app and by cascade; `foreign_key_check`; reset and re-key with a CA |
| **S2** | Ops, two capabilities, stubs, hooks, policy rows, the pinned serial in the renewal, `runtimeNameOK` | goldens unchanged; an agent with stubs announces nothing new; a renewal updates a `switched` row, a new enrollment does not; `services.runtime` after a swap |
| **S3** | `from_deploy_id` as live in `keepSet`, `versions`, `prune`, `env`, `files`; the state `moved`; `restore_hold` with its key and `services.confirm_restored` | with a `switched` row, many failed deploys, many variable versions and the clean-up leave the version whole; a restored archive holds jobs, hooks and updates until the container is seen running or a person confirms; a crash between restore and start; an open move in the archive loses no volume |
| **A1** | `moves.plan` and all refusals | one test per refusal, environments, open previews, `forkServer` and `found` volumes included; no value in the output |
| **A2** | The new app from the clone code; `mayRun` everywhere | the table, each state against each caller; three servers in a chain; a restart and a sibling's deploy work in `preparing` |
| **A3** | The image: a digest confirmed or ticked; `BuildRecorded` and what follows it | a false digest from an enrolled source needs the tick; an uploaded app is refused; the commit is gone; the build fails, is cancelled, is interrupted: the new app is deleted and the old one never stopped; another processor |
| **A4** | Hold, transfer, commit, without domains | two daemons: owners, links, empty folders identical; a job that is running; an unreadable folder; limits; cancel; K1 to K9. **Without a reconnect:** the old container is gone after the commit, and the old app runs again after a failed copy |
| **A5** | The names | swap with one app and with two; two apps moved, one goes back, then the other: the names are right each time; a queued webhook job; an environment follows; a change request made before is refused; crash before and after the commit |
| **A6** | Domains, arriving and leaving names, DNS | the domain table with Pebble and 0041's fake Cloudflare; the trust list changed in between; a request for a name of no open row; K10 |
| **A7** | The way back; volumes without an app | K11, K12; new server away, then back; new server with another instance id, revoked, enrolled again: Go back works and sends it nothing; old server enrolled again as the same machine and as another; `image_hooks` is back; both containers right without a reconnect; a missing volume; an older state restored: nothing starts on old data and the volume is listed |
| **A8** | Copy | the running app is not touched; jobs off; no domain |
| **C1** | The ops with the three modes; memory measured | per mode what is visible and removable; a hostile hub asks for everything on `own` |
| **C2** | `dockerview` per server | one server's facts never colour another; changing servers drops the cache; no timer is left |
| **C3** | Preview, prune and daily clean-up per server | the ADR 0025 rules on `clean`; the same image on two servers; the image of a `switched` move stays |
| **D1** | The two ops, files, restart | a chain for another key, another name, a CA certificate; a reboot without the panel; no answer, log or error holds a key |
| **D2** | Own certificate for a domain there | the old one serves until the new one is in; expiry alert; a waiting key is not replaced without the warning |
| **F1–F3** | Docker and servers; certificates; moves (plan, running, done, back). Part 2 of the checklist | Playwright with axe on all layouts, each with a failure |
| **G1** | Internal CA: create, sign, renew | Go's verifier **and OpenSSL** refuse: a name outside the zones, an IP address, an e-mail address, a URI, a code-signing certificate, another CA below it. The e-mail and URI cases use a certificate with their own purpose: OpenSSL 3.0.13 accepts such a name in a `serverAuth` certificate when the exclusion is an empty string (security review), which the purpose limit makes harmless. The root's key is in no file, row or log |
| **G2** | Replace, remove, lost; its screen | the step "Remove the old root" cannot be skipped |
| **M1** | Merge, generated files, sizes, idle memory of all nodes | figures replace the estimates here |
| **M2** | Reviews and fixes; guides (moving an app, Docker on servers, own certificates, internal CA), `security.md`, `architecture.md` ("Not in M10b"), `features.md`, `roadmap.md`, changelog; amendments of ADR 0025 and 0030; one new ADR: a move is a copy with a switch, what the hub may forward, keys are made where they are used | link check |

## Test plan

- **Unit:** the steps; policy rows of every action for admin, member, token and MCP; `server_info` with every capability of 0039 to 0046; a marker value in variables and files, then searched in all plans, rows, jobs, logs and messages.
- **Integration, two real Docker daemons.** Today's rig uses **one** daemon for hub and agents. Moves need two, because volume names, images and free space must differ: `docker:dind` in CI, whose socket the agent uses. **Whether the runner allows that was not checked**; the fallback is a second `dockerd` with its own data folder. Cases: panel → enrolled, enrolled → panel, enrolled → enrolled; 5 GB with memory watched on all three; K1 to K12; servers going away or enrolled again; an agent of the last release refused before anything changed; the containerd image store on one side. As built, `TestIntegrationMoveKillNine` and `TestIntegrationMoveServerGone` use one daemon, as the other remote-agent suites do: installs are told apart by their label, an agent's Docker goes away through a relay on its socket, and an image is never pulled to a daemon that lacks it.
- **Browser:** all layouts with axe; a move left and opened again; the code dialog in the middle; a move that fails.
- **By hand, on 1 GB servers:** the panel, a public server and one behind NAT. Move a real app with 2 GB and a domain there and back; pull the network cable during the copy; compare the shown outage with a stopwatch; idle memory before and after; the checklist.

## Reviews required

| Review | What |
|---|---|
| `security` | **Before building:** the new forwarding rule, the Docker modes, the site certificate ops, the CA. Then every diff, and E8 |
| `systems` | `mayRun`, the commit with the names, the crash table, the way back, older states, the migration |
| `accessibility` | All screens and the checklist |
| `footprint` | C1's memory, both agents, M1 |
| `reviewer` | Every diff |

## Risks

| Risk | What the plan does |
|---|---|
| Both apps run at once and work on the same queue or mail | rows decide, the old container is removed, crash tests count running containers |
| The outage surprises someone | "not known" where it is not known; a copy first; a hard limit |
| Something still uses a project's name after a swap | S1 searches every use of `projects.name`; the swap is refused while jobs wait; the tick can be cleared |
| The new build differs from the version that ran | said before the move, with the commit; health check before the switch; Go back uses the old image |
| Certificates over HTTP leave a gap | said before the move; DNS-01 offered first |
| Six plans below this one are not merged | S1 before anything else; E waits for none of them |
| An edge agent passes its memory line | measured first and after; it stops the plan, not the budget |

## Questions for the maintainer

| # | Question | Default |
|---|---|---|
| 1 | Certificates on enrolled servers only with a key made there? | Yes. The price: a certificate that already has a key cannot be used there |
| 2 | Docker page of an enrolled server: only ServerDock's own objects until its root sets a flag, and deleting foreign ones only by hand on that server? | Yes |
| 3 | After a move, is "arrived as it was read" enough, without reading the copy back? | Yes. Reading back about doubles the outage, and the old volume stays |
| 4 | Keep the old app's data until a person deletes it? | Yes, with size, age and the note that secrets stay there |
| 5 | The new project takes the old name when its last app has moved? | Yes, ticked, and it can be switched off |
| 6 | Leave databases, ports and bind mounts on enrolled servers open? | Yes, with databases as the next plan |
| 7 | Build the internal CA in this phase? | Yes, last. If it does not fit, it is dropped alone and the roadmap line stays open |

## Not confirmed

| Fact | Settled in |
|---|---|
| The SQL of revision 3: `built_images` and one CHECK are out, `services.restore_hold` is in, since the last run | S1 |
| Names and columns of 0042 to 0045 as merged; that `volume_out` leaves a stopped app stopped in the mode "keep running" | S1, A4 |
| That nothing breaks when an app that had a live version has `active_deploy_id` NULL. The systems review read today's readers of that column; those of 0040 to 0045 are not built | A2 |
| That clients other than Go enforce the CA's limits. From memory | G1, for OpenSSL; phones by hand |
| That Cloudflare Origin certificates can be made from a signing request. From memory | D2 |
| That a leaving name keeps its certificate for 48 hours while DNS points elsewhere, and that a failed renewal then does no harm | A6 |
| That the relay from 127.0.0.2 works on the CI runner. Usual on Linux, not tried | E1 |
| A second Docker daemon in the CI runner | A4 |
| All sizes, line counts and memory figures not marked as measured | M1 |
