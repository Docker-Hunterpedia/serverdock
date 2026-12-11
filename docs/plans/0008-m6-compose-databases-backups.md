# Plan 0008 — M6: Compose, databases and backups

**Status:** IMPLEMENTED on branch `p1-m6`; Revision 1 (as built) is at the end. Self-reviewed; not yet reviewed by `reviewer`, `security`, `systems`, `footprint` or `accessibility`.

**Author:** M6 track agent (AI) · **Date:** 2026-12-10

**Roadmap:** "Deploy from image, Dockerfile (git), and Compose (policy-checked)" (the Compose part) and "Postgres / MySQL / Redis one-click + scheduled S3 backups + restore". Plan 0002, section "M6 — Compose, databases and backups".

## Goal

- Deploy a Compose stack from an inline or uploaded file, checked by a default-deny policy on the fully resolved model.
- One-click Postgres, MySQL and Redis.
- Scheduled, encrypted S3 backups of those databases, each verified, with retention.
- Restore that needs fresh 2FA and the typed database name, and that takes a pre-restore backup first.

## Scope

1. **Service command** (prerequisite): a service may carry an argv `command` (no shell). Compose `command` and the Redis password need it.
2. **`internal/compose`**: parser, interpolation, resolver, policy, and the mapping to ServerDock services.
3. **Compose actions**: `compose.check` (read) and `compose.deploy` (mutate, sensitive).
4. **`internal/databases`**: templates and `databases.create` / `databases.list`.
5. **`internal/backup`**: backup format, S3 client, cron, target, schedules, runs, restore; Docker exec and archive upload on the agent; the boot-pass rule for an interrupted restore.
6. **Panel**: Databases page (create, schedule, backups, run, restore), Settings › Backups (S3 target), Compose page (paste or upload, check, deploy). Panel v2 components.
7. **Docs**: ADR 0014 (Compose), ADR 0015 (backups), roadmap lines, CHANGELOG, architecture background work, security notes.

## Out of scope (and why)

| Item | Why | Where it goes |
|---|---|---|
| Git-sourced Compose (`build`, `env_file`, `configs.*.file`, `secrets.*.file`, local `include`/`extends`) | needs a project directory, which M5 (git) provides | hook: `compose.Source` with `compose.DirSource` and `compose.InsideDir` (built and tested); M5 wires a checkout to it |
| State archives to the S3 target | M7b (`internal/statebackup`) is built in a parallel track, not on `main` | hook: `backup.Target.PutObject`; merge item below |
| "Self-update defers while a backup or restore runs" tests | M7b's quiesce check is not on `main` | merge item: M7b's check counts running jobs, and backup and restore are ordinary jobs; the tests must be added when both tracks are merged |
| Backup retention as a housekeeping task | the daily housekeeping job is M7b | retention runs at the end of each successful backup instead (no timer); can move to housekeeping after the merge |
| Volume backups | Phase 2 roadmap item | — |
| VPS bench re-run | maintainer item | — |

## Decisions taken

| ID | Decision | Why |
|---|---|---|
| D1 | **Our own Compose reader on `go.yaml.in/yaml/v3`, not compose-go** (ADR 0014). | yaml v3 is already linked into the binary (by Caddy), so the reader costs about 0 init and only our own code in binary size. compose-go v2 brings `mapstructure`, `go-units`, `godotenv`, `docker/cli` opts and its own loader; we would reject most of what it accepts anyway. An allowlist reader rejects unknown fields by construction. |
| D2 | Each Compose service becomes one ServerDock service in one project (the stack name). `compose.deploy` calls the existing actions (`services.create`, `services.update`, `services.set_command`, `services.env_set`, `services.set_volumes`, `services.set_resources`, `services.deploy`) as the same actor, so every check, audit row and the M3a deploy engine are reused, not copied. | reuse; one audit row per real change |
| D3 | Interpolation reads only the variables given with the request (`variables`), never the process environment. `${X:?msg}` with `X` unset fails the check. | plan 0002 rule |
| D4 | Accepted service keys: `image` (required), `command` (list or string split on spaces, no shell), `environment`, `ports` (one container port; `"H:C"` sets the public port; a host IP is refused), `expose`, `volumes` (named volumes of the stack only), `depends_on` (deploy order), `restart` (`unless-stopped`, `always`; others refused), `deploy.resources.limits.{memory,cpus}`, `mem_limit`, `cpus`, `networks` (only `default`). Top level: `name`, `services`, `volumes` (not external, no driver), `networks` (only `default`, not external). Anything else is refused with the list of every refused key. | allowlist, honest: nothing is silently ignored |
| D5 | Deny-list with security reasons (beyond "unsupported"): `privileged`, `network_mode`, `pid`, `ipc`, `userns_mode`, `cgroup_parent`, `security_opt`, `sysctls`, `device_cgroup_rules`, `devices`, `cap_add`, host-IP port bindings, bind mounts and the Docker socket, external networks and volumes, `serverdock.*` labels, remote `include`/`extends` (any URL). | plan 0002 deny list |
| D6 | The policy runs on the resolved model (after interpolation and merge of short and long syntax). | plan 0002 rule |
| D7 | File references (`env_file`, `include`, `extends.file`, `build.context`, `configs.*.file`, `secrets.*.file`) are refused for an inline source. `compose.InsideDir` (no absolute path, no `..`, symlinks resolved before the check) is the rule a directory source will use. | M5 hook |
| D8 | Databases are services: pinned images `postgres:17.6-alpine`, `mysql:8.4.6`, `redis:7.4.5-alpine`; credentials generated (24 random bytes, base64url) and stored as secret env vars; one named volume `data`; `stop_first`; no public port; `running` health check; no-new-privileges on. | plan 0002 "pinned images, credentials as secrets, no published ports, stop-first" |
| D8a | The service command supports one substitution, `$(NAME)`, replaced at container create with the value of the service's own variable `NAME` (the Kubernetes `$(VAR)` form). Redis runs `redis-server --requirepass $(REDIS_PASSWORD) --appendonly no`: the stored command holds only the reference, the value stays sealed in the env version, and the API shows the unexpanded command. The expanded argv goes only into the create body (like env values) and the policy checks it exactly. `$$(` escapes. A name that is not a variable of the service fails the check stage. | no secret in a plain column, no shell |
| D9 | **The backup pipeline runs on the agent side as one local-only op** (`backup_run`, `backup_verify`, `backup_restore`; plan 0002 rule 9: they carry secrets and change state). Today the agent is in-process, reached over the in-memory pipe. Op protocol lines cannot carry the dump, so the bytes never cross it: the op gets the target's credentials and the backup's data key as arguments (over the pipe only) and streams Docker exec → gzip → chunked AES-GCM → S3 multipart in one goroutine. **Buffer bound: one 8 MiB part in flight** (part size 8 MiB × 1), plus gzip state (about 1 MiB) and one 1 MiB chunk: about 10 MiB peak during a backup, 0 at idle. | plan 0002 "where the upload runs" |
| D10 | **Backup format** (ADR 0015): `SDBK` magic, version 1, the backup's 32-byte data key sealed by the master key (secretbox, AAD `backups/<object key>`), then 1 MiB chunks, each AES-256-GCM with nonce = 4 zero bytes ∥ 8-byte counter and AAD = header digest ∥ counter ∥ last-flag. Truncation, reordering, swapping between backups and a flipped bit are all refused. The plaintext is the gzip of the dump. | STREAM construction, stdlib only |
| D11 | **S3 client: our own SigV4 signer on `net/http`** (ADR 0015), payload hashed per part (no `UNSIGNED-PAYLOAD`). Dials through `netpolicy.Policy.Control`; https only unless the target has `allow_http` (tests and LAN MinIO), private addresses only with `allow_private` (audited, per target). Redirects are never followed. | plan 0002 rule 10; 0 new dependencies |
| D12 | **Each backup is verified**: after the upload the op downloads the object, authenticates every chunk, gunzips it and checks the plaintext size and SHA-256 recorded at upload. Only then is the backup `verified`; a mismatch makes it `failed` and the object is deleted. | "each backup is verified" |
| D13 | Dumps use argv only: `pg_dump -Fc -U <user> <db>`; `mysqldump --single-transaction --routines --databases <db> -uroot` with `MYSQL_PWD` in the exec environment (never argv); `redis-cli --no-auth-warning --rdb -` with `REDISCLI_AUTH` in the exec environment. Restore: ~~the dump is copied into the container with the archive API as `/tmp/sd-restore`, then `pg_restore --clean --if-exists -U <user> -d <db> /tmp/sd-restore` or `mysql -uroot -e "source /tmp/sd-restore"`, then the file is removed~~ **(integration fix round, 2026-12-10:)** the dump is streamed into the restore command's stdin, `pg_restore --clean --if-exists --no-owner --single-transaction --exit-on-error -U <user> -d <db>` or `mysql -uroot <db>`; the input ends cleanly only once the whole stream authenticated and matched the upload, otherwise it is cut short so the tool fails; no file is written in the container. Redis: stop, copy to `/data/dump.rdb`, start; a failed copy leaves it stopped and the service flagged `restore_interrupted`. | no shell |
| D14 | **Scheduling**: 5-field cron with an explicit IANA timezone (`UTC` default), stored per database. The next run is a queued job (`backup`, lock `service:<id>`, system actor, `run_after` = next time) on the **existing scheduler timer**; when a scheduled run ends (any outcome) the next one is queued. At most one queued scheduled backup per database. No new timer, no poller. | footprint rule; plan 0002 "one timer" |
| D15 | Jobs: `backup` (user "run now" as the user; scheduled as the system with a written reason) and `restore` (user only). Both hold the service's lock key, so they never run beside a deploy of the same database. | serialisation |
| D16 | **Restore**: `backups.restore` is destructive: fresh 2FA and `confirm` = `<project>/<service>` of the database; tokens and MCP denied. The run takes a **pre-restore backup** first (kind `pre_restore`, verified); if that fails, nothing is restored. The JobOnly run action re-checks fresh 2FA (like a delete). | plan 0002 rule |
| D17 | **Boot pass**: a restore job cut off by a restart is `failed (interrupted by restart)` and its service gets `needs_attention = restore_interrupted`; a backup job cut off is failed and its run row `failed`. | plan 0002 (systems, Revision 1) |
| D18 | Retention: keep the newest `keep` verified scheduled or manual backups per database (default 7, 1..90); pre-restore backups are kept 7 days. Pruned at the end of each successful backup run (S3 delete then row delete). | no housekeeping job yet |
| D19 | One S3 target per install (`backups.target_get`, `backups.target_set` sensitive, `backups.target_test`). Secret key sealed under the master key (AAD `backup_target/secret`), never returned. | simple |

## Footprint budget

- Idle: no new goroutine, no new timer. Scheduled backups are queued jobs on the M3a scheduler's one timer. **Background work table**: no new row; the scheduler row's text notes M6 cron.
- During a backup: one goroutine for the stream, peak about 10 MiB (D9), plus Docker exec stream buffers.
- New dependencies: **none** (yaml v3 already linked; SigV4, gzip, AES-GCM are stdlib).
- Binary: measured below (step 9).

## Security notes

- Compose input is untrusted: allowlist reader, deny list, resolved-model policy, path rule, no process env, no remote fetch.
- Secrets: S3 secret key and per-backup data keys sealed (secretbox); op args with secrets have `String`/`GoString`/`Format` that hide them; dump passwords go in exec env, never argv; the restore temporary file is removed. Sentinel tests cover DB, logs and audit rows.
- Restore: destructive tier, fresh 2FA, typed confirmation, pre-restore backup, interrupted-restore flag.
- S3 endpoint: netpolicy dial check, https only by default, `allow_private` per target and audited, redirects refused.
- New columns with ciphertext are added to `secretbox.AppColumns()`.

## Steps

1. Plan, ADRs 0014 and 0015.
2. Migration 0009; service `command` (`services.set_command`, snapshot, spec, policy).
3. `internal/compose` with fixtures; `compose.check`, `compose.deploy`.
4. `internal/databases`; `databases.create`, `databases.list`.
5. Agent: Docker exec and archive upload; `backup_run`, `backup_verify`, `backup_restore` ops.
6. `internal/backup`: format, S3, cron, store, actions, jobs, boot pass, wiring.
7. Panel: Databases, Settings › Backups, Compose; Playwright with axe.
8. Docs, roadmap, CHANGELOG.
9. Self-review, measurements.

## Tests

- Compose: a fixture per deny-list entry; path escapes (`..`, absolute, symlink); remote include refused; process env not read; unknown keys listed; resolved-model policy (an interpolated `privileged: ${X}` is refused).
- Command: policy exact match, `$(NAME)` expansion and unknown names.
- Backup format: round trip, truncation, reorder, bit flip, wrong key, swapped header.
- S3: SigV4 against the AWS documented example; multipart round trip against an in-process fake; redirect refused; private address refused without `allow_private`.
- Cron: parser, DST, timezones, "never" schedules refused.
- Jobs: scheduled backup re-queues itself; boot pass sets `restore_interrupted`.
- MinIO and real-database round trips: gated integration tests (`SD_INTEGRATION_DOCKER=1`, need Docker; not run on this Mac, where Docker is not running).
- Playwright: databases, backups settings and compose screens, axe in all projects.

## Maintainer items

- MinIO and database round-trip integration tests on a machine with Docker.
- VPS bench re-run (plan 0002 M6 exit) and the full S4 run.
- Screen-reader pass of the new screens.
- Reviews: `security` (required), `systems`, `footprint`, `accessibility`.

## Revision 1 (as built, 2026-12-10)

### Changes from the plan above

| ID | Change | Why |
|---|---|---|
| B1 | D7: with a directory source, only the path rule runs today; `include` and `extends` are still refused as "not supported yet" after it (a remote one is refused first, with its own reason). `env_file` is read by `DirSource.Open` only once M5 wires a checkout. | Keeps M6 small; the hook and the path rule are tested. |
| B2 | Compose `security_opt: ["no-new-privileges:true"]` is accepted (it maps to the service's no-new-privileges switch); every other `security_opt` is refused. | It only removes rights. |
| B3 | A secret variable reaches a Compose `command` only through `$$(NAME)` in the file (a `$(NAME)` reference after Compose interpolation), never as its value. | The command is stored in the clear. |
| B4 | `backups.list` is read scope (sizes and digests only); `backups.run` and `backups.schedule_set` are admin. Scheduled backups run through the ConsoleOnly system action `backups.run_scheduled` (a mutate with a written System reason). | Same tiers as the other actions. |
| B5 | The JS size allowance gains `M6_SCREENS` (15 KB; measured 13.9 KB gzip for the four new screens) in `web/scripts/size-limits.mjs`. The 250 KB budget is unchanged (201.7 KB). | `main` was already within 3 KB of the plan 0016 allowance; `footprint` must confirm. |
| B6 | A failed restore (not only an interrupted one) also sets `restore_interrupted`, and the restore's error names the pre-restore backup. | The database may be partly restored in both cases. |

### Footprint (macOS arm64, stripped `-s -w` builds, 2026-12-10)

| Figure | `main` (8321899) | `p1-m6` | Delta |
|---|---|---|---|
| Binary, raw | 54,808,050 B | 55,474,770 B | +666,720 B |
| Binary, gzip -9 | 19,448,453 B | 19,658,750 B | **+210,297 B (205 KiB)** |
| Package `init` (`GODEBUG=inittrace=1`, `version`) | 457 inits, 4,267,552 B, 30,441 allocs | 460 inits, 4,271,544 B, 30,511 allocs | +3 inits (compose, databases, backup; `archive/tar` is new), **+3,992 B, +70 allocs**, about 0 ms |
| Idle goroutines and timers | — | — | **none added** (scheduled backups are rows on the existing scheduler timer) |
| Peak during a backup | — | one 8 MiB part plus about 2 MiB of gzip and chunk state | about 10 MiB by construction (not measured on a real dump) |
| Panel JS (gzip) | about 187.8 KB | 201.7 KB | +13.9 KB (four lazily loaded routes; first load unchanged at 45.2 KB) |

The S4 QUICK and full runs and the S2 idle figure need the bench on Linux with Docker: **maintainer item**.

### Tests run

- Go: `go test ./...` passes except the known macOS-only failures (`TestCreateRefusesBindPropagationOtherThanRprivate` and eight `cmd/serverdock` uninstall, purge and bundle tests). New tests: `internal/compose` (deny-list fixtures, resolved model, process environment, remote and file references, path escapes, alias bomb, the actions), `internal/databases`, `internal/backup` (cron, target, schedule on the scheduler, run, verify failure, restore, failed pre-restore backup, failed and interrupted restore, ensure schedules), `internal/backup/stream` (format tampering, the SigV4 documented vector, multipart round trip, errors, redirects), `internal/agentops` backup ops end to end against the fake Docker and an in-memory S3, `internal/agent/dockerapi` exec demux, `cmd/serverdock` S3 dialer rules, `internal/deploy` command expansion and freeze, `internal/policy` command and `Cmd` checks.
- Playwright: `web/e2e/m6.spec.ts`, 4 tests in 8 projects, 32 passed, axe clean, no horizontal scroll at 320 px. Updated and re-run: `shell.spec.ts`, `security.spec.ts`, `domains-settings.spec.ts`, `services.spec.ts` (desktop and phone-390).
- Not run: MinIO and real Postgres, MySQL and Redis round trips (Docker is not running on this machine). Maintainer item below.

### Merge notes for the orchestrator

- Store migration `0009_databases_backups.sql` (renumber at merge). `internal/store/domains_migration_test.go` now globs the backup name (`v0005-v*`), since any later migration changes the target version.
- Shared files touched: `cmd/serverdock/server.go` (compose, databases and backup registration; the scheduler's dispatch of `backup`, `restore`, `backup_scheduled`; `localOps` takes the S3 dialer), `internal/api/rest_test.go` (registry and matrix inputs), `internal/agent/protocol.go` (three ops), `internal/jobs` (three kinds), `internal/deploy/interrupted.go` (one hook), `internal/secretbox` (`AppColumns` +1), `web/src/lib/SettingsNav.svelte`, the shell nav, `web/scripts/size-limits.mjs`, and the e2e specs that list the nav items.
- M7b: add the self-update deferral tests for a running `backup` and `restore` job, point the state-archive S3 target at `stream.S3` and the saved target, and move retention into the housekeeping job if wanted.
- M5: wire a checkout to `compose.DirSource` and lift B1.

### Maintainer items (as built)

- MinIO plus real database round trips (backup, verify, restore for each engine, a corrupted object refused, and a state archive to the target once M7b lands) on a machine with Docker.
- VPS bench re-run at the M6 exit and the full S4 run (rule 4).
- Screen-reader pass of Databases, a database, Settings › Backups and Compose stack.
- Reviews: `security` (required), `systems`, `footprint` (also B5), `accessibility`.
