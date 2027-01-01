# Plan 0076 — Changelog page on the website

**Status:** Built (short record). **Approved by:** the maintainer. **Date:** 2027-01-02
**When:** in the website pull request after v0.3.0.

## Goal

A changelog page on the website at `/changelog/`, in place of the link to `CHANGELOG.md` on GitHub.

## What it shows

- Published versions only: `vX.Y.Z` up to `release.version` of `site/src/data/status.json`. No release candidates, no "Unreleased". The file's order, newest first.
- For each version: an anchor (`#v0.3.0`), the date, "Latest" on the newest, a link to the release on GitHub, the introduction and "What you get" open.
- Every `###` section, and "Known limits" and "Release keys", closed, with the number of list entries. "Breaking changes" and "Before you upgrade" (or "update") are open with an amber line; "Upgrade notes" has the line and is closed. Without a "What you get" list, the first list of news is open.
- A section or bold label the code does not know is shown.
- A list of versions beside the text from 72rem, above it below that.

## How it is built

- At build time from `CHANGELOG.md`, through the same Markdown pipeline as the docs (a collection of its own, so there is no `/docs/` route). No copy of the text, no package, no script in the browser.
- `site/src/lib/changelog.mjs` cuts the rendered HTML into versions and sections. Links to the website become links inside it. A `<word>` written in a sentence is shown as text.
- A link to a section (`#v0.2.0-fixed`) points inside its `<details>`, so that the browser opens it. Seen in Chrome; Safari and Firefox are not checked.
- Linked from the footer, the phone menu, the version on the home page and the sitemap. Not in the header: seven links do not fit between 896 and about 970 px.

## Gate

Gate 16 of `site/scripts/gates.mjs`: the page exists, has exactly the published final versions, newest first, and starts with the release in `status.json`.
