# Plan 0026 — Small items before v0.1.0

**Status:** APPROVED (reviewer, 2026-12-11), revised after review rounds 1 and 2 (see "Review round 1" at the end).

## Goal

The maintainer's decision of 2026-12-11: *"record all the features for phase 2, the big ones only; the small ones we ship before the first release."* The big ones are in [features.md §14](../features.md#14-big-phase-2-features-maintainer-2026-12-11) and the Phase 2 list in [roadmap.md](../roadmap.md). This plan covers the small ones that ServerDock does not already do. Each was checked against the code first.

Roadmap items served: Phase 1 "Domains with automatic HTTPS … and actionable diagnostics", "basic alerts; email/webhook/Telegram notifications", "scheduled S3 backups + restore", "Automatic disk cleanup (old images, build cache)", and the Phase 1 exit ("security + accessibility reviews passed", honest state).

### Candidates checked

| # | Candidate | Result | Evidence |
|---|---|---|---|
| 1 | features.md row "Cross-service log search … incl. proxy access logs" (P1) | **Fixed in the docs pass of 2026-12-11** (no code). The row now says app container logs only; proxy access logs moved to the P2 request logs | `docs/plans/0011-m8-observability.md:23` and `:89` ("it keeps no access log") |
| 2 | DNS findings link to the provider's "add a record" help | **Missing** → item A | `internal/domains/copy.go:39-46` has fixed text only; `internal/domaincheck` looks up A/AAAA/CAA and never NS |
| 3 | Alert noise: one thread per problem; urgent vs quiet | **Partly exists.** Loud/quiet/handled, the digest and the reserved slots exist (plan 0018 E5): `internal/alerts/alerts.go:84-89`, `:371`, `internal/notify/notify.go:475`, `:573-576`. ShieldDock episodes send once: `alerts.go:536-549`. **Missing:** an open problem is re-sent every hour (`DedupeWindow`, `alerts.go:51`, `:358`), e.g. high memory every hour while it lasts; no thread id in e-mail or webhook; `update_available` goes out loud (`cmd/serverdock/m8wiring.go:107-110`, pinned by `alerts/urgency_test.go:47-66`); `cleanup_failed` and `update_available` never resolve → item B |
| 4a | Backups: drop records of copies no longer in the bucket | **Missing** → item C. Retention marks only what it deleted itself (`internal/backup/backup.go:915-963`); a copy removed outside ServerDock stays "Verified". The state-copy list is the same (`cmd/serverdock/offsite.go:261-324`). The S3 client has no HEAD or LIST (`internal/backup/stream/s3.go`) |
| 4b | A stale destination failure shows resolved after a later success | **Exists.** State copies: `cmd/serverdock/offsite.go:193` deletes the failure on success. Database backups: `internal/alerts/alerts.go:507-510` resolves `backup_failed` on success. Channels: `internal/notify/actions.go:118` clears `last_error` | — |
| 5 | Apply a rotated S3 key without turning backups off | **Exists.** `backups.target_set` upserts the target and seals a new secret (`internal/backup/target.go:161-194`); every job reads the target fresh (`target.go:115-136`, used at `backup.go:447` and `:944`); the form keeps or replaces the secret with no disable step (`web/src/routes/(shell)/settings/backups/+page.svelte:76-95`) | — |
| 6a | Failed builds never block prune or cleanup | **Exists.** Cleanup's only busy rule counts queued or running jobs (`internal/deploy/housekeeping.go:308`, `:419-426`); a failed build ends its job | — |
| 6b | Each deploy reclaims its superseded build layers | **Missing** → item D. A built image is recorded as ServerDock's only when a deploy row gets its `image_id` (trigger in `internal/store/migrations/0011_m8_alerts.sql:54-59`, set at `internal/deploy/rundeploy.go:779`). A build whose deploy is superseded or cancelled before it runs, or whose deploy could not be queued (`internal/deploy/buildrun.go:226-238`), leaves an image cleanup never removes. A build refused after the load (reserved label, `internal/build/run.go:154-156`) leaves its image too. The cache is trimmed to its cap only after a successful build (`run.go:157`) |
| 7 | Change a service's repo, branch or Dockerfile path in place | **Exists.** `services.set_git_source` upserts `git_sources` (`internal/deploy/builds.go:343-382`, `:405-438`, registered at `:637`); the Builds tab edits it (`web/src/routes/(shell)/services/[project]/[name]/(service)/builds/+page.svelte:143`) | — |
| 8 | ServerDock's helper containers never raise container-died alerts | **Exists.** Alerts need a service and deploy label and the live deploy (`internal/deploy/routes.go:74-82`, `internal/alerts/alerts.go:555-576`), and stay silent while a job holds the service (`alerts.go:572-576`). Backups exec in the live container and start none (`internal/agentops/backupops.go:53-61`, `:115-124`); the BuildKit container has only the builder label (`internal/build/builder.go:254`, `:267`) | — |
| 9 | Other small things seen while reading | Two stale doc strings, folded into B and C: `alerts.AlertOut.Kind` lists neither `backup_failed` nor `shield` (`internal/alerts/alerts.go:759`); `BackupStatusOut.LocalOnly` still says "no remote target until M6" (`internal/housekeeping/actions.go:106`). Three features.md rows were out of date and were fixed in the docs pass (IPv6 container networks to P2, host checks to P1, proxy rate limits and country rules to P2) | — |

### Also in v0.1.0, planned separately

These are decided and have their own mockups in progress in [docs/design/settings/](../design/settings/). They are **not** part of this plan:

- **Settings redesign:** a Settings home with sub-pages and one sidebar.
- **Certificates page** (Dokploy style): stored certificates, matched to domains by SAN.

## Out of scope

- Everything in features.md §14 (DNS provider tokens, request logs, proxy firewall, PWA, data explorer).
- Telegram reply threading: it needs the sent message id stored per alert. Telegram keeps the quiet/loud behaviour it has.
- A "resolved" notification. The panel shows resolved alerts; adding a send per resolve is more noise, not less.
- Listing the whole bucket (`ListObjectsV2`). A HEAD per recorded copy is enough and bounded.
- Removing a superseded build image at the moment its deploy is superseded, or any per-deploy trim (cut in review round 1: its own job keeps the busy rule true, so it could never run). Cleanup stays the one removal path (plan 0019).
- Provider help links for providers whose page has not been checked (see A).

## Design

### A. A help link on the DNS findings

**Problem.** `dns_none`, `dns_elsewhere` and `dns_aaaa_elsewhere` say "At your DNS provider, add an A record…" but do not say where. People on Cloudflare look for the page.

**Design.**
- Only when the check's result is one of those three codes, `domaincheck` asks for the NS records of the name, then its parent, up to 4 queries, with the resolver and timeout it already uses. It stops at the first NS answer. On-demand only, inside the existing `domains.check`.
- An embedded table maps NS host suffixes to a provider name and a fixed help URL. It ships with **Cloudflare only** (`.ns.cloudflare.com` → `https://developers.cloudflare.com/dns/manage-dns-records/how-to/create-dns-records/`, checked 2026-12-11). Another provider is added only with a checked URL and a test.
- The result gains `provider: {name, help_url}` (omitted when unknown). The URL always comes from the table, never from DNS data. The finding text does not change.
- `DomainMessage.svelte` adds one line under the next step: "How to add a record at Cloudflare" (an external link, `rel="noopener noreferrer"`, with "opens Cloudflare's docs" in its accessible name). Unknown provider: no line.

**Files.** `internal/domaincheck/check.go` (the NS walk after the codes at `:260` and `:428-432`), new `internal/domaincheck/providers.go`, `web/src/lib/domains.ts`, `web/src/lib/DomainMessage.svelte`, generated `docs/api/openapi.json` and `web/src/lib/api-types.ts`.

**Tests.** Go: the table match (suffix case-insensitive, trailing dot, a look-alike such as `ns.cloudflare.com.evil.example` refused); the walk stops at 4 queries and at the first answer; no NS query for any other code; a resolver failure leaves `provider` empty and the result unchanged. Playwright (`domains.spec.ts`, `domain-details.spec.ts`): the link shows for `dns_none` with a provider, not without; axe in the eight projects.

**Footprint.** Up to 4 extra DNS queries per on-demand check with one of the three codes; nothing idle. Binary: a few hundred bytes. JS: well under 0.2 KB gzip.

### B. Quieter alerts: one notification per ongoing problem

**Problem.** An open problem is sent again every hour while it lasts (`DedupeWindow`), so high memory or low disk repeats all day. Mail clients and webhook receivers cannot group the messages of one problem. The daily `update_available` notice is loud, and `cleanup_failed` and `update_available` never resolve.

**Design.**
- In `raise` (`alerts.go:320-392`), read `last_sent_at`, `resolved_at` and `detail` together. Send when the alert is **new or was resolved**. While it stays **open**, a loud alert is sent again only as a reminder after `RemindAfter = 24h`, with the title prefixed "Still happening: ". A quiet alert is sent again only when its detail changed (for example new images with updates). Everything else counts as suppressed, as today. The existing 1-hour window stays as a guard against flapping, across resolves too.
- `notify.Message` gains `Thread` (the first 24 hex characters of the SHA-256 of the alert key) and `Repeat bool`. The webhook body gains `thread` and `repeat`, which are additive. E-mail gets `Message-ID: <sd-<thread>-<unix>@<from domain>>`, with `In-Reply-To` and `References: <sd-<thread>@<from domain>>`, so mail clients group one problem. Telegram is unchanged.
- `update_available` is sent **quiet** (an informational notice). The `Housekeeping` hooks gain `Resolve(key)`: a successful cleanup resolves `cleanup_failed`, and an update check that finds none resolves `update_available`.
- Doc fixes: `AlertOut.Kind` lists `backup_failed` and `shield`; the `alerts.recent` summary says "one notification per problem, a reminder after 24 hours if it is still open".

**Files.** `internal/alerts/alerts.go`, `internal/notify/notify.go`, `internal/deploy/housekeeping.go` (`:209-258`), `cmd/serverdock/m8wiring.go` (`:107-111`), `internal/alerts/urgency_test.go` (`TestExistingKindsStayLoud`: `update_available` is now quiet, on purpose), `CHANGELOG.md` (the webhook fields and the new reminder rule).

**Tests.** Go: an open high-memory alert raised every 10 minutes for 23 hours sends once, then once more at 24 hours as "Still happening"; resolved then raised again after more than 1 hour sends at once; resolved then raised again within 1 hour is suppressed; a quiet alert with the same detail is not re-sent, but a changed detail is; `update_available` goes out quiet; a cleanup success resolves `cleanup_failed`; the webhook body carries the same `thread` for one key and a different one for another; the e-mail headers carry `References` with the thread id and no alert text (key hashed); the hourly cap and the loud reserve are unchanged (existing tests stay green).

**Footprint.** None idle. Fewer sends. No migration (the columns exist).

### C. Backup copies that are no longer in the bucket

**Problem.** If a copy is removed outside ServerDock (a bucket lifecycle rule, a manual delete, a changed target), the panel still lists it as Verified and offers to restore it. The restore then fails late.

**Design.**
- `stream.S3` gains `HeadObject(ctx, key) (found bool, err error)`, signed like the other calls: 200 means found, 404 means not found, and anything else is an error.
- **Database backups.** After a successful backup and **before** retention (`prune`, `backup.go:915`), the runner HEADs each verified copy of that database (at most 50, 10 s each, in order). Missing rows are then already `deleted` when retention counts the verified ones, so it keeps N copies that really exist. The pass stops at the first error that is not a 404, so a network problem never marks anything; retention then still runs on the rows as they are. On a 404, one update sets `state = 'deleted'` **and** `missing_at = now` together (`… WHERE id = ? AND state = 'verified'`), so retention never counts the row as a verified copy again. `missing_at` is a new nullable column; the `state` CHECK is unchanged. A copy used by a running restore is skipped.
- **Migration `0016_backup_missing.sql`.** It merges after plan 0021's `0015`, which rebuilds `backups`, and adds the column to the rebuilt table. The migration runner refuses a gap in the numbers, so 0016 cannot be applied to a database without 0015. A restore whose download answers 404 marks the row the same way and fails with "This backup is no longer in the S3 target (removed outside ServerDock, or the target changed)."
- `backups.list` reports a row as state `missing` when `missing_at` is set (its stored state is `deleted`), and the UI word is "Gone from the bucket" (`web/src/lib/databases.ts:37-51`). Restore is refused for it, as for any copy that is not verified (`backup.go:562-564`).
- **State copies (M7b).** `recordAndPrune` (`cmd/serverdock/offsite.go:261-324`) HEADs the recorded copies at the current target **before** it chooses which to keep, with the same stop-on-error rule (on an error it keeps the list as it is and chooses as today). It drops the ones that answer 404 from the list, so the newest 7 kept are copies that exist, and adds to the task message: "N older copies were no longer in the bucket (removed outside ServerDock) and are no longer listed."
- Doc fix: `BackupStatusOut.LocalOnly` reads "no verified copy in the S3 target".

**Files.** `internal/backup/stream/s3.go` and `stream/s3test/s3test.go` (HEAD in the fake), `internal/backup/backup.go`, a new migration `internal/store/migrations/0016_backup_missing.sql` (after plan 0021's 0015), `cmd/serverdock/offsite.go` (the `offsiteS3` interface and `recordAndPrune`), `internal/housekeeping/actions.go:106`, `web/src/lib/databases.ts`, generated API files.

**Tests.** Go with the S3 fake: an object deleted from the fake is marked missing after the next backup, with `state = 'deleted'` and `missing_at` set in one write, and `backups.list` shows `missing`; **retention still keeps N copies that really exist in the bucket** after one is marked missing (keep = 3, one of the three deleted from the fake: after the next backup, three verified copies are in the bucket and listed); a migrate test from a fixture database with 0015 applied runs 0016 and the column exists on the rebuilt `backups`, and the runner refuses 0016 on a database without 0015; a 500 or a timeout marks nothing and stops the pass; the HEAD count is bounded; a restore of a missing copy is refused, and a restore that meets a 404 marks it and says why; the state-copy list drops a copy deleted from the fake and the message says so; HEAD carries a SigV4 `Authorization` header and a payload hash (the fake checks both for every method, as for GET; it does not recompute the signature). Playwright: the "Gone from the bucket" row; axe.

**Footprint.** At most about 50 HEAD requests after each successful backup and up to about 10 after each state backup, on the existing job. Nothing idle. One nullable column.

### D. Build images are always cleanable

**Problem.** A built image whose deploy never runs (superseded, cancelled or not queued) or whose build is refused after the load is never recorded as ServerDock's, so cleanup never removes it, and each push can leave one behind. After a failed build the cache can stay over its cap until BuildKit's own GC runs.

**Design.**
- **Record at build time.** In the transaction that stores `builds.image_id` (`buildrun.go:219-221`), also `INSERT OR IGNORE INTO managed_images(image_id, ref, first_seen)` with the build's tag. **Until its deploy runs, the image is protected by the busy rule, not by `keepSet`:** the build job and the deploy job both hold `service:<id>`, and cleanup touches nothing while any service job is queued or running (`housekeeping.go:308`, `:419-426`). After that, cleanup's normal rules apply: kept versions stay, and a superseded or cancelled build's image goes at the next cleanup.
- **Refused after the load.** When `run.go:154` refuses an image that carries a reserved label, the builder removes that image by id, never forced, and logs one line if Docker refuses.
- **Trim after a failed build.** When a build fails and the BuildKit container is still running (not out of memory, not cancelled), run the same `prune` as after a success (bounded at 2 minutes, best effort).
- No per-deploy removal: cleanup stays the one removal path (plan 0019).

**Files.** `internal/deploy/buildrun.go`, `internal/build/run.go`, `docs/security.md` (the cleanup entry: built images are recorded at build time).

**Tests.** Go: **cleanup.run while the build job is running, after the image is recorded and before `queueBuilt`, reports skipped and the image stays** (the fake holds the build between the record and the enqueue); a successful build whose deploy is superseded before it runs leaves a `managed_images` row, and `cleanup.run` removes the image once no job is busy; a build refused for a reserved label asks the fake Docker to remove the image (never forced); a failed build with the builder still running calls prune, and an OOM-stopped or cancelled one does not; `TestEveryUnattendedDestructiveActionIsListedInTheThreatModel` stays green.

**Footprint.** None idle. Up to 2 minutes of BuildKit prune after a failed build, inside the build's own slot. Disk use goes down over time.

## Footprint budget (whole plan)

| Item | Idle RAM / CPU | Work per event | Binary / JS |
|---|---|---|---|
| A | none | ≤ 4 DNS queries per on-demand check with one of three codes | < 1 KB / < 0.2 KB gzip |
| B | none | fewer notifications | < 1 KB / 0 |
| C | none | ≤ ~50 HEADs after a backup, ≤ ~10 after a state backup | < 2 KB / < 0.1 KB gzip |
| D | none | one insert per build; ≤ 2 min prune after a failed build | < 1 KB / 0 |

No new goroutine, timer, dependency or background work. Idle RAM and CPU do not change, so no justification is needed. The `footprint` review checks the JS delta against `web/scripts/size-limits.mjs`.

## Security notes

- **A:** a new DNS query type, made only from the server's resolver as today. NS names are matched against a fixed table and never shown as a link. The help URL is a constant. External links use `noopener noreferrer`.
- **B:** e-mail headers carry a hash of the alert key, never names or secrets. `headerSafe` already strips control characters. The webhook fields are fixed shapes. Making `update_available` quiet does not touch the always-loud list of plan 0018 E5 (it holds no ShieldDock weakening).
- **C:** HEAD uses the same signed client, dialer policy and redaction (`d.clean`) as GET. Only a 404 changes state, so an attacker who breaks the network cannot hide good copies. Restore stays refused for anything not verified.
- **D:** cleanup stays the only unattended image removal, and its guards are unchanged (never forced, busy rule, keep set). Recording built images only widens "ours" to images ServerDock itself built and tagged under `serverdock.invalid/`. The reserved-label removal is by the id Docker just reported, never forced.

## Steps

The lighter review process applies: two batches, one combined review each.

**Batch 1 (Go).**
1. **B:** the alert send rule, the thread fields, `update_available` quiet, the `Resolve` hook, the doc strings, `urgency_test.go`, CHANGELOG. Testable alone with the existing fakes.
2. **C:** `HeadObject` in `stream.S3` and the fake, migration 0016 (after plan 0021's 0015 is merged) with its migrate test, the database-backup check and the restore 404, the state-copy check, the `LocalOnly` doc string.
3. **D:** record built images at build time, remove the refused image, prune after a failed build.

**Batch 2 (A, and the screens).**
4. **A (Go):** the NS walk, the provider table and the result field; regenerate the OpenAPI and API types.
5. **Web:** a labelled mockup first (`docs/design/`) of the finding with its help link and the "Gone from the bucket" row, for the visual review; then `DomainMessage.svelte`, `domains.ts` and `databases.ts`; Playwright and axe; update the website data and screenshots for the changed screens.

## Test plan

- **Unit and integration:** as listed under each item; `go test ./...`, `go vet`, the sentinel and threat-model tests, `make openapi` golden, `npm run check`, Playwright in the eight projects.
- **Manual, 1 GB VPS (or the real-host amd64 box):**
  - A: add a domain on a Cloudflare zone with no record and check that the link shows; add one on another provider and check that it does not.
  - B: lower a service's memory limit to trigger high memory and check that one notification arrives, not one per hour. Check that a Gmail or Apple Mail inbox groups the messages, and that the webhook receiver sees one `thread`.
  - C: delete a backup object in the MinIO console, take a backup, and check that the old row reads "Gone from the bucket" and Restore is refused.
  - D: push twice quickly to a git service, so the first deploy is superseded. Then run cleanup and check that `docker image ls` no longer lists the first build's tag.
- **Bench:** idle RSS and CPU unchanged (S2 and S4 in `bench/run.sh`); binary delta recorded.

## Reviews required

| Batch | Steps | Reviews |
|---|---|---|
| 1 | 1–3 | `reviewer`; `security` (alert headers, S3 HEAD and the marking rule, the built-image recording and removal); `systems` (the send rule across resolve and flapping, the HEAD stop-on-error rule, cleanup races with the build-time record, the busy rule between record and `queueBuilt`, migration 0016 after 0015); `footprint` (no background work, the per-event bounds) |
| 2 | 4–5 | `reviewer`; `security` (the NS lookup and the fixed URL table); `accessibility` (the link's name, the new state word, axe); a visual review of the mockup with screenshots; `footprint` (the JS delta) |

## Review round 1

Verdict: CHANGES NEEDED. What changed:

| # | Finding | Change | Where |
|---|---|---|---|
| 1 | C's migration number and order | `0016_backup_missing.sql`, merged after plan 0021's `0015` (which rebuilds `backups`). The migration runner refuses a gap. A migrate test runs from a fixture database with 0015 applied | C (design, files, tests), step 2 |
| 2 | C's row state on a 404 | One write sets `state = 'deleted'` and `missing_at = now` together; `backups.list` shows `missing` when `missing_at` is set. A test checks that retention still keeps N copies that really exist in the bucket after one is marked missing | C (design, tests) |
| 3 | D's optional per-deploy trim could never run (its own job keeps the busy rule true) | Cut from the design, steps, files and tests. Cleanup stays the one removal path | D, Out of scope, step 3 |
| 4 | D credited `keepSet` with protecting a fresh build image | Reworded: until its deploy runs, the image is protected by the busy rule (the build and deploy jobs both hold `service:<id>`). New Go test: `cleanup.run` while the build job runs, after the record and before `queueBuilt`, reports skipped and the image stays | D (design, tests), Reviews |
| R5 | (re-review) The HEAD pass must run before retention | The database-backup pass runs after the backup and before `prune`, so missing rows are already `deleted` when retention counts verified copies; if the pass stops on an error, retention still runs on the rows as they are. `recordAndPrune` drops 404 copies before choosing which to keep. The keep = 3 test is unchanged | C (design) |
