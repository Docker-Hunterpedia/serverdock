# 0042 — Size ceilings until Phase 2 closes

**Status:** accepted. The maintainer approved raising the size limits for Phase 2 in writing (2026-12-23). The numbers were chosen from the measurements below. The approval does not cover idle RAM or CPU. **Date:** 2026-12-25. **Amends:** [ADR 0036](0036-operator-tools.md) and point 2 of [ADR 0039](0039-raise-binary-ceiling-25-5mb.md).

**Context.** With plans 0043 and 0044 (without adoption) merged, the panel's JavaScript is 514.4 KB gzip in total, over the old ceiling of 500 KB. The first load, which every page needs, is 44.8 KB and did not grow. The release binary is 24.8 MB of 25.5.

What is left of Phase 2 by its plans' estimates:

| Plan | Binary |
|---|---|
| 0044: adopting containers | 0.07 MB |
| 0045: builds and previews | 0.23 MB |
| 0046: servers and moving apps | 0.11 MB |
| 0047: terminal, explorer, push, AI access | 0.4 MB |

Together that ends near 25.6 MB, which is above the ceiling of ADR 0039. It is written here now so that the last merge does not have to find it out.

**Decision.**

1. The panel's JavaScript ceiling follows the measurement: with each merged block it is set to the measured total plus at most 5 KB, and never above **620 KB**. It is 519 KB now. Each track has its own line and its own limit in `web/scripts/size-check.mjs`. With plan 0047's service worker (a plain file, counted from then on) it is 525 KB, and with the Devices page 529 KB (2026-12-25).
2. The first load keeps its own limit. A screen's code loads with that screen.
3. The binary ceiling stays at **25.5 MB** until a merged block needs more. It may then be raised once, to at most **26.5 MB**, with the measured number added here.
4. The slim agent's ceiling (4.25 MB) and the idle RAM and CPU budgets do not change.
5. When Phase 2 closes, both ceilings are set again: the measured size plus at most 0.5 MB for the binary and 5 KB for the JavaScript.

**Consequences.**

- A block that grows more than planned shows up in the size check of its own track, not only in the total.
- The panel downloads more only on the screens that need it; an install that never opens a terminal never loads one.
- The program carries each script and style only compressed (2026-12-25). It used to carry the plain file as well, which cost 0.5 MB of the download and 1.5 MB on disk. A client that does not accept gzip gets the file unpacked while it is sent.

## Amendment (2026-12-25): the terminal chunk counts apart

**Context.** Plan 0047 adds xterm.js with its fit add-on, 82.5 KB gzip, measured. With it the estimates of the plans add up to about 646 KB, over the 620 KB of point 1. Nobody who does not open a terminal downloads it.

**Decision.**

1. The 620 KB ceiling is for everything loaded in normal use.
2. The terminal chunk, loaded only on "Open terminal", counts apart and has a hard limit of **90 KB** (`TERMINAL_LIMIT` in `web/scripts/size-limits.mjs`).
3. The size check prints both numbers and their sum. It fails when either is over, and when xterm.js's code is anywhere but in that one chunk, loaded on demand.
4. The CSS ceiling is raised by 1.5 KB for xterm.js's stylesheet.

**Who decided.** The coordinator, under the maintainer's written approval of higher size limits for Phase 2 (2026-12-23). The 646 KB does not include the steps F3 and F4 of plan 0045.

**Consequences.** The sum a browser can download is at most 710 KB. A page that imported the terminal statically, or a build setting that moved xterm.js into a shared chunk, fails the build.
