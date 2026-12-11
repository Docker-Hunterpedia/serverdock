# Plan 0011 — Phase 1 M8: observability and housekeeping

**Status:** steps 1 to 4 implemented: metrics on branch `p1-m4b-m9`, notifications, alerts, disk cleanup, the update check, live logs and log search on branch `p1-m8` (Phase 1 completion track). What is built and what is not is in [As built](#as-built). Reviews by `footprint` (required), `systems`, `security` and `accessibility` are maintainer-scheduled items.

**Roadmap:** "Metrics (cgroup), live logs, log search, basic alerts; email/webhook/Telegram notifications", "Automatic disk cleanup (old images, build cache) + disk alerts", "'Update available' notice for app images" ([plan 0002](0002-phase-1-mvp-solo.md), M8).

## Goal

See what each app uses, hear about trouble without watching the panel, and never let the disk fill silently, while staying inside the idle budgets.

## Scope, in build order

1. **Metrics** from cgroups for every running managed container: CPU (% of one core) and memory (bytes, page cache excluded like `docker stats`). Two tiers: 15 s samples for 24 h in memory, 10-minute averages for 30 days in SQLite. Action `metrics.service` (read scope). A Usage card on the service page.
2. **Notifications and basic alerts:** channels (webhook signed with HMAC-SHA256, Telegram bot, SMTP with STARTTLS required), secrets in secretbox, targets checked with `netpolicy` (rule 10), a test send. Alerts: a failed deploy, a live version that stopped or keeps restarting outside a job, high memory or CPU (10-minute average), low disk space (`DATA` and Docker's root), a certificate close to expiry. Dedupe: one notification per alert key per hour; at most 30 an hour in all.
3. **Disk cleanup:** a preview and a run (destructive: fresh 2FA and the confirmation `images`) that removes images only ServerDock pulled that no live, queued, running or recent rollback deploy uses, and build cache unused for a day; automatic once a day (switchable).
4. **Live logs and log search:** a WebSocket stream on demand, a search over a bounded recent tail. **"Update available":** a registry digest check on demand or once a day, never an update.

## Out of scope

- Remote-agent metrics (remote agents stay read-only until Phase 2; plan 0002 rule 9). The collector runs in **server mode only**, so S4 does not change.
- More channels (Phase 3), alert rules written by the user, metrics export (Prometheus).
- A "resolved" notification, per-alert or per-channel routing, quiet hours (Phase 3 with the rules).
- Searching the embedded proxy's own log (it keeps no access log; plan 0002's "search across services + proxy" covers app services only here).

## Decisions taken

| # | Decision | Why |
|---|---|---|
| D1 | The collector runs in the control plane, reading `/sys/fs/cgroup` directly (v2: `system.slice/docker-<id>.scope` or `docker/<id>`; v1: the `cpuacct` and `memory` hierarchies). No Docker API call per tick. | A cgroup read is a few small file reads; `docker stats` would hold a stream per container. |
| D2 | **One 15 s ticker**, the first always-on periodic work (plan 0002 rule 3 row "Metrics collector"). With no running managed container a tick does nothing but list the state map. The 10-minute rollup is every 40th tick, not a timer. Retention pruning is a `DELETE` in the rollup's transaction (no timer). | Plan 0002 M8 key decisions. |
| D3 | **Memory cap:** at most 64 series (services) × 5,760 points × 12 bytes = **4.4 MB worst case**; typical (5 services) 0.35 MB. A service beyond 64 is not collected and its card says "not collected". | Plan 0002 M8: "caps the collector's buffers; the bound stated in MB". |
| D4 | Disk writes: one transaction every 10 minutes with one row per service (about 64 bytes each): 10 services ≈ 1,440 rows ≈ 92 KB a day before SQLite overhead. | Plan 0002 M8: measure disk writes per day. |
| D5 | Unknown is never 0: a point the collector could not read is left out, and the action returns `null` for "no sample", with the reason. | Rule: honest state. |
| D6 | Alerts are evaluated where the facts already arrive (the OOM tracker, the reconciler's state changes, the rollup tick for disk) — no new timer. | Plan 0002 M8. |
| D7 | Notification delivery runs on **one short-lived worker goroutine** that drains a bounded queue (512 facts) and exits; each send is one connection of at most 10 s, no keep-alive. Nothing waits in the background when idle. (Changed from "one goroutine per alert, 4 in flight": a single worker keeps the dedupe record and the hourly cap simple and serial.) | No idle cost. |
| D8 | Secrets of a channel are one sealed JSON blob (AAD `notify_channels/<name>`): the **webhook URL is secret too** (Slack, Discord and others put a token in it); only its host is shown. The column is in `secretbox.AppColumns`, so the start and `admin reset` refusals count it and `--forget-app-secrets` clears it and disables the channel. | Never show or log a token. |
| D9 | Webhooks are https only; the receiver checks `X-ServerDock-Signature: sha256=<hex HMAC-SHA256(key, "<X-ServerDock-Timestamp>.<body>")>`. The signing key is chosen by the operator (16 to 256 characters) and never returned. SMTP: STARTTLS required on any port but 465 (TLS from the start); a server without STARTTLS is refused before the password is sent. | Plan 0002 M8; nothing crosses the network in clear. |
| D10 | The netpolicy view for a send is the `domains.check` one (own addresses, on-link networks, app, project and Docker networks). When Docker does not answer the view is incomplete but still refuses every non-public address and this host's own: an alert must not wait for Docker. Hosts are checked at save and again by the dialer at every connect. | Rule 10 without blocking alerts. |
| D11 | Alert facts: the runner's end of a deploy (only a **final** failure: no retry follows; the text carries the stage and reason code, never the reason, which can quote app output), the reconciler's container events (the live deploy's container not running and **no job** queued or running for the service), the rollup (usage vs the service's limit or else the host's totals: at or above 90 % raises, under 80 % clears; disk under 10 % or 2 GiB raises, 15 % and 3 GiB clears), and the daily certificate check (14 days left: automatic renewal starts at 30). Unknown figures never alert. | Facts already known; no new timer. |
| D12 | Cleanup considers only images in `managed_images`, filled by a trigger on `deploys.image_id`, so it survives a service's delete and never touches an image ServerDock did not pull. It keeps the live deploy's image, every queued or running deploy's, and the newest 10 deploys per service that were once live; older rollback targets have their digest and are pulled again. It skips images entirely while any job is queued or running (a deploy may be about to use an old image). Docker refuses an image any container uses; the agent never forces. | Never break a rollback or a foreign app. |
| D13 | **No housekeeping job of our own:** M7b's housekeeping job does not exist on this branch, so the daily run rides on the collector's rollup (every 144th rollup by time, the last run kept in `meta`). One short-lived goroutine per run. | No new timer; the orchestrator can move the tasks onto M7b's job at the merge. **Superseded at integration (2026-12-10):** the cleanup and the image-update check are now tasks of M7b's housekeeping job; the rollup no longer runs them. |
| D14 | "Update available" asks the daemon's `/distribution/<ref>/json` (nothing pulled) with the registry credential the pull would use (`RegistryResolver.ForPull`, rule 10 checked), and compares the digest with the live image's repo digests. A digest-pinned reference is "pinned"; a failure is "unknown" with the reason. On demand a service checked in the last minute keeps its answer. Docker Hub may count the manifest request toward its pull limit: at most one per service per day. | Never auto-update; bounded registry traffic. |
| D15 | Live logs are a **WebSocket** route (`Upgrade` in the route table: session cookie only, exact `Origin`), gated by the `logs.live` action (write scope, audited read, MCP never). Lines are cleaned and the service's secret values removed (fail closed) before they are sent, batched every 250 ms or 32 KB. At most 4 streams, each at most an hour. | Plan 0002 M8: "live-log WebSockets use the M2 authz". |
| D16 | Log search reads at most 5,000 recent lines of each of up to 20 services, 8 MiB each and 20 s in all; RE2 only (linear time), pattern at most 200 characters; lines are redacted **before** matching, so a pattern cannot find or confirm a secret. At most 500 lines returned. Write scope, audited. | Bounded, no background collection. |

## Footprint

- Steps 2 to 4 add **no idle goroutine and no timer** (see the Background work rows "Daily housekeeping", "Alert worker" and "Live log stream" in `docs/architecture.md`). At idle the only new work is, every 10 minutes on the existing rollup, a few queries for the usage alerts and two `statfs` calls for the disk alert; once a day the housekeeping run.
- Idle: one goroutine parked on a 15 s ticker. Per tick with N running containers: 2N small file reads, no allocation beyond the ring slots. CPU and RSS are measured on this Mac with 0 and 5 containers (see As built) and must be re-measured in CI (`footprint` review, full S2 run; S4 unchanged because the collector is server-mode only).

## Security notes

- `metrics.service` is a plain read (read scope, MCP-visible): CPU and memory figures are not secret.
- Notification secrets (webhook signing key, Telegram bot token, SMTP password) are `sd:"secret"` inputs, sealed in secretbox, never returned, never logged, redacted from errors. Webhook bodies are signed (`X-ServerDock-Signature: sha256=<hex>` over the body, with a timestamp header).
- Channel targets go through `netpolicy` at save and at every send (the dial-time check). Redirects are not followed; no environment proxy is used.
- Every send failure is mapped to a fixed text (the `*url.Error` carries the URL, and with it a token): `TestFailuresAreFixedTextsWithoutSecrets`, `TestChannelSecretsNeverLeave` (list, audit rows, log, config columns).
- `cleanup.run` is destructive with a System reason (listed under "Unattended destructive actions"); `updates.check` is a mutate with a System reason (listed too). `logs.live` and `logs.search` are write-scope audited reads; MCP sees neither. Read scope (and MCP): `alerts.recent`, `updates.list`, `housekeeping.status` (names and fixed texts only).
- The agent ops `image_list`, `image_remove`, `build_cache` and `image_distribution` are local-only (`RemoteOK` false).

## As built

**Built (step 1, metrics):**
- `internal/metrics`: the collector (cgroup v2 systemd and cgroupfs layouts, cgroup v1 `memory` + `cpuacct`), the 15 s in-memory tier (12-byte samples, ring of 5,760), the 10-minute rollup to `metrics_10m` with 30-day pruning in the same transaction, the 64-series cap. Started in `runServer` only (server mode), joined at shutdown.
- `metrics.service` (read scope; also an MCP tool): 1 h at 15 s, 24 h at 60 s (every 4th sample), 30 d at 10 min; unknown samples are `null`, `collected: false` when off or over the cap.
- Usage card on the service page (v2 `Card`): CPU now, memory now (and the limit), lowest/average/highest as text, decorative charts (`aria-hidden`), a period switch (`aria-pressed`), no polling.
- Background work row in `docs/architecture.md`.
- Tests: `TestCgroupLayoutsAndMath` (both v2 drivers and v1, the page-cache rule, unknown first CPU sample, a bad id), `TestRollupWritesAveragesAndPrunes`, `TestSeriesCapAndMemoryBound`, `TestRingKeepsTheNewest24Hours`; Playwright `e2e/usage.spec.ts` (figures as text, unknown never 0, period switch, no request in 16 s idle, failed read) in all eight projects.

**Measured (this Mac, Apple M-series, Go benchmark):** `BenchmarkTickTenContainers`: **0.50 ms and 35 KB allocated per tick with 10 containers**, that is about 0.003 % of one core at one tick per 15 s. Memory: 69 KB per collected service after 24 h (12 bytes x 5,760), 4.4 MB at the 64-service cap. Disk: one rollup transaction per 10 minutes, one row per service (10 services: 1,440 rows a day). **Not measured:** the S2 and S2-loaded CI bench with the collector (needs Linux cgroups; macOS has none, so the collector reads nothing here) and the full non-QUICK S4 run (S4 should be unchanged: the collector never starts in agent mode). Both are maintainer/CI items before merge.

**JS budget:** this track adds 5.4 KB gzip (passkey screens and the Usage card: main 186.5 KB, branch 191.9 KB). `web/scripts/size-limits.mjs` raises the JS baseline by exactly that, with the reason in the file; `footprint` must review it.

**Built (steps 2 to 4, branch `p1-m8`):**
- Store migration `0011_m8_alerts.sql` (renumbered at the merge): `notify_channels`, `alerts`, `managed_images` (with its trigger and a back-fill), `image_updates`.
- `internal/notify`: the three senders over a netpolicy dialer, validation, `notify.list`, `notify.set` (keep_secret), `notify.delete`, `notify.test`. `notify_channels.secret` in `secretbox.AppColumns`; `admin reset --forget-app-secrets` lists, clears and disables channels.
- `internal/alerts`: the engine (worker, dedupe, cap, open/resolved), the facts (deploy end, container change, rollup usage, disks, certificates) and `alerts.recent`.
- Agent ops `image_list`, `image_remove`, `build_cache`, `image_distribution` (dockerapi `ImageList`, `ImageRemove`, `BuildCache`, `BuildCachePrune`, `Distribution`).
- `internal/deploy/housekeeping.go`: `cleanup.preview`, `cleanup.run`, `updates.check`, `updates.list`, `housekeeping.status`, `housekeeping.set`, the daily run, `Routes.CertExpiries`. Hooks: `RunnerConfig.OnFinished`, `ReconcilerConfig.OnContainer`, `metrics.Config.OnRollup` (now with the averages).
- `internal/deploy/livelogs.go` (`logs.live`, `logs.search`) and `internal/api/livelogs.go` (the WebSocket route); OpenAPI documents the route.
- Panel (v2 components): Settings › Notifications (channels, add/edit, Send test, recent alerts), Settings › Housekeeping (preview, Clean up now with a typed confirmation and step-up, the daily settings and last run), the service's **Logs** tab (Start/Stop live output, search), the **Image updates** card on the service page (Check now).
- Docs: Background work rows, `docs/security.md` (A7 WebSocket row built, two unattended entries).

**Tests (steps 2 to 4):** Go: `internal/notify` (validation without echoing secrets, a signed webhook verified, fixed failure texts, netpolicy refusing loopback, private and metadata targets for HTTP and SMTP, STARTTLS required with a fake SMTP server, the actions never leaking a secret), `internal/alerts` (dedupe, hourly cap, retry after a failed send, unhealthy only for the live version outside a job and cleared when running, final deploy failure only, high memory vs the limit and unknown never alerting, disk low and an unreadable disk, certificate expiry, no worker left at idle; all with `-race`), `internal/deploy` (`TestCleanupKeepsLiveRollbackAndForeignImages`, `TestCleanupLeavesImagesAloneDuringAJob`, `TestUpdateCheckStates`, `TestDailyRunIsDueOncePerDayAndHonoursTheSettings`, `TestLogSearchRedactsBeforeMatchingAndIsBounded`, `TestCleanupRunIsListedAsUnattended`), `internal/api` (`TestLiveLogsStreamsCleanedLinesToASession`, `TestLiveLogsRefusals`, `TestLiveLogsNoContainerIsAConflictBeforeTheUpgrade`, the OpenAPI golden). Playwright `e2e/observe.spec.ts` (5 tests, all eight projects: axe-clean, no sideways scroll at 320 px, unknown never 0, no stream before Start).

**JS budget:** steps 2 to 4 add 15.0 KB gzip in route chunks (191.9 KB -> 206.9 KB; first load unchanged at 45.3 KB); `web/scripts/size-limits.mjs` raises the baseline by 15,100 bytes with the reason. `footprint` must review it.

**Not built, and why:**
- An OOM alert of its own: an out-of-memory kill shows as "Service restarting" or "stopped" (the restart policy restarts it) and on the service page (plan 0005 step 10); a separate notification would double it.
- Searching the proxy's log (the embedded proxy keeps no access log) and backup-outcome alerts (M6 is another track: its job outcome can call `alerts.Engine.Raise` at the merge).
- Real-Docker integration tests for the four new agent ops and an end-to-end "OOM -> webhook" run (Docker-backed tests need a host with Docker; the ops are covered by unit tests against fakes). Maintainer/CI item.

**Maintainer items:** the `footprint` review (S2 idle and S2-loaded with the collector and the rollup hook, the JS baseline raise), `security` review (the WebSocket route, the senders, the two unattended actions), `systems` review (the housekeeping run on the rollup, cleanup during deploys), `accessibility` review and a screen-reader pass of the three new screens (the live output is a scrollable region, not a live region, on purpose), and a real send on each channel kind with real credentials (never done by an agent).

**The step 1 "not built" list, kept for the record (all done in steps 2 to 4, except as noted above):**
- Notifications (webhook, Telegram, SMTP) and basic alerts (OOM, service stopped, low disk). They need secretbox app columns (with the `admin reset --forget-app-secrets` path), `netpolicy` targets, a Settings screen and delivery tests.
- Disk cleanup of old images and build cache, and disk alerts. Cleanup needs new local-only agent ops (image list and remove) and the daily housekeeping job from M7b (another track).
- Live logs and log search (a WebSocket route with the M2 authz and G13 cleaning in the browser).
- "Update available" for app images (a registry digest check on the housekeeping job).
