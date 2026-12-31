# Handover: database health (plan 0064, part A)

Branch: `wip/dbhealth`. It ships after v0.3.0, so it is not merged into `feat/phase-3a`. Part B of the plan (staging with data) was not started. This branch adds no migration.

## State

Part A is built, with its guide and pictures. `feat/phase-3a` at `cc51bae1` is merged in. Waiting for two short second reviews and the maintainer's yes on the screens.

To review: `9b42234b` (the third review's three "should" points), `6eb021f0` (conflicts of the merge), `aa21ebcb` (a stopped database is never deployed), `39eed3da` (two actions decided for shared variables).

New with the merge:

- Stop and start: a deploy starts a stopped service, so a stopped database is not read and not changed, and a Stop during a try is not undone.
- Postgres search path: the health questions already run with an empty `search_path` and schema-qualified names, which is stricter.

## Tested

On the tree of `8e9efc42`:

- `go test -tags integration ./internal/localops -run TestIntegrationDBHealth`: pass, none skipped. PostgreSQL 14, 17, 18, MySQL 8.4 and 9.7, Redis 7.4, MongoDB 8.0.
- `go test -tags integration ./cmd/serverdock -run '^TestIntegrationDatabaseSlowQueries$'`: pass.
- `web/e2e/database-health.spec.ts`, desktop, phone-390 and dark: 24 passed.
- `npm run build`, `make build`, `npm run check` (194 node tests), `npm run check:e2e`, `go vet`, `gofmt`: clean.
- Website type check, build and gates (`site-check.sh`): pass.
- `go test` of the touched packages (`actions`, `agent`, `agentops`, `api`, `dbhealth`, `deploy`, `localops`): pass. `cmd/serverdock`: the 8 tests that fail only as root, the shared-variables gate (fixed in `39eed3da`, rerun: pass, with `internal/deploy -run Shared`) and `TestStageBHangupRemovesItsRootCopy` (failed once under load, passed four times alone; this branch does not touch that code).

Sizes: JS 751.4 KB of 800 KB gzip; program 28.68 MB gzip of 40 MB, of which this branch's Go code is 61 KB.

## Not tested

- The full `go test ./...` (only the touched packages).
- Rollback and major upgrade on a real server (snapshot tests only). Wait ends and cancel with fakes only.
- A stopped database on a real server (tests with fakes).

## Notes

- Development or lab data made by an early build of this branch must be made again.
- The pictures for the public website come from CI only.
