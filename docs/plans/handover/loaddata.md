# Handover: Load data (plan 0057), branch `wip/loaddata`

Written 2026-12-29, when Phase 3 was paused. **Do not merge this branch as it is.** It has one open HIGH point that can delete a database (security 1) and one that leaves a customer's dump on disk (security 2).

## State

- Built: steps L1, L2, L2b, L3, L3b, L4, and most of L5, L6, L7 (actions, dialogs, guide, docs, browser tests).
- The branch has `wip/stopstart` (plan 0052) merged into it. It does not have the newest `feat/phase-3a`. Its migration is `0035_loads.sql`, after `0034_stop_and_start.sql`; check the number again when merging.
- Reviews of the plan are folded into `docs/plans/0057-load-data.md`. Code reviews received: security and accessibility (below). The systems and footprint review of the code was not received.
- The guide pictures are not made (the main session makes them). The two dialogs have no approved screen: the maintainer must see them before the merge.

## Done after the reviews arrived

Two faults found while writing kill tests, fixed with tests (`internal/backup/loadsettle_test.go`):

- Postgres did not write the stage `loaded` after the exchange. A kill at the wrong moment could end in "Nothing was changed" although the new data was in use. Now `loaded` is written durably before the old database is dropped. The stage `exchanged` is gone.
- A cut Redis load into an empty database was called "incomplete". Now it is emptied again. Settling writes `cleared` after it empties something, before apps start.

Accessibility: all 15 required points are written in code. See "Accessibility" below for what is still unproven.

## Next step

1. Security 1 (a failing test is already there: `internal/backup/loadown_integration_test.go`, build tag `integration`; it was never run, neither before nor after a fix).
2. Security 2, 3, 4, 5, then the five "should" points.
3. Run all tests (see "Tested"). Then a second security look (range: from `8e0796f` to the tip), then the systems review.
4. The proofs that were never run.

## Security review (at `a5eac98`): CHANGES REQUIRED, nothing of it is fixed yet

### 1. HIGH. A database named `<db>_sdold` is taken for the load's own

Where: `internal/agentops/loadin.go` (`pgPrepare` looks at `_sdload` only; `drop_old` has no mark check; `state` goes by name only), `internal/backup/loadactions.go` (`settleOnce`), `internal/backup/load.go` (`ownDatabases`, `failed`).

- A person has a database `app_sdold`. ServerDock stops during stage `loading`. The next start sees `app` and `app_sdold`, decides "the exchange was done", drops the person's database and says "The data was loaded". Tried: it happens.
- A dump can do it: `commit; CREATE DATABASE app_sdold;`. The exchange then fails for this and every later load, the page does not name the database (`ownDatabases` hides it) and says "Nothing was changed".
- Found while reading: `pgPrepare` prints `foreign` but its script goes on, and its last line marks any `_sdload` without a comment as ours. So a person's `_sdload` is marked and dropped by the next load.

What to do: nothing is dropped or renamed by name alone. The mark is the database comment, with the load's id (`serverdock load <id>`). Check for both names that are not marked by this load before any change (also in `inspect`, so the upload and the press refuse and name the database). Create `_sdload` without `IF NOT EXISTS`, then comment it. Set the mark on the old database inside the exchange's transaction. `state`, `drop_old`, `discard` and `restore_name` act only on marked ones. `ownDatabases` returns only the database itself. If `_sdload` cannot be removed, the message names it. Settling says "done" only for stage `exchanging` with `db` and marked `old` and no marked `new`. Tests: a foreign `_sdold` before the load, one made by the dump, a stop in stage `loading` with one present, a foreign `_sdload` without a comment.

MySQL, MongoDB, Redis and volumes were looked at for the same pattern: they only replace the app's own database or file, and a load into a volume makes a new volume with a random name and removes only one it made itself. Confirm this in the second review.

### 2. HIGH. The file of a queued load can stay on disk without end

Where: `internal/loads/loads.go` (`Claim` stops the 1 hour timer; `settle` runs only from `Begin`), `internal/backup/backup.go`, `internal/backup/loadactions.go` (`runLoad`), `internal/volumes/load.go`.

Only `Finish` deletes the file. It is not reached when the queued job is cancelled, its session is revoked, the person is no longer an administrator, or `runLoad` returns early. Up to 20 GB of customer data then stays in plain text. When the job row is pruned, `job_id` becomes NULL, `settle` skips the row and every `loads.begin` says "another file is being uploaded" until a restart.

What to do: settle from the scheduler's `OnDone` (`cmd/serverdock/server.go`), also called for cancelled queued jobs: a `running` row with an empty stage whose job ended is failed and its file deleted. A row that began to change something loses its file too (settling does not need it), and settle it (`SettleLoads` must then read the row again after taking the lock). `settle` also takes rows with `job_id IS NULL`, except a `Claim` in progress (keep those ids in memory). The start and housekeeping sweep what is left. An old row never blocks uploads. Tests: cancelled while queued, session revoked, role lost, for databases and volumes.

### 3. MEDIUM. An archive brings setuid programs and file capabilities into the volume

Where: `internal/loadfile/tree.go`, `Rewrite`. It keeps mode bits and all extended attributes. Tried: a file with mode 4755 and `security.capability` owned by 501 becomes owned by root and setuid when "Like the volume now" is chosen. What to do: for every owner choice, `out.Mode &= 0o1777` and drop every PAX record except the times. Test both owner choices.

### 4. MEDIUM. Protections that no test holds

- The loading programs' user: with `pg_restore`, `psql` and `mysql` run as root, the attack tests still pass. Add a table test of `loadCommand` that pins user and argv for each kind, and one real check of the uid of the running program.
- Outside access off: no load test has a row in `port_forwards` or sets `HoldDatabase`. Add a test with an open port: after a good, a failed and a cut load the row is gone, `outside_json` has it, nothing puts it back.
- No row data leaks (the plan's sentinel test): a dump that fails on a planted value, then search the load row, job, activity entry and log.
- A hostile custom-format archive has no test.
- The role lost while waiting: a test now exists.

### 5. MEDIUM. `docs/security.md` promises a protection that does not exist

It says custom-format Postgres is restored as the database's own role, not as a superuser. That role is a superuser. "SQL text that switches or creates a database is refused" is not true for hostile text either. What to do: first check whether a custom dump can be restored by a role that is not superuser without breaking ordinary dumps (untrusted extensions such as `vector` or `postgis` would fail). If it breaks them, say in `security.md` and the guide: every dump runs with all rights of the database, as the database's system user in the container, not as root; the first reading catches honest mistakes, not attacks. Add this warning to the dialog. The guide's "The app's own password still works" needs "or the load is reported as failed".

### Should

1. No sign-in check after the load (plan D3 step 9). A dump can rewrite `pg_hba.conf` and reload it; no list shows that. Run `databases.CheckRefused` after the load and report the result.
2. `set_password` for Postgres turns off `log_statement` but not `log_min_duration_statement`; a dump can set it to 0 so the password reaches the container log. Add `SET log_min_duration_statement = -1` (or send a SCRAM verifier).
3. "Empty" looks at one database, but the dump reaches the whole server. Ask for the code also when the server holds other databases that are not system ones.
4. The first reading cannot be cancelled. Give `loadfile.Database` and `loadfile.Volume` a context.
5. `loadCommand` does not compare `Kind` with `Engine`. Add the check.

Looked at with nothing found: the upload route and roles, upload limits and file rights, archive path checks, fixed argv and no password in argv or logs, `\restrict` key, MongoDB `--nsInclude`, outside access closing, fixed error sentences. Accepted by the plan: a dump has all rights inside the database's container and its network.

## Accessibility and usability review: all 15 points written, browser tests not run

1. "Left stopped by the load" only for an incomplete load, and only apps still stopped.
2. Results end when no longer true: a backup put back ("The backup from <time> was put back"), a volume switched.
3. "Start them anyway" asks first (danger dialog), runs once, says which apps did not start.
4. Closing while `loads.begin` runs gives the id back and sends no file; `putFile` rejects an already aborted signal.
5. While queuing, the dialog cannot be closed and says "Queuing the load...".
6. A running upload asks before Escape, Cancel or in-app navigation; `beforeunload` guard; after a cancel the page says so.
7. The dialog says what failure does and how to go back; the done status says it too; guide has "Go back"; an incomplete load without a usable backup has a next step.
8. `danger-confirm` button and `.error` style.
9. One error per field, with `aria-invalid`, `aria-describedby`, focus, cleared on change.
10. `Dialog.svelte`: `dialog, dialog.wide` in the phone rule. It changes every wide dialog on phones: run the specs that open one on phone-390 and phone-320.
11. "Load a dump" and "Load files" do not open while a load runs, and say why.
12. The dialog has its own two-factor dialog; the page handler is restored after; "No code was given. Nothing was sent/queued."
13. Archive names listed by position (no duplicate key).
14. Refresh announces how the load went.
15. A load read for one database is not shown on another.

New tests for these are at the end of `web/e2e/load-data.spec.ts`; `internal/backup/loadsettle_test.go` has `TestWhatALoadSaysEndsWhenItIsNotSoAnyMore` for 1 and 2 on the server. New pictures for `db-11-queuing` and `db-12-stop` are not made.

Optional points, not done: show SHA-256 after upload; say pooler, apps of other projects on a shared network and the container's protections (now says "No other app of this project uses it"); on the ready step the live region only says "Nothing was changed yet" (done); the Guide button takes its own row at 320 px. Server refusals now start with a capital (done in the dialog).

## Tested

At `a5eac98` (before the fixes above): `go vet` and `gofmt` clean; Go tests of the touched packages passed (as root, 8 tests of `cmd/serverdock` fail for that reason only); web check, e2e type check and build passed; `load-data.spec.ts` 27/27 on desktop, phone-390 and dark; real containers: the load job for Postgres (text and custom), MySQL, Redis, MongoDB, and the Redis key count cases; volume integration and attack tests passed before the stop-and-start merge.

At the tip: `go build`, `go vet` (also `-tags integration` of `internal/backup`), `npm run check`, `npm run check:e2e` and the web build pass. **Not run:** the Go tests after the last fixes (the settle tests failed as expected before the fix and were not run to the end after it), all browser tests with the new dialog code, all integration tests.

## Proofs never run

- L2: a database named `postgres`; only large objects; data only in other schemas; a kill at each point of the exchange on a real server; full disk; a client that reconnects in a loop; PostgreSQL 14 to 18.
- L1: memory with a large file (5 GB under the unit's limits, the panel still answers).
- L3 (MySQL): `--databases`, two databases, `other`.t, all forms of `USE`, a view and procedure of root, `\!`, an app that makes its tables at start, a killed dump program.
- L3b: Redis 6.2, several MongoDB databases and users, a wrong RDB checksum, a killed dump program.
- A run on a 1 GB server; other browsers; 200 % zoom for the new states.

## Notes

- The "Remove" button that breaks its word in the mounts table at 1280 px does not come from this work: no commit of this branch touches that table (it is in the merged stop-and-start and web package commits, or older).
- `web/src` and the API description changed, so the `screens` check will report stale: refresh from the CI artifact.
- Database names longer than 56 characters cannot be loaded (room for the suffixes). A kill between `CREATE DATABASE` and its comment leaves an unmarked `_sdload`; after fix 1 the next load names it for the person to remove.
