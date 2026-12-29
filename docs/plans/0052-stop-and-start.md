# Plan 0052 — Stop and Start a service (Phase 3A: A9)

Status: approved with changes (security), all required changes in. Parent: [plan 0048](0048-phase-3.md) part A9, split from
[plan 0051](0051-project-page-and-shared-variables.md). Ships in v0.3.0.

## Goal

A person stops a service (the approved card menu and danger zone) and it stays stopped, whatever
restarts, until a person starts or deploys it. The panel never says stopped while a container runs.

## Out of scope

Stop of a whole project or stack in one action, sleeping when idle, schedules for stop and start,
stop on a preview, freeing public ports or memory limits. Restore hold, adoption hold, "moved" and
maintenance mean other things and are not reused.

## Design

### D1. State

- `services.stopped_at` (the wanted state) and `services.stop_job_id`, plus
  `refused_push_stopped` (today's `refused_push_reason` has a CHECK for `held` and `moved` only).
- **Who stopped it is recorded** (kind, id, whether an administrator). What an administrator or an
  admin token stopped, only an administrator starts, also by deploying: members and write tokens
  get "An administrator stopped this service; ask one to start it." What a member stopped, a member
  may start. A member's Stop never replaces an administrator's.
- `services.stop` writes `stopped_at` **in the action's transaction**, before any container is
  touched, and queues the job `service_stop`. `services.start` clears it in its transaction and
  queues `service_start`.
- Containers are stopped, not removed. All containers of the live version: web copies and workers.

### D2. Jobs on the service lock

- Both jobs take `service:<id>`, so they never run beside a deploy, restart, backup hold, restore or
  delete.
- The stop transaction **cancels every queued deploy, build and restart** and asks a
  running build or deploy to cancel. The waiting next scheduled backup is **not** cancelled: only a
  run queues its successor, so a due run is recorded as skipped and queues the next (corrected
  after the systems review, R2). A deploy past its switch finishes; the stop job runs after it.
- **Stop is refused while a data deploy, restore or volume restore is queued or running.**
- A build holds the same lock and queues its deploy as it ends (`buildrun.go`). That transaction
  checks again: **a build queued before Stop never leads to a deploy that starts the app**; the
  image is kept, "not deployed: the service was stopped".
- **A deploy queued before Stop never starts the service**: while `stopped_at` is set, only a job
  with an id above `stop_job_id` may run.
- **How long Stop waits**: until the job holding the lock ends, then the grace time plus
  `StopExtra`. A cancelled build or deploy should end within a minute (measure it); its hard limit is
  its own job timeout (a build up to 4 h). A running backup is not cancelled (limit 13 h). The page
  shows "Stopping: waiting for the backup to end. The app still runs."
- Stop again, or Start while stopping, replaces the queued job; the last wish wins.

### D3. When `stopped_at` is cleared

- By `services.start`.
- By the commit of a deploy, redeploy or rollback queued after the stop, in the same transaction
  that makes the version live, **before** its routes are applied.
- Not before. **A failed or cancelled deploy from stopped leaves the service stopped**: its new
  containers are removed, the old ones stay down, stop-first does not restart them, and the page
  says "The deploy failed. The service is still stopped." Its health gate runs on the new ones only.

### D4. Every path that starts or recreates a container

**Not inside `mayRun`**, which also gates work that only reads. A check of its own takes an
explicit purpose, `starts now`, `deploys` or `reads the source only`, and is called at each place
below. `builds.start` (`builds.go:713`) and uploads (`uploadbuild.go:211`) are `deploys`; promote's
source (`promote.go:159`) is `reads the source only` and stays allowed.

| Path | When stopped |
|---|---|
| `resync.startStopped`, local and per server | does not start |
| Reconciler start action (`reconcileactions.go`) | refused in the action itself, whatever called it |
| Run-deploy creating and starting candidates | allowed only for a job above `stop_job_id` |
| Stop-first restart of the previous version (`stopfirst.go` `startOldOne`) | does not start |
| Restart job (`restart.go`) | cancelled by Stop, refused at the action ("use Start") |
| Interrupted-job recovery and the late resync | does not start; a half-done stop is finished |
| Volume backup hold (`volumecopy.go` `startHeld`) | holds only running containers, so none; an agent that restarts held ones later is caught by D5 |
| Volume restore and switch, database restore (`backupops.go` stops and starts), upgrade, conversion | refused: "start it first". Stop is refused while one runs |
| Scheduled jobs, one-off commands | skipped and recorded as skipped; refused at the action |
| Volume backup | runs; it never starts a container |
| Move go back | a service stopped on the new server comes back stopped on the old one |
| Adoption steps | Stop refused for held apps, so none |

The implementer greps every `ContainerStart`, `ContainerRestart` and `ContainerCreate` again and
adds a test that fails when a new caller does not pass the check.

### D5. Failures, restarts, offline servers

- **Wanted stopped but running**: the job retries; after its attempts the service shows "Failed to
  stop" with Docker's reason (redacted) and a Retry button. The next resync (start of ServerDock,
  Docker events reconnect, a server's reconnect, "Check now") stops it again. No new timer.
- **Docker restart or reboot**: `unless-stopped` keeps an explicitly stopped container stopped. A
  crash loop is ended by the stop call. Both are integration tests, not assumptions.
- **Crash between the flag and the stop**: the job is resumed or the resync sees the flag and stops.
- **A stop Docker had begun when ServerDock died**: the late resync covers it; it must not start a
  stopped service.
- **Remote server offline**: Stop and Start are refused, as Restart is. A service stopped before it
  went offline shows "Unknown (last known: stopped)".
- **Older agent**: if its version predates this plan, the state shows "Unknown" and Stop is refused
  with "upgrade the agent". An agent downgraded while a service is stopped still accepts the route
  apply (D6).
- **Containers gone** (removed by hand or pruned): Start redeploys the live version on the panel's
  own server; on a remote server it does not (see the last section).
- Start checks health as after a restart. A failure shows "Failed to start"; wanted stays running,
  so the resync tries again.

States: Stopping, Stopped, Failed to stop, Starting, Failed to start, Unknown. "Stopped" is shown
only when the flag is set **and** no container of the service runs.

### D6. Proxy, ports, certificates

- Routes are built from the database, so a resync keeps the answer. Each domain of a stopped service
  answers **503 "This service is stopped"**, sent as the existing maintenance site rule with that
  message: no new page value or field, which an older agent would reject for the whole apply
  (`proxyapply.go`, unknown page). It wins over the app's maintenance text and site login.
- Domains stay configured, so certificates are renewed.
- Public ports stay reserved: a web port answers the same 503; a database or raw TCP port and
  "access from outside" refuse connections. Nobody else can take the port.
- A static site has no container: the proxy answer is the whole stop.

### D7. Together with other features

| Feature | Behaviour |
|---|---|
| Deploy, redeploy, rollback by a person | allowed (D1 rule), the confirm says "this also starts it" |
| The same by API token or CI | refused with a clear message unless it says `start: true` (also builds, uploads and promote's target) |
| Webhook, CI hook, auto deploy, auto update, upload-only token | unattended: not run; a push is recorded as refused, "the service is stopped" |
| Indirect deploys (`templates/claim.go`, `templates/update.go`, `databases/pooler.go`, `databases.go`) | skip stopped services and say so in their result; a skipped sign-up close is not reported closed |
| Plan 0051 "Deploy N services" | skips stopped ones and says so |
| `compose.deploy` | saves settings, leaves stopped ones stopped and lists them |
| Restore hold | Stop is allowed and the hold stays; releasing it does not start a stopped service |
| Moves | a stopped service cannot be moved or copied: start it first |
| Adoption | refused while held |
| Maintenance | kept; shown again after Start |
| `previous_version_down` | Stop allowed and clears the flag |
| `versions_kept` | Stop refused until settled |
| Terminal sessions | end when the container stops; no new one |
| Running cron or one-off command | Stop refused: "wait for it, or stop it" |
| Poolers and database users | the confirm names the services that use it (`projects.links`), pooler included |
| Database dumps and restore tests | recorded as skipped, never as success (there is no "backup is old" alert) |
| Previews | no Stop on a preview; stopping production leaves them; seeding from a stopped database is refused |
| State restore | stopped stays stopped |
| Delete | works as today |
| Never deployed | no Stop |

**Alerts**: no "exited" or unhealthy alert for a stopped service. The "came back after a restart"
check leaves it out and says how many are stopped. "Failed to stop" raises one alert. Stopping a
service with alerts on sends **one notice** (who and what), since its alerts then go silent.
`stopped_at` joins `changes/plan.go` `configSQL`, so an approval notices it.

### D8. Actions, roles, UI

| Action | Risk, scope | Member | Notes |
|---|---|---|---|
| `services.stop` | mutate, write | apps yes; databases and poolers no | audited; `heldGuard` refuses held apps |
| `services.start` | mutate, write | what a member stopped | audited; a server folder needs what Restart needs |

API tokens with write scope may call them, as Restart, within the D1 rule. MCP cannot: it is read
only. A change request from an AI tool may propose them like Restart; its approval includes the
wanted state. Both go in `member.go`, `member.golden` and `previewRules` (refused).

UI: Stop or Start in the card menu, service header and danger zone, with a confirm that lists
domains that will answer 503 and services that use it. State is a word with an icon; the change is
announced. Cards follow while stopping or starting, as for a deploy.

### D9. Downgrade

v0.2.1 and older refuse the migrated database. After restoring the pre-migration backup, the old program
**starts stopped services again**. The guide and release notes say so.

## Security notes

No new secret or port; the only input is a service name. The risks are a stop that does not hold
(D4, D5), an outage by a token or member (as Restart; audited) and a public 503 (it names nothing).

## Footprint

Idle RAM and CPU: 0, no timer. Panel JavaScript ≤ 2 KB, program ≤ 40 KB gzip in the release
(measured in each step; about 0.55 MB was free on 2026-12-26, shared with plan 0051).

## Steps

| Step | Content | Done when |
|---|---|---|
| S1 (M) | Migration, the check with its purposes at every D4 path, state read model | every D4 path tested with the flag set by hand |
| S2 (M) | Actions, jobs, cancellation, deploy rules (D2, D3) | races with queued and running deploys pass |
| S3 (M) | Proxy answer, ports, static sites, agent version gate | 503 survives resync; certificate renews |
| S4 (M) | Retry, failed states, resync, alerts, restart check, remote servers | reboot and crash tests; offline shows unknown |
| S5 (M) | D7: webhooks and auto deploy, jobs, backups, compose, previews, moves, approvals | one test per row |
| S6 (S) | UI, guide with pictures, website data, Guide link, API docs, release notes | browser and axe pass |

Review together: S1 to S3 (reviewer, systems, security), S4 to S6 (reviewer, systems,
accessibility, footprint).

## Tests

- **Unit:** the check and its purpose on every path; job ordering; queued-before-stop refused, also
  a build's deploy; failed deploy from stopped, stop-first and blue-green; who may start; tokens
  with and without `start: true`, upload-only; indirect deploys; route apply for an older agent.
- **Integration:** real Docker: stop, restart Docker, restart ServerDock, reboot; kill ServerDock
  between flag and stop and during it; a crash-looping app; a remote server offline and back.
- **Manual, 1 GB VPS:** stop an app and a database, reboot, check the page, the domain and memory,
  start both.

## Reviews required

Reviewer (plan and each group), systems (D1 to D7, D9), security (D4, D6, D8), accessibility (S6),
footprint. No questions for the maintainer.

## Built differently, or read one way

- **Going back a move** of a stopped app is refused ("start it first"), instead of coming back
  stopped: the safest reading.
- **"Moved or copied"** (D7, Moves) is read as a move. Copying a project's settings to a new
  environment starts nothing and is not refused.
- **A skipped scheduled database dump** is a backup row marked failed with "skipped: the database is
  stopped" (the table has no skipped state), and raises no `backup_failed` alert. Restore tests read
  dumps already made and run as before.
- **The Services list** does not follow a Stop or Start by itself, as it follows no deploy: it says
  to use Refresh. The service's page follows it.
- **A container that exits** in a service of several containers, all of them down, now reads
  "Exited" (it read "Stopped"), which now means stopped on purpose.
<<<<<<< ours
=======
- **Containers gone on a remote server:** Start does not redeploy there. The Start is queued, the
  stop is cleared, and the job fails with "use Redeploy"; the person presses Redeploy.
- **No alert about old backups.** ServerDock has no "backup is old" alert, so nothing reminds
  anybody of a database that stays stopped and therefore has no new backups. The question before a
  Stop says that backups are skipped; nothing may rely on an alert.
- **A Stop that came with a restored state** (systems review R3) stops nothing and closes no domain
  while the restore hold is on: if the app runs, the page offers Start and Retry stop.
>>>>>>> theirs
