# Plan 0033 — M10d: agent certificate renewal, master key re-key (internal CA deferred)

**Status:** DRAFT, **Revision 1**: review round 1 resolved. Footprint approved; reviewer, security and systems asked for changes. All items and the coordinator's D-E and D-H are taken; see the table at the end. It builds on [plan 0031](0031-m10b-remote-operations.md) (M10b: enrolled ops, capabilities, the sync on the hello goroutine, the per-server ops gate) and [plan 0032](0032-m10c-slim-agent-and-ssh-install.md) (M10c: the slim agent, SSH re-install). It ships in the same PR at the maintainer's request.

**Author:** planner (AI) · **Date:** 2026-12-13

**Roadmap:** Phase 2: "Master key re-key; agent cert renewal/revocation; internal CA for private names; per-project alert routing".
- This plan does the first two.
- It defers the internal CA (D9, with the reason).
- Per-project alert routing is left to a later plan; it is not part of M10d.

**Binding inputs:** `CLAUDE.md`; [ADR 0009](../decisions/0009-agent-channel-tls.md); [ADR 0018](../decisions/0018-self-update-handover.md) (the pre-update snapshot and rollback); [ADR 0027](../decisions/0027-server-enrollment.md); [ADR 0030](../decisions/0030-remote-servers-run-their-own-apps.md); [ADR 0031](../decisions/0031-agent-distribution-ssh-install-and-upgrades.md); [ADR 0015](../decisions/0015-backups.md); [ADR 0023](../decisions/0023-state-archives-off-site.md); `docs/security.md` rule 5. **This plan proposes [ADR 0032](../decisions/0032-agent-certificate-renewal.md) and [ADR 0033](../decisions/0033-master-key-ring-and-rekey.md).**

**Code read (references checked in review round 1):**
- `internal/pki/agentcert.go` (`AgentLifetime` 365 days; `SignAgent` ignores the CSR subject).
- `internal/servers` (`Authenticate`, `Revoke`, `Enroll`).
- `internal/hub/hub.go`: `attachAs` and its post-attach re-check, 345–362; "agent connected" logged at 363.
- `internal/agent/enroll.go`: the `.new` files; `rollForward` at 229, with its comment from 225; `LoadIdentity` at 251.
- `internal/secretbox/secretbox.go`:
  - `KeyIDMetaKey = "secretbox_key_id"` at 112;
  - `LoadOrCreate` at 147–186: it refuses when the recorded id differs from the key's, at 167;
  - `Column{Table, Column}` at 367; `AdminColumns`/`AppColumns` at 371–400; `Columns()` at 404.
- `cmd/serverdock/maintenance.go`: `meta.state_backup_mac` sealed with the AAD `meta/state_backup_mac` (34–35, `Seal` at 585, written at 596–597). It is not in `Columns()` today.
- `cmd/serverdock/admin.go` (`admin reset`); the self-update rollback in `selfupdate.go`.

## Goal

- **Renewal:** an enrolled server's certificate is renewed with a fresh key long before it expires, with no admin action, and the panel says when it happened.
- **No lock-out:** an interrupted renewal can never lock a healthy server out.
- **Takeover signals:** renewal never helps someone who stole a server's key, and the hub raises what it can see of such a takeover.
- **Master key:** an admin can re-key ServerDock's master key from the console after a suspected exposure. The command and guide say honestly what that does and does not protect.
- **Interruptions:** every interruption leaves a state that the panel or console describes truthfully and that the next run repairs.

## Out of scope

| Not in M10d | Why | Where |
|---|---|---|
| **An internal CA for private names** | D9 | a later Phase 2 plan |
| An admin "re-key this server" action with step-up | D-E: cut. "Renew now" runs the normal renewal; a suspected stolen key is revoke plus re-enroll | not planned |
| Uploaded certificates on remote servers | the same later plan as D9 | later Phase 2 |
| Rotating the hub CA (10-year life) | every agent must pin a new fingerprint | its own plan before year 9 of an install |
| A grace period for an expired agent certificate | ADR 0032 | never |
| An online master key re-key (server running) | ADR 0033 | not planned |
| Rewriting S3 backup objects under the new key | immutable there | not planned; the retired key opens them |
| Rotating the secrets themselves (TOTP seeds, tokens, credentials) | they are third-party or user secrets; the command and guide list them (D7) | by the admin |
| Per-project alert routing | not part of M10d | a later plan |

## Decisions

### D1. When renewal runs (ADR 0032 decision 1; D-H)

- **Threshold:** `cert_not_after − now ≤ 120 days`, on the hub's clock.
- **Renewal is the last step of a sync** (plan 0031 D6 item 4, step 6), before the session is marked synced. It runs only with the server's **ops gate held exclusively**: the sync turns its own hold into the exclusive one, which succeeds only when it is the only holder. If anything else holds the gate, the step is skipped.
- **Conditions** (all must hold, otherwise the step is skipped and the reason recorded):
  1. The threshold is reached.
  2. The agent lists `identity/1`. Without it, the page says "this agent cannot renew; upgrade it to the M10d agent before <expiry>".
  3. The session has been attached for **≥ 10 minutes** (stable). On the sync that follows `hello`, renewal therefore normally does not run.
  4. **Not paused for takeover signals** (D4): no "session replaced from a different address" and fewer than 2 source-address changes for this name in the last 24 h.
  5. **No issuance in the last 24 h** (`next_issued_at`), unless the previous `next` was promoted. This stops a renewal loop.
  6. Not expired (ADR 0032: no grace).
- **Triggers** (no timer of its own; the `server_renew` job kind of revision 0 is dropped):
  1. **The daily housekeeping run** (it already runs the certificate expiry task). For each connected, synced server past the threshold, it calls the same sync entry point as `servers.sync`. A server whose gate is busy is **skipped until the next day** and noted in the run's summary.
  2. **"Renew now"** (`servers.renew {name}`, D-E). This is mutate, admin scope, audited, and **not** step-up or Sensitive: it changes nothing a normal renewal would not. It runs the same entry point with the threshold condition waived; every other condition applies. Refusals are 409s that name the condition: "web1 is offline", "a deploy is running on web1", "web1 connected 3 minutes ago: wait until it has been connected for 10 minutes", "renewal is paused: web1's connection moved between addresses (see Needs attention)", "a renewal was issued at <time>; it completes when web1 reconnects".
  3. The hello sync, only if the session is somehow already 10 minutes old (in practice never). One code path for all three.

### D2. The renewal exchange

| Step | Who | What | Limits |
|---|---|---|---|
| 1 | hub → agent | **`identity_csr`** `{}` (EnrolledOK, `identity/1`) | timeout 10 s; result ≤ 2 KiB `{csr}` |
| 1a | agent | a new P-256 key written to `identity/agent.key.next` (0600, `O_EXCL\|O_NOFOLLOW`, an older `.next` pair removed first); the CSR | the key never leaves the agent |
| 2 | hub | `pki.CheckCSR`; `SignAgent(csr, session name)` (subject ignored). **One transaction:** `next_serial`, `next_sha256`, `next_not_after`, `next_issued_at` (replacing an unused next), the intent audit row `servers.renew` (actor `system` or the admin; args `{serial, sha256, not_after}`) | one signature |
| 3 | hub → agent | **`identity_install`** `{certificate, ca}` (EnrolledOK, `identity/1`) | timeout 10 s; request ≤ 8 KiB |
| 3a | agent | checks: the chain to the **pinned** CA only; `clientAuth` only; the agent role URI and its **own current name**; the public key equals `agent.key.next`'s; `NotAfter` later than the current certificate's. Writes `agent.crt.next` (0600, fsync, directory fsync). Answers `{ok}` | `invalid` otherwise; current files untouched |
| 4 | hub | outcome audit row; closes the session with the reason **`renewed`** (shown as disconnected, never revoked: D-H) | |
| 5 | agent | the dial loop (D3) | |
| 6 | hub | `Authenticate` accepts the current or an unexpired next serial. **Promotion happens in `attachAs`, after the post-attach re-check has passed** (D3) | one indexed write |

Neither op carries a secret. Both are added to plan 0031's pinned `EnrolledOK` allowlist after security review.

### D3. Switching to the new certificate without a lock-out (review item 1)

**The hub.**
- `attachAs` runs the post-attach re-check (hub.go 345–362). For a session authenticated with the `next` serial, and only after that re-check passes, it promotes **with compare-and-set**:

  `UPDATE servers SET replaced_serial = cert_serial, replaced_at = now, cert_serial = next_serial, cert_sha256 = next_sha256, cert_not_after = next_not_after, next_* = NULL, renewed_at = now WHERE name = ? AND state = 'enrolled' AND cert_serial = ? AND next_serial = ?`

- **Zero rows** (revoked, re-enrolled or promoted meanwhile): the session is closed with the reason the re-check would give, and nothing is promoted.
- **One row:** any other session of that name is closed with the reason `renewed`. Then the `OnAttach` hook and the "agent connected" log run (plan 0031's moved log).
- Plan 0031's resolver check ("the session's serial equals the row's serial") accepts the row's `next` serial too. In practice it sees only the promoted serial.

**The agent** (`internal/agent/enroll.go` and the dial loop):
- **`rollForward` and `LoadIdentity` are extended to the `.next` pair:**
  - `agent.key.next` without `agent.crt.next` is an unfinished renewal: kept until the next `identity_csr` replaces it.
  - When `agent.key.next` is gone and `agent.crt.next` holds the certificate for the current `agent.key`, a half promotion is finished: the certificate is moved into place.
- **The roll-forward runs at the start of every dial attempt**, not only at process start.
- **Which certificate it dials with:**
  - When a complete `.next` pair exists, the agent dials with it first.
  - **Promotion of the files** happens when `hello` succeeds on a session that used `.next`: rename the key, then the certificate, then fsync the directory. The order lets the roll-forward finish a crash in between.
- **Refusals:**
  - An **explicit 401** for `.next` makes the agent dial **at once** with its current certificate.
  - **`.next` is deleted only after an explicit 401 for `.next` and an acceptance of the current certificate** on the following dial (the "hub restored from an older backup" case).
  - On 503, 429 or a network error it keeps `.next` and retries with normal back-off.
  - When **both** are refused with 401, it keeps both, alternates between them, and returns to M10a's normal back-off (10 minutes). This covers a hub that promoted the serial but whose `hello` never arrived.
  - `TestRefusedNextFallsBackImmediately` pins the fall-back and the back-off reset.

### D4. Takeover signals (review item 4)

A thief who copied an agent's key and certificate can connect as that server until the key is revoked. Renewal must not make this worse, and the hub raises what it can see.

- **"Session replaced from a different address":** a new session of a name replaces a **live** one whose source address differs.
  - The hub raises Needs attention and an alert (`server_session_takeover`, deduplicated hourly) and records `takeover_at`.
  - The message: "web1's connection was replaced by one from 198.51.100.4 (was 203.0.113.7). If you did not move or reinstall web1, revoke it and re-enroll".
- **"A replaced certificate of web1 is still trying to connect":** a 401 for a serial equal to `replaced_serial` more than 15 minutes after `replaced_at`. The real agent switches within seconds, so a later attempt points to a copied key. Needs attention plus an alert (`server_old_cert_in_use`), deduplicated hourly.
- **Address flapping:** the hub keeps `last_addr`, `addr_changed_at` and `addr_changes_24h`. Automatic renewal and "Renew now" are paused for a name with `takeover_at` in the last 24 h or two or more address changes in the last 24 h. The page says so and why.
- The guide's answer to a suspected copy is **revoke, then re-enroll**: a renewal over a session the thief might hold does not lock the thief out.

### D5. Data model: migration `0020_server_cert_renewal.sql`

```sql
ALTER TABLE servers ADD COLUMN next_serial      TEXT;
ALTER TABLE servers ADD COLUMN next_sha256      TEXT;
ALTER TABLE servers ADD COLUMN next_not_after   TEXT;
ALTER TABLE servers ADD COLUMN next_issued_at   TEXT;
ALTER TABLE servers ADD COLUMN renewed_at       TEXT;
ALTER TABLE servers ADD COLUMN replaced_serial  TEXT;
ALTER TABLE servers ADD COLUMN replaced_at      TEXT;
ALTER TABLE servers ADD COLUMN last_addr        TEXT;
ALTER TABLE servers ADD COLUMN addr_changed_at  TEXT;
ALTER TABLE servers ADD COLUMN addr_changes_24h INTEGER NOT NULL DEFAULT 0;
ALTER TABLE servers ADD COLUMN takeover_at      TEXT;
CREATE UNIQUE INDEX servers_next_serial ON servers(next_serial) WHERE next_serial IS NOT NULL;
```

Rules pinned by `TestMigration0020`:
- The `next_*` columns are all NULL or all set, and only while `state = 'enrolled'`.
- `Revoke` and `Enroll` clear the `next_*` and `replaced_*` columns in the statement that changes `cert_serial`.
- **An unused next expires 7 days after `next_issued_at`** (review item 5). `Authenticate` refuses it from then on, and the daily housekeeping run clears it with a `system` audit row.
- `servers.Registry` stays the only writer. The 0018 checks are not rewritten.

### D6. Failures and honest state (ADR 0032 decisions 3 and 4)

| Event | Result | Shown |
|---|---|---|
| Disconnect after 1a | a `.next` key with no certificate; the next renewal replaces it | nothing; retried by the next daily run |
| Disconnect after 2 | an unused `next` in the registry (expires after 7 days) | "Renewal started, not finished" |
| Answer lost after 3a | both sides have `next`; the next dial uses it and is promoted | normal |
| Hub promoted, agent never got `hello` | the agent alternates `.next` and current; `.next` is accepted | normal |
| Hub restored from a backup made before the promotion | `.next` refused; the current certificate accepted → `.next` deleted | normal |
| Hub restored from a backup made before the renewal, and the agent already promoted its files | both refused: **re-enroll** (D7 item 11's restore note) | "certificate refused"; the restore output and `doctor` say so |
| Revoke or re-enroll during a renewal | both serials cleared; the compare-and-set promotes nothing | Revoked, or the new enrollment |
| Disk full at 1a or 3a | `invalid` with the reason; current files untouched | "Renewal failed on web1: <reason>"; Needs attention; retried by the next daily run |
| Offline past `cert_not_after` | refused; exit 78 at the agent's next start (M10a); no renewal possible | "Certificate expired on <date>: re-enroll it" with both re-enroll paths |
| Gate busy at the daily run | skipped until tomorrow | the run's summary; Needs attention only from 30 days left |
| Paused for takeover signals | not renewed | D4's messages |
| Agent without `identity/1` | not renewed | "upgrade the agent to renew" with the expiry |

- **Warnings:** Needs attention and the `server_cert_expiring` alert at 30 and 7 days left without a renewal, from the daily run, deduplicated.
- **The API:**
  - `servers.list` and `servers.get` gain `renewed_at` and `cert_days_left`;
  - `renewal`: `none`, `pending` with `next_issued_at`, `paused` with the reason, or `failed` with a cleaned reason kept in memory until the next attempt.
- "Renewed" is shown only after the promotion.

### D7. Master key re-key (ADR 0033)

**Command:** `serverdock admin rekey-master [--yes]`, and `--resume` (below). Console only, run as the DATA owner with the server stopped (the data-directory lock).

**Key loading in every program (review item 6).** `secretbox.Recover(dataDir, meta)` runs **before `LoadOrCreate`'s check** in every program that opens the key:
- the server;
- `admin reset`, `admin rekey-master`;
- `state restore`;
- `doctor` (read-only: it reports and does not repair);
- the ADR 0018 self-update rollback path.

It reads `meta.secretbox_key_id` (the **existing** `secretbox.KeyIDMetaKey`; no new meta key) and the files:

| Files and meta | Action |
|---|---|
| `master.key.next` exists; meta = id(`.next`) | **roll forward**: make sure `retired/<old id>.key` exists and is byte-equal to `master.key` (copy and fsync if missing; refuse if different), then rename `.next` onto `master.key` and fsync the directory; logged |
| `master.key.next` exists; meta = id(`master.key`) | **roll back**: delete `.next`; logged |
| `master.key.next` exists; meta is neither | refuse (exit 78), keep both files: "the master key files do not match this database; see docs/install.md#master-key-recovery" |
| no `.next`; meta = id(`master.key`) | normal |
| no `.next`; meta names a key in `retired/` | **a database restored from before a re-key** (a state backup, ADR 0018's pre-update snapshot, a pre-migrate copy). Exit 78: "this database is sealed with retired key <id>; run `serverdock admin rekey-master --resume` to re-seal it with the current key". Columns are never opened with a retired key at run time (item 8) |
| no `.next`; meta names neither | refuse (today's `LoadOrCreate` behaviour) |

**`rekey-master` steps:**
1. Refuse when:
   - the server runs (the lock);
   - **an ADR 0018 update trial is in progress** (its trial file exists), because the rollback would bring back a database sealed with the old key;
   - `Recover` reports anything but "normal".
2. **Check:** every registered value opens with the current key. Otherwise list the class and the count, and change nothing.
3. **Free space:** the snapshot (database size) **plus the WAL** for rewriting every sealed row (estimated as the sealed bytes plus page overhead, at least the database size) plus 10 %. Refuse with both numbers otherwise.
4. **Snapshot:** `VACUUM INTO DATA/backups/pre-rekey-<time>.db`.
5. **New key:** 32 bytes from `crypto/rand`. **Regenerate if its 4-byte id equals the current id or any file in `retired/`.** Write `master.key.next` (0600, fsync, directory fsync).
6. **Retire the old key:** copy `master.key` to `retired/<old id>.key` (0600, fsync, directory fsync). If the file exists, it must be byte-equal; otherwise refuse.
7. **One write transaction**, on a connection with **`PRAGMA synchronous=FULL`**:
   - re-seal every registered value (D8) with the new key under the same AAD;
   - set `meta.secretbox_key_id` to the new id;
   - commit.

   Then `PRAGMA wal_checkpoint(TRUNCATE)` and an fsync of the database file and its directory.
8. Rename `master.key.next` onto `master.key`, and fsync the directory.
9. Audit row `admin.rekey_master` (actor `console`; args `{old_key_id, new_key_id, rows}`; never key bytes).

**`--resume`:** for a database restored from before a re-key (the table above). It opens with the retired key named by meta, which is one of the two paths allowed to (item 8). It re-seals to the current `master.key` with steps 2–4, 7 and 9, and writes no new key.

**Honest output and guide** (review item 10). The command prints:
- how many values were re-sealed, and the retired key's id;
- **"What this protects":** a copy of the old key file taken **without** the database no longer opens future copies of the database.
- **"What it does not protect":** whoever had the old key and a copy of the database or a state archive already has those secrets. So:
  1. **rotate the secrets themselves**: registry passwords, git tokens, webhook secrets, the GitHub App's key and secrets, notification channel secrets, the S3 key, API tokens;
  2. **set up TOTP again**: `admin reset` for the admin's second factor;
  3. **S3 backups and state archives made before now still open with the retired key**: consider deleting them, and delete `DATA/backups/pre-rekey-<time>.db` once a new state backup is verified;
  4. **take a new state backup now.**

**Retired keys:**
- Deleting one is **deleting the file** `DATA/keys/retired/<id>.key`; there is no `--drop-retired` command.
- `doctor` lists each retired key, its retirement time (from the audit row) and how many recorded S3 backups were made before it. Those backups cannot be restored without the file.
- Retired keys are in `datadir.SecretPaths`; `doctor --bundle` excludes them; the state backup and archives include `retired/`.

**After a hub restore** (review item 11): the restore guide, `state restore`'s output and `doctor` say "servers whose certificates were renewed after this backup was made must be re-enrolled". They name ADR 0018's update rollback snapshot as one way this happens.

### D8. The sealed-value registry (review items 7 and 8)

- **`secretbox.Column` is extended in place** (`secretbox.go:367`) rather than adding per-package lists:
  - `Class` (the AAD prefix), `Key []string` (the row key columns), and `AAD func(row []string) string`;
  - a `Where` for key/value tables, so `meta.state_backup_mac` (AAD `meta/state_backup_mac`, `maintenance.go:34–35, 585`) is covered.
- `AdminColumns`/`AppColumns`/`Columns()` keep working for the existing start check and `admin reset`.
- **Run-time registration:**
  - Packages register their classes with `secretbox.Register(Column)` at init, next to their seal code.
  - **`Seal` refuses an AAD whose class is not registered** (`ErrUnregisteredClass`). A forgotten column therefore fails its own tests at once, instead of being missed by a re-key.
  - The S3 header class `backups/` is registered as **"not in the database"**, and the state-archive format is not a master-key seal (passphrase-derived).
- **Which key opens what** (item 8):
  - Database classes open **only with the current key**; a missed or stale column fails loudly.
  - Retired keys open only the `backups/` class (S3 headers, for restores), plus the explicit `secretbox.RekeyOpener` that only `rekey-master` and `--resume` build.
- `TestRekeyResealsEveryColumn` fills each registered value through its real code path, re-keys, and opens every value with the new key only. `TestSealRefusesUnregisteredClass`. `TestRetiredKeyOpensOnlyBackups`.

### D9. The internal CA for private names: deferred

Deferred to a later Phase 2 plan:
- **Trust cannot be delivered or checked by ServerDock.** The root must be installed on every client, and the panel could not report honest HTTPS state for those names.
- **It adds a high-value secret** (a CA key for any private name) with its own backup, rotation and name-constraint rules (not enforced by every client).
- **The need is covered today:** bring-your-own certificates (M4a) and stored certificates (ADR 0026) let an admin use their own internal CA on the local server. Caddy's internal issuer stays a hidden test option.
- It depends on **uploaded certificates on remote servers**, which plan 0031 deferred. The two belong in one plan.

The roadmap line keeps "internal CA for private names" open with a pointer here.

### D10. Footprint budget

- **No timer, goroutine or cache.** Renewal runs inside the sync entry point, called by the daily housekeeping run and by one action. The `server_renew` job kind is dropped.
- **Per renewal:** one P-256 key on the agent, one signature and about five small writes on the hub. Idle RSS: no change (S2, S3, S4).
- **Takeover signals:** a few column writes at attach time, and only when the address changed.
- **Master re-key:** console only. One row at a time in memory; the free-space check covers the WAL.
- **Binary:** ≤ +30 KB gzip on the server, ≤ +8 KB on the slim agent, measured at the end (D-G). **JS:** ≤ +900 B gzip on the `remoteServers` track (about 341 KB in total after all three plans, under the 350,000 B ceiling).

### D11. Security notes

- Keys never leave the agent. The hub decides every certificate field.
- **Renewal is no weaker than enrollment:** only over a session that authenticated with a registry-held certificate and passed the re-check, after 10 stable minutes, not while takeover signals are fresh, never after expiry.
- **Two valid serials** exist only between steps 2 and 6, for at most 7 days, for the same name; revoke clears both. Promotion is compare-and-set after the re-check.
- **Stolen keys:** renewal does not help a thief lock the owner out unnoticed. A live session replaced from another address, and the old certificate used after promotion, both raise alerts. The answer is revoke plus re-enroll.
- **Master key:**
  - console only, as the DATA owner;
  - no key byte is logged, audited, printed or sent;
  - the database never stays sealed with a retired key at run time;
  - `Seal` refuses unregistered classes;
  - the command's output states what a re-key does not protect.
- **Crash safety:** `synchronous=FULL` plus a checkpoint before the key rename. The retired copy is made before the rename. `Recover` handles every file and meta combination and refuses the ambiguous one while keeping both files.

## Steps

1. **Registry and migration.** `0020`; `Registry.IssueNext`, `Authenticate` with an unexpired next, `PromoteCAS`, the 7-day expiry, `Revoke`/`Enroll` clearing next and replaced. Tests: `TestMigration0020`, `TestNextSerialAuthenticatesUntilPromoted`, `TestUnusedNextExpiresAfter7Days`, `TestPromoteIsCompareAndSet`, `TestRevokeAndReenrollClearNext`, `TestNewNextReplacesUnused`.
2. **Hub attach.**
   - Promotion in `attachAs` after the re-check; closing the other sessions with `renewed`.
   - The takeover signals and address columns; plan 0031's serial check accepting next.
   - Tests: `TestPromotionOnlyAfterRecheck`, `TestPromotionLosesRaceToRevoke`, `TestRenewedSessionIsDisconnectedNotRevoked`, `TestSessionReplacedFromOtherAddressAlerts`, `TestReplacedSerialAfter15MinutesAlerts`, `TestAddressFlappingPausesRenewal`.
3. **Agent.**
   - The `identity_csr` and `identity_install` handlers and `identity/1`.
   - `rollForward`/`LoadIdentity` for `.next`, run in the dial loop; the dial order, file promotion and deletion rules of D3.
   - Tests: `TestInstallChecksPinNameKeyAndExpiry`, `TestInstallRefusalKeepsCurrentIdentity`, `TestNextPreferredThenPromotedOnHello`, `TestRefusedNextFallsBackImmediately` (including the back-off reset), `TestNextKeptOn503AndNetworkError`, `TestNextDeletedOnlyAfterCurrentAccepted`, `TestBothRefusedAlternates`, `TestHalfPromotionRollsForwardInDialLoop`; the allowlist pin updated.
4. **Hub flow.**
   - Renewal as the last sync step under the exclusive gate, with D1's conditions.
   - The daily run calling the sync entry and skipping busy servers; `servers.renew`.
   - Audit rows, the failure reason, the 30/7-day entries and alerts.
   - Tests (a fake enrolled agent over the real session code): `TestRenewalAtThreshold`, `TestNoRenewalAbove120Days`, `TestNoRenewalBefore10StableMinutes`, `TestDailyRenewalSkipsBusyServer`, `TestAtMostOneIssuePer24h`, `TestEachD6RowLeavesTheStatedState`, `TestExpiredCertificateNeverRenews`, `TestRenewNowRefusalsName409Reason`.
5. **Panel.** The certificate section (expiry, days left, last renewal, pending, paused or failed with the reason), Renew now, the takeover entries, and the expired state with both re-enroll paths. Tests: `web/e2e/servers.spec.ts`, axe in the eight projects, the size track.
6. **Sealed-value registry and ring.**
   - `Column` extended; `Register` and the refusal in `Seal`; registrations in each package, including `meta.state_backup_mac`.
   - The ring with the retired-key rule; `datadir.SecretPaths`; archives carrying `retired/`.
   - Tests: `TestSealRefusesUnregisteredClass`, `TestEveryExistingSealSiteRegisters` (the full server test suite runs with the refusal on), `TestRetiredKeyOpensOnlyBackups`, `TestStateArchiveCarriesRetiredKeys`.
7. **`Recover` and `admin rekey-master`.**
   - `Recover` wired before `LoadOrCreate` in all five programs.
   - The command with its refusals, free-space check, snapshot, id-collision regeneration, retired copy, `synchronous=FULL` transaction, checkpoint and rename; `--resume`; the output; doctor's retired-key list; the restore notes.
   - Tests: `TestRecoverTable` (every row), `TestRekeyResealsEveryColumn`, kill points between every step (`testhooks`) and `TestRekeyPowerLossAfterCommit` (the database file copied before the checkpoint), `TestRekeyRefusedDuringUpdateTrial`, `TestRestoredOldDatabaseNeedsResume`, `TestResumeReseals`, `TestKeyIdCollisionRegenerates`, `TestOldS3BackupRestoresAfterRekey` (MinIO, CI integration), `TestRekeyFreeSpaceIncludesWAL`, `TestRekeyNeverLogsKeyBytes`.
8. **Docs.**
   - `docs/architecture.md`: renewal, the key ring, no Background work row, footprint.
   - `docs/security.md`: rule 5, the agent-channel and master-key rows. `docs/security-evidence.md`.
   - `docs/guides/add-a-server.md`: renewal, expiry, Renew now versus revoke and re-enroll, takeover alerts.
   - `docs/install.md`: master-key recovery, `--resume`, re-key's honest scope, retired keys, re-enrolling after a restore.
   - The roadmap (internal CA deferred with D9's pointer), ADR 0027's consequence amended, ADRs 0032 and 0033 accepted after review, the changelog.
   - The binary delta (D-G).

## Test plan

- **Unit and package:** per step.
- **Integration:**
  - A real `serverdock-agent` renews against a hub with an injectable clock 250 days ahead, waits out the 10 stable minutes on a fake clock, reconnects with the new certificate, and the old one is refused afterwards (and raises the alert after 15 minutes).
  - Kill -9 the agent between 3a and 5, and between its two renames: it comes back.
  - Restore the hub's database from before the promotion: the agent falls back and deletes `.next`.
  - Re-key with MinIO holding pre-re-key backups, then restore one.
  - Restore a pre-re-key state backup: `--resume` is required and works.
- **Playwright:** step 5.
- **Manual (maintainer, a 1 GB VPS hub with one remote server):**
  1. Renew now, and watch the server reconnect within seconds; the expiry changes.
  2. Stop ServerDock, run `admin rekey-master` and read its output. Start it, sign in with TOTP, and deploy an app with secret env.
  3. Restore an S3 backup made before the re-key.
  4. Restore the pre-re-key state backup and run `--resume`.

## Reviews required

| Review | Why |
|---|---|
| `reviewer` | plan approval; every diff |
| `security` | identity ops, promotion, takeover signals, no grace, the key ring, `Seal` registration, retired-key scope, honest output (steps 1–4, 6, 7) |
| `systems` | the lock-out analysis, crash and power-loss states, `Recover`, restores (steps 1–3, 7) |
| `footprint` | confirms no timer or idle cost (steps 4, 7) |
| `accessibility` | step 5 |

## Questions for the maintainer

None blocks the plan. Defaults:
1. Renew at 120 days left, after 10 stable minutes, at most once per 24 h; no grace after expiry.
2. Master re-key is console-only with the server stopped.
3. The internal CA is deferred (D9).

## Review round 1 (2026-12-13)

| # | From | Finding | Resolution |
|---|---|---|---|
| D-E | coordinator | Cut `servers.rekey`; a plain "Renew now" without step-up | D1 trigger 2: `servers.renew` (admin, audited, not Sensitive); the threshold waived, the other conditions kept |
| D-H | coordinator | Renewal under the per-server gate; a busy server is skipped until tomorrow; a renewal-replaced session is disconnected, not revoked | D1, D2 step 4, D3, D6; `TestDailyRenewalSkipsBusyServer`, `TestRenewedSessionIsDisconnectedNotRevoked` |
| D-G | coordinator | Measure the binary delta at the end | D10, step 8 |
| 1 | security, systems, reviewer (HIGH) | Lock-out: promote after the re-check with compare-and-set; delete `.next` only after an explicit 401 and acceptance of the current certificate; keep it on 503/429/network errors; alternate; extend `rollForward`/`LoadIdentity` and run them in the dial loop; plan 0031's serial check accepts next | D3; steps 2–3. References verified: `attachAs` re-check at `hub.go:345–362`; `rollForward` at `enroll.go:229` (comment from 225) and `LoadIdentity` at 251 (the item said 225–246, which is the `rollForward` body); plan 0031 D6 item 3 already says next is accepted |
| 2 | systems, security | Renewal as the last sync step under the gate; daily run skips when busy; disconnected, not revoked | D1; plan 0031 D6 item 4 step 6. The `server_renew` job kind is dropped |
| 3 | systems | A minimum gap against a renewal loop | D1 condition 5: at most one issuance per 24 h unless promoted; `TestAtMostOneIssuePer24h` |
| 4 | security (Med-High) | Alerts for a session replaced from a different address and for a replaced certificate still trying; renew only after N stable minutes; pause on flapping | D4 (N = 10 minutes; 15 minutes after promotion for the old-certificate alert; a pause on 2+ address changes or a takeover in 24 h); D5 columns. Because renewal waits 10 stable minutes, the hello sync in practice never renews; the daily run and Renew now do, through the same sync entry point |
| 5 | security | An unused next expires | D5: 7 days; `Authenticate` refuses it, and housekeeping clears it |
| 6 | reviewer, security | Use `meta.secretbox_key_id`; recovery before `LoadOrCreate` in every program; roll back only when meta equals `master.key`'s id; handle restores; regenerate on id collision; check the retired copy | D7 `Recover` table and steps 1, 5, 6; the existing key and the check verified at `secretbox.go:112, 147–186, 167`. Revision 0's `meta.master_key_id` is removed. A re-key is refused during an ADR 0018 update trial. A restored database that names a retired key exits 78 with `--resume` |
| 7 | reviewer, security | Extend `secretbox.Column`/`Columns()`; cover `meta.state_backup_mac`; run-time registration instead of source scanning | D8 (verified `Column` at `secretbox.go:367`, `Columns()` at 404; `state_backup_mac` at `maintenance.go:34–35`, sealed at 585, written at 596–597, not in `Columns()` today) |
| 8 | security (Med) | Retired keys open only `backups/` plus restore and re-key | D8 "Which key opens what"; `TestRetiredKeyOpensOnlyBackups` |
| 9 | systems (Med) | `synchronous=FULL` or a checkpoint before the rename; relax the mismatch rule; copy to `retired/` idempotently before the rename | Both durability measures are taken (D7 step 7), and the copy is done before the rename and on roll-forward (D7 step 6 and the `Recover` table). **The relaxed rule is applied only in part:** a database whose meta names a key in `retired/` is recognised (not treated as lost), but the server does not start on it. It exits 78 and points to `rekey-master --resume`, because item 8 forbids opening database columns with a retired key at run time. Only `--resume` re-seals it |
| 10 | security, systems | Honest scope of a re-key; rotate the secrets; TOTP again; old backups; simplify `--drop-retired` | D7 "Honest output and guide"; `--drop-retired` is removed: delete the file, and `doctor` lists retired keys and the backups that need them |
| 11 | systems | Restore guide and doctor: re-enroll servers renewed after the backup; name the ADR 0018 rollback snapshot | D7 "After a hub restore"; D6 row; step 8 |
| 12 | footprint | A refused `.next` falls back at once and resets to normal back-off when the current certificate is refused too; the free-space check includes the WAL | D3 refusals and D7 step 3. **Adjusted to item 1:** a refused `.next` is not cleared before the redial; it is deleted only once the current certificate is accepted, so the "hub promoted but `hello` was lost" case cannot lock the agent out. The immediate fall-back and the back-off reset are pinned in `TestRefusedNextFallsBackImmediately` |
| 13 | reviewer | "The M10d agent", not M10c | D1 condition 2 |
