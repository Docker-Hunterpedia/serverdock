# Handover: networks (plan 0053, ADR 0056)

Branch `wip/networks`, ready to merge. Delete this file and `reviews/networks-systems.md` after the merge.

## State

Built. The security review's 12 points, the accessibility review's 16 points and the systems review's 9 required changes are in the code. The migration is `0037_networks.sql`. Differences from the plan are in `docs/plans/0053-networks.md`, "Built".

The systems review was never finished by its reviewer and the changes since 45b5ee7 had no second review by security, accessibility or systems.

## Real-container cases

In `internal/deploy/networks_*integration_test.go`; all passed on Docker 29. CI runs them with the rest of `internal/deploy`, except two that need a throwaway daemon and are skipped unless set:

- `TestNetworksSurviveADockerRestart`: `SD_TEST_DOCKERD_RESTART`, `SD_TEST_DOCKERD_KILL` (run in a `docker:29-dind` container).
- `TestNetworksWhereDockerDoesNotFilterRefuses`: `SD_TEST_NO_FILTER` (dind with `"iptables": false`; it shows the attack works there, then the refusal).

## Not tested

- A reboot of the machine; ServerDock really killed mid-apply (the half-applied state is made by the test).
- Docker 25 and the nftables firewall backend; `bridge-nf-call-iptables=0` on a real system (unit test only).
- Two installs on one Docker (unit test only); IPv6 on real containers.
- A preview made by a webhook (the test writes the preview row itself).
- Screen reader and browser zoom.
- A restore of a state backup, and an upgrade from v0.2 and back, with networks.

## For the project page

The tab's content is `web/src/lib/networks/ProjectNetworks.svelte` (prop `project`), now at `/projects/[project]/networks`. What the canvas needs is in the plan, "Built".
