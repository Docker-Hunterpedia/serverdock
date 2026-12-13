# 0033 — Master key re-key: a key ring with retired keys, one re-seal transaction, console only

**Status:** proposed with plan 0033 (M10d) · **Date:** 2026-12-13 · **Builds on:** M2's `internal/secretbox` (each ciphertext carries a 4-byte key id), [ADR 0015](0015-backups.md) (backups), [ADR 0023](0023-state-archives-off-site.md) (state archives)

**Context.** Every sealed value (TOTP seeds, app environment versions, registry passwords, git tokens, webhook secrets, the GitHub App key, notification secrets, stored certificate keys, the S3 secret) is sealed under `DATA/keys/master.key`. Today there is no way to change that key after a suspected exposure (a copied data directory, a leaked state archive and its passphrase) other than `admin reset --forget-app-secrets`, which deletes the secrets. Database backups on S3 also carry a data key wrapped by the master key in each object's header, and those objects cannot be rewritten in place.

**Decision.**

1. **A key ring.** `DATA/keys/master.key` is the current key, the only one that seals. `DATA/keys/retired/<key id>.key` (0600, in a 0700 directory) are earlier keys, used only to open. `secretbox` picks the opening key by the key id in the ciphertext header, which every ciphertext already carries.
2. **Re-key is a console command with the server stopped:** `serverdock admin rekey-master`. It takes a pre-re-key snapshot, writes the new key as `master.key.next`, and in **one write transaction** re-seals every registered sealed column and records `meta.master_key_id`. Only after the commit does it retire the old key and rename the new one into place. Start-up rolls a half-finished re-key forward (the database names the new key) or back (it does not). The running server holds the database lock, and an online re-key would have to stop every writer anyway.
3. **Every sealed column is registered** in one list (`table`, row key, column, AAD), and a test fails when a `Seal` call site's AAD prefix is not in it. So a new secret column cannot be forgotten by a re-key.
4. **S3 backup objects are not rewritten.** Their headers keep the old key id; the retired key opens them. A retired key is deleted only by an explicit `rekey-master --drop-retired <id>`, which says how many recorded backups need it and asks for the id typed again.

**Consequences.**
- After a re-key, a copy of the old key no longer opens anything sealed in the database. It still opens S3 backups made before the re-key, until the admin drops the retired key, and state archives made before it (they contain the old key ring by design).
- The state backup and archives include `DATA/keys/retired/`. A new state backup is needed after a re-key; the command says so.
- The server is down for the re-key: seconds for a typical install.
