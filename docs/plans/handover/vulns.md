# Handover: known problems and end of support (plans 0059 and 0061)

Branch `wip/vulns`. Stopped on 2026-12-30: this is v0.5.0, and v0.3.0 comes first. It builds; it is not reviewed again since the second security review.

## State

- The points of the first security, systems and accessibility reviews and of the second security review ([reviews/vulns-security.md](reviews/vulns-security.md)) are worked in, with its recommended field "Never send names that begin with". What solved each is in the "review" sections of the two plans.
- Migrations `0040_security.sql` and `0041_dependencies.sql` follow `feat/phase-3a` without a gap. The decision is ADR 0061.
- Program size: about 200 KB more (gzip), within the 40 MB limit (ADR 0064).

## Tested, on 4c135a70

- `go vet ./...` and `go test ./...`: every package passed except these. `cmd/serverdock` and `internal/deploy` hit the 10 minute limit on a loaded machine (**not finished on this commit**; both passed on earlier commits of the branch, `cmd/serverdock` apart from the 8 tests that fail as root). Those 8 failed again, and `netpolicy` fails without IPv6.
- All browser tests, desktop, phone and dark, stopped before the end: 3286 passed, 10 failed, 77 skipped, 201 did not run. Most failures are the machine (`ERR_NETWORK_CHANGED`, TLS errors); the others were **not run again**, so they are not explained: `service-detail` (Restart stays disabled), `builds` (no "Git source saved."), `changes` (status text empty), `phone-pass` (two), `push-devices`, `shell` (dark, reflow).
- `security-pages` alone: 24 of 24. `svelte-check`, web script tests, `check:e2e`: passed.

## Next step

After v0.3.0: merge `feat/phase-3a`, check the migration numbers, run `cmd/serverdock` and `internal/deploy` with `-timeout 30m` and all browser tests again, then a review of the commits after the second security review.

## The child process under the unit (2026-12-30)

Tried once in an Ubuntu 24.04 container (1 GB, one processor) with the `[Service]` settings of the unit template, the real `serverdock` binary as the child and Canonical's real noble list: the list was read (39 MB private memory at most, about 50 s); priority 19 and `oom_score_adj` 1000 were set under the seccomp filter; a child over 96 MB ended itself; with `MemoryMax=64M` the kernel killed the child and the parent ran on.

That machine has cgroup v1. **`OOMPolicy=continue` itself was not tried**: systemd acts on it only with cgroup v2.

## Not tested

`OOMPolicy` on cgroup v2, a real OSV request, real lists over some days, `ReadRepoFiles` with a private repository.

## Pictures needed

`vulnerabilities-list`, `end-of-support-list` and `app-dependencies-list` in `docs/guides/images/` (the shots are in `site/scripts/guide-screens.mjs`).
