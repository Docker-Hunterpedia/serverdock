# Plan 0010 — Phase 1 M7b: state backup and self-update

**Status:** **IMPLEMENTED on branch `p1-m7b`, not reviewed.** Written and built in one track of the Phase 1 completion run (2026-12-10), under the rule "choose the recommended or simplest safe option and record it". The required reviews (`security`, `systems`; also `footprint`, `accessibility`) have not run yet; see [Reviews required](#reviews-required). ADR 0018 (self-update handover) is drafted with it.

**Author:** M7b track agent (AI) · **Date:** 2026-12-10

**Roadmap:** Phase 1, milestone M7b of [plan 0002](0002-phase-1-mvp-solo.md) (run order 7). Items: "Self-update with candidate + rollback" and "ServerDock state backup + rehearse restore".

**Binding inputs:** plan 0002, section "M7b — State backup and self-update" (every bullet is traced in [Traceability](#traceability)); plan 0009's hand-offs to 0010 ("Notes this plan hands to later plans"); ADRs [0016](../decisions/0016-install-shape.md) and [0017](../decisions/0017-release-signing.md); `docs/security.md` rules 7, 10 and 11.

## Goal

ServerDock backs up its own state every day, encrypted with a key only the operator's passphrase can open; it updates itself to a verified, signed release through a trial boot with automatic rollback; a restore can be rehearsed without touching the live data; and a full restore runs from the console. From here an install updates itself instead of being reinstalled (after the one M7a → M7b hop).

## Scope

1. **Daily housekeeping job** (`internal/housekeeping`, a system job kind on the M3a scheduler): one recurring row, at most one queued; two tasks, `update_check` and `state_backup`, each turned off on its own; a failing task is recorded and does not stop the other.
2. **Encrypted state archives** (`internal/statebackup`): passphrase → argon2id → X25519 key pair (the server keeps only the public key); each archive uses an ephemeral X25519 key, ECDH, HKDF-SHA256 and chunked AES-256-GCM; contents are an online `VACUUM INTO` snapshot, `DATA/keys`, `DATA/pki` and a facts file (schema, version, audit head hash and row count). Local only, in `DATA/backups/state/`; newest 7 kept; written `.tmp`, fsynced, renamed, then verified with the in-memory key before older ones are pruned.
3. **Self-update** (`internal/update` for the `update.json` state machine and the boot decision; `cmd/serverdock/selfupdate.go` for the job): quiesce → verify → self-check → 503 for writes → free space → rollback snapshot → `update.json` → swap → exit; the candidate counts attempts first, runs a trial with no Docker actions, and on success writes `done`; at attempt 3 it rolls back.
4. **Rehearse restore** (`serverdock state restore --rehearse ARCHIVE`): extract to `DATA/tmp/`, open the copy read-only and immutable, `PRAGMA integrity_check`, `audit verify`, migrate a scratch copy, report; the live data is never touched.
5. **`serverdock state restore ARCHIVE`**: console only, holds the data-directory lock (refuses while the server runs), needs the passphrase, refuses a newer schema, restores in the snapshot restore order, then appends one `system` audit row to the restored database.
6. **Panel**: one page, Settings > Backups and updates (D19): state backups (passphrase, archives, "back up now", the local-only notice, the daily task switch) and updates (versions, check now, update now, the last outcome, the update-check switch); Overview "needs attention" items for "no state backup", "newest archive older than 48 h", "update deferred since T, blocked by <job>" and "update rolled back".
7. **M7a step 15 docs** (plan 0009): `docs/install.md` (Not released yet), the A10 rows in `docs/security.md`, `docs/architecture.md`, the roadmap, plan 0002 notes, and README/CONTRIBUTING text prepared but not flipped.

## Out of scope

- Remote archive targets (S3): plan 0008 (M6). Archives stay on the server and the UI says so.
- Network restore (UI/REST): not offered in Phase 1 (plan 0002).
- App-data backups: M6. The "disposable or backed up elsewhere" rule stays.
- Release notes rendered in the panel: the Updates page links to the release on GitHub (the manifest carries no notes).
- The real-VM evidence (a recorded failed-update rollback with a migration, a recorded restore, the first self-update in the pre-dogfood log): maintainer items.

## Decisions taken

| # | Decision | Why |
|---|---|---|
| D1 | **The housekeeping job is a system job kind (`housekeeping`, lock key `install:housekeeping`).** After each run it queues the next one 24 h later; at boot, once the scheduler's gate is open, one row is queued 15 minutes later only when none is queued (`EnsureRecurring`, which never moves an existing row). | Rule 3: no new timer; reuses the one "next due" timer. |
| D2 | **Task switches and results live in `meta`** (`housekeeping_update_check`, `housekeeping_state_backup`: `"off"` turns a task off; `housekeeping_last_<task>`: JSON with time, outcome and a short message). | No schema change needed. |
| D3 | **Migration 0007 rebuilds `jobs`** to add the terminal state `deferred`. | Plan 0002 asks for a terminal `deferred` state; a STRICT table's CHECK can only change by a rebuild. The migration runs with foreign keys off and is checked by `foreign_key_check` (M1 runner). |
| D4 | **The update is a system job kind (`update`, lock key `install:update`)**, queued by the `system.update` action (fresh 2FA, session only, audited as the user). A run that times out waiting for other jobs returns `jobs.Deferred(msg)`; the scheduler records `deferred`. | One job model; the boot pass and the generic quiesce check apply to it. |
| D5 | **Quiesce polls the jobs table once a second** (running rows of this `boot_id`, other than the update's own id), bounded at 10 minutes, only while an update runs. | No new idle work; the wait is bounded. |
| D6 | **The write gate is in two places**: the action registry refuses every non-read action (all callers, the system invoker included) with "unavailable: ServerDock is updating", and the HTTP layer answers 503 to unsafe requests on routes other than the actions route. | Reads (POST to read actions) must keep working so the panel can show progress. |
| D7 | **The trial serves the panel only.** The scheduler, the reconciler and the boot run (network, routes) start after `done`. App domains answer again a few seconds after the trial passes. | Plan 0002 says the reconciler "only regenerates Caddy routes from the DB"; the reconciler's route regeneration needs a container list and its resync acts on Docker (the orphan rule), so splitting it is riskier than a few more seconds. Recorded as a departure for `systems`. **Fix round (2026-12-10):** writes are closed for the whole trial (actions, webhooks and `POST /mcp` get 503; the API stays readable) and open after `done`, before the scheduler starts. Not done: rendering the app route config from the database and checking it with Caddy's adapter in the trial (the D7 improvement `systems` suggested); the route code builds its config from the reconciler's container state, so a database-only render is a separate piece of work, left for a later milestone. |
| D8 | **`serverdock update` is a console command that prints the update state** (`update.json`, the installed and available versions) and says to start the update on the panel's Updates page. | The update needs fresh 2FA and runs as a job inside the server; a console path into the running server would be a new unauthenticated channel. `install.sh` and `serverdock upgrade` already point to `serverdock update`. |
| D9 | **Rehearsal is `state restore --rehearse`**, not a new subcommand. It runs while the server runs (no lock; it only writes under `DATA/tmp/`, which is wiped at boot). | Plan 0002 keeps the CLI list closed; the passphrase never reaches the server. |
| D10 | **argon2id parameters:** 64 MiB, t = 3, p = 1 at setup. **Caps on restore:** memory ≤ 256 MiB, 1 ≤ t ≤ 10, 1 ≤ p ≤ 4, salt 16 to 64 bytes; checked before any allocation. | Plan 0002 asks for caps of at most 256 MiB with bounds on t and p. |
| D11 | **Passphrase:** at least 12 characters (refused below), at most 1024 bytes; warned (not refused) when it is on a short embedded list of common passwords, uses one character class only, or has fewer than 6 distinct characters. | Plan 0002: minimum length plus a warning. |
| D12 | **A wrong passphrase is detected before decryption**: the archive header carries the archive key pair's public key; restore derives the key from the passphrase and compares. | An honest "wrong passphrase" instead of "corrupt archive". |
| D13 | **Restore keeps what it replaces**: the current `serverdock.db`, `keys/` and `pki/` move to `DATA/backups/pre-restore-<utc>/` (0700). | Nothing is destroyed by a restore; the operator deletes it when satisfied (docs say it holds the old master key). |
| D14 | **The release base URL** is the hidden server flag `--release-base-url` (https; http only for loopback), default GitHub. | Tests and mirrors (plan 0009 D22). |
| D15 | **A self-update whose manifest is signed by a key that is not in `/etc/serverdock/keys/` (or is listed in `keys/retired`) is refused** and points to `sudo serverdock upgrade`. | Plan 0009 hand-off (systems N4, SEC L2): root must keep trusting the binary after the swap. |
| D16 | **Exit codes:** the old process exits 0 after the swap (systemd `Restart=always` starts the candidate); a rollback exits 75. Neither uses 78. | Plan 0009 hand-off: trial and rollback exits never use 78. |
| D17 | **The `.prev` binary is kept after `done`** (the next update replaces it); the `from` version's manifest pair is removed after `done`, the `to` pair after a rollback. | At most two manifest pairs (ADR 0016); `.prev` costs disk only. |
| D19 | **One page, Settings > Backups and updates**, instead of two. | Two pages cost 7.5 KB of SPA gzip against 3.9 KB left of the plan 0016 allowance; one page shares the loading and error code. |
| D20 | **The SPA's JS allowance is raised from 12 to 16 KB** (`web/scripts/size-limits.mjs`). Written reason: the page and its Overview items add about 6.5 KB gzip (193.0 KB total against main's 186.5 KB); `footprint` review open. | The allowance is shared by every Phase 1 milestone left. |
| D21 | **E2E tests answer `system.maintenance` quietly by default** (`e2e/fixtures.ts`), because a fresh test server has no passphrase and the Overview would always list "No state backup exists". `maintenance.spec.ts` asks the real server or mocks its own states. | Keeps the other Overview tests about what they test. |
| D18 | **Version capability `self-update`** is added to `version --json`, so `install.sh` and `serverdock upgrade` hand over to `serverdock update` (plan 0009 D5). | Already wired in M7a. |

## Footprint budget

| | M7a | M7b | Limit |
|---|---|---|---|
| Idle goroutines, timers | — | +0: the housekeeping job is one queued row on the scheduler's timer; no poller | rule 3 |
| S2 / S4 | M7a CI | +0 to 0.5 MB (code pages) | S2 ≤ 62, S4 judged against 48.0 + 0.5 (plan 0009 FP-5) |
| Per run (daily) | — | one `VACUUM INTO` (≈ DB size on disk), a tar stream through 64 KiB AEAD chunks, one read-back pass; heap stays under 1 MiB beyond SQLite's page cache | not idle |
| Passphrase set / restore | — | argon2id 64 MiB, once per action | not idle |
| Update check | — | one HTTPS GET of a ≤ 16 KiB manifest and an ≤ 80 B signature per day, off with a switch (ADR 0007) | |
| Disk | — | up to 7 archives (≈ DB + keys each); one rollback snapshot only during an update; the `.prev` binary (~57 MB) | |
| SPA JS (gzip) | 186.5 KB | 193.0 KB (+6.5) | 250 KB budget; allowance raised to baseline + 16 KB (D20) |
| Dependencies | — | none new (`crypto/ecdh`, `crypto/hkdf`, `crypto/aes`, `golang.org/x/crypto/argon2` already linked) | rule 4 |

**Raises idle RAM?** No new idle goroutine, timer or cache. The update's quiesce poll exists only while an update job runs.

## Security notes

- **Signature before any swap**: the manifest is verified with the running binary's keys (`release.Check`), its signer must be in the root key set and not retired, the floor and "no downgrade" apply, the downloaded bytes are hashed and the hashed file is the renamed file, and the new binary must pass `version --self-check` (expected version and arch) before anything changes.
- **Archives are always encrypted**; the server never holds the passphrase or the private key. The header is read before authentication, so its argon2 parameters are capped before allocation (D10); every chunk is authenticated with the header hash and a final-chunk flag as additional data, so truncation, reordering and header edits fail. **Fix round (M1, 2026-12-10):** the AEAD proves only that an archive was made for the public key, which is not secret, so anyone holding it could forge one. At setup the passphrase also derives a MAC key (HKDF-SHA256 of the argon2id seed, info `serverdock state archive mac v1`), which the server keeps sealed with the master key (`meta.state_backup_mac`); each archive ends with HMAC-SHA256(MAC key, header ‖ SHA-256 of each chunk's ciphertext). Restore derives the MAC key from the passphrase and checks the tag over the whole file before it writes anything (`TestArchiveForgedWithThePublicKeyIsRefused`).
- **Extraction is strict**: only `serverdock.db`, `state-archive.json`, `keys/<name>` and `pki/<path>` regular files; no links, no `..`, no absolute paths; sizes capped; files 0600, directories 0700.
- **Restore only from the console** on an authentic archive, holding the data-directory lock (rule 11: no unauthenticated windows). Network restore is not offered.
- **Fresh 2FA** for `state.set_passphrase` and `system.update`; both session only. `state.backup_now` and the switches are mutate actions with the normal rules. The passphrase is `sd:"secret"`: never recorded, logged or returned.
- **New unattended destructive work**: the housekeeping task deletes archives older than the newest 7 (only after a new one verified). It is not an action, so the "Unattended destructive actions" list gains a row for completeness.
- **Accepted:** archives are on the same disk as the data until M6; a stolen archive plus a weak passphrase is an offline guessing target (argon2id 64 MiB slows it; the strength warning says so).

## Steps

1. Plan (this file), migration 0007, jobs (`deferred`, the two kinds, `EnsureRecurring`), store helpers (lock, snapshot, restore order, pre-migrate skip).
2. `internal/statebackup` (key, archive, verify, retention, extract, rehearse) with tests.
3. `internal/update` (state file, boot decision, rollback steps) with kill-between-steps tests.
4. Server wiring: housekeeping job, update job, trial boot, write gate, boot-pass rule for the update job, actions.
5. CLI: `state restore [--rehearse]`, `update`, `version --self-check`, the `self-update` capability.
6. Panel: Backups and Updates pages, Overview items, Playwright.
7. Docs (M7a step 15 and M7b).

## Tests

Unit and integration tests are named in the code; the plan 0002 test list maps to them in [Traceability](#traceability). Playwright covers the two pages and the attention items in all projects with axe.

## Reviews required

`security` (required), `systems` (required), `footprint`, `accessibility`, `reviewer`. None has run.

## Not built in this track

- **The M7a upgrade printout** still shows the raw `DATA` copy command; it stays valid for restore-then-downgrade, but plan 0002 asks that the advice become "copy the encrypted archive off the server". Left for the review (it touches tested M7a installer text).
- **The fixture database from a real M7a install** (plan 0009 step 16 item 12) does not exist yet, so the "first self-update from a real M7a database" test runs on generated fixtures (`v6.db` and the migration test of 0007); N-1 and N-5 upgrades are covered by the existing per-milestone fixture tests, which open `v2.db` to `v6.db` with the new migration list.
- **Real-systemd tests** of the swap-and-restart (`install-e2e.yml`): the in-process tests drive `runServer` through the swap, three failed trials, the rollback and the old binary's start, but not systemd's restart itself.
- **"Writes get 503" during the real HTTP path** is tested at the registry and the middleware separately, and through the job at the registry.

## Maintainer items

- Run the M7a → M7b hop (`sudo serverdock upgrade`) on the Hetzner test host, then a self-update to a second signed pre-release; record both in `docs/research/08-dogfood.md`.
- Record the failed-update rollback with a migration, and a `state restore`, on a real systemd host (plan 0002 exit evidence).
- Commit the fixture database from a real M7a install upgraded by reinstall to `internal/store/testdata/` (plan 0009 step 16 item 12); the self-update test then runs against it.
- Screen-reader pass of the Backups and Updates pages.
- Destroy the raw `DATA` copies made under the M7a operating rules once an encrypted archive has been copied off the server.

## Traceability

| Plan 0002 M7b requirement | Where |
|---|---|
| Daily housekeeping job, tasks switchable, failures isolated | D1, D2, `internal/housekeeping` |
| Archive contents and encryption (argon2id → X25519, ECDH, HKDF, chunked AES-GCM) | `internal/statebackup` |
| argon2id caps before allocation | D10, `statebackup.ParseHeader` |
| Passphrase minimum and warning | D11, `statebackup.CheckPassphrase` |
| Local only, `.tmp` → fsync → rename → verify, keep 7, free-space check | `statebackup.Writer` |
| UI notice and attention items | Backups page, Overview |
| Rollback snapshot separate from archives | `store.Snapshot`, `update` |
| `update.json` state machine, atomic writes, who may act | `internal/update` |
| Update job and boot pass, settle before archiving | D4, `update.Settle`, `deploy.ResolveInterrupted` skip |
| Quiesce (pause first, generic, bounded, `deferred`) | D5, `selfupdate.go` |
| Verify, self-check, 503, free space, snapshot, swap, exit | `selfupdate.go`, D6, D16 |
| Candidate: attempts first, `EXTEND_TIMEOUT_USEC`, trial without Docker, `done`, delete snapshot | `update.Boot`, D7 |
| Attempt 3 rollback, restore order, safe to repeat | `update.Rollback`, `store.RestoreSnapshot` |
| Rollback audit row, once, by the old binary | `update.RecordRollback` |
| Pre-migrate backup skipped only for `trial` addressed to self | `store.Options.SkipPreMigrateBackup`, `update.SkipBackup` |
| Rehearse restore | D9 |
| `state restore` | `cmd/serverdock/statecmd.go` |
