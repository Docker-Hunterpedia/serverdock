# Handover: Stop and Start (plan 0052)

## State

Paused. The code is complete on branch `wip/stopstart`, with one failing browser test (see the end). It is not merged into `feat/phase-3a`.
The last code commit is `57f41f6`. It contains `feat/phase-3a` as it was then.
The database migration is `0035_stop_and_start.sql`. If another 0035 lands first, rename this one.
A migration is never edited once it is merged.

## Done

- Plan steps S1 to S6: actions, jobs, resync, proxy 503, dashboard, CLI, guide, changelog.
- The required changes of the first reviews: systems, security, code and accessibility.
- The "should" points of the code review and of the security review.
- The second systems review:
  - Confirming a restored app takes its restored stop back. A failed stop-first deploy of such
    an app brings the old version back.
  - A Stop or Start cut off by a restart ends as cancelled. A Start on a server that is away
    ends as deferred. A static site shows a failure only while the proxy lacks its routes.
  - The index on jobs is `jobs_lock(lock_key, id)`. With 60 services and 20,000 jobs the list
    query took 21 ms (178 ms with the old index, on a busy machine).
  - All three "should" points, and tests for: leaving the page while the question loads, a
    refused Start of a static site, the alert wiring, the migration on a filled v0.2.1 database.

## Open review points

1. **The guide's picture is missing** (required by the code review and both systems reviews).
   `docs/guides/stop-and-start.md` shows `images/stop-and-start-dialog.webp`, which does not
   exist. Take a picture of the question the dashboard asks before a Stop: the dialog
   "Stop <project>/<app>?" with the addresses that will answer "This service is stopped". Save it
   as `docs/guides/images/stop-and-start-dialog.webp`, in the style of the other guide pictures.
2. **The changes made after the second systems review have not been reviewed** (commits
   `91d72ce` and the test after it). Ask a systems reviewer to look at them.
3. **Screenshots of the website** are stale, because `web/src` changed. Refresh them from the CI
   artifact as `CONTRIBUTING.md` says.

## Known limits (written, not fixed)

- On a remote server, Start does not deploy again when the containers are gone. The page says
  "Failed to start" and the person presses Redeploy.
- There is no alert about old backups. A stopped database gets no new backup.
- A static site that a restored backup says was stopped stays stopped. The person presses Start.
- The test of the alert wiring reads the source of `cmd/serverdock/server.go`.
- The jobs that a server's resync settles are tested as a function (`settledAfterJob`), not end
  to end.

## Tested

On `57f41f6`:

- `go vet ./...`; `go test` of `internal/deploy`, `store`, `jobs`, `alerts`, `appcli`, `api`,
  and a few tests of `cmd/serverdock` (wiring and size).
- `npm run check` (140 node tests), `check:e2e`, `npm run build` (JS in normal use 689.6 KB of 800).
- Browser specs `stop-and-start` and `services` on desktop, phone-390, phone-320 and dark: see
  "Result of the last browser run" below.

Earlier, not repeated on `57f41f6`:

- `go test` of `changes`, `databases`, `backup`, `compose`, `previews`, `templates`, `actions`,
  `auth`.
- The whole of `cmd/serverdock` as root: nine tests fail (`TestSSH*`, `TestTerminalJob*`,
  `TestUpdatesSetJob`, `TestStageBHangupRemovesItsRootCopy`). The same nine fail on
  `feat/phase-3a` without this work.
- Browser specs `processes`, `overview` (desktop, phone-390), `environments`, `service-detail`.
- `TestE2EStopAndStart` (`internal/e2e`) passed on Ubuntu 24.04 with its own Docker daemon: kill
  of ServerDock during a Stop, restart of ServerDock, restart and kill of Docker, Docker restart
  while ServerDock is down, an app in a crash loop. It ran before the reviews' later changes.

## Not tested

- A remote server with a real agent (only fakes).
- Other Linux distributions for the end-to-end scenario.
- A screen reader by hand.

## Next step

Add the picture, have the last changes reviewed, merge the newest `feat/phase-3a`, check the
migration number, run CI, then merge.

## Result of the last browser run (on `57f41f6`)

220 passed, 22 skipped, 2 failed. Go, `npm run check` and the build passed.

Both failures are the new test "Leaving the page while the question before a Stop is being read
asks nothing later" in `web/e2e/stop-and-start.spec.ts`, on desktop and on dark: the click on the
breadcrumb link "Projects" timed out after 30 s. The same test passed on phone-390 and phone-320.
The likely cause is the test (that link is probably not clickable at wide widths), but this was
not checked. First thing to do: fix the test (leave the page by another link) and run the spec
again. Do not merge with it failing: CI runs it.

The specs `processes` and `overview` last ran on `92eee47`, `environments` and `service-detail`
before that.
