# 0033 — Master key re-key: a key ring where retired keys open only backups, one durable re-seal transaction, console only

**Status:** proposed with plan 0033 (M10d), **Revision 2** (review rounds 1 and 2) · **Date:** 2026-12-13 · **Builds on:** M2's `internal/secretbox` (a 4-byte key id in each ciphertext; `meta.secretbox_key_id` checked by `LoadOrCreate`), [ADR 0015](0015-backups.md), [ADR 0018](0018-self-update-handover.md) (pre-update snapshot and rollback), [ADR 0023](0023-state-archives-off-site.md)

**Context.** Every sealed value (TOTP seeds, environment versions, registry, git, webhook, GitHub App and notification secrets, stored certificate keys, the S3 secret, the state backup MAC key) is sealed under `DATA/keys/master.key`. After a suspected exposure the only option today is `admin reset --forget-app-secrets`, which deletes the secrets. S3 backup objects carry a data key wrapped by the master key in their header and cannot be rewritten. Snapshots and restores can bring back a database sealed with an older key.

**Decision.**

1. **A key ring with a narrow role for old keys.**
   - `master.key` is the only key that seals and the only one that opens database values at run time.
   - `retired/<id>.key` files open only the `backups/` class (S3 object headers) and, through an explicit opener, the re-key and `--resume` paths.
   - A database value under any other key fails loudly.
2. **The existing `meta.secretbox_key_id` names the key the database is sealed with.** No new meta key.
3. **`secretbox.Recover` runs before `LoadOrCreate`** in every program that opens the key: the server, `admin` commands, `state restore`, `doctor` (report only) and the self-update rollback path.
   - It checks first whether meta names `master.key`. If so and a `.next` exists, it rolls back: delete `.next`, and delete the retired copy of the current key only when it is byte-equal.
   - Otherwise it rolls a half re-key forward (meta names `.next`: make sure the retired copy exists and matches, then rename).
   - It refuses and keeps both files when meta names neither.
   - A database whose meta names a **retired** key (a pre-update, pre-migrate or pre-re-key snapshot copied back) stops start-up with `admin rekey-master --resume`.
     - `--resume` checks every value with that exact key, then re-seals with the current key in one transaction, and is safe to run again after a crash.
     - `state restore` offers the re-seal at once; the unattended update rollback prints the instruction.
4. **Re-key is a console command with the server stopped:** `admin rekey-master`.
   - It is refused during an ADR 0018 update trial.
   - It checks free space for the snapshot and the WAL, then takes a snapshot.
   - It writes a new key as `.next`, regenerating on a key-id collision with the current key or any retired one.
   - It copies the old key into `retired/` first.
   - It re-seals every registered value and updates `secretbox_key_id` in **one transaction with `synchronous=FULL`**, followed by a WAL checkpoint and fsync.
   - Only then does it rename the new key into place.
5. **Every sealed value is registered at run time.** `secretbox.Column` gains the class (AAD prefix), the row key and the AAD builder, and covers key/value rows such as `meta.state_backup_mac`. **`Seal` refuses an unregistered class**, so a new secret cannot be forgotten by a re-key.
6. **Honest scope.** The command and the guide say that a re-key protects future copies of the database against an old key file taken alone. It does **not** protect secrets already read with a copy of the database or an archive. They list the secrets to rotate, TOTP to set up again, and the pre-re-key backups and snapshot to consider deleting.
7. **Retired keys are deleted by deleting the file.** `doctor` lists each retired key and the recorded S3 backups that need it. There is no `--drop-retired` command.

**Consequences.**
- After a re-key, a copy of the old key opens no database value. It still opens pre-re-key S3 backups and state archives until the admin deletes those backups or the retired key.
- State backups and archives include `retired/`; a new state backup is needed after a re-key, and the command says so.
- Restoring an older database needs `rekey-master --resume` once. Earlier ServerDock versions refuse such a database through the existing key-id check, which is honest but needs the current version to repair.
- The server is down for the re-key: seconds for a typical install.
