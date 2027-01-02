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

1. The panel's JavaScript ceiling follows the measurement: with each merged block it is set to the measured total plus at most 5 KB, and never above **620 KB** (**636 KB** since the amendment of 2026-12-26, below). It is 519 KB now. Each track has its own line and its own limit in `web/scripts/size-check.mjs`. With the screens of plan 0045 ("Build in GitHub Actions", the previews page and its settings, loaded with their routes) it is 540 KB, and with what a Compose file changes (the previews and the Compose page) 543.5 KB (2026-12-25). With the builder servers screens of 45-C4 in the same build it is 549.5 KB (measured 544.9 KB). With the Docker page of a connected server, the own-authority certificate and the lines for a restored or moved app (46-C, 46-F) it is 572.5 KB (measured 567.7 KB, 2026-12-26), and with the internal certificate authority (46-G) 581 KB (measured 576.3 KB). On the block 4 side, measured apart: with plan 0047's service worker (a plain file, counted from then on) it is 525 KB, and with the Devices page 529 KB (2026-12-25). With blocks 3 and 4 in one build it is 594 KB (measured 589.4 KB, the terminal chunk of 82.5 KB apart; CSS 34.9 KB against 35.1 KB, 2026-12-26). With the internal CA and the later work of both blocks it is 603 KB (measured 599.1 KB; CSS 35.2 KB against 35.3 KB).
2. The first load keeps its own limit: **50 KB** gzip of the scripts `index.html` preloads (measured 46.2 KB, 2026-12-26), checked by `web/scripts/size-check.mjs`. A screen's code loads with that screen. The first load is not all that a first visit fetches: the panel's shared library is one chunk of 91.1 KB gzip (2026-12-26) that nearly every page imports, so the first signed-in page fetches it on top of the first load, once.
3. The binary ceiling stays at **25.5 MB** until a merged block needs more. It may then be raised once, to at most **26.5 MB**, with the measured number added here. **Raised to 26.5 MB (2026-12-26):** blocks 3 and 4 in one build measure 25,828,485 bytes gzip -9 (the slim agent 4,431,049, inside its ceiling). This was the one raise; needs a `footprint` review. Measured on the tree with both blocks, the data explorer and the slim agent's smaller op list (2026-12-26, release tags, gzip -9): server 26,355,475 bytes on amd64 and 23,885,414 on arm64; slim agent 4,227,154 bytes on amd64 and 3,798,231 on arm64. On amd64 about 145 KB (server) and 223 KB (slim agent) are left; neither ceiling is to be raised again in Phase 2. *(The server's ceiling was raised once more, to 28 MB, by [ADR 0051](0051-community-templates.md).)*
4. The slim agent's ceiling is raised once, from 4,250,000 to **4,450,000 bytes** gzip -9. Measured with plan 0045's builder on the slim agent (`builder on/off` and `build_run`): 4,345,910 bytes; the ceiling is that plus 100 KB. The reason: an enrolled server that is a builder runs the same BuildKit driver, checks and log redaction as the panel, and a second, smaller implementation of them would be a second thing to keep safe. No zstd decoder is linked (ADR 0044; a test holds it). The idle RAM and CPU budgets do not change.
   The CSS ceiling is raised from 32.6 to **34.5 KB** gzip in total (2026-12-25): with Block 3 merged it measured 33.0 KB; what grew are the styles of the adoption, preview, builder and Compose-change screens, which load with their routes. It is raised once more, to **36.0 KB**, for the merge of blocks 3 and 4 (2026-12-26): the floating list of the environment menu takes 0.4 KB, and with the terminal and explorer of block 4 a trial merge measured 35.2 KB without that menu. With the later work of both blocks it measured 35.2 KB (2026-12-26).
5. When Phase 2 closes, the ceilings are set again: the measured size plus at most 0.5 MB for the binary and 5 KB for the JavaScript. The slim agent's ceiling is reset then too, to its measured size plus at most 100 KB.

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

## Amendment (2026-12-26): 636 KB of JavaScript and 37.5 KB of CSS

**Context.** Blocks 3 and 4 in one build, with the move pages, the environment menu, previews from Compose and the data explorer, measure 629,438 bytes gzip of JavaScript in normal use and 36,828 bytes of CSS: over the 620 KB of point 1 and the 36.0 KB of point 4. Measured again after the last merges (2026-12-26): 630.0 KB of JavaScript and 37.0 KB of CSS. The first load is 46.5 KB, under its limit of 50 KB; what is beyond it loads on demand. A `footprint` look at the merged build found nothing cheap to cut.

**Decision.** `JS_CEILING` is **636 KB**. The budget stays the measured total plus at most 5 KB: **634 KB**. The CSS ceiling is **37.5 KB** in total. Point 5 sets all of them again when Phase 2 closes. The terminal chunk's own limit and the first load's do not change.

**Who decided.** The coordinator, under the maintainer's written approval of higher size limits for Phase 2 (2026-12-23).

**Consequences.** With the terminal chunk's 90 KB a browser can download at most 726 KB.

## Amendment (2026-12-26): 800 KB of JavaScript and 100 KB of CSS

**Context.** The new dashboard (a sidebar, a board per project, new ShieldDock, Templates, Settings and Environment pages) measures 651.1 KB gzip of JavaScript in normal use and 43.4 KB of CSS, over the 634 KB and 37.5 KB above. The first load is 46.6 KB, under its limit of 50 KB.

**Decision.** `BUDGET` and `JS_CEILING` are **800 KB**, and the CSS ceiling is **100 KB** in total. The rule "the measured total plus at most 5 KB" of point 1 no longer applies. The limits of the first load (50 KB) and of the terminal chunk (90 KB) do not change.

**Who decided.** The maintainer, in writing (2026-12-26).

**Consequences.** Every page beyond the first load is still loaded only when it is opened, so what a person waits for first does not grow. The check catches a large mistake, no longer a small one: look at the printed totals in review.

## Amendment (2027-01-02): 1 MB of JavaScript

**Context.** With database health, loading data, the security pages, SSH protection and the deploy lock, v0.4.0 measures 798.5 KB gzip of JavaScript in normal use, under the 800 KB by 1.5 KB. The first load is 47.9 KB. A `footprint` look found about 5 KB to save without a cost to somebody who opens a page.

**Decision.** `BUDGET` and `JS_CEILING` are **1 MB** (1000 KB, 1 KB = 1000 bytes). The limits of the first load (50 KB), the terminal chunk (90 KB) and CSS (100 KB) do not change.

**Who decided.** The maintainer, in writing (2027-01-02).

**Consequences.** As above: pages load when they are opened, so what a person waits for first does not grow. With the terminal a browser can download at most 1090 KB, over all pages together.
