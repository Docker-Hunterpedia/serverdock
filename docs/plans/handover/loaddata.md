# Handover: loading data (plan 0057)

Branch `wip/loaddata`, for v0.4.0. Built on `feat/phase-3a` at `cc51bae1`. Not merged, not pushed.

## Stopped on 2026-12-31 at the maintainer's request (this section wins over older lines)

Ships in **v0.4.0**. The required point of the [third security review](reviews/loaddata-security-3.md) is written (`9167638c`), with the test that a cancelled job takes its file, and MongoDB's failed load writes no rows into the log (`000b5f74`). The migration is `0041_loads.sql`, both guide pictures are in, `feat/phase-3a` at `2dd15a02` is merged in, and everything builds. This settles points 2 and 5 of "Open".

**Next:** 1. merge `feat/phase-3a` again; 2. a short confirmation by security of the timer fix; 3. the open systems points, if any are left; 4. the tests with real databases and the browser tests again on the last commit; 5. show the dialogs to the maintainer (not asked yet).

## State

The code and security reviews are answered, the points of the second security review too. Proofs on a real Docker pass: round trips of the four engines and of a volume, hostile dumps, kill at ten points, put back the backup, a restored state backup with a load running, MySQL 8.4 and 9.7 (`SD_IT_MYSQL=mysql:9.7.4` runs the tests with "Load" and `mysql` in their name against 9.7). `go test ./...` fails only for the 8 tests that need a user other than root and `netpolicy` without IPv6.

## Open

1. A third look by security at the commits after `ce548fcf`.
2. Guide pictures `docs/guides/images/loading-data-dialog.webp` and `loading-data-ready.webp` (`site/scripts/guide-screens.mjs`). Without them the site does not build.
3. The maintainer has not seen the dialogs.
4. WebKit and Firefox: the specs have not run there.
5. No test for the wiring `OnDone` to `JobEnded` in `cmd/serverdock/server.go`. MongoDB's container log after a failed load is not checked for rows.
6. CI screenshots after the merge (migration is `0041_loads.sql`).
