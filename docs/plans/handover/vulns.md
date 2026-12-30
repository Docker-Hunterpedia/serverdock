# Handover: known problems and end of support (plans 0059 and 0061)

Branch `wip/vulns`. Ready to merge, but not reviewed again since the second security review.

## State

- The points of the first security, systems and accessibility reviews and of the second security review ([reviews/vulns-security.md](reviews/vulns-security.md)) are worked in, with its recommended field "Never send names that begin with". What solved each is in the "review" sections of the two plans.
- Migrations `0035_security.sql` and `0036_dependencies.sql` follow `feat/phase-3a` without a gap. The decision is ADR 0061.
- Program size: about 200 KB more (gzip), within the 40 MB limit (ADR 0064).

## The child process under the unit (2026-12-30)

Tried once in an Ubuntu 24.04 container (1 GB, one processor) with the `[Service]` settings of the unit template, the real `serverdock` binary as the child and Canonical's real noble list: the list was read (39 MB private memory at most, about 50 s); priority 19 and `oom_score_adj` 1000 were set under the seccomp filter; a child over 96 MB ended itself; with `MemoryMax=64M` the kernel killed the child and the parent ran on.

That machine has cgroup v1. **`OOMPolicy=continue` itself was not tried**: systemd acts on it only with cgroup v2.

## Not tested

`OOMPolicy` on cgroup v2, a real OSV request, real lists over some days, `ReadRepoFiles` with a private repository.

## Pictures needed

`vulnerabilities-list`, `end-of-support-list` and `app-dependencies-list` in `docs/guides/images/` (the shots are in `site/scripts/guide-screens.mjs`).
