# 0018 — Self-update handover: restart into a trial with automatic rollback

**Changed by [0052](0052-two-factor-at-sign-in-counts-for-the-session.md):** starting an update needs the signed-in session, not a fresh code.

**Status:** Proposed (plan 0010, M7b; closes A3 of plan 0002 with option b, restart). Implemented in this change (the Phase 1 integration); `security` and `systems` review pending. · **Date:** 2026-12-10

**Context.** From M7b an install updates itself instead of being reinstalled. The control plane holds a data-directory flock, is the single SQLite writer and runs the embedded Caddy in process, so two versions cannot run side by side (no `SO_REUSEPORT` overlap). The binary lives in `DATA/bin/`, writable by the service (ADR 0016), and the unit is `Type=notify` with `Restart=always`, `RestartPreventExitStatus=78` and `TimeoutStartSec` (plan 0009). Root must keep trusting the binary after a swap: the root wrapper accepts only a binary that matches a manifest signed by a key in `/etc/serverdock/keys/` (ADR 0017).

**Decision.**

1. **The update is a job** (system kind `update`), started by a user with fresh two-factor. It pauses the scheduler, then waits (at most 10 minutes) until no other job of this boot runs. The check is generic over job state, so builds, backups and restores added later are covered. Past the bound it ends in the terminal state `deferred`, naming the blocking job.
2. **Verify, then prepare, in the old process:** the signed manifest with the running binary's keys; the signer in `/etc/serverdock/keys/` and not retired (otherwise point to `sudo serverdock upgrade`); newer than the running version (the only way back is the rollback); the floor; the binary downloaded through a temp file in `DATA/bin/` that is hashed and renamed to `serverdock.new`; `serverdock.new version --self-check` must report the expected version and arch. Then writes are closed (non-read actions and unsafe non-action requests answer 503), free space is checked (2.2 × the database + 64 MiB), an online `VACUUM INTO` rollback snapshot is taken, the new manifest pair is written beside the binary, `DATA/update.json` is written (`trial`), `serverdock` → `serverdock.prev` and `serverdock.new` → `serverdock` are renamed with a directory fsync, and the process exits 0. systemd starts the candidate.
3. **`update.json` governs every step.** Phases `trial` → `done`, or `trial` → `rolling_back` → `rolled_back`; every write is atomic and written before the step it guards. A binary acts only on a file addressed to it (`to` for the trial and the rollback, `from` for recording a rollback); any other non-terminal file is ignored and shown as stale by `serverdock status`.
4. **The candidate's trial.** Its first action, before opening the database, is to count the attempt. It migrates (the snapshot replaces the pre-migrate backup only in this case), serves only the panel, and runs its health check; the scheduler, the reconciler and the boot run start only after `READY=1` and `done`. A crash or a start timeout is an attempt; at attempt 3 it rolls back: restore the snapshot in a fixed, repeatable order, swap `.prev` back, exit 75 (never 78). The old binary writes one audit row for the discarded window and settles the job `failed ("rolled back")`.

**Alternatives considered.**

- **Side-by-side handover (`SO_REUSEPORT`, socket passing).** Ruled out: the flock, the single SQLite writer and the in-process Caddy cannot run twice.
- **A root helper or an `OnFailure=` rollback unit.** Not needed: the self-check, the attempt counter as the first action and `Type=notify` cover the realistic failures without new root code.
- **The trial regenerating app routes from the database.** Deferred: the reconciler's route work needs the container list and its resync acts on Docker (the orphan rule). App domains return a few seconds after the trial passes.

**Consequences.**

- Apps keep running in Docker; the proxy and the panel are down for a few seconds per update, longer with a migration (bounded by the 10-minute migration cap).
- Writes made during a failed trial are discarded; the audit row records the window and the trial's last audit head.
- A self-update can never go to a release signed by a key root does not trust, and never downgrades.
- The `.prev` binary stays on disk (about 57 MB) until the next update replaces it.
- The update needs the scheduler, which opens after the reconciler's first resync: with Docker down, an update waits.
