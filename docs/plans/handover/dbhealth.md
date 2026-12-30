# Handover: database health (plan 0064, part A)

Phase 3 was paused by the maintainer. Branch: `wip/dbhealth`. Part B of the plan (staging with data) is not part of this work and was not touched.

## State

Part A is built. All review points that were received are answered in code. Not merged into the phase branch. The last two answers were not reviewed again, and the last full check after the newest base merge did not run.

## Built

- Health page of a database: a reading on request (PostgreSQL, MySQL, Redis, MongoDB), at most five findings, slow queries. Nothing runs in the background, nothing is stored.
- PostgreSQL: turn slow queries on and off (one redeploy, taken back when the check fails), clear the record. MySQL: clear the record.
- Guide `docs/guides/database-health.md`, API, tests.
- No column and no migration. The library list is read from the command in the live deploy's snapshot (`deploy.LivePreload`). A list being tried reaches its own deploy only (`deploy.WithPreload`).

## Review points and how they were answered

First round (plan reviews, code systems review R1 to R6, security "numbers in query texts", accessibility): done before the second round.

Security re-review: approved with 1 required change and 3 "should". All done, each with a unit case seen failing first (commit `d7090fc`). **Not reviewed again.**

1. Required. Words of a comment could be shown. (a) PostgreSQL ends a `--` comment at `\r` or `\n`, MySQL at `\n` only. (b) In a number, `+` or `-` after `e` belongs to it only when a digit follows, else `--` starts a comment (`1e--phone`).
2. Should. PostgreSQL 14 stores `0x1F` as `$1x1F` and `963_912_345` as `$1_912_345`: a letter or `_` directly after `$1` makes all of it `?`.
3. Should. `x$e'...'`: an `e` after `$` does not start an `E''` string.
4. Should. "Taking it back could not be queued (...)" must carry only a `UserError` text; other errors are logged.

Second systems review: not approved, 2 required changes and 3 "should". All done (commit `dee70ee`). **Not reviewed again.**

- N1. Required. The stored list (`databases.slow_queries`) could differ from what runs: "Turn off" could disappear with a false sentence, and a try that ended unseen was undone by the next deploy. Answer: nothing is stored; the live deploy says what is loaded; both columns, the migration and the settling code are gone. A database without a live deploy is a new one, so its list is empty.
- N2. Required. The disk finding measured ServerDock's data folder. Answer: it measures Docker's data folder (`docker.DataRoot`, 5 s limit); when unknown or not visible there is no finding.
- Should 1. Saved changes are asked for again before taking it back; then the answer does not say "as before".
- Should 2. An edited migration: gone with N1. **Development or lab data made by an earlier build of this branch must be recreated** (its schema has a migration this build does not have).
- Should 3. Plan A6 text corrected.

## Tested

On `dee70ee` (before the last base merge):

- `go vet ./...`, the integration-tag vet of `cmd/serverdock` and `internal/localops`, `gofmt`: clean.
- `go test ./...`: all packages pass except known or base failures: 8 tests of `cmd/serverdock` that fail only as root; `netpolicy` `TestDialerJudgesTheDialledAddress` (no IPv6 here); `internal/backup/targets` `TestOnlyThisPackageSpeaksSSH`, which failed on the base branch too and whose test file changed in the newer base.
- Web node tests and the e2e type check ran without an error shown.

On an older head (`761e6a7`, before N1, N2 and the security points): integration tests with real PostgreSQL 14/17/18 and MySQL, the slow queries test of `cmd/serverdock`, and `web/e2e/database-health.spec.ts` (desktop, phone, dark: 24 passed). JS 691.8 KB of 800 KB gzip.

## Not tested

Nothing below ran after `dee70ee` or the last base merge:

- The integration tests (`go test -tags integration ./internal/localops -run TestIntegrationDBHealth`, `go test -tags integration ./cmd/serverdock -run '^TestIntegrationDatabaseSlowQueries$'`). The second one has new code that reads the list from the snapshot and **has never run**.
- The browser spec, `npm run build`, `make build`.
- The full Go test run on the merge of the newer base (size limit 40 MB, SSH output limits). On that merge only `go build ./...` and the tests of `internal/release` and `internal/backup/targets` ran; they passed.

Also not covered: rollback and major upgrade on a real server (unit tests of the snapshot only); wait ends and cancel are tested with fakes only.

## Pictures

Screenshots of the web UI for the website come from CI only.

## Next step

1. Run the checks under "Not tested".
2. Security and systems review of `d7090fc` and `dee70ee`.
3. Merge. No migration to renumber.
