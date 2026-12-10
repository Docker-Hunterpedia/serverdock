# 0015 — Database backups: format, S3 client, where the upload runs

**Status:** proposed 2026-12-10 (plan 0008, M6). Needs `security`, `systems` and `footprint` review.

**Context.** M6 adds one-click Postgres, MySQL and Redis with scheduled backups to S3-compatible storage and a restore. Plan 0002 requires: argv dumps, compression, chunked AES-GCM with a per-backup key wrapped by the master key, S3 multipart with endpoints checked by the outbound-URL policy, restore with typed confirmation, fresh 2FA and a pre-restore dump, a boot-pass rule for an interrupted restore, the S3 client chosen on measured cost, and a statement of where the upload runs and how much it buffers.

**Decision.**

1. **Format (version 1).** `SDBK` ∥ `0x01` ∥ u16 length ∥ the backup's 32-byte data key sealed with the master key (secretbox, AAD `backups/<object key>`) ∥ chunks. Each chunk is u32 length ∥ AES-256-GCM ciphertext of up to 1 MiB of plaintext, nonce = 4 zero bytes ∥ big-endian 8-byte counter, AAD = SHA-256(header) ∥ counter ∥ last-flag byte. The plaintext is the gzip of the dump. A truncated stream (no last chunk), a reordered or repeated chunk, a chunk from another backup, a changed header and a flipped bit are all refused. The object is self-describing: with the master key, a backup can be opened without the database row.
2. **S3 client: a small SigV4 signer on `net/http`** (stdlib only). Operations: create, upload part, complete and abort multipart upload; get, put and delete object. Each part's payload is hashed and signed (no `UNSIGNED-PAYLOAD`). The transport dials through `netpolicy.Policy.Control`; https only unless the target sets `allow_http`; private and this host's own addresses only with the target's `allow_private` (audited); redirects are never followed. **Cost:** no new module and no `init()` work; binary growth is our own code only (plan 0008 step 9). An AWS or MinIO SDK would add a large tree for six requests.
3. **The upload runs on the agent side** as one local-only op (`backup_run`; `backup_verify` and `backup_restore` likewise). The op protocol cannot carry the dump and must not: the op gets the target's credentials and the data key over the in-process pipe and streams Docker exec → gzip → encrypt → multipart in one goroutine. **Buffer: one 8 MiB part in flight** plus about 2 MiB of gzip and chunk state, about 10 MiB peak during a backup, nothing at idle.
4. **Verification.** After the upload the op downloads the object, authenticates every chunk, gunzips it and compares the size and SHA-256 of the dump with the values from the upload. Only a verified backup counts; a mismatch deletes the object and fails the run.
5. **Restore** is destructive: fresh 2FA, the typed `<project>/<service>`, tokens and MCP denied, a verified pre-restore backup first. A restore cut off by a restart is failed and flags the service `restore_interrupted`, because the database may be half-restored.
6. **Scheduling** uses the existing job scheduler's one timer: the next scheduled backup is a queued job; when it ends the following one is queued. No new timer.

**Consequences.**
- Losing the master key loses every backup. The master key must be kept off the server (the M7b state backup and the docs say how).
- Verification doubles the transfer of each backup. That is the price of "each backup is verified"; a later setting could verify a sample instead.
- Remote agents (Phase 2) will need their own copy of this op behind per-agent identity; until then the op is local-only like every write op.
