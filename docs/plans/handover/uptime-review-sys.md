# Plan 0063, uptime checks (S1 to S5): systems and footprint review, round 1

Commit d0676bb1. "Tested" below means: small Go tests in a private copy (deleted), with the checker's real code, a real database and a simulated clock. Hanging answers were simulated as the agent gives them: 10 s each, 2 at a time. Everything else is from reading. I made no profile and no memory measurement.

**Verdict: CHANGES REQUIRED.** The base is sound: no timer of its own, one short write in 10 minutes, bounded history, nothing done without checks. But a large outage is never reported (1), and an alert that is not delivered at once is never delivered (2). Both defeat the purpose of the feature. Memory: keep 3 MB for now and wait for the new pairs (last section).

## Required

### 1. When about 16 or more checks of one call hang, nothing is ever down and nobody is told (tested)
`Checker.ask` gives a call 75 s (`internal/uptime/checker.go:204`). `probe.Parallel` is now 2, so 25 hanging checks need about 125 s. The op's own limit was raised to 135 s (`internal/agent/protocol.go`, `probeOpTimeout`), the caller's was not. The call is cut, **all** its answers are lost, and every check in it becomes unknown (`no_answer`). `unknown` also sets `Fails` to 0 (`state.go:120`), so three in a row never happens. Raising 75 s alone does not help: a 30 s check is "late" after 90 s, and "late" sets `Fails` to 0 too.

30 minutes of outage, everything answered before it:

| Checks | State at the end | Alerts |
|---|---|---|
| 10 of 60 s, all hang | 10 down | `uptime_checker` after 3 min 15 s |
| 20 of 60 s, all hang | 20 unknown (`no_answer`), never down | **none** |
| 50 of 60 s, all hang | 50 unknown (`no_answer`), never down | **none** |
| 50 of 30 s, all hang | 50 unknown (`late`), never down | **none** |
| 50 of 60 s, every second one hangs | 25 down | first after 7 min 45 s |

This is "web1 has lost its network", the case D4 has its own alert for. `TestAllChecksTimeOut` does not see it, because its timeouts take no time.

**Change (proposed, not tried):**
- a. Keep 2 at work, but a check that has waited 2 s gives its place away, up to 10 in all. The two places still bound the handshakes. By calculation 25 hanging checks then take about 34 s.
- b. `late` and `no_answer` leave `Fails`, `Goods` and `FirstFail` alone. The state is still shown as unknown. Offline, refused and stopped go on breaking the row.
- c. The time limits of caller, op and worst round come from one constant, with a test that caller > op > worst round.
- d. A test with answers that take time (`testing/synctest` works with the store): 20, 50 and 100 checks that all hang end in one `uptime_checker` alert.

### 2. An alert that is not sent the first time is never sent (tested)
The checker raises "down" once and stores `alerted = 1` (`checker.go:430`). The engine expects facts to be raised again: a failed send, one over the hourly cap and one within the hour are tried "at the next occurrence", and "Still happening" needs one as well. There is none. With the real `alerts.Engine`:

- Second outage 10 minutes after the first, lasting 30 hours: sent were only "shop is down" and "shop is back". **The last word is "back" while the app is down for 30 hours.**
- The channel fails when the alert is raised and works again soon after; the app stays down for 30 hours: **nothing was sent**. This is likely in real life, since the server that lost its network is often the one that sends.
- From reading: an alert still queued at a stop of ServerDock is lost the same way (`Engine.Close` relies on the next start raising it again).

**Change:** at each 10 minute rollup, raise every open "down" that is not held, and every open `uptime_checker`, again. The engine removes repeats. One thing is missing there: when a resolved row opens again within the hour, `send_state` still says `sent`, so `due` takes it as delivered and waits 23 hours. Clear `send_state` when a resolved row opens again (`alerts.go`, the UPDATE in `raise`), and run the other kinds' tests. Tests: the two cases above. The guide then says: "is sent when the hour is over, if it still lasts".

### 3. A check that was paused, changed or removed during a round still sends "down" (tested: pause, remove)
`round` keeps pointers. `save` puts a **new** object in the map and `remove` deletes it; the old object's `gen` never changes, so `c.gen != a.gen` in `tell` (`checker.go:418`) is never true. After a remove the key is resolved **before** it is raised, so the alert stays open. With the extra round of D4 the window can be minutes.
**Change:** `tell`, `reached`, `judgeServer` and `take` look the check up by id under the lock and compare `gen`. Test both cases.

### 4. Asking "all others" makes each of them asked twice (tested) and removes the spreading
`take` adds a whole interval to `nextDue`. For a check that was not due it is then more than one interval ahead, and `Tick` reads that as "the clock went back" (`checker.go:125`) and makes it due at once. A 30 minute check was asked with the round and again one tick later. All others now share one `nextDue`, so the load stays bunched. If several checks reach their limit one after the other, a 30 minute check can collect 3 failures within minutes.
Once S6 uses `SetHeld`: a held check that is down is never `Alerted`, so `reached` is true at every round and all others are asked every time.
**Change:** in `take`, `nextDue` is never later than `now + step`. `reached` ignores held checks. An extra question does not add to `Fails` of a check that was not due.

### 5. Checks hold off agent upgrades and certificate renewal, and the page says something untrue
`uptimeProbe` holds a gated lease (`ForRead`) for the whole call. `TryExclusive` never waits, so an upgrade or a renewal of the agent's certificate is refused ("a deploy or another operation is running") whenever a round runs. With hanging checks one runs nearly always. The comment at `ForQuestion` (`internal/deploy/serverops.go:324`) names this danger.
In the other direction every error but "too old" becomes `server_offline`, "The server that asks is not connected", also for busy, upgrading and still being checked.
**Change:** a lease bound to the session, with the capability check but not counted as in use (like `ForStream`). Two honest reasons: offline, and busy (upgrade or first check). Test: `TryExclusive` succeeds during a probe.

### 6. A planned deploy, restart or move of the app sends "down"
Nothing installs `SetHeld`; D4 holds alerts for a rollout or a maintenance only. A 30 s check reaches 3 failures after a minute. A stop-first deploy with a slow start can take longer, and a move stops the old app for the copy. ServerDock's own "service stopped" alert stays silent then (`alerts.Engine.busy`: a job with `lock_key = service:<id>` queued or running). I found no Stop action for an app; a container stopped by hand is a real "down", and that is right.
**Change:** for a check linked to an app, hold the alert while such a job is queued or runs, or a move has the app stopped. State and outage are recorded as now; the alert goes out at the next failure after it. Read this once per round **outside** the lock: `held` is called with `mu` held, and a query there would stop `Tick`, and with it the metrics.

### 7. Project and linked app are read once and then go stale (from reading)
`check.project`, `projectID` and `service` are filled by `read` only. Deleting a project, or a move that swaps two projects' names (`internal/deploy/swapnames.go`), changes the database, not the memory. `uptime.pause` passes the remembered **name** to `save`: after a delete it is refused ("no such check: project …") until a restart, and after a swap it files the check under the other project, whose members and channels then get it. A domain added after the check is never linked.
**Change:** keep the project's id, not its name; pause and resume touch only `paused`; read project and linked app from the database in `uptime.list`/`get` and when an alert is built. Work out the link from the host name then, instead of storing it once. Test: delete and swap.

### 8. One address that cannot be opened stops the whole panel from starting (from reading)
`Load` returns the error of `Box.Open` (`store.go:187`), and `cmd/serverdock/server.go:1131` ends the start with it.
**Change:** that check is loaded paused with `address_lost` and logged; the others go on. An error of the database itself may still end the start.

## Should

1. `uptime_outages` has no limit by number. A flapping 30 s check can make an outage about every 3 minutes: some 50,000 rows in 90 days for one check. Keep the newest 1,000 per check in `Prune`. Days (9,000) and half hours (4,800) are bounded as planned.
2. `Rollup` runs on the collector's goroutine and waits for `flushMu`, which `history` and `slots` hold while they read, and for the writer, with `context.WithoutCancel` and no limit. Metrics' own rollup waits for the same writer, so the risk is small. Run it on a goroutine counted in `rounds`, with a limit of 30 s.
3. The day's "seconds down" starts at the third failure, the outage at the first: 120 s against 240 s for one outage in `TestDownAfterThreeUpAfterTwo`. Add the time since `first_fail` when the outage opens.
4. `uptime_checker` stays open, and holds back single alerts, if all checks of that server are moved or removed while it is open. Resolve it when the server has no active check left.
5. Removing a revoked server does not name the checks that ask from it (`internal/servers/remove.go`, `inTheWay`). They stay "not connected", and a later server of the same name takes them over.
6. The header of `0035_uptime.sql` says 0033; correct it before the merge, since it may not be edited afterwards. The move behind v0.3.0 may change the number again. The comment in `protocol.go` still says "5 at once".
7. Add the feature to `docs/architecture.md` (Background work, Footprint).

## Memory

**The new profile** (the coordinator's figures, one pair, profile build, not checked by me): `RssAnon` +2.7 MB, live heap nearly the same, the rest garbage between collections, mostly TLS record buffers in `probe.contains` and the agent's JSON.

This fits what reading suggested: it is working room for garbage, not data that is kept, so there is no single 0.8 MB to find. It also corrects my own guess: I expected the handshakes to dominate, and they do not.

**Recommendation: do not raise the limit now.** 2.7 MB is under 3, but it is one pair of another build, against three pairs of +3.6 to +3.9 MB with the release build. Decide on the new release pairs, taken **after** change 1, which alters what runs at once.

**Cuts, most promising first:**
1. The agent's JSON. Each call reads the whole Docker network list, up to four times a minute, though it rarely changes, and reads the interfaces twice (`internal/agentops/probeop.go`). One interface read serves both. Do not cache the network list without the security review: the rule asks for fresh data.
2. The page's text. `contains` stops at the word already. Reading at most 64 KB instead of 256 KB lowers the peak for large pages, but it changes what the guide promises, and does little for a 32 KB page as in the measurement.
3. Not here: a forced collection or a lower `GOGC`. It changes the whole panel to satisfy one number.

**If the release pairs still miss 3 MB, an honest reason for 4 MB** (the maintainer decides):

> 50 checks a minute cost X MB of anonymous memory and 0.2 % of one processor. Without checks it is 0. It is working room for new connections, not data that grows with time, and 0.4 % of a 1 GB server. Every check opens a new connection and reads the real certificate, and we do not give that up for less than 1 MB.

Say also that the highest allowed load, about 100 questions a minute from one server, has not been measured.

## Looked at and fine

- **Metrics tick.** `Tick` takes only `mu`, which nobody holds over a database or network call today. `alerts.Raise` and `Resolve` only queue. Probes run on their own goroutines, one call per server.
- **One hanging server** does not hold up the others.
- **Flapping.** 3 failures, 2 good answers and the engine's hour bound the messages; "back" is quiet.
- **Restart.** An outage stays open, the time stopped is unknown, a short restart keeps the state. After a crash up to 10 minutes are shown as "not running", as planned.
- **Clock.** A jump of an hour ahead (tested): "late" for one tick, failures counted anew, then down with a single alert. Back: asked again at once. A clock that is years ahead at the nightly run removes the history; acceptable.
- **Older agent without `probe/1`:** the op is never sent; "needs an agent upgrade"; works by itself after the upgrade. The local agent is the same program.
- **Migration 0035:** only adds tables, foreign keys cascade, no further index is needed at 100 checks.

## Not tried

- The changes proposed in 1 and 4: a run with them waited for a free slot and was ended unrun when the feature moved behind v0.3.0.
- Finding 7 (my test failed in its own setup), and findings 5, 6 and 8.
- A real connected agent, a real hanging network, a real server.
