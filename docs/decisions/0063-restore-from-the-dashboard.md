# 0063 — ServerDock is restored from the dashboard, and a restart puts it in place

**Status:** accepted (plan 0054 part A, approved by review). **Date:** 2026-12-29. Changes [0023](0023-state-archives-off-site.md) point 13.

## Context

- Restoring ServerDock's own data needed a shell, the right commands and the file on the server.
- A running server cannot replace its own database under itself, and a stop in the middle must never leave a mix of two states or fall back to the old one without saying so.
- Apps added or deployed since the backup are unknown to the restored database. The orphan rule would have removed them.

## Decision

1. **The dashboard restores,** for a signed-in administrator: a practice run first, then a new one-time code, the typed name and the passphrase. No token, MCP client, webhook or member.
2. **All slow and doubtful work happens before the restart.** The running server prepares a complete new state. The next start moves files by a journal, holds the result on trial and returns the old state after two failed starts. The console command uses the same steps.
3. **Nothing of an app is removed because of a restore.** The restore records the id counters; what is older and unknown to the restored state is "outside" until a person deploys it again or removes it.
4. **The replaced state is kept 7 days** and can be returned to, in the dashboard or with `serverdock state back`. It is not exact: sessions and tokens stay ended.
5. **The passphrase is kept in memory only.** The key derivation is capped at 64 MiB in the running server; larger settings restore on the console.

## Consequences

- An app deployed since the backup is not reachable until it is deployed again.
- Where nothing would start ServerDock again, the dashboard only tries; the console restores.
- A new upload route is free of the 64 KiB body limit, for administrators' sessions only.
- Nothing runs when nobody restores: no timer, no loop, no cache.
