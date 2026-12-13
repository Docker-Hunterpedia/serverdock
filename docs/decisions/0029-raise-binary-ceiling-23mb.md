# 0029 — Raise the release binary ceiling from 22 MB to 23 MB gzip

**Status:** accepted (maintainer, 2026-12-13: raising budgets is approved) · **Date:** 2026-12-13 · **Amends:** the ceiling in [`docs/architecture.md`](../architecture.md) (set to 22 MB on 2026-12-11) and in `CONTRIBUTING.md`

**Context.**

- **The ceiling.** The release binary (linux/amd64, `-tags spa`, `-trimpath -ldflags "-s -w"`, `gzip -9`) was limited to 22 MB. It was raised from 21.5 MB on 2026-12-11 because the growth was Phase 1 feature code with no new dependency.
- **It was already over.** Measured on this branch with a local stdlib build (not the pinned release container):

  | Commit | What it is | gzip bytes |
  |---|---|---|
  | `20dd06d` | the branch base | 22,552,833 (already above 22,000,000) |
  | `4207ecf` | M10a, server enrollment | 22,631,177 (+78 KB) |
  | HEAD before the plan 0030 review fixes | plan 0030, server updates from the panel | 22,718,324 (+87 KB) |

  So the 22 MB figure had stopped being true before plan 0030 and nothing checked it: no CI step measures the binary. The release checklist asks for the number by hand.
- **Why the growth is acceptable.** M10a and plan 0030 add no new module (`golang.org/x/sys` moved from indirect to direct), no goroutine, timer or cache. The growth is feature code and its tests' fixtures are not linked.

**Decision.**

1. The release ceiling is **23 MB gzip** (23,000,000 bytes) for the `-tags spa` linux/amd64 binary, measured as above.
2. `docs/architecture.md`, `CONTRIBUTING.md` and `RELEASING.md` say 23 MB. ADR 0011 states the RAM and CPU ceilings only and is unchanged.
3. The SPA JS budget is separate and unchanged (`web/scripts/size-limits.mjs`; `JS_TRACKS.hostUpdatesRun` has its own written reason).

**Consequences.**

- At 22.72 MB there are about 280 KB of headroom, enough for one more feature of the size of plan 0030. The next feature that adds more than that needs its own written reason before it merges.
- **Follow-ups, before tagging a release:**
  - re-measure with the pinned release container (the local number is a stdlib build and can differ);
  - add a CI size check that fails above the ceiling, so the figure cannot drift again unnoticed.
- The ceiling is a release gate, not a footprint promise: the promise is RAM and CPU at idle (ADR 0011), which plan 0030 does not change.
