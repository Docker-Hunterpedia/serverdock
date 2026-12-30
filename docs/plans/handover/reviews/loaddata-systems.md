# Load data (plan 0057, revision 4): systems, code and footprint review

**UNFINISHED: stopped on 2026-12-29 because Phase 3 is paused. See "Not looked at" at the end.**

**Verdict so far: CHANGES REQUIRED.** Twelve required changes. Numbers 1 to 6 are about data, or about a false statement on data.

- Reviewed: branch `wip/loaddata`, commit `a5eac98d3d55f2957f28d12991625dd5bddaef59`, its own commits against `f589b42` (the last `wip/stopstart` commit merged into it; merge base with `feat/phase-3a` is `8e0796f`).
- The worktree was changed by somebody else while I read (uncommitted: `loadsettle_test.go`, `loads/actions.go`, web files). I did not review those edits. Where they touch a point below, it says so.
- "Proved" = a small Go test with the branch's own fakes, in a scratch copy. "Read" = from the code only. No real database was run by me.

What is right: Postgres loads beside the old data; both renames are one transaction; clients that reconnect are shut out before the rename; a cut source never counts as whole; the lock is taken at start before any job runs; `loaded` and `cleared` go forward only; no goroutine or timer when idle; streaming everywhere; `runRestore` and its commands are not changed.

## Required

### 1. Redis: the way back does not work when Redis is left stopped (proved)
Case: Redis with data, the copy of the file breaks off, or the disk gets full. `failed()` leaves Redis stopped and says "Put back the backup". `runRestore` takes a new backup first, and that needs a running container. Result: "nothing was restored: the pre-restore backup failed: the database's live container is not running". Read: the same happens when the new file does not fit in the container's memory and Redis restarts without end. The person has a good backup and no way to use it.
**Change:** after a failed Redis load, always do what `LoadDiscard` does (empty RDB, start), also when it was not empty before. State stays `incomplete`. The restore then works as it is. Test: load fails in the copy, then `backups.restore` succeeds, on a real Redis.

### 2. MySQL: a stop between DROP and CREATE leaves no database, and the restore cannot make it (read)
`LoadPrepare` sends `DROP DATABASE; CREATE DATABASE`. A cancel or a kill there, followed by `LoadEnd` (restart of the container), can leave neither. The backup before a restore dumps a database that is not there and fails; the restore itself connects to it by name and fails too. When it is made again later, the character set is lost, because it is read from the database that is gone.
**Change:** after `LoadEnd`, in `failed()` and in `settleOnce`, make the database again if it is missing, with the character set written into the load's row before the drop. Test on real MySQL.

### 3. MySQL, MongoDB, Redis: what apps write between the backup and the stop is lost (proved)
`LoadInto` takes the backup (step 3) while the apps run, and stops them after it (step 8). With a slow S3 this is minutes to hours of orders. If the load fails, "the backup taken just before the load" does not have them. The plan has the same order, so the plan changes too.
**Change:** for these three engines stop the apps first, then back up. If the backup fails, start them again (`finish` does that). Say in the dialog that the apps are down during the backup.

### 4. Postgres: "nothing was changed" is said when the new data is in use (proved, two ways)
- **a.** The exchange is committed, but its answer is an error (cancel, time limit, a lost connection, the `COMMENT` after the `COMMIT`). `failed()` never asks which names exist. It says "Nothing was changed. The data in shop/db is as it was."
- **b.** ServerDock is killed after `drop_old` when `exchanged` was not written (only a warning), or was lost with the power. `settleOnce` finds only `<db>` at stage `exchanging` and says the same.
- The apps now work on the new data, and in case a the old data stays as `<db>_sdold`.

**Change:** as the plan says, write `loaded` durably after the exchange, and drop the old database only after that. After any error of the exchange ask `LoadState`: no `_sdload` left means it was done. Run the exchange with `context.WithoutCancel` and a time limit of its own. (The uncommitted `loadsettle_test.go` expects part of this.)

### 5. Postgres: a left-over `<db>_sdold` is dropped and a cut load is called done (proved)
`settleOnce` takes "`<db>` and `<db>_sdold` exist" as "the exchange was done", at every stage and without looking at `_sdload`. `drop_old` has no check of whose database it is; `prepare` and `discard` have one for `_sdload`.
Case: 4a, or a `drop_old` that failed, leaves `_sdold` with the original data. The next load is killed while it loads. At the start ServerDock drops the original, says "The data was loaded", and `_sdload` stays on the disk. A database of a person with that name is dropped too. Until then every load fails at the exchange with a wrong reason ("it stayed in use").
**Change:** the exchange was done only if `_sdold` exists **and** `_sdload` does not **and** the stage is `exchanging` or later. Mark the old database in the exchange (`COMMENT`) and drop only a marked one. `prepare` refuses, with its name, when an unmarked `_sdold` exists.

### 6. The backup taken before the load is deleted after 7 days, even if the database is still incomplete (read)
`prune` deletes `pre_restore` copies after 7 days, and keeps the newest 7 others. The nightly backup goes on with the half database and pushes out the good ones. After a week nothing is left of the state before the load.
**Change:** `prune` keeps every copy named by a load that is `incomplete` while the service has `restore_interrupted`; scheduled copies do not push others out while that mark is set. Say the 7 days in the guide.

### 7. Redis that was empty before is called incomplete after a kill, and stays stopped (proved)
`settleOnce` leaves Redis out of the "was empty" row (`info.Engine != databases.Redis && l.WasEmpty`). There is no backup, so there is no button either. D3 and D6 say it is made empty again.
**Change:** `LoadDiscard` for Redis there. (The uncommitted test expects this.)

### 8. A short pause of the database turns a harmless failure into "incomplete" (proved for Postgres)
On a small server a Postgres process is killed for memory; Postgres then recovers for some seconds. `failed()` calls `LoadEnd` once, gets a refusal, and says "The database is incomplete. Put back the backup", with the mark on the service, although the old data was never touched. MySQL and MongoDB that were empty: `LoadPrepare` is tried once with the same end, and without a backup. A failing `LoadDiscard` is only logged, though the old database may still be closed to its apps.
**Change:** wait until the database answers (up to some minutes) before `LoadEnd`, `LoadPrepare` and `LoadDiscard` in `failed()`. Postgres before the exchange is never `incomplete`. If the clean-up does not work, keep the lock and go on in the way `settleLoad` does.

### 9. A load that was not settled is let go, and emptied at some later start (read)
`written()` returns false when the job is cancelled or its time ends. The job then ends and **the lock is released**, with the row still `running` at `loading`. The same when `Finish` fails: it is only logged. Then a person starts the apps by hand and they write. Weeks later ServerDock restarts, finds `was_empty` and `loading`, and empties the database. Until that restart no load at all is possible on the server.
**Change:** a load that began to change something never gives its lock back unsettled. `written()` and `Finish` end only on the stop of the server, not on the job's cancel or time. Test: the write fails, the job is cancelled, the database stays locked.

### 10. Settling has no end and no time limit, and it holds the lock (read)
`settleLoad` tries for ever. If the database's container does not start any more, or Docker hangs, the service is locked: no redeploy, no restore, no Stop, and no other load on the server. The page says "Loading". A step has no limit of its own; the agent's is 6 hours.
**Change:** each small step gets 5 minutes. After about 15 minutes of settling: `incomplete` with the plain reason, the mark on the service, and the lock is free. A row that ended so is never emptied later. For Postgres the names are settled before the next load.

### 11. The stages before the change are not durable (read)
`stage()` is an ordinary write, and SQLite runs with `synchronous=NORMAL`. After a power loss the row can say `closing` while MySQL has already dropped the database: "Nothing was changed", and the apps are started on an empty database. The plan asks for durable writes from step 7 on.
**Change:** `WriteTxDurable` for `preparing`, `loading` and `exchanging`, and for `stopped_json`. That is some writes for each load.

### 12. The uploaded file stays when its load is cancelled while it waits (proved)
A load that waits in the queue, or for the lock, and is cancelled (by a person, or because the session was revoked) leaves the file: up to 20 GB of a customer's data in plain text, with no timer, until the next upload or restart. D1 says it is deleted when its load ended.
**Change:** call the store's `settle` from the scheduler's `OnDone` for both kinds of job. Test both ways.

## Should

1. **The page says apps are "Left stopped by the load" after a good load:** `stopped_json` is never cleared, and the page shows it for `done`. This is a false statement. It must not be merged as committed; the uncommitted change in `internal/loads/actions.go` seems to repair it.
2. Set `PGAPPNAME` for every `psql` step, so that `LoadEnd` ends an exchange that still runs after a kill. Today it only finds the loading program.
3. Between `CREATE DATABASE` and `COMMENT`, a kill leaves an unmarked `_sdload`, and every later load is refused. Write the mark's name in the row, or accept an empty one when the last load's stage was `preparing`.
4. The first reading runs inside the upload's request. A tunnel or proxy that ends a silent request (often after 100 s) makes large files impossible: the context ends and the file is dropped. Read on without the request, and let the page ask `loads.get`. Say in the guide that a tunnel may also limit the size of an upload.
5. `loads/` belongs in `datadir.SecretPaths()`, as D1 says; `doctor` checks that list.
6. Apps of other projects on a shared network are not listed and cannot be chosen (`appsToStop` refuses them), though D3 asks for it. Until it is built, the dialog says so.
7. After a failed Redis load into an empty one, the accounts are asked at once after the start; the answer can be "these were left behind: accounts … that could not be listed". Leave that look out for Redis.
8. Texts of `watchDisk` say "the restore was stopped" for a load.

## Migration
`0035_loads.sql` is additive and the index can be widened safely (no row has the reason `load` yet). Its number is taken: `wip/stopstart` is now `0035` itself (after `0034_login_reset`), and `dbhealth`, `networks` and `vulns` have a `0035` too. So it is `0036` or later, given at the merge. Merge the present `wip/stopstart` in first (this branch has it up to `f589b42`) and run its tests again. `DROP INDEX spare_volumes_one_restore` needs no change by order.

## Memory, time, disk
By reading: 256 KiB for the upload, 64 KiB buffers while loading, long lines never held, lists and output bounded, one load at a time, idle cost 0. The page cache under `MemoryHigh=256M` is **not** measured. A load has 6 hours (the agent's limit), backup and load together 13. Postgres needs room for both copies; the first check and `watchDisk` cover it.

## Backups, tasks, Stop and Start at the same time
Jobs of the service wait for the lock; a data deploy and a Stop of the database are refused. An app that a person stopped or started in between is left alone. Good. Gaps: 3, 6, 9.

## Tests that pass with broken code
Twelve runs were planned (a baseline and eleven broken copies of `load.go` and `loadactions.go`). **None finished before the stop, so nothing is known here.**

Also: `TestLoadIntoAnEmptyDatabase` pins `exchanged` as the last stage, which is fault 4. No committed unit test has a load for Redis or MongoDB in the frame (the integration tests do). No committed test has a failing step in `failed()`, a kill at a real point (rows are set by hand), or a restore after an incomplete load. That last one would have found 1.

## The proofs that were not run

**Must run before merging** (each is about data, or about the server staying up):

| Step | Proof | Why |
|---|---|---|
| L1 | a 5 GB file under `MemoryHigh=256M`, `MemoryMax=384M` | the promise of a 1 GB server; nothing else shows it |
| L2 | full disk: stopped, `_sdload` gone, another app answers | the whole server depends on it |
| L2 | kill at each point of the exchange, with a client that reconnects in a loop | 4 and 5 |
| L2 | a database called `postgres` | the exchange has a way of its own (`template1`) |
| L2 | only another schema, only large objects: not empty | "empty" decides whether there is a backup |
| L2 | PostgreSQL 14 and 18, whole way with the exchange | the ends of the range: locale columns and `\restrict` differ |
| L3 | an app that makes its tables at start; kill of ServerDock while it loads and between DROP and CREATE; the dump program (or reader) killed at half; a view and a procedure of `root` | 2, 3 |
| L3 | "Put back the backup" after an incomplete load, MySQL, MongoDB and Redis | 1, 2: the promise of the feature |
| L3b | Redis 6.2 | it has its own way of counting |
| L3b | the copy of the file cut at half (the wrong checksum has a unit test and may wait) | 1 |
| L3b | MongoDB archive with several databases, through the job | the choice of the source; the op alone is tested |
| L5 | a kill test for each row of D6. Rows set by hand are enough for most; a real kill of the process for: MySQL loading, Postgres exchange, Redis copy | 4, 5, 7, 11 |

**May wait** (before the release, not before the merge): PostgreSQL 15 to 17 (one run each; 17 is the default and runs already); an old MariaDB dump; all forms of `USE` on a real server (the unit tests have them); `` `other`.t `` and the other hostile MySQL cases that only name things; a 2 GB dump on a real 1 GB server with two apps; arm64; cgroup v2 memory limit; a reboot of the whole machine. The dump program as a source (D7) has no caller yet: before plan 0056 is merged.

## Not looked at, or not finished
- The runs with broken code (above).
- No test of the branch was run by me, and no real database: "read" points (2, 6, 9, 10, 11 and the memory case of 1) are not proved by a run.
- The uncommitted edits in the worktree; the merge with the present `wip/stopstart`.
- The web dialogs only in part; `loadfile/tree.go`, the guide, `security.md` and the API document not read.
- Whether the resync starts a Redis that a failed load left stopped.
- The program's size and the size of the page's JavaScript were not measured.

The tests that show the faults are beside this file, in `loaddata-systems-proofs.go.txt` (they go into `internal/backup/`).
