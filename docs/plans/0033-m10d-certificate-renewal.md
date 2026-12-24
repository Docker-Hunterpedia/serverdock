# Plan 0033 — M10d: agent certificate renewal, master key re-key (internal CA deferred)

**Status:** APPROVED, **Revision 2** (round 3: reviewer, security, systems and footprint approved; round-3 notes applied in the text).
- Review round 1 is resolved (Revision 1, committed at cb9c5b5).
- Round 2: footprint and security approved; systems and the reviewer asked for changes. All round 2 items, including the optional S3, are taken; see the "Review round 2" table at the end. It builds on [plan 0031](0031-m10b-remote-operations.md) (M10b: enrolled ops, capabilities, the sync on the hello goroutine, the per-server ops gate) and [plan 0032](0032-m10c-slim-agent-and-ssh-install.md) (M10c: the slim agent, SSH re-install). It ships in the same PR at the maintainer's request.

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
- `cmd/serverdock/admin.go` (`admin reset`); the self-update rollback in `selfupdate.go`; `statecmd.go`: `state restore` replaces the database, `DATA/keys` and `DATA/pki` (124).
- Round 2:
  - `internal/hub/hub.go`: an old session of the same name is closed at once (338–344); the hello goroutine starts at 370.
  - `internal/housekeeping/housekeeping.go:240`: `TaskTimeout` is 10 minutes.
  - `go.mod:11`: hashicorp/yamux v0.1.2.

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
- **One renewal-only entry** (R0033-1): `renewIfDue(server, reason)` in `internal/deploy/serversync.go`. It does three things, on the server's current, synced session:
  1. `server_info`, for fresh capabilities and the instance id;
  2. **the ops gate taken exclusively** (`TryExclusive`). Busy means skipped;
  3. the exchange of D2.

  It is **bounded at 60 s per server**. It never lists containers or applies routes, so it is far cheaper than a full sync.
  Whoever takes the gate exclusively must close the session so that open `ForStream` log streams end (plan 0032 D5); renewal does this with its disconnect (D3).
- **Plan 0031's sync calls it as its last step** (plan 0031 D6 item 4, step 6), before the session is marked synced. There, the sync turns its own hold on the gate into the exclusive one, which succeeds only when it is the only holder.
- **Conditions** (all must hold; otherwise it is skipped and the reason recorded):
  1. The threshold is reached.
  2. The agent lists `identity/1`. Without it, the page says "this agent cannot renew; upgrade it to the M10d agent before <expiry>".
  3. **The instance is unchanged** (X0033-1): the instance id just reported equals `servers.instance_id`, and the session is not marked `instance_changed` (plan 0031 D6). A new certificate is never issued to a machine whose Docker identity changed.
  4. The session has been attached for **≥ 10 minutes** (stable). On the sync that follows `hello`, renewal therefore normally does not run.
  5. **Not paused for a confirmed takeover signal** (D4): no confirmed concurrent session (`takeover_at`) and no old-certificate signal (`old_cert_seen_at`) in the last 24 h. **An address change alone never pauses** (S1).
  6. **No issuance in the last 24 h** (`next_issued_at`), unless the previous `next` was promoted. This stops a renewal loop.
  7. Not expired (ADR 0032: no grace).
- **Triggers** (no timer of its own; no job kind):
  1. **The daily housekeeping run** (it already runs the certificate expiry task) calls `renewIfDue` for each connected, synced server past the threshold, one at a time.
     - Each call has its own 60 s bound. **The whole task stays inside the housekeeping task's existing 10-minute bound** (`housekeeping.TaskTimeout`, `housekeeping.go:240`).
     - The run records every server it skipped (busy, a condition, or not reached before the bound) with the reason, in the task's summary and on the server's `renewal` field ("skipped today: a deploy was running"). They are tried again the next day.
  2. **After a remote job's per-service resync** (S3; plan 0031 D6 item 5): when a renewal is due and was skipped today, the job's end calls `renewIfDue` once. The job no longer holds the gate, so a server that was busy at the daily run usually renews right after its deploy.
  3. **"Renew now"** (`servers.renew {name}`, D-E).
     - Mutate, admin scope, audited, and **not** step-up or Sensitive: it changes nothing a normal renewal would not.
     - It calls `renewIfDue` with the threshold waived; every other condition applies.
     - Refusals are 409s that name the condition:
       - "web1 is offline";
       - "a deploy or another operation is running on web1";
       - "web1's Docker identity changed: revoke it, or re-enroll it if you reinstalled or moved it";
       - "web1 connected 3 minutes ago: wait until it has been connected for 10 minutes";
       - "renewal is paused: a second connection for web1 was seen at <time> (see Needs attention)";
       - "a renewal was issued at <time>; it completes when web1 reconnects".
  4. The sync after `hello`, only if the session is somehow already 10 minutes old (in practice never).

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

- **The promotion commits before the hello goroutine starts** (S2, X0033-2). `attachAs` runs it synchronously after the re-check and before `drain.Go(func() { s.hello(ctx) })` (`hub.go:370`). So an agent that receives `hello`, and only then promotes its files, knows the hub has already committed the same promotion.
- **Any write error** (a busy or failing database, a context timeout) **closes the session before `hello`**. Nothing is promoted, and the agent sees a closed connection, not a 401. It keeps `.next` and redials with normal back-off: a failed write is not a refusal. `TestPromotionWriteErrorClosesBeforeHello`.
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

- **A confirmed concurrent session** (S1, R0033-2). Today `attachAs` closes an old session of the same name as soon as a new one arrives (`hub.go:338–344`). A dead connection is often still in the map: a NAT rebinding or a reboot, with yamux's keep-alive not yet expired. So "replaced from a different address" alone proves nothing.
  - **When the old session's address differs from the new one,** `attachAs` first sends it a **yamux `Ping`** (hashicorp/yamux v0.1.2 `Session.Ping`). The wait is bounded at **5 s** by closing the old session when the bound passes, which ends the ping. **The ping never runs under `h.mu`** (Z0033-1, Y1, reviewer round 3): `attachAs` reads `old` and stores the new session under the lock as today (`hub.go:325–340`), calls `h.mu.Unlock()`, and only then pings and closes `old` (before today's `old.ys.Close()` at 341–344). So `Hub.Get`, `List`, `Disconnect` and other attaches (including the local agent's `localCaller`, `cmd/serverdock/deploywiring.go:104-107`) never wait on a ping. `TestPingDoesNotHoldHubMutex`: while a ping to an old session that never answers is pending, `Hub.Get` for another name and `List()` return at once.
  - **Known gap, stated plainly (Z0033-2):** a thief who copied the key **and** `DATA/instance` and connects only while the real server is offline causes only the address-change information line, and after 10 stable minutes a daily run could renew the certificate to it. It is caught afterwards by `old_cert_seen_at` when the real agent returns with the old certificate. The guide's answer is the same: revoke, then re-enroll.
  - **The ping is answered:** two live agents hold the name at once. The hub records `takeover_at`, and **once the new session has passed its re-check** raises Needs attention and the alert `server_session_takeover` (deduplicated hourly): "two connections for web1 were live at once, from 203.0.113.7 and 198.51.100.4. If you did not run a second copy of web1's agent, revoke it and re-enroll".
  - **No answer, or an error:** the old session was dead. This is **information only**: the server page's details show "reconnected from a new address at <time>", the log line stays at Info, and there is no alert and no pause.
  - Either way the old session is then closed, as today. Only an address change pays the ping's wait of up to 5 s; a same-address reconnect does not ping.
  - `TestAddressChangeWithDeadOldSessionIsNotTakeover`, `TestLiveConcurrentSessionRaisesTakeover`.
- **"A replaced certificate of web1 is still trying to connect":** a 401 for a serial equal to `replaced_serial` more than 15 minutes after `replaced_at`. The real agent switches within seconds, so a later attempt points to a copied key. The hub records `old_cert_seen_at` and raises Needs attention plus an alert (`server_old_cert_in_use`), deduplicated hourly.
- **The pause:** automatic renewal and "Renew now" are paused for 24 h after `takeover_at` or `old_cert_seen_at`, and **only** after those confirmed signals. The hub keeps `last_addr` and `addr_changed_at` for the information line only.
- **Expiry warnings name an active pause** (R0033-2): the 30- and 7-day Needs attention entries and the `server_cert_expiring` alert say "renewal is paused since <time>: <signal>; revoke and re-enroll, or wait until <time>".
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
ALTER TABLE servers ADD COLUMN addr_changed_at  TEXT;   -- information only (S1)
ALTER TABLE servers ADD COLUMN takeover_at      TEXT;   -- a confirmed concurrent session
ALTER TABLE servers ADD COLUMN old_cert_seen_at TEXT;   -- the replaced serial presented > 15 min after promotion
CREATE UNIQUE INDEX servers_next_serial ON servers(next_serial) WHERE next_serial IS NOT NULL;
```

Rules pinned by `TestMigration0020`:
- The `next_*` columns are all NULL or all set, and only while `state = 'enrolled'`.
- `Revoke` and `Enroll` clear the `next_*`, `replaced_*`, `takeover_at` and `old_cert_seen_at` columns in the statement that changes `cert_serial`.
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
| Gate busy at the daily run, or not reached in the 10-minute task bound | skipped; tried again after the server's next remote job (S3), and the next day | the run's summary and the server's `renewal` field ("skipped today: <reason>"); Needs attention only from 30 days left |
| Promotion write fails | the session is closed before `hello`; nothing promoted; the agent keeps `.next` and redials | normal after the redial |
| Instance changed | not renewed (X0033-1) | plan 0031's instance-changed state and alert; Renew now's 409 |
| Paused after a confirmed takeover signal | not renewed for 24 h | D4's messages; the expiry warnings name the pause |
| Address changed, old session dead | renewed as normal | "reconnected from a new address" in the details only |
| Agent without `identity/1` | not renewed | "upgrade the agent to renew" with the expiry |

- **Warnings:** Needs attention and the `server_cert_expiring` alert at 30 and 7 days left without a renewal, from the daily run, deduplicated. When a pause is active they name it, its reason, and when it ends (D4).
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

It reads `meta.secretbox_key_id` (the **existing** `secretbox.KeyIDMetaKey`; no new meta key) and the files. **The rows are checked in this order. The first match wins, and meta = id(`master.key`) is always tested first** (X0033-3):

| # | Files and meta | Action |
|---|---|---|
| 1 | meta = id(`master.key`); no `.next` | normal |
| 2 | meta = id(`master.key`); `.next` exists | **roll back** (the transaction never committed). Delete `.next`. Delete `retired/<id(master.key)>.key` **only if it is byte-equal to `master.key`**: it is step 6's copy of the still-current key. A file with that name but other bytes is kept and reported. fsync the directory; logged |
| 3 | `.next` exists; meta = id(`.next`) | **roll forward**: make sure `retired/<id(master.key)>.key` exists and is byte-equal to `master.key` (copy and fsync if missing; refuse if different), then rename `.next` onto `master.key` and fsync the directory; logged |
| 4 | `.next` exists; meta is neither | refuse (exit 78), keep both files: "the master key files do not match this database; see docs/install.md#master-key-recovery" |
| 5 | no `.next`; meta names a key in `retired/` | **a database from before a re-key**: ADR 0018's pre-update snapshot, a pre-migrate copy, the pre-re-key snapshot, or a database file copied in by hand. (A `state restore` brings back the archive's own `DATA/keys`, so it normally lands on row 1.) Columns are never opened with a retired key at run time (item 8). In the server: exit 78, "this database is sealed with retired key <id>; run `serverdock admin rekey-master --resume` to re-seal it with the current key". In the restore paths: see "Restores" below |
| 6 | no `.next`; meta names neither | refuse (today's `LoadOrCreate` behaviour) |

**Restores (S4).**
- **`state restore`** (`statecmd.go`) runs `Recover` on the restored data directory before it reports success. On row 5 it says so and offers the re-seal at once: "re-seal now with the current key? [y/N]", or `--reseal` for scripts. It runs `--resume`'s code; declining leaves the honest exit-78 state.
- **The ADR 0018 self-update rollback** runs unattended, so it does not prompt. On row 5 it prints and logs the `--resume` instruction and leaves the server stopped with exit 78.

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

**`--resume`:** for a database restored from before a re-key (row 5). It opens with the retired key named by meta, which is one of the two paths allowed to (item 8). It writes no new key. The steps:
1. **Check with the retired key named in meta** (S4): every registered value must open with **that** key, not just any key in the ring. Otherwise list the class and the count, and change nothing.
2. Free space and the snapshot (steps 3–4).
3. Step 7's single `synchronous=FULL` transaction, re-sealing to the current `master.key` and setting `meta.secretbox_key_id` to its id at commit, then the checkpoint and fsync.
4. The audit row.

**A rerun after a crash is safe:**
- before the commit, meta still names the retired key and the database is unchanged, so `--resume` starts again;
- after it, `Recover` reports row 1, and `--resume` answers "nothing to resume" with exit 0.

`TestResumeCrashThenRerun` kills it before and after the commit.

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
- `doctor` lists each retired key and the time its file was kept (the file's time). Those backups cannot be restored without the file. *(Amended after review: the count of S3 backups made before each key is dropped; listing S3 from `doctor` is out of scope.)*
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
- **Takeover signals:** only when the address changed, one yamux ping to the old session (≤ 5 s wait on that attach) and a few column writes.
- **Daily run:** `renewIfDue` costs one `server_info`, one exchange and ≤ 60 s per due server, inside the existing 10-minute housekeeping task bound. It is not a full sync.
- **Master re-key:** console only. One row at a time in memory; the free-space check covers the WAL.
- **Binary:** ≤ +30 KB gzip on the server, ≤ +8 KB on the slim agent, measured at the end (D-G). **JS:** ≤ +900 B gzip on the `remoteServers` track (about 341 KB in total after all three plans, under the 350,000 B ceiling).

### D11. Security notes

- Keys never leave the agent. The hub decides every certificate field.
- **Renewal is no weaker than enrollment.** It runs only over a session that authenticated with a registry-held certificate and passed the re-check, and only:
  - with the instance unchanged;
  - after 10 stable minutes;
  - not within 24 h of a confirmed takeover signal;
  - never after expiry.
- **Two valid serials** exist only between steps 2 and 6, for at most 7 days, for the same name; revoke clears both. Promotion is compare-and-set after the re-check and commits before `hello`. A failed write closes the session.
- **Stolen keys:** renewal does not help a thief lock the owner out unnoticed.
  - A confirmed concurrent session (the old one answered a ping) and the old certificate used after promotion both raise alerts and pause renewal.
  - An address change with a dead old session is information only, so ordinary reconnects do not raise false alarms.
  - The answer is revoke plus re-enroll.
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
   - Promotion in `attachAs` after the re-check and before the hello goroutine; a write error closes the session; closing the other sessions with `renewed`.
   - The ping of an old session from another address; the takeover signals and their pause; the information-only address line; plan 0031's serial check accepting next.
   - Tests: `TestPromotionOnlyAfterRecheck`, `TestPromotionCommitsBeforeHello`, `TestPromotionWriteErrorClosesBeforeHello`, `TestPromotionLosesRaceToRevoke`, `TestRenewedSessionIsDisconnectedNotRevoked`, `TestLiveConcurrentSessionRaisesTakeover`, `TestAddressChangeWithDeadOldSessionIsNotTakeover`, `TestPingBoundedAtFiveSeconds`, `TestReplacedSerialAfter15MinutesAlerts`, `TestPauseOnlyAfterConfirmedSignal`.
3. **Agent.**
   - The `identity_csr` and `identity_install` handlers and `identity/1`.
   - `rollForward`/`LoadIdentity` for `.next`, run in the dial loop; the dial order, file promotion and deletion rules of D3.
   - Tests: `TestInstallChecksPinNameKeyAndExpiry`, `TestInstallRefusalKeepsCurrentIdentity`, `TestNextPreferredThenPromotedOnHello`, `TestRefusedNextFallsBackImmediately` (including the back-off reset), `TestNextKeptOn503AndNetworkError`, `TestNextDeletedOnlyAfterCurrentAccepted`, `TestBothRefusedAlternates`, `TestHalfPromotionRollsForwardInDialLoop`; the allowlist pin updated.
4. **Hub flow.**
   - `renewIfDue` (`server_info`, the exclusive gate, the exchange; 60 s bound) with D1's conditions, called by the sync's last step, the daily run, the post-job resync and `servers.renew`.
   - The daily run's per-server and total bounds and its skipped list.
   - Audit rows, the failure reason, the 30/7-day entries and alerts naming an active pause.
   - Tests (a fake enrolled agent over the real session code): `TestRenewalAtThreshold`, `TestNoRenewalAbove120Days`, `TestNoRenewalBefore10StableMinutes`, `TestNoRenewalWhenInstanceChanged`, `TestDailyRenewalSkipsBusyServer`, `TestDailyRenewalIsNotAFullSync`, `TestDailyRenewalPerServerAndTotalBounds` (a hanging agent is skipped after 60 s; the rest are recorded as not reached when the task bound ends), `TestPostJobResyncTriesSkippedRenewal`, `TestAtMostOneIssuePer24h`, `TestEachD6RowLeavesTheStatedState`, `TestExpiredCertificateNeverRenews`, `TestRenewNowRefusalsName409Reason`, `TestExpiryWarningNamesActivePause`.
5. **Panel.** The certificate section (expiry, days left, last renewal, pending, paused or failed with the reason), Renew now, the takeover entries, and the expired state with both re-enroll paths. Tests: `web/e2e/servers.spec.ts`, axe in the eight projects, the size track.
6. **Sealed-value registry and ring.**
   - `Column` extended; `Register` and the refusal in `Seal`; registrations in each package, including `meta.state_backup_mac`.
   - The ring with the retired-key rule; `datadir.SecretPaths`; archives carrying `retired/`.
   - Tests: `TestSealRefusesUnregisteredClass`, `TestEveryExistingSealSiteRegisters` (the full server test suite runs with the refusal on), `TestRetiredKeyOpensOnlyBackups`, `TestStateArchiveCarriesRetiredKeys`.
7. **`Recover` and `admin rekey-master`.**
   - `Recover` wired before `LoadOrCreate` in all five programs.
   - The command with its refusals, free-space check, snapshot, id-collision regeneration, retired copy, `synchronous=FULL` transaction, checkpoint and rename; `--resume`; the output; doctor's retired-key list; the restore notes.
   - Tests: `TestRecoverTable` (every row), `TestRekeyResealsEveryColumn`, kill points between every step (`testhooks`) and `TestRekeyPowerLossAfterCommit` (the database file copied before the checkpoint), `TestRekeyRefusedDuringUpdateTrial`, `TestRestoredOldDatabaseNeedsResume`, `TestResumeReseals`, `TestResumeChecksWithMetaNamedKey`, `TestResumeCrashThenRerun`, `TestStateRestoreOffersReseal`, `TestUpdateRollbackPrintsResume`, `TestRecoverRollbackDeletesByteEqualRetiredCopy`, `TestRecoverChecksCurrentKeyFirst`, `TestKeyIdCollisionRegenerates`, `TestOldS3BackupRestoresAfterRekey` (MinIO, CI integration), `TestRekeyFreeSpaceIncludesWAL`, `TestRekeyNeverLogsKeyBytes`.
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
  - Copy the pre-re-key snapshot over the database (as the ADR 0018 rollback would). The server refuses with the `--resume` text; `--resume` works; killing it mid-way and running it again works.
  - Two agents with the same identity connect from two addresses: the takeover alert and the pause. One agent reconnects from a new address after its old connection died: no alert.
- **Playwright:** step 5.
- **Manual (maintainer, a 1 GB VPS hub with one remote server):**
  1. Renew now, and watch the server reconnect within seconds; the expiry changes.
  2. Stop ServerDock, run `admin rekey-master` and read its output. Start it, sign in with TOTP, and deploy an app with secret env.
  3. Restore an S3 backup made before the re-key.
  4. Stop ServerDock, copy the pre-re-key snapshot over the database, start it (refused with the `--resume` text), and run `--resume`.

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

## Review round 2 (2026-12-13)

Verdicts: footprint and security approved; systems and the reviewer asked for changes. References were checked against the code.

| # | From | Finding | Resolution |
|---|---|---|---|
| S1 | systems (medium) | Ping the old session (about 5 s) before calling a takeover; an address change alone is information only; pause only on a confirmed concurrent session or the old-certificate signal | D4: a yamux `Ping` (hashicorp/yamux v0.1.2, `go.mod:11`) to an old session from another address, bounded at 5 s by closing it. An answer means `takeover_at` plus the alert; no answer means an information line only. The pause is only on `takeover_at` or `old_cert_seen_at`. D5: `addr_changes_24h` removed, `old_cert_seen_at` added. `TestAddressChangeWithDeadOldSessionIsNotTakeover`. Verified that `attachAs` today closes the old session at once (`hub.go:338–344`); the ping goes before that close |
| S2 | systems | The compare-and-set commits before `hello`; any write error closes the session, and is not counted as a refusal | D3 hub bullets: synchronous before `drain.Go(… s.hello …)` at `hub.go:370`; `TestPromotionWriteErrorClosesBeforeHello`, `TestPromotionCommitsBeforeHello` |
| S3 | systems (optional; coordinator: yes) | The post-job resync also tries a due, skipped renewal | D1 trigger 2 (renewal-only entry); plan 0031 D6 item 5 points to it; `TestPostJobResyncTriesSkippedRenewal` |
| S4 | systems | Restore commands detect a retired-key database and offer the re-seal; `--resume` checks with the key named in meta; a rerun after a crash is safe | D7 "Restores" (`state restore` offers it, or `--reseal`; the unattended ADR 0018 rollback prints the instruction) and `--resume`. `TestResumeCrashThenRerun`, `TestResumeChecksWithMetaNamedKey`, `TestStateRestoreOffersReseal`. Note: `state restore` replaces `DATA/keys` too (`statecmd.go:124`), so it normally lands on `Recover` row 1. The plan's examples of row 5, the integration test and manual check 4 now use the pre-re-key or pre-update snapshot instead of a state backup |
| X0033-1 | security | An explicit "instance unchanged" renewal condition and 409 text | D1 condition 3; Renew now's 409; D6 row; `TestNoRenewalWhenInstanceChanged` |
| X0033-2 | security | Same as S2 | As S2 |
| X0033-3 | security | `Recover`'s rollback deletes a byte-equal retired copy; check meta = id(`master.key`) first | D7: the ordered `Recover` table (rows 1–2 first); row 2 deletes `retired/<id>.key` only when byte-equal to `master.key`; `TestRecoverRollbackDeletesByteEqualRetiredCopy`, `TestRecoverChecksCurrentKeyFirst` |
| R0033-1 | reviewer | The daily renewal uses a renewal-only entry (`server_info`, exclusive gate, exchange) with a per-server bound (60 s) and a total bound inside the housekeeping budget; record skipped servers | D1: `renewIfDue`; 60 s per server; inside `housekeeping.TaskTimeout` (10 minutes, verified at `housekeeping.go:240`); skipped servers in the summary and the `renewal` field; `TestDailyRenewalIsNotAFullSync`, `TestDailyRenewalPerServerAndTotalBounds` |
| R0033-2 | reviewer | Same as S1; the expiry warnings name an active pause and its reason | D4 and D6 warnings; `TestExpiryWarningNamesActivePause` |

## Review round 3

Reviewer, security and systems approved Revision 2; footprint approved in round 2. The non-blocking notes are applied in the text: Y1/Z0033-1 (ping after `h.mu.Unlock()`), Y2 (sync cancelled from the drain goroutine, no `context.AfterFunc`), Y3 ("upgrading" window 8 min), Z0032-1 (stage B token content check and `cd -P` removal), Z0033-2 (known gap stated).

## Amendments after review (2026-12-13, fix pass on commits 302f5a2..01fe4dc)

The five reviews of the implementation asked for changes. What changed in the plan:

- **`renewInSync` is removed.** Renewal has three triggers, not four: the daily run, the end of a remote job (one retry of a renewal the daily run skipped; it never restarts the 24 hour window of that skip), and "Renew now". It is no longer the last step of a sync. A refusal never replaces a recorded failure with a weaker "skipped" reason.
- **`state restore --reseal` and its prompt are dropped.** `state restore` prints the `admin rekey-master --resume` instruction when the restored database names a retired key (row 5), and says that servers renewed after the archive was made must be re-enrolled on every path. It copies the master key it replaces, and the replaced directory's retired keys, into `DATA/keys/retired/`, so S3 backups made with them still open.
- **`next_base_serial` (migration 0020, amended in place; it is unreleased).** A next certificate is issued over the current serial the renewing session holds. `IssueNext` takes that serial and, inside its transaction, requires `cert_serial` to equal it, the row to be enrolled and renewal not to be paused. `AuthenticateCert` accepts a next only while `cert_serial` still equals its base, and `PromoteCAS` requires the same. The column is all-or-none with the other `next_*` columns.
- **Durability.** The promotion and the issue commit with `synchronous=FULL` (`Store.WriteTxDurable`), before the agent is told or the session is released.
- **The session is closed after an issue**, whatever the install answered (by session, not by name). A timeout or a broken connection says the agent "may not have taken" the certificate; only an answer from the agent says it "did not take" it.
- **`NewCSR` never deletes a complete `.next` pair**: it refuses the request while one exists.
- **Seal registry per column.** `Seal` accepts an AAD only when a registered column has its class and shape; `meta` only `state_backup_mac`. `TestEveryExistingSealSiteRegisters` runs in each seal site's package. `TestOldS3BackupRestoresAfterRekey` (`-tags integration`, `internal/backup`, run by the CI integration job) is a release blocker.
- **Re-key audit and recovery.** The outcome row carries `{old_key_id, new_key_id, rows}` with actor `system/console`. A failure after the commit says the database is re-sealed and that `keys/master.key.next` holds the new key. A hook sits between COMMIT and the checkpoint. `Recover` still finishes a committed re-key when `master.key` is unreadable, removes half-written key copies, and a transient I/O error on it is not exit 78.
- **D7 `doctor`**: see the amended line in D7 above (no S3 count).

## Known limits

- With a hub database that cannot be written, an agent that holds a `.next` pair and dials with it stays offline: the promotion cannot be recorded, so the session is closed before `hello`. This is by design (a promotion is never assumed); it ends when the database is writable again, or the agent falls back after a refusal of the next certificate.
