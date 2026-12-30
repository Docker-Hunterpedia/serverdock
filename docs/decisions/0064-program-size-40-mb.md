# ADR 0064 — The ServerDock program may be 40 MB compressed

Date: 2026-12-29 · Status: accepted by the maintainer · Replaces the server's ceiling of [ADR 0051](0051-community-templates.md) (28 MB). The slim agent's ceiling (4.45 MB, [ADR 0042](0042-size-ceilings-until-phase-2-closes.md)) stays.

## Context

The release program (linux/amd64, `gzip -9`) measured 28.01 MB on `feat/phase-3a` on 2026-12-29, just above its ceiling, before most parts of Phase 3 were merged. The thirteen parts in work add about 1.4 MB (three measured, ten estimated). Parts that are not started come on top.

What could be cut instead:

- Repacking the community templates saves about 0.3 MB and loses nothing. It is done anyway. Measured 2026-12-30 (linux/amd64, `gzip -9`, local build with the flags of CI): the program went from 28,034,220 to 27,712,093 bytes (322,127 less). Listing the templates, opening one and reading a logo allocate no more than before, and no more memory stays.
- Building our code without inlining saves up to 1.2 MB, and made the request guard almost three times as slow (1.7 to 4.7 µs).
- A Caddy of our own without the parts we do not use saves 0.6 MB or more, and we would have to carry its security updates.

## Decision

The ceiling of the server's release program is **40,000,000 bytes `gzip -9`**, set by the maintainer. The suggestion was 29.7 MB; the maintainer chose more room for Phase 3. It is now the same figure as the general budget for the program in `docs/architecture.md`.

## Consequences

- The size costs download time and disk space. The budgets for idle memory and processor do not change, and a bigger program is no reason to raise them.
- The ceiling no longer warns early: CI fails only above 40 MB. So each plan still states what it adds, and the footprint review compares the measured size with the last release (v0.2.0: 27.45 MB on amd64, measured 2026-12-26).
- The room is not a goal. New large dependencies still need a written reason.
