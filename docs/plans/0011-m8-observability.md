# Plan 0011 — Phase 1 M8: observability and housekeeping

**Status:** step 1 (metrics) implemented on branch `p1-m4b-m9` (Phase 1 completion track, done after M4b and M9). What is built and what is not is in [As built](#as-built). Reviews by `footprint` (required), `systems`, `security` and `accessibility` are maintainer-scheduled items.

**Roadmap:** "Metrics (cgroup), live logs, log search, basic alerts; email/webhook/Telegram notifications", "Automatic disk cleanup (old images, build cache) + disk alerts", "'Update available' notice for app images" ([plan 0002](0002-phase-1-mvp-solo.md), M8).

## Goal

See what each app uses, hear about trouble without watching the panel, and never let the disk fill silently, while staying inside the idle budgets.

## Scope, in build order

1. **Metrics** from cgroups for every running managed container: CPU (% of one core) and memory (bytes, page cache excluded like `docker stats`). Two tiers: 15 s samples for 24 h in memory, 10-minute averages for 30 days in SQLite. Action `metrics.service` (read scope). A Usage card on the service page.
2. **Notifications and basic alerts:** channels (webhook signed with HMAC-SHA256, Telegram bot, SMTP with STARTTLS required), secrets in secretbox, targets checked with `netpolicy` (rule 10). Alerts: a container killed for memory (OOM), a running service that stopped outside a deploy, low disk space for `DATA`, and an alert test. Dedupe: one notification per alert key per hour.
3. **Disk cleanup:** a dry-run preview and a run (fresh 2FA) that removes dangling images and images no service's last 10 deploys use, never an image a rollback needs.
4. Live logs, log search and "update available": see [As built](#as-built).

## Out of scope

- Remote-agent metrics (remote agents stay read-only until Phase 2; plan 0002 rule 9). The collector runs in **server mode only**, so S4 does not change.
- More channels (Phase 3), alert rules written by the user, metrics export (Prometheus).

## Decisions taken

| # | Decision | Why |
|---|---|---|
| D1 | The collector runs in the control plane, reading `/sys/fs/cgroup` directly (v2: `system.slice/docker-<id>.scope` or `docker/<id>`; v1: the `cpuacct` and `memory` hierarchies). No Docker API call per tick. | A cgroup read is a few small file reads; `docker stats` would hold a stream per container. |
| D2 | **One 15 s ticker**, the first always-on periodic work (plan 0002 rule 3 row "Metrics collector"). With no running managed container a tick does nothing but list the state map. The 10-minute rollup is every 40th tick, not a timer. Retention pruning is a `DELETE` in the rollup's transaction (no timer). | Plan 0002 M8 key decisions. |
| D3 | **Memory cap:** at most 64 series (services) × 5,760 points × 12 bytes = **4.4 MB worst case**; typical (5 services) 0.35 MB. A service beyond 64 is not collected and its card says "not collected". | Plan 0002 M8: "caps the collector's buffers; the bound stated in MB". |
| D4 | Disk writes: one transaction every 10 minutes with one row per service (about 64 bytes each): 10 services ≈ 1,440 rows ≈ 92 KB a day before SQLite overhead. | Plan 0002 M8: measure disk writes per day. |
| D5 | Unknown is never 0: a point the collector could not read is left out, and the action returns `null` for "no sample", with the reason. | Rule: honest state. |
| D6 | Alerts are evaluated where the facts already arrive (the OOM tracker, the reconciler's state changes, the rollup tick for disk) — no new timer. | Plan 0002 M8. |
| D7 | Notification delivery runs on a short-lived goroutine per alert, bounded to 4 in flight and 10 s each; nothing waits in the background when idle. | No idle cost. |

## Footprint

- Idle: one goroutine parked on a 15 s ticker. Per tick with N running containers: 2N small file reads, no allocation beyond the ring slots. CPU and RSS are measured on this Mac with 0 and 5 containers (see As built) and must be re-measured in CI (`footprint` review, full S2 run; S4 unchanged because the collector is server-mode only).

## Security notes

- `metrics.service` is a plain read (read scope, MCP-visible): CPU and memory figures are not secret.
- Notification secrets (webhook signing key, Telegram bot token, SMTP password) are `sd:"secret"` inputs, sealed in secretbox, never returned, never logged, redacted from errors. Webhook bodies are signed (`X-ServerDock-Signature: sha256=<hex>` over the body, with a timestamp header).
- Channel targets go through `netpolicy` at save and at every send (the dial-time check).

## As built

**Built (step 1, metrics):**
- `internal/metrics`: the collector (cgroup v2 systemd and cgroupfs layouts, cgroup v1 `memory` + `cpuacct`), the 15 s in-memory tier (12-byte samples, ring of 5,760), the 10-minute rollup to `metrics_10m` with 30-day pruning in the same transaction, the 64-series cap. Started in `runServer` only (server mode), joined at shutdown.
- `metrics.service` (read scope; also an MCP tool): 1 h at 15 s, 24 h at 60 s (every 4th sample), 30 d at 10 min; unknown samples are `null`, `collected: false` when off or over the cap.
- Usage card on the service page (v2 `Card`): CPU now, memory now (and the limit), lowest/average/highest as text, decorative charts (`aria-hidden`), a period switch (`aria-pressed`), no polling.
- Background work row in `docs/architecture.md`.
- Tests: `TestCgroupLayoutsAndMath` (both v2 drivers and v1, the page-cache rule, unknown first CPU sample, a bad id), `TestRollupWritesAveragesAndPrunes`, `TestSeriesCapAndMemoryBound`, `TestRingKeepsTheNewest24Hours`; Playwright `e2e/usage.spec.ts` (figures as text, unknown never 0, period switch, no request in 16 s idle, failed read) in all eight projects.

**Measured (this Mac, Apple M-series, Go benchmark):** `BenchmarkTickTenContainers`: **0.50 ms and 35 KB allocated per tick with 10 containers**, that is about 0.003 % of one core at one tick per 15 s. Memory: 69 KB per collected service after 24 h (12 bytes x 5,760), 4.4 MB at the 64-service cap. Disk: one rollup transaction per 10 minutes, one row per service (10 services: 1,440 rows a day). **Not measured:** the S2 and S2-loaded CI bench with the collector (needs Linux cgroups; macOS has none, so the collector reads nothing here) and the full non-QUICK S4 run (S4 should be unchanged: the collector never starts in agent mode). Both are maintainer/CI items before merge.

**JS budget:** this track adds 5.4 KB gzip (passkey screens and the Usage card: main 186.5 KB, branch 191.9 KB). `web/scripts/size-limits.mjs` raises the JS baseline by exactly that, with the reason in the file; `footprint` must review it.

**Not built, and why:** the track's budget ran out after M4b, M9 and metrics. Each item below needs its own step with tests; none is started, so nothing half-done ships.
- Notifications (webhook, Telegram, SMTP) and basic alerts (OOM, service stopped, low disk). They need secretbox app columns (with the `admin reset --forget-app-secrets` path), `netpolicy` targets, a Settings screen and delivery tests.
- Disk cleanup of old images and build cache, and disk alerts. Cleanup needs new local-only agent ops (image list and remove) and the daily housekeeping job from M7b (another track).
- Live logs and log search (a WebSocket route with the M2 authz and G13 cleaning in the browser).
- "Update available" for app images (a registry digest check on the housekeeping job).
