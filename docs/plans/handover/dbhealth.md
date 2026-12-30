# Handover: database health (plan 0064, part A)

Branch: `wip/dbhealth`. The maintainer closed the scope of v0.3.0: database health belongs to a later version and is not merged now. Part B of the plan (staging with data) was not started.

## State

Part A is built and approved by the third review (security and systems). The review's three "should" points are done in `9b42234b`, each with a test seen failing first; that commit itself was not reviewed. No open review point. The branch adds no migration.

Built: a Health page per database (PostgreSQL, MySQL, Redis, MongoDB) with a reading on request and slow queries; turning slow queries on and off (PostgreSQL) and clearing the record; guide `docs/guides/database-health.md`; API and tests. Nothing runs in the background and nothing is stored: the live deploy's snapshot says what a database loads.

## Tested on 9b42234b

- `make build` (the web build was made just before, and no web file changed after it): OK.
- `go vet ./...`, the integration-tag vet of `cmd/serverdock` and `internal/localops`, `gofmt`: clean.
- `go test -tags integration ./cmd/serverdock -run '^TestIntegrationDatabaseSlowQueries$'`: pass.
- `go test -tags integration ./internal/localops -run TestIntegrationDBHealth`: pass.
- `web/e2e/database-health.spec.ts` on desktop, phone-390 and dark: 24 passed.
- `go test ./internal/dbhealth`: pass.

Just before that commit (same web files): `npm run check` (147 node tests pass), `npm run check:e2e`, JS 703.1 KB of 800 KB gzip.

## Left

- The full `go test ./...` on `9b42234b` did not finish (stopped while the first part, `./cmd/...`, was waiting or running). Run it all. Known failures here: 8 tests of `cmd/serverdock` that fail only as root, and `netpolicy` `TestDialerJudgesTheDialledAddress` without IPv6.
- Then merge the branch the release is made from again and repeat the checks above.

## Notes

- Development or lab data made by an earlier build of this branch must be made again.
- Rollback and major upgrade are tested on the snapshot only, not on a real server. Wait ends and cancel are tested with fakes only.
- Screenshots of the web UI for the website come from CI only.
