# 0039 — Raise the release binary ceiling from 24 MB to 25.5 MB gzip

**Status:** accepted. The maintainer approved raising the size limits for Phase 2 in writing (2026-12-23). The number was chosen from the measurements and estimates below. The approval does not cover idle RAM or CPU. **Date:** 2026-12-24. **Amends:** [ADR 0038](0038-raise-binary-ceiling-24mb.md), [`docs/architecture.md`](../architecture.md), `CONTRIBUTING.md`, `RELEASING.md` and `.github/scripts/binary-size.sh`.

**Context.** Measured as in ADR 0038 (linux/amd64, the release tags, `gzip -9`, local builds):

| Point | gzip bytes | Change |
|---|---|---|
| shared base of app shapes (plan 0043; last row of ADR 0038) | 23,363,957 | |
| volume backups, backup targets, the release step, IPv6, static files (plans 0042 and 0043) | 23,617,739 | +254 KB |
| database upgrades, processes and several copies (plans 0042 and 0043) | 23,834,805 | +217 KB |

That leaves 165 KB. The rest of Phase 2, by the estimates in its plans:

| Plan | Estimate |
|---|---|
| 0043: public ports, database access, static sites | about 0.1 MB |
| 0044: config file, adoption, `serverdock up`, templates | 0.25 MB (one measured part came out 31 KB above its estimate) |
| 0045: builds and previews | 0.23 MB |
| 0046: servers and moving apps | 0.11 MB |
| 0047: terminal, explorer, push, AI access | 0.4 MB |

Together about 1.1 MB, so about 24.95 MB. Parts measured so far were often larger than estimated.

- **It does not reach other servers:** they run the slim agent, which keeps its own limit of 4.25 MB.
- **It costs disk and one download,** not idle memory or CPU, which are the promise ServerDock makes (ADR 0011).
- **The alternatives:** raise it a little with every track, which turns the limit into a formality; or a second download for some features, which makes setup and upgrades harder for every user.

**Decision.**

1. The release ceiling is **25.5 MB gzip** (25,500,000 bytes) until the end of Phase 2.
2. The panel's JavaScript ceiling stays at 500 KB; the total is 470.8 KB now.
3. The slim agent's ceiling and the idle RAM and CPU budgets do not change.
4. When Phase 2 closes, the ceiling is set again, to the measured size plus at most 0.5 MB.

**Consequences.**

- Each merged track is still measured, and a new module needs its own written reason.
- Before a tag, measure again in the pinned release container (ADR 0029).
