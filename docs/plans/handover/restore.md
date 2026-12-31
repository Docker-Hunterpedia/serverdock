# Handover: restore ServerDock from the dashboard (plan 0054, part A)

Branch `wip/restore`. Delete this note after the merge.

## State

- Built: plan steps S1 to S7, the review changes of accessibility, systems and security (5 required), the "Restore tests" of the plan, `feat/phase-3a` with Stop and Start merged, sample data for the demo.
- Tested: `go vet`, the Go tests of the touched packages (8 tests of `cmd/serverdock` fail when run as root: SSH keys, terminal job, updates set job; they did so before), web checks and build, `restore.spec.ts` on desktop, phone-390, dark and forced-colors, the script tests.

## Open

- `TestE2ERestoreFromDashboard` (real systemd: a whole web restore, two failing restores in a row, the go-back lines on the console) has **never run**. It takes about 35 minutes (two waits of 11 minutes).
- `TestE2ERestoreAtStart` ran before the last merges only.
- When the load-data branch is merged: `internal/restore/blocked.go` must also refuse while the table `loads` has a row in state `waiting`, `arriving`, `ready` or `running`.
- The guide picture `docs/guides/images/restore-from-s3-page.webp`, and the screenshots from the CI artifact if the check says stale.
- Plan S8 on a 1 GB server: `memory.peak`, `high` and `oom_kill` of the unit before and after a practice run; write the numbers into `docs/architecture.md`.
- Security review: the second review was not finished (see `reviews/restore-security.md`, "Not looked at"). The five required points are done; the fixes are not reviewed.
- Systems and accessibility reviews of the fixes.
