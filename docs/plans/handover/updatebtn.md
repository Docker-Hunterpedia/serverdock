# Handover: the update button (plan 0054, part B)

Phase 3 is paused. Branch `wip/updatebtn`; the last code commit is `46ed32e` (a merge of `feat/phase-3a` as it was then).

## State

**It builds. Do not merge it as it is: one test fails because of this branch** (first open point).

Part A of plan 0054 (restore) is not part of this work.

## Done

- The **Update** button (top bar, phone menu, Settings > Updates) and one dialog: what is new, the steps the server reports, every end.
- The signed news file (`serverdock-news.txt`): built by `reltool news`, checked in the dry run of the release, signed by hand (`RELEASING.md`). No update depends on it.
- The full-disk rules: space set aside in `DATA/update.reserve`; a start that fails with under 1 MB free waits 10 min 10 s (longer than the unit's start-limit window) instead of restarting until systemd gives up; a passed trial stays passed; a stop during the wait is a clean stop.
- Guide `docs/guides/update-serverdock.md`, CHANGELOG, architecture and security pages, plan 0054 section D13.
- Reviews: security approved (its required change and all "should" items done); accessibility approved (three required changes done, "should" 1 to 4 done); systems approved with no required change (third round; its four optional points are done).

## Open

### 1. Fix a failing test (needed before any merge)

`TestOneMoreExtendAfterRunnerAndUntilReady/one_more_extension_when_the_runner_returns` (`cmd/serverdock/startnotify_test.go`) wants 2 `EXTEND_TIMEOUT_USEC` messages. It now gets one more.

Cause, from reading the code: in `runServer` (`cmd/serverdock/server.go`), after `update.Boot`, the heartbeat is stopped and started again on every start (`hb.Stop(); hb = beat()`), and each start sends one extension.

Fix: start the heartbeat anew only when `Boot` really waited for space, for example count the tries inside the function given to `retryFullDisk` and restart only when there was more than one. The reason for the restart must stay: the cap on the migration counts from the start of the heartbeat, and a wait in `Boot` of up to 10 minutes would use it up. Do not change the test. Then run all of `go test ./cmd/serverdock`.

### 2. Before the pull request

- Merge the newest `feat/phase-3a` (conflicts so far: `CHANGELOG.md`; check that lines stay under "Unreleased" and not under a released version), then `make openapi` and `cd web && npm run types`.
- Two guide pictures are missing: `docs/guides/images/update-serverdock-page.webp` (Settings > Updates) and `update-serverdock-dialog.webp` (the dialog with its list of news). The maintainer side takes them; shots are listed in `site/scripts/guide-screens.mjs`.
- The `screens` check will report stale: refresh from the CI artifact (`CONTRIBUTING.md`, "Refresh screenshots"), never from a local capture.
- The `install-e2e` workflow has two new scenarios (`TestE2EUpdateOnAFullDiskOfABadVersion`, `...OfAGoodVersion`, about 13 minutes each). They have not run in CI.

### 3. Left out on purpose or not done

- No "Updating" label on the button while an update runs and the dialog is closed (accessibility "should" 5): the shell reads only on load, so the label could stay after the end.
- Every try of the trial counts, also one that failed only on a full disk (decision and reason in plan 0054, D13). Worth a new look when every version that can be gone back to has the wait.
- Accepted limits: nothing serves while the disk is full; a way back to a version without the wait (0.2.x before this) on a disk that is still filling can end at systemd's start limit (`sudo systemctl reset-failed serverdock` is the way out); a disk that goes full and free five times in 10 minutes can reach the limit too.
- The published 0.1.0 CHANGELOG section would fail the news check (a line over 200 characters). Only the version being released is checked.

## Tested, on `46ed32e`

- `go vet ./cmd/serverdock ./internal/update ./internal/api ./internal/actions`: ok.
- `go test ./internal/update ./internal/api ./internal/actions`: ok.
- `go test ./cmd/serverdock`: fails 8 tests that fail only as root (the SSH key, SSH way-in, terminal job and `TestUpdatesSetJob` tests) **and** the heartbeat test of open point 1.
- `npm run check` (svelte-check 0 errors, 134 node tests), `npm run check:e2e`, `npm run build`, `make build`: ok. First load 47.2 KB gzip, all JavaScript 690.6 KB of 800 KB.
- Browser specs `update-dialog` and `maintenance` on desktop, phone-390 and dark: 78 passed. On an earlier commit also on phone-320 (104 passed).
- `TestE2EUpdateOnAFullDiskOfABadVersion` with real systemd and a full ext4 image (ubuntu 24.04): passed. The good-version scenario passed on an earlier commit (before the last three code changes).

## Not tested

A real update watched in a browser; time away during a restart; a screen reader and 200% zoom; XFS and btrfs; a disk filled by root processes; arm64 and other distributions; a way back to an older release with no wait; the release workflows and real signing of the news file.

## Next step

Fix open point 1, run `go test ./cmd/serverdock`, then merge `feat/phase-3a` and take the pictures.
