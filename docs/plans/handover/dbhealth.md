# Handover: database health (plan 0064, part A)

Branch: `wip/dbhealth`. It ships after v0.3.0, so it is not merged into `feat/phase-3a`. Part B of the plan (staging with data) was not started. This branch adds no migration.

## Stopped on 2026-12-31 at the maintainer's request (this section wins over older lines)

Ships in **v0.4.0**. Both reviews approved and the maintainer approved the screens on 2026-12-31. `feat/phase-3a` with networks and the restore is merged in (`deafa956`) and everything builds. **Not done after this merge:** the tests, and a look whether the merge changed an approved screen (`Dialog.svelte` and `app.css` changed on phones).

## State

Part A is built, with its guide and pictures. `feat/phase-3a` at `cc51bae1` is merged in. The second reviews: systems approved; security asked for two points about query texts, done with the minors of both in `a8464a3d`. Waiting for that commit to be looked at and the maintainer's yes on the screens.

## CHANGELOG text

Add this under the release that ships it (it is not in `CHANGELOG.md`, so that v0.3.0 does not list it):

```markdown
### Database health
- A database has a **Health** page: connections, size, cache hits, long and slow queries, and a plain sentence for what stands out. It is read when you open it, never in the background. [Guide](docs/guides/database-health.md).
- For PostgreSQL, **Turn on slow queries** adds `pg_stat_statements` to what the database already loads and deploys it again; a database that does not start with it is started as before.
- Query texts are hidden until an administrator asks, with comments and quoted values removed as far as ServerDock can tell.
```

## Tested on `a8464a3d`

- Integration, `TestIntegrationDBHealth`: PostgreSQL 14, 17, 18, MySQL 8.4 and 9.7, Redis, MongoDB: pass, none skipped. Without the MySQL fix it fails on both versions.
- Integration, `TestIntegrationDatabaseSlowQueries`: pass.
- `go test` of `localops`, `dbhealth`, `deploy`: pass. `go vet`, `gofmt`: clean.

## Tested earlier, on the tree of `8e9efc42`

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
