# Handover: known problems and end of support (plans 0059 and 0061)

Branch `wip/vulns`, ready for reviews. It ships after v0.3.0 and is not merged into `feat/phase-3a`.

## Stopped on 2026-12-31 at the maintainer's request (this section wins over older lines)

Ships in **v0.4.0**. Commits for the seven systems points and for the fourth security review's points are written, `feat/phase-3a` at `0d44fe3a` is merged in, and everything builds. The reviews: [systems](reviews/vulns-systems.md), [security 4](reviews/vulns-security-4.md).

**Next:** 1. compare the commits after `32b9c095` with both reviews, point by point, then a short confirmation by both; 2. run the unit and browser tests again on the last commit (the full run after the merge was not finished or not reported); 3. new pictures of the screens and the maintainer's yes (not asked yet).

## For the changelog of the release after v0.3.0

Kept here so that they are not in v0.3.0's notes. Move them into `CHANGELOG.md` when this branch is merged; the links there start at the repository root.

### Security checks
- **ShieldDock › Vulnerabilities** compares the server's packages with Ubuntu's or Debian's security list and CISA's list of problems used in attacks. Off until you switch it on; only public files are downloaded. [Guide](../../guides/vulnerabilities.md).
- **ShieldDock › End of support** shows until when the system, Docker, databases and apps get security fixes. [Guide](../../guides/end-of-support.md).
- **ShieldDock › App dependencies** checks an app's lock file against OSV.dev. Off for every app until an administrator switches it on, because names and versions of the packages are sent. Names that must stay private can be kept from being sent. [Guide](../../guides/app-dependencies.md).

## State

- The points of the first security, systems and accessibility reviews of the second security review ([reviews/vulns-security.md](reviews/vulns-security.md)) of the third and fourth, and of the systems review of the code are worked in, with its recommended field "Never send names that begin with". What solved each is in the "review" sections of the two plans.
- `feat/phase-3a` at `0d44fe3a` (with networks) is merged in. The migrations are `0041_security.sql` and `0042_dependencies.sql`, after `0040_networks.sql`. The decision is ADR 0061.
- Guides with their pictures are in.
- Program: 28,840,630 bytes gzip for `make build`, within the 40 MB limit (ADR 0064). Web JavaScript in normal use: 758.7 KB of 800.

## Tested (2026-12-31)

- `go vet ./...`, `go test ./...` in three parts: all pass except the 8 tests of `cmd/serverdock` that fail as root and `netpolicy` without IPv6. One more `cmd/serverdock` failure (the shared-variables decision for the two new actions) is fixed and was run again alone.
- `svelte-check`, web script tests, `check:e2e`, website build and gates.
- Browser, desktop, phone-390 and dark: `security-pages`, `axe-routes`, `phone-pass`, `shell`, `overview`, `service-detail`, `builds`, `changes`, `push-devices`, `setup`, `access-stepup`: 777 passed, 8 failed with `ERR_NETWORK_CHANGED` on this machine and passed when run again. The other specs were not run.
- The child process under the unit (2026-12-30): in an Ubuntu 24.04 container (1 GB, one processor) with the `[Service]` settings of the unit template, the real binary as the child and Canonical's real noble list: read with 39 MB private memory at most in about 50 s; priority 19 and `oom_score_adj` 1000 set under the seccomp filter; a child over 96 MB ended itself; with `MemoryMax=64M` the kernel killed the child and the parent ran on.

## Not tested

`OOMPolicy=continue` itself (that machine has cgroup v1; systemd acts on it only with cgroup v2), a real OSV request, real lists over some days, `ReadRepoFiles` with a private repository.
