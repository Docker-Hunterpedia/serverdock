# 0038 — Raise the release binary ceiling from 23.5 MB to 24 MB gzip

**Status:** accepted. The maintainer approved raising the two size limits for Phase 2 in writing (2026-12-23). The approval covers the binary and the panel's JavaScript. It does not cover idle RAM or CPU. **Date:** 2026-12-24. **Amends:** [ADR 0034](0034-raise-binary-ceiling-23-5mb.md), [`docs/architecture.md`](../architecture.md), `CONTRIBUTING.md`, `RELEASING.md` and `.github/scripts/binary-size.sh`.

**Context.** linux/amd64, `-tags spa,nobadger,nomysql,nopgx`, `-trimpath -ldflags "-s -w"`, `gzip -9`, local builds with the same panel build in each:

| Point | gzip bytes | Change |
|---|---|---|
| operator tools, with the release tags (plan 0038, ADR 0036) | about 21,670,000 | |
| environments and members, request logs and app protection, DNS providers and tunnel (plans 0039 to 0041) | 23,236,542 | about +1.57 MB |
| MongoDB and ClickHouse (plan 0042) | 23,283,934 | +47 KB |
| PgBouncer (plan 0042) | 23,334,579 | +51 KB |
| shared base of app shapes (plan 0043) | 23,363,957 | +29 KB |

That leaves 136 KB. Volume backups, database upgrades, app shapes and public ports do not fit.

- **No new module:** the module count stayed at 134 in the last four rows. The growth is feature code.
- **It does not reach other servers:** they run the slim agent, which has its own limit (4.25 MB).
- **It costs disk and one download,** not idle memory or CPU, which are the promise ServerDock makes (ADR 0011).
- **The alternative** is a second download for some features. That makes setup and upgrades harder for every user, to save half a megabyte.

**Decision.**

1. The release ceiling is **24 MB gzip** (24,000,000 bytes), measured as above.
2. The panel's JavaScript ceiling stays at **500 KB** ([ADR 0036](0036-operator-tools.md)); the total is 461.8 KB now. A track that needs more names its size and its reason here first.
3. The idle RAM and CPU budgets do not change.

**Consequences.**

- About 636 KB are left. Each merged track is measured, and a new module needs its own written reason.
- Before a tag, measure again in the pinned release container (ADR 0029).
