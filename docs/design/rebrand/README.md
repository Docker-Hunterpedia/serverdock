# Rebrand: panel colours and website home

Approved by the maintainer 2026-12-12 (Claude Design canvas).

The files here are the approved mockups: `Main.dc.html` (website home), `Panel-Overview.dc.html` and `Panel-Services.dc.html` (dark panel), `Panel-Overview-Light.dc.html` (light panel) and `canvas.json` (the notes). Fonts are loaded by the mockups only; the product keeps its system font stack.

## Tokens

| Token | Dark | Light |
|---|---|---|
| page `--bg` | #090D12 | #F5F7FA |
| cards `--surface` | #101720 | #FFFFFF |
| raised or hover `--surface-2` | #141E29 | #EDF1F5 |
| decorative lines `--line`, `--line-2` | #1D2730, #25313D | #E6EBF0, #DCE2E9 |
| control borders `--field` | #5B6B80 | #7A8594 (the mockup's #8792A0 is 2.8:1 on raised surfaces, so it is darkened to reach 3:1) |
| text, muted, faint | #E8ECF1, #A6B0BC, #8A94A1 | #0E141B, #3D4752, #5E6875 |
| primary button fill `--accent`, text `--on-accent` | #C8F36A, #11170B | #C8F36A, #11170B, border #7FA62B |
| ring arc, Running dot, nav marker `--accent-mark`; focus | #C8F36A | #0A6B45 (lime on white is under 2:1) |
| amber, red (status icons) | #F5B83D, #FF7B72 | #A15C00, #B42318 |

Lime is used only for the primary button, the usage-ring arc, the Running dot, the current navigation item (an inset 3 px bar), the pressed filter chip and focus. Amber is never text. Forced colours still map to system colours. `web/scripts/contrast-check.mjs` checks every pair (4.5:1 text, 3:1 UI).
