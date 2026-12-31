# Handover: restore ServerDock from the dashboard (plan 0054, part A)

Branch `wip/restore`. Delete this note after the merge.

## State

- Built: plan steps S1 to S7, the review changes of accessibility, systems and security (required and the chosen minor ones), the "Restore tests" of the plan, `feat/phase-3a` with Stop and Start merged, sample data for the demo, the guide picture.
- Tested on the final product code: `go vet` (also with the integration and e2e tags), the Go tests of the touched packages (8 tests of `cmd/serverdock` fail when run as root: SSH keys, terminal job, updates set job; they did so before), `restore.spec.ts` on desktop, phone-390, dark and forced-colors, the script tests, the Docker integration tests `TestOutside*`, and on real systemd in containers `TestE2ERestoreFromDashboard`, `TestE2ERestoreAtStart`, `TestE2ERestoreForm1ThenDowngrade` and `TestE2ERestoreForm2ThenInstallShReinstall`.
- Memory of the practice run, measured in a container (not a real server, a 61 MB database): the process peaked at about 145 MB, under a 384 MB limit and under a 1 GB limit beside 600 MB of other load; nothing was killed.

## Open

- When the load-data branch is merged: `internal/restore/blocked.go` must also refuse while the table `loads` has a row in state `waiting`, `arriving`, `ready` or `running`.
- Screenshots from the CI artifact if the `screens` check says stale.
- Plan S8 on a real 1 GB server: `memory.peak`, `high` and `oom_kill` of the unit before and after a practice run; write the numbers into `docs/architecture.md`.
- The security reviewer's one look at the changes.
