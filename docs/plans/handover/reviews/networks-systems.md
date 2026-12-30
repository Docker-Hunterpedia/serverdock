UNFINISHED (stopped on 2026-12-29 because Phase 3 is paused). Verdict so far: CHANGES REQUIRED, do not merge.

Networks (plan 0053), systems review. Reviewed: 45b5ee7. The builder then committed 1220702; I read only the parts of its diff that touch these findings and ran nothing on it. "Run" = shown with a throwaway test outside the repository. "Read" = from the code only. No real container was used.

## Required before merging

1. **Connected servers: the reconciler starts containers without applying networks** (read; still so in 1220702).
   `internal/deploy/serversync.go:614` gives the reconciler the raw client (`Ops: ops`), not `Nets.Ops(...)`. The local reconciler and server jobs do use it. The sync also starts containers before `RepairOn` runs. A service with a pending separation or "no internet" therefore starts with its old reach, against "every start applies first, fail closed".
   Change: wrap it as in `serverjob.go`. `TestEveryStartOfTheControlPlaneIsKnown` passes with this fault, because it counts call sites and not what ops they are given; test the wiring.

2. **One broken service held up every separation on the server** (run at 45b5ee7: three repairs, only connects, the healthy service stayed pending).
   1220702 appears to fix this with groups of projects, and has a test. Not checked further. Within a group one broken service still blocks the rest.

3. **A deploy or start never settles the pending state** (read). `network_applied_rev` is written only in `applyOn`; `applyContainer` does not write it. `copyNetworks` inserts members, so the trigger raises the revision to 1. Each environment, copy, preview or moved app with an own network therefore says "Not applied yet" after a good deploy, until a resync or a later save on that server. The guide says "deploy the service again" clears it.
   Change: after a successful deploy, apply the service once through `applyOn`.

4. **A small `--project-pool` is not acceptable as built** (read). The reserve of 64 free /25 is fixed. A /19 or /20 has 64 and 32 blocks, so it can never have an own network; a /18 has 128. The refusal comes only after the change is stored: the service stays pending, and its next deploy, restart and task fail with "no free range".
   Change: check the range before saving (plan D3), and reserve min(64, a quarter of the pool). A limit for small pools is fine for v0.3.0 if it is refused up front and the guide says so.

5. **The sweep can remove a network that was just made** (read). `RepairOn` and `Sweep` read the rows to keep, then ask the agent, with no lock shared with `ensureOwn`. A network saved in between has no container yet and is removed; the connect then fails and nothing retries it before the next resync.
   Change: read the rows and sweep under the same lock as `ensureOwn`.

6. **A pooler can be shown as applied when it is not** (read). A pooler with revision 0 borrows its database's, and that is stored as applied (say 1). The next save raises its own revision from 0 to 1, equal to applied, before anything was applied. If the apply fails, the page says nothing.
   Change: always derive a pooler's revision from its database's.

7. **A task whose networks fail is left behind** (read). `Client.TaskStart` returns after a failed `Before` without removing the created container; `startTask` cleans up only when the error is not a definite agent answer or there are files. The leftover is listed as a task, so later applies try it again and can fail on it.
   Change: remove the created container when `Before` fails. 1220702 makes this path the usual one for all tasks.

8. **Repair blocks what must not block** (read). Locally, `server.go` detaches `Repair` from the 5 s bound of `OnConnected` and gives it a minute, on the one goroutine that handles container events. On connected servers it runs inside the sync, directly under the comment "Neither may block", holding the slot and lease (`SyncBound` 3 min).
   Change: run it outside both, with its own lease and bound.

9. **Unit tests pass with broken code** (run at 45b5ee7). Nine faults put in together: "no internet" never sent, short names in shared networks, repair skipping members and strays, no disconnect before a start, shared networks copied as own ones, the NET_RAW check off, sweep ignoring the keep list and labels, foreign networks accepted, health dialling the wrong address. The selected tests of `internal/agentops` and `internal/deploy` still passed. There are no unit tests of the agent's handlers.
   Change: test the handlers against a fake Docker, and make `isoOps` check the networks it is given. In CI, name the three integration tests in a step that fails when they are skipped: `SD_TEST_BINARY` is not set in any workflow, so the connection test is skipped there.

## Smaller

- The guard "a new row refuses a network that already has containers" holds once on this server: `ownRange` stores the range before the ensure, so the second try is no longer "new" (read).
- If the `-off` network is removed by hand while its app is stopped, nothing makes it again at Start: `internetConnect` returns early because the stored endpoint is there (read; needs a real test).
- `alloc` is one lock for all servers, held up to 30 s per call; `applyOn` goes on after a timeout, 2 x 30 s per container, under the server's lock. A hung agent can delay deploys elsewhere and a stop-first restore (read).
- `ForJob` does not set `Avoid`, so deploys on connected servers do not send the recorded ranges (read).
- A project's name swap left old shared names in place at 45b5ee7; 1220702 raises the revision and repairs. Not checked.

## Real-container cases to test before merging

1. Connected server: pending separation, reconnect, start by the sync.
2. Stop-first: failed new version of an offline app and of a separated one, old one restored.
3. Stop, remove the `-n` and `-off` networks by hand, Start.
4. Docker daemon restart and reboot with own, shared and offline services.
5. Before/after commands and cron of an offline app: no internet from the first instruction.
6. ServerDock killed between connect and disconnect, and between save and apply.
7. Pooler with its database apart; environment and preview of a separated project.

Can follow later: the full Docker 25/29 and nftables matrix on every distribution, if the short run passes.

## Not looked at, or not finished

- 1220702 as a whole (filter checks, alert, move ticks, probe ranges, repair inside the deploy commit), and uncommitted work.
- My tests for findings 3 to 6 did not finish; those rest on reading.
- Moves and Go back beyond the plan's judgement, moves with shared membership in practice, restore of a state backup, upgrade from v0.2 and going back in practice, migration 0035 after the merge.
- Background cost was not measured. From the code there is no timer; 1220702 adds a server read to each Networks page view.
- The web pages, API types and the probe's policy (security and accessibility reviews).
