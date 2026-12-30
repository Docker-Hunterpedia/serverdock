# Handover: moving in (plan 0056), paused

Branch `wip/movein`, based on `feat/phase-3a` at 8e0796f. No review of the code yet.

## State

It builds. It is not a finished feature: ServerDock can be installed beside another panel, but no app can be moved yet and no page or action for moving exists.

## Done per step

| Step | State |
|---|---|
| S1 guest install | Done, except the two points under "Open points" |
| S2 installer | Done |
| S3 look at the old panel | Part only: the report's types (`internal/movein/report.go`) and the reading of the old proxy's rules from labels and files (`proxyrules.go`) |
| S4 records | Not started |
| S5 verdicts, groups, room, asking the old route | Done as plain functions. Nothing calls them yet |
| S6a values of the old apps | Done: the op `old_values` and the judge's option for Swarm. Nothing calls it yet |
| S6b and later | Not started |

## Open points

- S1: the page of Git webhooks does not say yet that webhooks do not arrive on a guest.
- S1: the message about an app that shares the panel's address is unchanged for a guest.
- S3 missing: the Swarm reads for the look, `old_look`, the `movein` tables (no migration was added) and the action `movein.look`.
- S3, to decide: the plan reads the proxy's files with a helper container that runs ServerDock's program. There is no image with the program in it. A helper that is never started, read with Docker's archive call, is simpler, but it reads as Docker's daemon (files with mode 600 too). Security has to agree before that.
- S5: an address list (`ipAllowList`) on a host gives "sign-in not known", so a login has to be set. The plan did not say this; it is the safe side.
- The agent's own list of reserved ports is read once at start. 8443 is refused for new choices only, so an app that already has 8443 keeps being served after an update, but its port settings cannot be saved again.
- For plan 0058: the start time of the certificate wait of waiting domains has to be reset at the finish.
- For S7: ServerDock's own clean-up of Docker can remove stopped containers and images of the other panel.
- Merging `feat/phase-3a` as it is now gives one conflict, in `CHANGELOG.md`.
- No guide yet (S11). The rule of this repository is that a feature ships with its guide.

## Tested

- `go build ./...`, `go vet`, `gofmt`.
- `go test` of `internal/deploy`, `domains`, `statebackup`, `agent`, `agent/proxy`, `agent/dockerapi`, `agentops`, `checks`, `front`, `movein`, `adopt`: passed.
- `go test ./cmd/serverdock`: run in full once. Ten tests failed. Eight are known to fail only when run as root. Two were caused by this work, were fixed, and passed in a filtered run afterwards. The full package was not run again.
- `npm run check`: passed.
- `TestE2EInstallBesideAnotherPanel` on Debian 12 in a system container, with a stand-in for Dokploy: passed (refused without `--beside`, installed, upgraded, the other panel unchanged). It ran before `old_values` and before the installer got its step name `front`.

## Not tested

- A real Dokploy or Coolify, a real machine, other distributions, arm64.
- `old_values` against a real Docker. Its tests use a fake daemon with invented data, and the cgroup v2 case is made by hand, not recorded.
- The install scenarios that stop the installer after each step, with the new step `front`.
- Lint of the new code alone: the run was stopped before it gave a result.
- Browser tests.

## Next step

Finish S3 (`old_look`, tables, `movein.look`), after the question about the helper. Then S4. Reviews needed for the code: reviewer, security (installer, `old_values`, proxy rules, asking the old route), systems (listeners, installer), footprint.
