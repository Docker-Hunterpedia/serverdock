# 0023 — State archives go off the server: the same S3 target, the archive unchanged, fail closed on a weak passphrase

**Changed by [0052](0052-two-factor-at-sign-in-counts-for-the-session.md):** turning the copy off needs the signed-in session, not a fresh code.

**Status:** Accepted 2026-12-11 (plan [0020](../plans/0020-ux-polish-before-release.md), item 9; the maintainer accepted the recommended defaults, QUX-1 and QUX-2 included). It extends [ADR 0015](0015-backups.md) and does not replace it. · **Date:** 2026-12-11

**Context.**

- The daily state backup (plan 0010) writes an encrypted archive to `DATA/backups/state/`. It holds the database snapshot (every sealed secret, the S3 secret key among them), `DATA/keys` (the master key) and `DATA/pki`. Until now the archive stayed on the server it protects: a lost disk loses the archives with it.
- Database backups already go to an S3 target (ADR 0015), so the target, its sealed secret and the outbound-URL rule (`netpolicy`, https unless `allow_http`, no redirects) exist.
- An archive is encrypted to an X25519 public key derived from the backup passphrase by argon2id (an ephemeral key per archive, ECDH, HKDF-SHA256, chunked AES-256-GCM) and carries an HMAC tag made with a key derived from the same seed. The server keeps the public key and the MAC key, **sealed with the master key**.

**Decision.**

1. **Copy the archive, unchanged, to the existing S3 target** at `<prefix>serverdock-state/<name>`, inside the state backup task of the daily housekeeping job (and Back up now), after the local archive was written and verified. No new task, timer or goroutine.
2. **Do not re-encrypt.** Wrapping the file under the master key would make the copy useless exactly when the server and its master key are lost. The passphrase is the root of recovery. This closes ADR 0015's consequence "Losing the master key loses every backup" for the server's own state.
3. **A bucket-only writer cannot forge an archive** (no MAC key) and cannot read one without the passphrase. **Root on the server can forge one** (it can open the MAC key with the master key), but root on the server already owns everything the archive protects.
4. **Verify by reading it back:** `GetObject`, then compare size and SHA-256 with what was sent. A mismatch deletes the object and fails the upload. The MAC cannot be checked without the passphrase; a byte-exact copy of a file the local step already verified is enough.
5. **Retention by recorded key.** Each copy is recorded in `meta` `state_backup_remote` (newest first, at most 32 entries) with its object key, endpoint, bucket, prefix, size, SHA-256, upload time and **key fingerprint** (the first 16 hex characters of the SHA-256 of the stored public key, so the panel and the restore guide can say which passphrase a copy needs). ServerDock keeps the newest 7 tracked copies for the current target and deletes older ones by their recorded key. **It never lists the bucket and never deletes an object it did not record.**
6. **Locks are honoured.** A delete refused with 403, 409 or an object-lock error marks the entry `kept_by_bucket`: it is not retried, it does not fail the task, and the message counts it. Any other delete error is retried at the next run.
7. **A changed target is not chased.** Entries recorded for another endpoint, bucket or prefix are dropped from the list without deleting anything, and the message says how many were left behind. Counts and "local only" follow the current target.
8. **Fail closed on a weak passphrase (QUX-1).** `state.set_passphrase` records `strong` or `weak` in `meta` `state_backup_key_strength` **in the same transaction** as the key and the MAC key. Upload is refused for `weak` and for no row (a passphrase set before this change), with the warning "Off-site copies wait for a stronger backup passphrase". Local archives continue.
9. **A visible switch, on by default (QUX-2).** "Copy state backups to the S3 target" is stored as `housekeeping.set_task state_backup_upload` (an absent row means on). `set_task` is `Sensitive`: turning it off needs a fresh two-factor code and is audited. The panel says in one sentence what a copy holds and who can open it.
10. **An honest failure.** An upload failure makes the task return "Archive X written and verified on this server. Upload to S3 failed: <reason>" together with the error, so the recorded outcome is `failed`. The local archive stays. The upload shares the task's 10-minute timeout with the archive.
11. **Read scope is split.** `system.maintenance` gives every reader counts and times. The S3 location, the last error and the key fingerprints go only to a signed-in session or a token with admin scope. Attention text is generic.
12. **The upload runs in the control-plane process.** ADR 0015 put database uploads on the agent because a dump comes from `docker exec`. A state archive is a file in `DATA` on the control plane's disk and Phase 1 is one process. **Phase 2 consequence:** a remote agent never receives state archives; the control plane keeps uploading its own.
13. **Restore in v0.1.0 is manual** (`docs/guides/restore-from-s3.md`: download with any S3 tool, `serverdock state restore --rehearse`, then `serverdock state restore`). In-panel restore and `serverdock state fetch` come later. The off-site list itself comes back from the archive: it shows the copies known when that archive was made.

**Consequences.**

- Each copy in the bucket can rebuild the server, so anyone who reads the bucket **and** knows the passphrase has everything. The passphrase must be long and random and kept off the server; the guide says so, and recommends bucket versioning or object lock and a lifecycle rule.
- The same credentials write database backups and state copies, so root on the server can delete the remote copies. Object lock turns that into "kept by the bucket" rather than a failure.
- Verification doubles the transfer of each copy (a few MiB a day). Peak memory during the upload is one 8 MiB part and a 32 KiB read buffer, for seconds.
- A bucket writer could swap in an older genuine archive (rollback). The guide tells the reader to check the date and SHA-256 against the Off-site row.
- A very slow link can exceed the shared 10-minute limit; the upload is aborted and reported as "timed out".
