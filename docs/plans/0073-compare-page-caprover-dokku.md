# Plan 0073 — Compare page: CapRover and Dokku

**Status:** Built 2027-01-02, with the first table of sources as read in December 2026. **Author:** AI · **Date:** 2026-12-30
**When:** part 2 of **one** website pull request, right after v0.3.0 is published. Part 1 is the live demo, with its own plan. Nothing here goes into v0.3.0.
**Facts:** [compare-caprover-dokku.md](../research/compare-caprover-dokku.md). **Builds on:** [plan 0014](0014-public-website.md).

## Goal

The compare page shows ServerDock beside Coolify, Dokploy, CapRover and Dokku, with a source and a date for each tool, says what the others do better, and stays readable at 320 px.

**Not in this plan:** checking Coolify and Dokploy again; new rows (proposed in the research, the maintainer decides); prices of the two Pro versions.

## Files

| File | Change |
|---|---|
| `site/src/data/compare.ts` | `Row` gets `caprover` and `dokku`; `TOOLS` holds each tool's key, name, date checked and research link; sources of the new cells. `Cell` gets an optional `checked`, for a cell checked again alone. A cell not found says "Not found in their docs" |
| `site/src/components/CompareTable.astro` | Columns come from a `tools` prop; `colspan` is worked out from it; cells and column heads get `data-tool`; the chooser, when `choose` is set |
| `site/src/pages/compare/index.astro` | Title, description, lead, caption with both dates, two more "Pick … if" cards, a section "What they do better", sources and method with both research files |
| `site/src/pages/index.astro` | The short table keeps Coolify and Dokploy; its link says that CapRover and Dokku are on the full page |
| `site/src/styles/site.css` | The chooser and the rules that hide columns |
| `site/tests/site.spec.ts` | The tests below |

`site/public/site.js`, `site/public/_headers` and `site/scripts/gates.mjs` do not change. `site.js` is already near its limit of 2,048 bytes.

## The chooser

- A `<fieldset>` with the legend "Compare ServerDock with" and five radio buttons: Coolify (chosen at first), Dokploy, CapRover, Dokku, All four. No form is sent, and there is no script.
- CSS only: `.cmp-box:has(input[value="dokku"]:checked)` hides the cells and heads of the other tools with `display: none`, so screen readers skip them too.
- The rules sit in `@media screen and (max-width: 63.99rem)` and `@supports selector(:has(*))`. Wider, in print, or without `:has()`, the chooser is hidden and every tool shows.
- **Without JavaScript** everything works the same. The strict CSP stays: no inline style or script, no `style=`.

**Accessibility**
- Real radio buttons: arrow keys, one Tab stop, visible focus, a target of at least 44 px, state shown by more than colour, also in forced colours.
- The chooser comes before the table in reading order. The choice changes only the table and moves neither focus nor page.
- A line under the legend says that the other tools are hidden: "Showing one tool at a time. All four shows everything."
- At 200 and 400 % zoom the narrow view appears by itself. Text wraps; nothing is cut.
- The stacked cells keep their visible tool name (`data-who`). Check with a screen reader that the name is read with the cell, as `display: block` can remove the table's roles; if it is not, add the roles back in the HTML.

## Fair words

- The lead says that CapRover and Dokku also run on 1 GB, and that both are older and more proven.
- "Not found in their docs" is never shown as a cross or in a warning colour.
- Dokku's sign-in by SSH key is described as what it is, not as missing 2FA.
- Memory figures name who gave them. No sentence says ServerDock is "the lightest".
- "What they do better" has at least three points each, from the research, in the same type size as the rest.

## Tests and gates

| Check | Passes when |
|---|---|
| `npm run check`, `build`, `gates` | No errors; gates 1, 2, 5 and 7 without a change to them |
| Playwright, phone (320 px) | Coolify at first; each choice shows ServerDock and that tool only; "All four" shows all; no sideways scroll for any choice |
| Playwright, desktop | Five columns, no chooser, no sideways scroll at 1024 and 1440 px |
| Playwright, keyboard | Arrow keys change the choice and the table; focus stays |
| Playwright without JavaScript | The chooser works the same |
| axe | No violations with Coolify, Dokku and "All four" chosen |
| Data | Every row has a cell and at least one https source for each of the five tools; every tool has a date |

ServerDock's sources stay the shared line at the end of the list. The group heading's `colspan` must not leave an empty column when tools are hidden: checked at 768 px.

## Steps

1. **Check the facts again** (S). On the day of the pull request, open every link of the new cells, compare the words, and update the dates in the research and in `TOOLS`. A cell that changed is corrected in both.
2. **Data and table** (S). `compare.ts`, `CompareTable.astro`; the home page's table looks as before.
3. **Chooser and styles** (S), with the tests.
4. **Page text** (S): lead, cards, "What they do better", sources and method.
5. **Look at it** at 320, 390, 768, 1024 and 1440 px and in print; pictures for the maintainer.

**Reviews:** `reviewer` (every cell against its source), `accessibility` (chooser and table). `security` only if `_headers`, `site.js` or a gate has to change after all. `footprint` is not needed: nothing here is in the binary.

## Risks

| Risk | Answer |
|---|---|
| A cell is wrong or out of date | Step 1, a date for each tool, and the "Report a mistake" link |
| Somebody on a phone thinks only Coolify is compared | The legend, the line under it and the lead name all four |
| Five columns are tight just above 64rem | Raise the limit to 72rem if the 1024 px picture is hard to read |

**For the maintainer to decide:** whether some of the proposed rows go in now. The first four show where ServerDock is behind; they need new Coolify and Dokploy cells, so one more round of research.
