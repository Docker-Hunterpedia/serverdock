# Plan 0033 — M10d: agent certificate renewal and re-key, master key re-key (internal CA deferred)

**Status:** DRAFT, revision 0, not yet reviewed. It builds on [plan 0031](0031-m10b-remote-operations.md) (M10b: enrolled ops, capabilities, sync) and [plan 0032](0032-m10c-slim-agent-and-ssh-install.md) (M10c: the slim agent, SSH re-install). It ships in the same PR at the maintainer's request (coordinator, 2026-12-13).

**Author:** planner (AI) · **Date:** 2026-12-13

**Roadmap:** Phase 2, "Master key re-key; agent cert renewal/revocation; internal CA for private names; per-project alert routing". This plan does the first two, defers the internal CA (D9, with the reason), and leaves per-project alert routing to a later plan (not part of M10d).

**Binding inputs:** `CLAUDE.md`; [ADR 0009](../decisions/0009-agent-channel-tls.md) (hub CA; agents never open streams); [ADR 0027](../decisions/0027-server-enrollment.md) (P-256 key on the agent, 1-year certificate, the registry is the truth, re-enroll is a takeover); [ADR 0030](../decisions/0030-remote-servers-run-their-own-apps.md) (enrolled ops, capabilities, sync); [ADR 0031](../decisions/0031-agent-distribution-ssh-install-and-upgrades.md) (SSH re-install as repair); [ADR 0015](../decisions/0015-backups.md) and [ADR 0023](../decisions/0023-state-archives-off-site.md) (what the master key protects off the server); `docs/security.md` rule 5. **This plan proposes [ADR 0032](../decisions/0032-agent-certificate-renewal.md) and [ADR 0033](../decisions/0033-master-key-ring-and-rekey.md).**

**Code read:** `internal/pki/agentcert.go` (`AgentLifetime` 365 days, `SignAgent` ignores the CSR subject, `NewAgentKey`), `internal/servers` (`Authenticate(name, serial, sha)`, `Revoke`, `Enroll`), `internal/hub/identity.go` (`stillValid`), `internal/agent/enroll.go` (the `.new` files and roll-forward); `internal/secretbox/secretbox.go` (key id in each ciphertext, `ErrWrongKey`) and its 14 `Seal` call sites (auth, env, registries, git tokens, webhooks, GitHub App, notification channels, stored certificates, the S3 target, the backup data keys in S3 object headers); `cmd/serverdock/admin.go` (`admin reset`, the console-with-the-server-stopped pattern).

## Goal

An enrolled server's certificate is renewed with a fresh key long before it expires, with no admin action, and the panel says when it happened. An admin can re-key a server or ServerDock's master key after a suspected exposure. Any interruption leaves a state that the panel or the console describes truthfully and that the next run repairs.

## Out of scope

| Not in M10d | Why | Where |
|---|---|---|
| **An internal CA for private names** | D9 | a later Phase 2 plan |
| Uploaded certificates on remote servers | depends on the same later plan | later Phase 2 |
| Rotating the hub CA (10-year life) or its key | every agent must pin a new fingerprint; needs a two-CA trust window | its own plan before year 9 of an install |
| A grace period for an expired agent certificate | ADR 0032 decision 4 | never |
| An online master key re-key (server running) | ADR 0033 decision 2 | not planned |
| Rewriting S3 backup objects under the new master key | objects are immutable there | not planned; the retired key opens them |
| Per-project alert routing | not part of M10d | a later plan |

## Decisions

### D1. When the hub renews (ADR 0032 decision 1)

- **Threshold:** `cert_not_after − now ≤ 120 days`, judged on the hub's clock.
- **Triggers** (no timer of its own):
  1. the M10b `server_sync` job, after `server_info`, on every connect;
  2. the daily housekeeping job, which already runs the certificate expiry task. It queues a `server_renew` job (system kind, lock key `server:<name>`, at most one queued per server) for each connected server over the threshold;
  3. `servers.rekey {name}` (D6), at once, whatever the expiry.
- Renewal needs the server connected, synced and listing `identity/1`. If it lists no such capability (an M10b agent), the server page says "this agent cannot renew; upgrade it (M10c) before <expiry>".
- **One renewal at a time per server.** It runs under the M10b per-server sync mutex, so a sync and a renewal never interleave.

### D2. The renewal exchange

| Step | Who | What | Limits |
|---|---|---|---|
| 1 | hub → agent | **`identity_csr`** `{}` (EnrolledOK, capability `identity/1`) | timeout 10 s; result ≤ 2 KiB: `{csr}` (one PEM block) |
| 1a | agent | makes a new P-256 key, writes `identity/agent.key.next` (0600, `O_EXCL|O_NOFOLLOW`; an older `.next` pair is removed first), builds the CSR | the key never leaves the agent |
| 2 | hub | checks the CSR (`pki.CheckCSR`: one block, P-256, valid signature); signs with `SignAgent(csr, session name)` (the CSR's subject is ignored); **in one transaction** writes `next_serial`, `next_sha256`, `next_not_after`, `next_issued_at` (replacing an unused next) and the intent audit row `servers.renew` (actor `system`, or the admin for a re-key; args `{serial, sha256, not_after}`) | one ECDSA signature |
| 3 | hub → agent | **`identity_install`** `{certificate, ca}` (EnrolledOK, `identity/1`) | timeout 10 s; request ≤ 8 KiB |
| 3a | agent | verifies: chain to the **pinned** CA only (not the `ca` field, which is only compared to the pin), `clientAuth` only, the agent role URI and its **own current name**, the public key equals `agent.key.next`'s, `NotAfter` later than the current certificate's. Writes `agent.crt.next` (0600). Answers `{ok}` | refuses with `invalid` and deletes nothing current |
| 4 | hub | outcome audit row; `Hub.Disconnect(name)` | |
| 5 | agent | the dial loop prefers a complete `.next` pair. When the hub accepts it (the WebSocket upgrade succeeds), it renames `.next` into place (key, then certificate; the M10a roll-forward finishes a half rename at start) | |
| 6 | hub | `Authenticate` accepts the current or the next serial. A connection with the next serial **promotes** it in one transaction (`cert_serial` ← `next_serial`, next cleared, `renewed_at` set), then `Disconnect`s any other session of that name | one indexed write |

Neither op carries a secret. They are added to plan 0031's pinned `EnrolledOK` allowlist after security review.

### D3. Data model: migration `0020_server_cert_renewal.sql`

```sql
ALTER TABLE servers ADD COLUMN next_serial    TEXT;
ALTER TABLE servers ADD COLUMN next_sha256    TEXT;
ALTER TABLE servers ADD COLUMN next_not_after TEXT;
ALTER TABLE servers ADD COLUMN next_issued_at TEXT;
ALTER TABLE servers ADD COLUMN renewed_at     TEXT;
CREATE UNIQUE INDEX servers_next_serial ON servers(next_serial) WHERE next_serial IS NOT NULL;
```

Rules kept in code and pinned by `TestMigration0020`: the next columns are all NULL or all set; they can be set only while `state = 'enrolled'`; `Revoke` and `Enroll` (a re-enrollment) clear them in the same statement that changes `cert_serial`. The 0018 table checks are not rewritten (no table rebuild); `servers.Registry` is the only writer, as today.

### D4. Expired, offline and other failures (ADR 0032 decisions 3 and 4)

| Event | Result | Shown |
|---|---|---|
| Disconnect after step 1 (CSR made, nothing signed) | the agent has a `.next` key with no certificate; the next renewal replaces it | nothing to show; the renewal runs again at the next sync |
| Disconnect after step 2 (signed, not installed) | the registry has an unused `next`; the next renewal replaces it | "Renewal started, not finished (it is retried when web1 reconnects)" |
| Install's answer lost after step 3a | the agent has the `.next` pair and the hub has `next`: the next dial uses it and is promoted | normal |
| The hub refuses the `.next` certificate (the hub was restored from an older backup, or the server was re-enrolled meanwhile) | the agent deletes `.next` and dials again **at once** with its current certificate (not M10a's 10-minute wait, which applies only to the current certificate) | the renewal runs again at the sync |
| Both refused | M10a behaviour: "re-enroll this server" | Revoked or "certificate refused" |
| Hub restart between steps | the registry's `next` survives; same as the rows above | |
| Revoke or re-enroll during a renewal | both serials are cleared in the same statement; step 3 or 6 then fails `ErrRevoked` | Revoked, or the new enrollment |
| Agent disk full or files not writable at 1a or 3a | the op fails `invalid` with the reason; current files are untouched | "Renewal failed on web1: <reason>"; Needs attention; retried at the next sync or daily |
| **Server offline past `cert_not_after`** | the hub refuses the certificate (at the hub's clock); the agent stops with exit 78 at its next start (M10a). No renewal is possible (ADR 0032 decision 4) | "Certificate expired on <date>: re-enroll it" with the two re-enroll paths (`servers.add` with re-enroll and the printed command, or `servers install … --force` from M10c) |
| Hub clock ahead or behind | the hub signs `NotBefore = now − 5 min`; a slow agent clock is handled by M10a's start-time check; the clock offset warning (M10b) explains an odd expiry | |
| Agent without `identity/1` | no renewal | "upgrade the agent to renew" with the expiry |

**Warnings and alerts:** Needs attention when 30 days or less are left and the certificate was not renewed (the server is offline or cannot renew), and again at 7 days. A `server_cert_expiring` alert at those two points comes from the daily housekeeping run, deduplicated as M8 alerts are. The Servers list shows the expiry date and the last renewal.

### D5. Hub-side honesty

- `servers.list` and `servers.get` gain `renewed_at`, `renewal` (`none`, `pending` with `next_issued_at`, or `failed` with a cleaned reason kept in memory until the next attempt) and `cert_days_left`.
- "Renewed" is shown only after the promotion in step 6. Steps 1 to 5 alone show "pending".

### D6. Re-keying a server

`servers.rekey {name}` (mutate, admin scope, SessionOnly, Sensitive: it changes the server's credential; not destructive, because the old certificate keeps working until the new one connects). It runs D2 at once and answers when step 4 has finished: `{renewed: false, pending: true}`, which the page turns into "Re-key sent; it completes when web1 reconnects (seconds)". With the server offline it answers 409 "web1 is offline: re-key when it reconnects, or re-enroll it". A suspected stolen agent key is handled by **revoke plus re-enroll**; the guide says so, because a re-key run over a session the thief may hold does not lock the thief out.

### D7. Master key re-key (ADR 0033)

**Command:** `serverdock admin rekey-master [--yes]` (console only, the server stopped, opened as the DATA owner like `admin reset`; "stop ServerDock first" otherwise).

1. Load the current key and the retired keys; refuse if any sealed row cannot be opened (it lists the table and the count, and changes nothing).
2. Take a snapshot (`VACUUM INTO` `DATA/backups/pre-rekey-<time>.db`, the pre-migrate backup's rules for free space).
3. Make a 32-byte key from `crypto/rand`; write `DATA/keys/master.key.next` (0600, fsync, directory fsync).
4. **One write transaction:** for every row of every registered sealed column (`secretbox.Columns`, D8), open it with the ring, seal it with the new key under the same AAD, and update it; then insert or replace `meta.master_key_id` (hex of the new key id); then commit.
5. Copy the old key to `DATA/keys/retired/<old id>.key` (0600, fsync), rename `master.key.next` to `master.key`, and fsync the directory.
6. Audit rows `admin.rekey_master` (actor `system`/`console`, args `{old_key_id, new_key_id, rows}`, never key bytes). Print: the rows re-sealed, the retired key's id, "take a new state backup now", and "S3 backups made before now open with the retired key (`--drop-retired` removes it)".

**Start-up rules** (the server and every console command that opens the box):
- `master.key.next` exists and `meta.master_key_id` equals its id: finish step 5 (roll forward) and log it.
- `master.key.next` exists and the meta id is not its id: the transaction never committed, so delete `.next` (roll back) and log it.
- `meta.master_key_id` is set and the loaded `master.key` has another id (with no `.next` to explain it): refuse to start (exit 78) with "the master key does not match this database (it expects key <id>): restore DATA/keys from the same backup as the database". This is checked before the database is used.
- No `meta.master_key_id` (never re-keyed): today's behaviour.

**`--drop-retired <id>`:** lists how many backup rows were created before that key was retired (backup runs record their time; the re-key time is in the audit row), asks for the id typed again (or `--yes` with `--confirm <id>`), then deletes the file. Without the key, those S3 backups cannot be restored; the prompt says so.

**What is not re-sealed:** S3 backup objects (their header's wrapped data key keeps the old key id; the ring opens it); state archives (sealed with the passphrase-derived key, not the master key; they contain `DATA/keys` including `retired/`).

### D8. The sealed-column registry

`secretbox.Columns` lists `{table, key columns, column, AAD builder}` for every sealed database value. Each package that seals adds its entries next to its code. `TestEverySealSiteIsRegistered` scans the non-test sources for `Seal(` and the AAD prefix each passes, and fails for a prefix the list does not cover. The S3 header AAD (`backups/…`) and the state-archive formats are listed as "not in the database" exceptions with the reason. `TestRekeyResealsEveryColumn` fills each registered column through its real code path, re-keys, and opens every value with the new key only.

### D9. The internal CA for private names: deferred

Deferred to a later Phase 2 plan, for these reasons:
- **Trust cannot be delivered or checked by ServerDock.** A private CA is useful only once its root is installed on every browser, phone and client that visits the names. ServerDock can neither do that nor tell whether it was done, so the panel could not report honest HTTPS state for those names.
- **It adds a high-value secret** (a CA key that can issue for any private name), with its own backup, rotation and constraint rules (name constraints, which not every client enforces).
- **The need is covered today:** bring-your-own certificates per domain (M4a) and stored certificates (ADR 0026) let an admin use their own internal CA for private names on the local server. Caddy's internal issuer stays a hidden test option (`--tls-issuer internal`).
- It depends on a design for **uploaded certificates on remote servers**, which plan 0031 also deferred. The two belong in one plan.

The roadmap line keeps "internal CA for private names" open with a pointer to this section.

### D10. Footprint budget

- **No timer, goroutine or cache.** Renewal runs inside the existing sync job, the daily housekeeping job and one action. A `server_renew` row is queued at most once a day per server that needs one.
- Per renewal: one P-256 key on the agent, one signature on the hub, about four small writes. Idle RSS: no change (S2, S3, S4).
- Master re-key: console only. Transient memory is one row at a time and is never held across the table.
- Binary: ≤ +30 KB gzip on the server, ≤ +8 KB on the slim agent. JS: ≤ +900 B gzip on the `servers` track (the certificate section, Re-key, the states).

### D11. Security notes

- **Keys never leave the agent.** The hub decides every certificate field, so a compromised agent cannot rename itself or widen its role through renewal.
- **Renewal is no weaker than enrollment.** It runs only over a session that authenticated with the current, registry-held certificate and passed the per-op re-check. An expired certificate never renews.
- **Two valid serials** exist only between steps 2 and 6, both for the same name, both registry-held; revoke clears both.
- **`servers.rekey`** is admin, session-only and Sensitive (fresh 2FA). Revoke plus re-enroll remains the answer to a stolen key (D6).
- **Master key:** re-key needs console access as the DATA owner (root-equivalent anyway). No key byte is ever logged, audited, printed or sent. The pre-re-key snapshot holds old ciphertexts only (no key). The guide says to delete it once the new state backup is verified. Retired keys stay as sensitive as the current one, and are listed in `datadir.SecretPaths`; `doctor --bundle` excludes them.
- **A partial re-key** can never leave a database that no key opens: the database commit and the key file rename are ordered, and start-up repairs either side (D7).

## Steps

1. **Registry and migration.** `0020_server_cert_renewal.sql`; `Registry.IssueNext`, `Authenticate` with the next serial, `Promote`, and `Revoke`/`Enroll` clearing next. Tests: `TestMigration0020`, `TestNextSerialAuthenticatesUntilPromoted`, `TestPromoteClosesOldSession` (with the hub), `TestRevokeAndReenrollClearNext`, `TestNewNextReplacesUnused`.
2. **Agent side.** The `identity_csr` and `identity_install` handlers and the `identity/1` capability; the dial loop preferring `.next`, promoting after acceptance, and falling back at once on refusal; roll-forward of a half promotion. Tests: `TestInstallChecksPinNameKeyAndExpiry`, `TestInstallRefusalKeepsCurrentIdentity`, `TestNextPreferredThenPromoted`, `TestRefusedNextFallsBackImmediately`, `TestHalfPromotionRollsForward`, the allowlist pin updated.
3. **Hub flow.** The renewal inside `server_sync`, the `server_renew` job from housekeeping, `servers.rekey`, audit rows, the in-memory failure reason, the 30/7-day Needs attention entries and alert. Tests (fake enrolled agent over the real session code): `TestRenewalAtThreshold`, `TestNoRenewalAbove120Days`, `TestEachD4RowLeavesTheStatedState` (one subtest per row), `TestExpiredCertificateNeverRenews`, `TestRekeyNeedsFreshTwoFactor`, `TestRekeyOfflineIs409`.
4. **Panel.** The certificate section on the server page (expiry, days left, last renewal, pending or failed with the reason), Re-key with its dialog, and the expired state with the two re-enroll paths. Tests: `web/e2e/servers.spec.ts` additions and axe in the eight projects; the size track.
5. **Key ring.** `secretbox` opening by key id from the ring, `secretbox.Columns`, the registrations in each package, `TestEverySealSiteIsRegistered`; `datadir.SecretPaths` and the state archive include `retired/`. Tests: `TestRingOpensRetiredAndSealsWithCurrentOnly`, `TestStateArchiveCarriesRetiredKeys`.
6. **`admin rekey-master`.** The command, the snapshot, the transaction, the key file order, the start-up roll-forward and roll-back, the mismatch refusal, `--drop-retired`. Tests: `TestRekeyResealsEveryColumn`, `TestRekeyCrashBeforeCommitRollsBack`, `TestRekeyCrashAfterCommitRollsForward` (`testhooks` kill points between each step), `TestKeyMismatchRefusesStart`, `TestOldS3BackupRestoresAfterRekey` (a MinIO integration test, CI `integration` job), `TestDropRetiredNeedsTypedId`, `TestRekeyNeverLogsKeyBytes` (sentinel).
7. **Docs.** `docs/architecture.md` (renewal in the remote servers section, the key ring in the secrets section, no Background work row since no timer is added, the footprint line), `docs/security.md` (rule 5, agent-channel rows, the master key asset row), `docs/security-evidence.md`, `docs/guides/add-a-server.md` (renewal, expiry, re-key versus revoke), `docs/install.md` (recovery: re-key and the retired keys), the roadmap line (renewal and re-key built; internal CA deferred with D9's pointer), ADR 0027's consequence amended, ADRs 0032 and 0033 accepted after review, the changelog.

## Test plan

- **Unit and package tests:** per step above.
- **Integration:** a real `serverdock-agent` process renews against a hub whose clock is set 250 days ahead (an injectable clock in the hub only), reconnects with the new certificate, and the old one is refused afterwards. Kill -9 the agent between steps 3a and 5 and check that it comes back on `.next`. Re-key with MinIO holding pre-re-key backups, then restore one.
- **Playwright:** step 4.
- **Manual (maintainer, 1 GB VPS hub with one remote server):** Re-key from the panel and watch the server reconnect within seconds; `servers list` shows the new expiry. Stop ServerDock, run `admin rekey-master`, start, sign in with TOTP (re-sealed), deploy an app with secret env (re-sealed), restore an S3 backup made before the re-key.

## Reviews required

| Review | Why |
|---|---|
| `reviewer` | plan approval; every diff |
| `security` | identity ops, two-serial window, no-grace rule, master key handling and the sealed-column coverage (steps 1–3, 5, 6) |
| `systems` | interrupted renewal and re-key states, start-up repair, hub restore from backup (steps 1–3, 6) |
| `footprint` | confirms no timer or idle cost (steps 3, 6) |
| `accessibility` | step 4 |

## Questions for the maintainer

None blocks the plan. Defaults chosen:
1. Renew at 120 days left; no grace after expiry (ADR 0032).
2. Master re-key is console-only with the server stopped (ADR 0033).
3. The internal CA is deferred (D9) to the plan that also brings uploaded certificates to remote servers.
