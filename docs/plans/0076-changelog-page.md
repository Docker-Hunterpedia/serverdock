# Plan 0076 — A changelog page on the website

**Status:** Approved. **Author:** AI · **Date:** 2026-12-31
**When:** any website pull request. It does not wait for v0.3.0 and says nothing about it. **Builds on:** [plan 0014](0014-public-website.md).

## Goal

"Changelog" opens a page of this website, not a file on GitHub. A person who is about to update sees at once what is new and what breaks.

**Not in this plan:** the dashboard, `serverdock`, the text of `CHANGELOG.md`, a light theme.

## Design

- **One source.** The pages are made at build time from `CHANGELOG.md`. Nothing is typed twice, and a new release appears by itself.
- **Only what can be installed.** A version is shown when it is a final version and not newer than `release.version` in `status.json`. "Unreleased" is never shown. Release candidates are left out, with one line that they are on GitHub.
- **`/changelog/`**: a timeline, newest first. Each version has its date, its first paragraph (or, without one, the headings of its sections), its breaking changes, and links to its own page and its GitHub release.
  - The newest version stands out, with its whole introduction, its breaking changes in full, and links to its sections.
  - Older versions show the first sentence of each breaking change, and a link that says there is more. A version with none says so. All places of a version that name a breaking change count: its sections, and a paragraph or list item that starts with it.
  - Links to the update guide and to the feed.
- **`/changelog/v0.2.1/`**: the full text with anchors, a list of versions at the left, "On this page" at the right when there are three sections or more, previous and next version. On a phone both lists are closed `<details>`.
- **Links** go through the same plugin as the docs: a published doc becomes a page of the site, other files go to GitHub with the arrow, a missing file fails the build with its line in `CHANGELOG.md`.
- **Feed:** `/changelog/atom.xml`, one entry per version. About 20 lines, no dependency, passes gate 1 as it is.
- **Also moved:** the version on the home page and "release notes" on the install page open these pages.

**Changed from the request, with the reason**
- **No light version.** The website is dark only (`color-scheme: dark`); light exists only in print. One light page would not fit the others. The page uses the shared colours, so it follows if a light theme comes. Print is checked instead.
- **The header does not get the link.** It has no room at 768 to 1024 px. The footer and the phone menu do.

## Files

| File | Change |
|---|---|
| `site/src/lib/changelog.ts` | Reads `CHANGELOG.md`: versions, introduction, breaking changes; which versions are published. No dependency |
| `site/src/content.config.ts` | A second collection, `changelog`: each part rendered by Astro's own Markdown pipeline |
| `site/src/pages/changelog/` | `index.astro`, `[version].astro`, `atom.xml.ts` |
| `site/src/nav.ts`, `Header.astro`, `Base.astro`, `sitemap.xml.ts`, home, install | Links, the feed's `<link>`, the sitemap |
| `site/src/styles/site.css` | The timeline; everything else uses the styles that are there |
| `site/scripts/gates.mjs` | Gate 16 |
| `site/tests/site.spec.ts` | The tests below |
| `.github/workflows/site.yml` | `CHANGELOG.md` joins the paths that start a deploy; without it a corrected text would not go live |
| `RELEASING.md` | One sentence: the merge that sets `status.json` also shows the version here |

`site.js` and `_headers` do not change. There is no guide: nothing in the dashboard changes.

## Tests and gates

| Check | Passes when |
|---|---|
| Gate 16, which reads `CHANGELOG.md` by itself | Every published version has its page and is linked from the overview, no other version has one; every list item and heading of a version is on its page; every breaking change is on the overview; no item of "Unreleased", nor its heading, is on a changelog page or in the feed; the date is the one in `status.json`; one `h1` each |
| Gates 1, 5, 7 | No inline code, no new script, no broken link or anchor |
| Playwright, 1440 and 320 px (from the sitemap) | One `h1`, no sideways scroll, no axe violation, no console error |
| Playwright, overview and version page | Newest first; breaking changes visible without a click; previous and next; also without JavaScript |

## Sizes

Measured on 2026-12-31, raw and gzip. The aim was an overview under 10 KB gzip. The page of v0.1.0 is long because its text is (74 KB of Markdown).

Overview 11 KB (3.4 KB). v0.2.1 10 KB (3.4), v0.2.0 53 KB (16.8), v0.1.1 24 KB (7.7), v0.1.0 101 KB (32.1). Feed 1.9 KB (0.6).

## Risks

| Risk | Answer |
|---|---|
| A guide that an old version links to is renamed | The build fails and names the line; correct the link in `CHANGELOG.md` |
| The form of a version's heading changes | The build fails: `## vX.Y.Z — YYYY-MM-DD` is the only form taken |
| Only the first sentence of an old breaking change is read | The link beside it says that there is more |
