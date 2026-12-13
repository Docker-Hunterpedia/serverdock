# 0034 — Raise the release binary ceiling from 23 MB to 23.5 MB gzip

**Status:** accepted. The maintainer approved raising sizes and budgets for phase 2, and plan 0031's pre-agreed rule allows about 23.5 MB with a written reason. **Date:** 2026-12-13. **Amends:** [ADR 0029](0029-raise-binary-ceiling-23mb.md), [`docs/architecture.md`](../architecture.md), `CONTRIBUTING.md`, `RELEASING.md` and `.github/scripts/binary-size.sh`.

**Context.**

- **The 23 MB ceiling** dates from ADR 0029. It applies to the linux/amd64 `-tags spa` binary built with `-trimpath -ldflags "-s -w"` and measured with `gzip -9`. It left about 280 KB of headroom.
- **What M10 has cost so far** (local stdlib builds, not the pinned release container):

  | Point | gzip bytes | Change |
  |---|---|---|
  | before M10b | about 22,730,000 | |
  | M10b, remote operations (plan 0031) | 22,891,627 | +160 KB (plan budget +120 KB) |
  | M10c steps 1 to 5 (plan 0032): slim-agent refactor, agent manifest and shared download code, stamped installer embed, `serverdock servers install` | 22,983,659 | +93 KB (plan budget +20 KB) |

  That leaves 16,341 B. The rest of M10c (the agent upgrade, the guard and `servers.upgrade_agent`) and M10d (plan 0033, certificate renewal and master-key re-key, +30 KB budgeted) will not fit.
- **Why the growth is acceptable.**
  - It adds no new module.
  - It is feature code that the hub needs: it enrolls, installs, upgrades and renews agents on other servers.
  - The proxy-free agent that runs on worker servers is a separate binary (`serverdock-agent`, 3.77 MB gzip), so the growth does not reach those servers.
  - The promise ServerDock makes is idle RAM and CPU (ADR 0011). Binary size changes neither.
- **The alternatives cost more.**
  - Moving the release and installer tooling out of the main binary would make the operator fetch a second tool, just to add a server.
  - Cutting M10c or M10d features would drop parts of the Phase 2 exit criteria.

**Decision.**

1. The release ceiling is **23.5 MB gzip** (23,500,000 bytes), measured as in ADR 0029.
2. These are updated to the new figure: `.github/scripts/binary-size.sh` (`CEILING=23500000`), its test, `docs/architecture.md`, `CONTRIBUTING.md` and `RELEASING.md`.
3. The slim agent (`serverdock-agent`) has its own budget in plan 0032. It is not counted here.

**Consequences.**

- About 516 KB of headroom is left at 22.98 MB. That is enough for the rest of M10c and for M10d, with room for their estimates to be wrong in the same way M10b's and M10c's were.
- **Measured after M10d** (local stdlib build, commit 01fe4dc): 23,089,228 B, about 410 KB under the ceiling. Over the window f324ef1..01fe4dc the binary grew by 95,823 B gzip: about 81 KB is M10d (the re-key and recovery tooling about 29 KB, certificate renewal about 33 KB) and about 15 KB is the M10c fixes. That is above plan 0033's +30 KB estimate because the re-key and recovery tooling is admin-only code in the hub binary; it needs no new module. The slim agent grew from 3,894,589 to 3,918,648 B (+24,059 B, against a plan limit of +8 KB) for the CSR, the identity install and the renewal dial loop. The idle memory of the slim agent was not measured, because it needs an enrolled host; it is a release check.
- Measure again after M10c and after M10d. Any feature that would leave less than 100 KB needs its own written reason before it merges.
- Before tagging, measure again with the pinned release container, as ADR 0029 says. The local figure is a stdlib build.
