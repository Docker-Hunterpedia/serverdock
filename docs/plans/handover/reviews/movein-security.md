APPROVED WITH FIVE REQUIRED CHANGES

Security review of `wip/movein` at 3afaed55, range cb325b00..HEAD (plan 0056, S3 and S4). By reading, plus two throw-away tests through a Go overlay (worktree not changed, tests removed). No Docker or Postgres was run by me.

No way was found to make the operation run or read something of a caller's choice, and no path by which a password, hash, command or variable value leaves unsealed.

## Required

### 1. A cut list is read as complete, so a sign-in can be missed (medium)
`internal/agentops/oldrecords.go:86` (`jsonRows`, `LIMIT 2000`, no order), `internal/agentops/oldlook.go:145` and `:171` (`Truncated`), `internal/movein/verdict.go` (`Truncated` is never used).

Row 2001 of `security` or `domain` is dropped and nobody is told. Its login is then no lock in `Attach`. In the look, app 501 and later are left out with their Traefik labels, while `ProxyRead` stays true. What is left is only the request to `/`, which sees no lock on a path.

**Fix:** ask for `LIMIT 2001` and refuse a list longer than 2000 with "too large to read". A truncated look sets `ProxyRead = false`. Test both.

### 2. Not every text of the database is cleaned, and the login match breaks on it (medium-low; reproduced)
`oldrecords.go`, `decodeRecords`: raw stay `AppName` of domains, mounts, redirects, ports, schedules and backups, `Certificate`, mount `Type`, port `Protocol`, schedule `Kind`, backup `Engine` and `Schedule`, and `Cleanup`. They reach the browser and `report_json` with control and direction characters and without a length. `AppName` of apps and logins is cleaned, so with an odd name the two differ: in the test a domain whose app has a login came out with **no** lock.

**Fix:** clean every text field, `AppName` everywhere by the same function; `Cleanup` only yes, no or empty. Test: one record of each kind with a direction character, and that the lock is found.

### 3. Hashing the logins has no bound (medium-low; measured)
`oldrecords.go:325`, the loop over `in.Logins`: one hash took 0.18 s here, so 2000 take 6 minutes of a full CPU. The loop does not look at `ctx`, so it goes on after the 30 s limit and the operation's 1 minute. Whoever may add logins in the old panel can cause this, and about 170 honest logins already make the read impossible.

**Fix:** check `ctx.Err()` in the loop, and hash at most, say, 100. The others keep user name and lock, without a hash ("set a new password").

### 4. "Forget" leaves host names that came from the records (low; reproduced)
`internal/moving/moving.go:300` (`forget`, used by `Sweep`), and `internal/auth/adminreset.go:494`: only `$.records` is removed. `answers` also holds the names asked because of the records, with status and redirect host. After "Forget" the name was still in `report_json` and in the database file. The plan says all of it is deleted.

**Fix:** remove `$.answers` too, in all three (hosts are then "not known" until the next look), or keep only answers for hosts of the report. Test it.

### 5. The sentinel test is not what the plan promises (the known open point)
`internal/moving/moving_test.go`, `TestRecordsAreReadSealedAndForgotten`, looks at the answer, `report_json`, two audit columns and the sealed bytes. **Judgement: complete it now.** It is small, and S6b and S8 add writers and log lines that it has to catch.

I ran it once by hand (debug log captured, `slog.Default` too; `serverdock.db` and its WAL read as bytes; after a read, a second look and a failed read): no hash and no command in either.

**Fix:** put that into the test, with a planted secret in an error of the agent as well. In the integration test, also plant one in what makes `psql` fail, and look for it in the returned error.

## Optional

1. **Git address without `://`** (`withoutLogin`): `oauth2:token@git.example.com/a.git` passes whole (reproduced). Git does not take that form as a login, so it is unlikely to be stored. Drop what stands before `@` when it holds a `:`.
2. **The container of `dokploy-postgres`** (`panelPostgres`) is found by a label anybody's container can carry. A user of the old panel who knows the service's id could answer in its place with invented records. The SQL is fixed, so nothing leaks. Refuse when more than one running container matches.
3. **Comments that are not true:** migration 0040 and the head of `report.go` say no user name is kept; login and database user names are in `report_json` and in the answer. Correct the migration before the merge, it is not edited after.
4. **`RecordsView.Logins` is `[]movein.RecordLogin`**, which has a `hash` field, empty only because `readRecords` blanks it. The plan asks for a type of its own: add one without the field, as `ScheduleView` is.
5. **No alert** on `movein.read_records`, though the plan's failure table (row 2) names one. Raise it or strike the words. Panel version and tables missing in the activity entry: acceptable.
6. **`json_remove` fails on an unreadable `report_json`**, and then the whole sweep fails, sealed column included. Use `CASE WHEN json_valid(...)`.
7. **State backups** made between a read and "Forget" keep the sealed column (encrypted). Say so in the guide.

## Checked, nothing found

- **What it runs:** fixed argument list, no shell, `-X`, fixed SQL on standard input, `READ ONLY`, time limits, `pg_catalog` first, qualified tables, columns with type and "is a table" compared before the read. The request is not used at all. 4 MiB, strict decoding, fixed error sentences; `psql`'s words are dropped.
- **What it reads:** no variable, file content, database password, Compose text or build secret. `username` of an app only as yes or no.
- **The look:** two constant folders, helper never started, body pinned (read-only `Mounts`, no network, no capability), removed after use; bounded archive, links make it incomplete, `acme.json` is not kept. Values of variables only compared in the agent.
- **Asking the old proxy:** 127.0.0.1:443 only, plain host names, at most 100, no redirect followed, nothing secret sent.
- **Who:** all four actions need an administrator's session; tokens, members and MCP are refused (tested), the read needs a fresh code, all are pinned. Both operations are local only: no enrolled server serves them.
- **At rest:** sealed under the master key, bound to the row, in the key change, the key reset and the support bundle's search. `secure_delete` is on.
- **Expiry:** at the start and with the daily job, which is not one of the switchable tasks; ended moves too; another kind of panel drops the records.

## Not checked

- A real Dokploy, Coolify, Traefik or Swarm; the integration test (read, not run); the package suites and the full Go suite.
- The completeness of the Traefik rules (`proxyrules.go`, reviewed before; its four fixes were not looked at again) and `old_values` (S6a).
- Restore of a state backup with an open move (D9, not built), sealing of choices, the route file, screens.
