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

1. The panel's JavaScript ceiling follows the measurement: with each merged block it is set to the measured total plus at most 5 KB, and never above **620 KB**. It is 519 KB now. Each track has its own line and its own limit in `web/scripts/size-check.mjs`. With the screens of plan 0045 ("Build in GitHub Actions", the previews page and its settings, loaded with their routes) it is 540 KB, and with what a Compose file changes (the previews and the Compose page) 543.5 KB (2026-12-25). With the builder servers screens of 45-C4 in the same build it is 549.5 KB (measured 544.9 KB). With the Docker page of a connected server, the own-authority certificate and the lines for a restored or moved app (46-C, 46-F) it is 572.5 KB (measured 567.7 KB, 2026-12-26), and with the internal certificate authority (46-G) 581 KB (measured 576.3 KB). For the merge of blocks 3 and 4 it was set once to 603 KB, what a trial merge of both used, so that the later merges need no new number (594.6 KB with the move and copy pages, 2026-12-26).
2. The first load keeps its own limit: **50 KB** gzip of the scripts `index.html` preloads (measured 46.2 KB, 2026-12-26), checked by `web/scripts/size-check.mjs`. A screen's code loads with that screen.
3. The binary ceiling stays at **25.5 MB** until a merged block needs more. It may then be raised once, to at most **26.5 MB**, with the measured number added here. That raise was taken with blocks 3 and 4 merged: the ceiling is **26.5 MB** (26,500,000 bytes). Measured on 2026-12-26 with the release tags, gzip -9: server 25,798,464 bytes on amd64 and 23,366,066 on arm64; slim agent 4,427,063 bytes on amd64 and 3,974,560 on arm64.
4. The slim agent's ceiling is raised once, from 4,250,000 to **4,450,000 bytes** gzip -9. Measured with plan 0045's builder on the slim agent (`builder on/off` and `build_run`): 4,345,910 bytes; the ceiling is that plus 100 KB. The reason: an enrolled server that is a builder runs the same BuildKit driver, checks and log redaction as the panel, and a second, smaller implementation of them would be a second thing to keep safe. No zstd decoder is linked (ADR 0044; a test holds it). The idle RAM and CPU budgets do not change.
   The CSS ceiling is raised from 32.6 to **34.5 KB** gzip in total (2026-12-25): with Block 3 merged it measured 33.0 KB; what grew are the styles of the adoption, preview, builder and Compose-change screens, which load with their routes. It is raised once more, to **36.0 KB**, for the merge of blocks 3 and 4 (2026-12-26): the floating list of the environment menu takes 0.4 KB, and with the terminal and explorer of block 4 a trial merge measured 35.2 KB without that menu.
5. When Phase 2 closes, the ceilings are set again: the measured size plus at most 0.5 MB for the binary and 5 KB for the JavaScript. The slim agent's ceiling is reset then too, to its measured size plus at most 100 KB.

**Consequences.**

- A block that grows more than planned shows up in the size check of its own track, not only in the total.
- The panel downloads more only on the screens that need it; an install that never opens a terminal never loads one.
- The program carries each script and style only compressed (2026-12-25). It used to carry the plain file as well, which cost 0.5 MB of the download and 1.5 MB on disk. A client that does not accept gzip gets the file unpacked while it is sent.
