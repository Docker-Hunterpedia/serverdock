# Plan 0014: Public website (serverdock.oday-bakkour.com)

**Status:** steps 1–6 merged; the site is live. **Revision 4 (visual redesign) is APPROVED (reviewer, accessibility, footprint; 2026-11-29) and implemented in PR #28, now in review round 1**; see [Revision 4](#revision-4-visual-redesign-maintainer-decision-2026-11-29). Earlier: revision 3 approved 2026-11-28 by reviewer, security, accessibility and footprint (`94a0493`). Their approval NITs are folded in; see "Revision 3, approval NITs". The maintainer accepted the recommended answers (Q1–Q4, Q6–Q8); Q5 (Bot Fight Mode) is decided at step 6. · **Author:** planner (AI). The maintainer has not confirmed this plan, except where the [maintainer answers](#10-maintainer-answers-2026-11-28) are recorded. · **Date:** 2026-11-28

**Roadmap:** this is not a product milestone. It serves the README's "Open" and "Honest" promises and gives the project reach before the early usable version. It changes nothing in the binary, the agent or the web UI.

**Binding inputs:**
- the maintainer decisions and answers of 2026-11-28 (the URL, Cloudflare Pages, Astro in `site/`, the page list, the visual language of `docs/assets/og.html`, and Q1 to Q8 below);
- the README merged in PR #11 (`8854e76`), which is the source of truth for content;
- `CLAUDE.md`: report state honestly, make no unmeasured claims, add no telemetry, and never put secrets in logs or in the repo.

**Preconditions:**
- **P1 (met).** PR #11 (the README, `docs/assets/og.html` and `og.png`) is merged to `main` at `8854e76`, and the GitHub social preview has been uploaded. Rebase this branch on `main` before step 1.
- **P2: PR #7 must be merged before steps 3, 4 and 5.** PR #7 (commit `79296ac`, CI run 46147556661) does two things this plan needs:
  - it records the M3a CI bench figures in `docs/research/05-phase0-measurements.md` and `bench/results/`;
  - it reorders the milestones in `docs/roadmap.md`, which feeds the Roadmap page, the "what's next" section on Home and `status.json`.
  Steps 1 and 2 do not depend on it.

## 1. Goal

A fast, accessible, static public website at **https://serverdock.oday-bakkour.com** that:
- states the hook: *anyone can build a server manager; few take care of the details, the usage and the usability. AI can build what you ask for, but someone has to lead it and check the work*;
- backs every claim with a number or a link to evidence in the repo, giving the source and the date;
- publishes the public docs from `docs/*.md` at build time, so the site never drifts from the repo;
- is honest about status: **pre-release, Phase 1, no install script yet**;
- meets the product's own accessibility bar, and ships no JavaScript, no tracking and no third-party requests.

## 2. Out of scope

- Install instructions, downloads or a "Get started" flow. There is no install script until the early usable version, and the site says so.
- Blog, newsletter, search, comments, translations (English only), and a theme toggle (Q7).
- Any analytics or RUM, including Cloudflare Web Analytics. Third-party fonts, badges, embeds and CDNs.
- Rendering `docs/plans/`, `docs/research/`, `docs/wireframes/`, `docs/accessibility/` or the `docs/diagrams/` sources as pages (Q1). These are linked on GitHub instead.
- An interactive API reference. The site links to `docs/api/openapi.json`.
- Pages Functions, `_worker.js`, `_routes.json` or any server-side code. A gate enforces this (section 3.5).
- Preview deploys on PRs (Q4). Each PR gets the built site as a CI artifact instead.
- The `/styleguide/` page in production. It is built only in test builds (section 3.4).

## 3. Design

### 3.1 Information architecture

```
/                 Home
/features/        Features
/benchmarks/      Benchmarks
/roadmap/         Roadmap
/docs/            Docs index (generated)
/docs/<slug>/     One page per published doc (generated)
/security/        SECURITY.md (generated) + link to the threat model
/contributing/    CONTRIBUTING.md (generated)
/404.html         h1 "Page not found", links to Home and Docs
/.well-known/security.txt
```

**Header.** The header is never sticky, at any size. It holds:
- the logo and "ServerDock";
- the main nav: Features, Benchmarks, Roadmap, Docs, and "GitHub" (with visually hidden text " (on GitHub)");
- a **status pill** reading "Pre-release · Phase 1" that links to `/roadmap/#status`. Its accessible name starts with its visible text, followed by visually hidden text ". See project status" inside the link. It has no `aria-label`.

**Footer.** Inside `<nav aria-label="Footer">`:
- AGPL-3.0;
- "No tracking, no cookies, no third-party scripts. Hosted on Cloudflare Pages.";
- Security and Contributing;
- the site's source on GitHub;
- "Built with AI agents, led by a human".

**Navigation without JS** (accessibility 5):
- The main nav links are rendered twice:
  - `<nav aria-label="Main">`, shown at widths of `48rem` and up;
  - `<details><summary>Menu</summary><nav aria-label="Main menu">…</nav></details>`, shown below `48rem`.
- The hidden copy uses `display:none`, so only one copy is ever in the accessibility tree.
- The docs sidebar uses the same pattern: `<nav aria-label="Docs">` on wide screens, `<details><summary>Docs pages</summary>` on narrow ones.
- Every `<summary>` has visible text, a target of at least 44×44 px, the focus ring, and a visible state marker that is more than a rotating arrow: a CSS-only "+" / "−" set from `details[open]`. The summary's name stays "Menu". The open or closed state comes from `<details>` itself, so it is never added to the name.
- The navs are named Main, Main menu, Docs, Docs pages, On this page and Footer.
- Breakpoints are in `rem`, so 200% zoom gets the narrow layout.

### 3.2 Page outlines and copy direction

The copy is plain, short and concrete, in the README's voice. The README is the source of truth. A PR that changes a claim in the README also changes the site in the same PR; the reviewer checks this.

**Home**
1. **Hero.** Two columns that stack on phones.
   - **Heading.** The h1 is **og.html's line**: "Anyone can build a server manager. **We sweat the details.**" The README uses its own variant, "Few sweat the details." The h1 must fit in two lines at 320 px.
   - **Sub line and chips.** The chips look like links and make sense on their own ("54 MB idle RAM: see benchmarks", and so on).
   - **Deploy card** (accessibility 4). *[Revision 3: the hero shows the real "live deploy" screenshot instead, if the maintainer confirms R3-Q1. This HTML card is used only if the answer is no.]* A `<figure>` holding:
     - an `<ol>` of stages. Each stage has a visible ✓, a visually hidden state word ("done") and the stage note;
     - a result line;
     - the figcaption "Example of a blue-green deploy in ServerDock, not a live deploy".

     The card has no `role=img` and no `aria-live`. The optional entrance animation never changes the reading order, and its final frame is the static state. Every stage label must be true for M3a; the reviewer checks it against plan 0004.
   - **Meter** (reviewer 3, accessibility 3). The visible text "54 MB of 1 GB" carries the meaning.
     - The bar is a decorative inline `<svg aria-hidden="true">`. Its fill is a `<rect>` whose `width` **attribute** is computed at build time from `benchmarks.json` as value ÷ 1024: 54/1024 = **5.3%**. (og.html says 5.4%; the site corrects this in its own copy only.)
     - It is a fixed figure, not `<meter>`, `<progress>` or `role=meter`.
     - Track and fill have at least 3:1 contrast in both themes. In forced colours the fill uses `CanvasText`/`Highlight`.
2. **Status callout.** "Pre-release. Deploying from an image is built and tested; there is no install script yet." It names the early-usable milestone as `roadmap.md` lists it after P2, and links to the Roadmap.
3. **"The details we care about".** Eight cards from the README table.
   - Each card has an Evidence link with a unique name, such as "Evidence for Light" (using visually hidden text), plus "on GitHub" when the link leaves the site.
   - The Light card's comparison ("popular panels idle at 0.7–1.2 GB") is presented as **the conclusion of our research summary**, not a measurement, and links to Benchmarks Table B.
4. **"Built with AI, led by a human".**
   - The pipeline as an `<ol>` styled like the deploy stages.
   - The README's four bullets.
   - Links to `CLAUDE.md` and `.claude/agents/` on GitHub.
5. **"What works today (M1–M3a)" and "What's next".** The next milestones come from `status.json`, in the order `roadmap.md` gives after P2.
6. **Closing line.** A link to Build from source, labelled as for contributors only.

**Features**
- **"Works today"**: M1–M3a, from the README list.
- **"Planned"**: grouped by phase from `docs/features.md`. Planned items get the text tag "Planned" and never a tick.
- A link to `/docs/features/`.
- No feature is shown as available before its milestone closes.

**Benchmarks** (reviewer 4)
- **Method.** What VmRSS means; the S2 and S4 scenarios; the difference between the CI runner, a local container and a 1 GB VPS; medians of 3 runs. Dates use `<time datetime>`. SHAs wrap (`overflow-wrap:anywhere`).
- **Table A: ServerDock.** Each row shows the value, environment, commit, date and source. The rows:
  - S2 live watcher (CI), S4 (CI) and idle CPU (CI), using the PR #7 figures;
  - binary size (gzip);
  - SPA first-load JS;
  - the zero-downtime recording;
  - the restart outage.
- **Table B: other panels.** Idle RAM and official minimums only, cited and dated 2026-11-20 (Q2).

  | Row | Displayed source (`primary_url`) | Checked source (`source_path`, line at the time of writing) |
  |---|---|---|
  | Coolify official minimum: 2 CPU / 2 GB | coolify.io installation docs | `docs/research/01-coolify-dokploy.md` l.11 |
  | Dokploy official minimum: 2 GB | docs.dokploy.com installation docs | research 01 l.42 |
  | Dokploy app container 800–850 MiB, about 1 GB on a fresh install | Dokploy issue #3909 | research 01 l.46 |
  | *Research conclusion, not a measurement:* "real idle cost of both is about 0.7–1.2 GB on the control plane" | link to research 01 on GitHub | research 01 l.66 |

  The table states that no primary source gives a total idle figure for Coolify. The wording is neutral ("reported in issue #3909"), with no CVE or security claims.
- **"Not measured yet" box.** The real 1 GB VPS check, arm64 (reported, not gated) and pull-time buffers. Any table cell without a number reads "not measured yet", never blank or a dash.
- **Data and the source check.** Every row comes from `site/src/data/benchmarks.json`.
  - Fields: `label`, `value`, `match_label`, `match_value`, `source_path` (checked), `source_anchor`, `primary_url` (displayed only), `environment`, `commit`, `date`.
  - The build fails unless:
    - (a) `source_path` exists;
    - (b) `match_label` and `match_value` both appear **on the same line** of that file. `match_value` must match on token boundaries: no digit, `.` or `,` directly before or after it, so `54.0` does not match `154.0` or `54.05`;
    - (c) `source_anchor` matches a heading in that file, using GitHub's slug rules.
- **Tables** (accessibility 7).
  - Each table has a `<caption>`, `scope=col`/`scope=row`, and a wrapping `<div role="region" tabindex="0" aria-labelledby="<caption id>">`.
  - Below `37.5rem` the first column is sticky.
  - The sticky first column takes at most 40% of the region's width at 320 px.
  - Below `37.5rem`, a visible text cue, "Scroll sideways for more columns", always shows.
  - The table elements keep their native `display`, so their table semantics are not lost.

**Roadmap**
- **Status block** (`#status`), built from `site/src/data/status.json`: the phase, milestones done, next milestones (from `roadmap.md` after P2), "Install script: not yet", and "as of <time>".
- **The full `docs/roadmap.md`**, rendered below the status block.
- **`roadmap-phases.svg`**, shown as `<img role="img" alt="…">` with a long description that links to the matching headings. It sits on a solid light panel in both themes and is checked for legibility in forced colours.
- **Updates.** The PR that closes a milestone updates `status.json`; the reviewer checks it.

**Docs**
- **Index.** Grouped as:
  - Start here: Vision, Features, Architecture, Roadmap;
  - Security: Threat model;
  - Design: UI, Decisions/ADRs;
  - Reference: the OpenAPI document on GitHub;
  - Engineering records: Plans, Research, Wireframes, as GitHub links with one line each.
- **Each doc page** has:
  - the doc's own `#` heading as the single h1;
  - "Source: docs/<file>.md (on GitHub)";
  - "Last changed <time>", from `git log -1 --format=%cs -- <path>` (the date only; no names or emails are read);
  - "Edit <title> on GitHub";
  - a table of contents in `<nav aria-label="On this page">`.
- **Repo URL.** One constant in `site/src/config.ts`.

### 3.3 Docs pipeline

- **The glob is the allowlist.** `site/src/docs.config.ts` sets the loader patterns:
  - `vision.md`, `features.md`, `architecture.md`, `roadmap.md`, `security.md`, `ui.md`;
  - `decisions/*.md`. This wildcard is accepted on purpose, because every ADR is public;
  - the root `SECURITY.md` and `CONTRIBUTING.md`.

  Everything else is unpublished by default. A build gate checks that the set of `dist/docs/*` routes **equals** the expanded allowlist. The file is in CODEOWNERS.
- **Loading.** Astro's built-in content collection `glob()` loader, with a base outside the project root (`../docs` and `..`). There is no copy step.
  - Step 3 first confirms that the loader accepts that base, and whether dev needs `..` in Vite `server.fs.allow`. If the loader cannot do this, the fallback is a 30-line custom loader using `node:fs`.
  - The docs have no front matter. The title is the first `#` heading. The description is the first paragraph, cut to 160 characters.
- **Link rewriting.** A local remark plugin, `site/src/lib/rewrite-links.mjs` (about 80 lines, no new dependency), rewrites each relative link and image in a published doc:
  1. Resolve the target with `realpath`, relative to the doc's repo path. **Fail the build on any path outside the repo root.**
  2. If the target is a published doc, link to its site route plus the anchor.
  3. If it is any other repo file, link to `<repo>/blob/main/<path>` (folders use `/tree/main/`) and add visually hidden " (on GitHub)" to the link text.
  4. If it is an image under `docs/`, copy it to `/docs-assets/` and give it `width`, `height` and `loading="lazy"`.
  5. If the target is missing, **fail the build** with the file and line.
  6. Leave absolute `http(s)` links as they are, with no `target="_blank"`.

  Heading ids follow GitHub's slug rules; step 3 tests this on the real docs.
- **Tables.** A rehype step wraps every table in the region described in section 3.2.
- **Code.** Prism (class-based, no inline styles). Its token colours are in the contrast table.
- **Raw HTML in docs.** This is trusted repo content, but it still passes through the CSP and the gates (no `<script>`, `on*=`, `style=` or `<style>`). So a doc cannot add inline styles, including `style=""` inside inline SVG.

### 3.4 Design system

- **Tokens.** `site/src/styles/tokens.css`. The dark values use the same names and values as og.html.

  | Token | Dark (og.html) | Light (starting values; the unit test is the gate) | Used for |
  |---|---|---|---|
  | `--bg` | `#0b0f14` | `#ffffff` | page |
  | `--bg2` | `#111821` | `#f4f7fa` | sections |
  | `--card` | `#111821` | `#ffffff` | cards, table regions |
  | `--code-bg` | `#0e141b` | `#eef2f6` | code |
  | `--text` | `#e8eef5` | `#0b0f14` | body text |
  | `--muted` | `#8b9bb0` | `#52627a` | secondary text |
  | `--accent` / `--accent-text` | `#3ddc97` / `#3ddc97` | `#3ddc97` (fills only) / `#0a7a50` | brand green |
  | `--accent2` / `--accent2-text` | `#5ab0ff` / `#5ab0ff` | `#5ab0ff` (fills only) / `#1f66b8` | links, focus ring |
  | `--warn-text` | `#f5b74a` | `#8a5a00` | warnings |
  | `--line` | `#1f2a36` | `#e3e8ee` | **decorative only** |
  | `--border` | `#5b6b80` | `#7a8899` | boundaries that matter (≥ 3:1) |
  | `--meter-track` | `#1a2430` | `#d5dde6` | meter track, with a 1 px `--border` outline that stays in forced colours |
  | `--meter-fill` | `--accent` | `--accent-text` (`#0a7a50`) | meter fill |
  | `--prism-*` | listed explicitly | listed explicitly | one token per Prism class used (comment, keyword, string, number, function, operator, punctuation, …). All are in the contrast test, and the list must be complete in `tokens.css` before step 2 closes |

  - **Contrast test** (`site/test/contrast.test.mjs`). It parses `tokens.css`, computes WCAG ratios and checks both themes:
    - every text token, including the Prism token colours, is at least 4.5:1 on each of `--bg`, `--bg2`, `--card` and `--code-bg`;
    - `--border`, the focus ring, and the meter fill against its track are at least 3:1.
  - **Token-match test.** A second test checks that the dark tokens still equal og.html's `:root`.
- **Surfaces.**
  - Text sits only on solid surfaces.
  - The og.html radial glows and 40 px grid appear only in areas without text: the hero margins and behind the card's outer edge.
  - An axe color-contrast result in "incomplete" fails the build, unless it is listed with a reason for the manual pass.
- **Theme.**
  - `:root { color-scheme: dark light; }`.
  - Dark is the default design; light applies under `prefers-color-scheme: light` (Q7).
  - A `prefers-contrast: more` block uses `--text` for `--muted` and `--border` for `--line`.
- **Type and layout.**
  - The system font stack, with no webfonts.
  - Font sizes and breakpoints in `rem`.
  - `overflow-wrap:anywhere` on SHAs, URLs and paths.
  - Text spacing (WCAG 1.4.12) must not clip text, so text containers have no fixed heights.
- **Focus and skip link.**
  - `:focus-visible` shows a 2 px ring with a 2 px offset in `--accent2-text`. It has at least 3:1 contrast in both themes and is never clipped by `overflow:hidden`.
  - The skip link is the first tab stop. It is visible on focus with a solid background of at least 3:1 and targets `<main id="main" tabindex="-1">`.
  - On docs pages the sidebar comes before `main` in the DOM, so the same skip link jumps past both the header and the sidebar.
  - With no sticky header, focus is never hidden (WCAG 2.4.11). `scroll-margin-top` is still set for anchor targets.
- **Targets.** These are at least 44×44 px: nav links, summaries, the pill, chips, sidebar items, footer links, the Evidence, Edit and Source links, and the "On this page" links. Links inside running text follow the 24 px rule.
- **Motion.** The optional card entrance animation, smooth scrolling and the `details` transition all sit inside `prefers-reduced-motion: no-preference`. Nothing else animates.
- **Forced colours.**
  - No `forced-color-adjust:none` on text.
  - The stage dots and the meter fill use system colours (`CanvasText`, `Highlight`).
  - The pill, chips, callouts, cards and table regions have real borders.
  - Meaning never depends on colour alone.
- **Language.** `lang="en"`, and a `lang` attribute on any non-English fragment.
- **Print.** A print stylesheet: light colours, no nav, link URLs shown after the links.
- **Favicon.** An SVG of the og.html logo on a solid tile, readable on both light and dark tab bars.
- **Components.** Chip, card, stage list, meter, evidence link, status pill, callout (info/warn), table region, doc layout, `<details>` nav, skip link.
- **`/styleguide/`.** Shows every component, including the focus ring, summary, skip link and a scrolling table. It is built only when `SITE_STYLEGUIDE=1`, which test builds set. A gate checks that the production build has no `/styleguide/`.
- **Meta per page.**
  - `<title>` "<Page> · ServerDock", `description`, and a `canonical` that always uses the custom domain.
  - Open Graph: `og:title`, `og:description`, `og:url`, `og:type`, and `og:image` = `/og.png` (1280×640) with `og:image:alt`.
  - `twitter:card=summary_large_image`, and `theme-color` for both schemes.
  - `og.png` is **copied from `docs/assets/og.png` at build time** and never committed twice.
  - `robots.txt`, and a `sitemap.xml` from a small endpoint.
- **`/.well-known/security.txt`** (security NIT, Q8):
  - `Contact:` the GitHub private advisory URL from SECURITY.md;
  - `Expires:` at most 11 months ahead, staying under RFC 9116's "less than a year". It is renewed in the same PR as every second 90-day token rotation;
  - `Canonical:` `https://serverdock.oday-bakkour.com/.well-known/security.txt`;
  - `Policy:` the SECURITY.md URL;
  - `Preferred-Languages: en`.

  The build fails when `Expires` is less than 30 days away. Step 6 confirms that private vulnerability reporting is turned on in the repo settings.

### 3.5 Build, gates and deploy

**`site/`.** Holds `package.json`, `package-lock.json`, `astro.config.mjs` and `.nvmrc` (the same Node version as `web/.nvmrc`). Configuration:
- `output: 'static'`, `build.inlineStylesheets: 'never'`, `trailingSlash: 'always'`;
- `image.service: passthroughImageService()`, so `astro:assets` and `sharp` never run at build time. Step 1 confirms that the build works with `--ignore-scripts`, which skips sharp's install script;
- no client islands;
- `ASTRO_TELEMETRY_DISABLED=1` in the npm scripts and in CI.

**`site/deploy/`.** Its own `package.json` and `package-lock.json` containing **only `wrangler`**, at an exact version (security B1, footprint 3).

**`site/public/_headers`**:
```
/*
  Content-Security-Policy: default-src 'none'; script-src 'none'; style-src 'self'; img-src 'self'; font-src 'none'; connect-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; upgrade-insecure-requests
  Referrer-Policy: no-referrer
  X-Content-Type-Options: nosniff
  Permissions-Policy: camera=(), microphone=(), geolocation=(), usb=(), payment=()
  Cross-Origin-Opener-Policy: same-origin
  Strict-Transport-Security: max-age=31536000
/_astro/*
  Cache-Control: public, max-age=31536000, immutable
https://:project.pages.dev/*
  X-Robots-Tag: noindex
https://:version.:project.pages.dev/*
  X-Robots-Tag: noindex
```
`style-src 'self'` also blocks `style=""` in inline SVG and in raw HTML from docs. The gates make sure nothing depends on inline styles.

**Build gates.** Gates 1–7 live in `site/scripts/gates.mjs`, which imports **only `node:` built-ins** and needs no `node_modules`. Gates 8–9 live in `page-weight.mjs`. Both run in the build job. The deploy job runs `gates.mjs --dist-only` (gates 1–5) again. The build fails on:
1. any `<script>` element, `on*=` attribute, `style=` attribute or `<style>` element in `dist`;
2. a missing `dist/_headers`, or one without `script-src 'none'`;
3. a missing `dist/.well-known/security.txt`, or one whose `Expires` is less than 30 days away;
4. any `dist/_worker.js`, `dist/functions/` or `dist/_routes.json`;
5. `/styleguide/` in a production build;
6. `dist/docs` routes that differ from the allowlist;
7. broken internal links or anchors. Every same-site `href`/`src` in `dist/**/*.html` must resolve to a file, and every `#id` must exist;
8. page weight over budget (section 4, `site/scripts/page-weight.mjs`);
9. the `dist` total over budget (section 4);
10. *(Revision 3, in `gates.mjs`)* the screenshot checks, described in Revision 3 under "Checks";
11. *(Revision 3, in `page-weight.mjs`)* the per-image and per-page image ceilings (section 4).

The benchmark source check and the link rewriter fail inside `astro build` itself. *(Step 5 deviation: the benchmark source check is gate 12 in `gates.mjs`, which CI runs after the build; the build itself does not run it. The link rewriter is as described.)*

**Local server for tests.** `site/scripts/serve.mjs` (`node:http`, about 60 lines, no dependency) serves `dist` with the `/*` rules from `_headers`, so Playwright runs **under the real CSP**. Any CSP violation in the console, or any request to another host, fails the test.

**CI workflow `.github/workflows/site.yml`.** Separate from `ci.yml`.
- **Not a required check.** The workflow is path-filtered, and a skipped run would block a required check. If the site build breaks on `main`, only the deploy fails and the last good version stays live.
- **Triggers.** `pull_request`, `push` to `main` and `workflow_dispatch`, for paths `site/**`, `docs/**`, `SECURITY.md`, `CONTRIBUTING.md` and `.github/workflows/site.yml`.
- **Top level.**
  - `permissions: contents: read`.
  - Actions pinned by SHA.
  - Workflow-level `concurrency: { group: site-${{ github.event.pull_request.number || github.ref }}, cancel-in-progress: ${{ github.event_name == 'pull_request' }} }`.
    - Every push and dispatch run on `main` shares the group `site-refs/heads/main`, and none is cancelled.
    - GitHub keeps one run going and at most one pending, and a newer pending run replaces an older pending one.
    - So runs on `main` go in order, and the newest commit is always the last to deploy.
- **Job `build`** (every trigger, no secrets):
  1. Check out with `fetch-depth: 0` and `persist-credentials: false`.
  2. `npm ci --ignore-scripts`, `npm audit --audit-level=high`, `astro check`.
  3. Production build, then the gates.
  4. Test build with the styleguide, served by `serve.mjs`.
  5. Playwright + axe, with `~/.cache/ms-playwright` cached.
  6. `upload-artifact` of the production `site/dist`, with **`include-hidden-files: true`** (for `.well-known/`), kept for 7 days.

  **Job time ceiling: 10 minutes.** Step 2 measures the job time and records it in this plan. If it is over the ceiling, the footprint reviewer decides at step 2 what moves (section 7). `timeout-minutes: 10`, matching the 4 min 13 s measured in step 2.
- **Job `deploy`** (security B1–B3, reviewer 5/6).
  - **Conditions.**
    - `needs: [build, e2e]` (step 4 split the Playwright run into the `e2e` job; the deploy must wait for the build and for both shards). Step 6 acceptance check: a failing `e2e` shard, or a WebKit failure on `main`, stops the deploy.
    - `if: github.ref == 'refs/heads/main' && (github.event_name == 'push' || github.event_name == 'workflow_dispatch')`.
    - `environment: production`.
    - `permissions: {}`. Step 6 confirms that the sparse checkout of the public repo still works with no permissions. If it does not, the job gets `contents: read` only.
    - Job-level `concurrency: { group: site-deploy-main, cancel-in-progress: false }`. One group covers every deploy, so deploys queue and never overlap.
    - A `workflow_dispatch` on `main` can redeploy, for example after a token rotation. A dispatch on any other ref only builds.
    - **No head-of-main check.** Because of the path filter, a later push that does not touch the site would make that check skip a site change forever. Ordering comes from the two concurrency groups.
  - **Steps.**
    1. Sparse checkout of **`site/deploy/` and `site/scripts/gates.mjs` only**, with `persist-credentials: false`.
    2. Run `npm ci --ignore-scripts` in `site/deploy`.
    3. Download the artifact from the current run (no `run-id`, no `github-token`) to `$RUNNER_TEMP/dist`.
    4. Run `node site/scripts/gates.mjs --dist-only "$RUNNER_TEMP/dist"` for gates 1–5. It uses only `node:` built-ins and runs **before** the only step that gets the token.
    5. With `working-directory: site/deploy`, run `npx --no-install wrangler pages deploy "$RUNNER_TEMP/dist" --project-name=serverdock --branch=main --commit-hash=$GITHUB_SHA`.
  - **Secrets.** Only the wrangler step has step-level `env`: `CLOUDFLARE_API_TOKEN: ${{ secrets.CLOUDFLARE_API_TOKEN }}`, `CLOUDFLARE_ACCOUNT_ID: ${{ vars.CLOUDFLARE_ACCOUNT_ID }}`, `WRANGLER_SEND_METRICS: "false"`.
  - **Fallback.** Step 6 confirms whether `wrangler pages deploy` needs workerd's install script, which `--ignore-scripts` skips. If it does:
    - the fallback is a plain `npm ci` (scripts allowed) of the **same `site/deploy` lockfile**, with the token not in the environment during the install;
    - `cloudflare/wrangler-action` (Cloudflare's own) may only run the wrangler that is already installed, never install its own, and using it needs security sign-off at step 6.
  - **Honest state.** The summary reports "deployed <url>" only after wrangler exits 0. A failure or cancel reads "deploy failed or was cancelled … check the Cloudflare dashboard for what is live": a failure before the upload leaves the last good version live, but a cancel during the upload may not.
- **Bench and integration gate** (security B4, reviewer 2).
  - `docs_only` in `.github/scripts/bench-needed.sh` gains exactly `':(exclude)site/'`. The check for `.go` files anywhere still applies.
  - The `changes` job's output decides **both `bench` and `integration`** in `ci.yml`, so a site-only PR skips both.
  - Update the `docs_only` comment, the `ci.yml` comments at l.278–280, and the `architecture.md` tree at l.249 (add `site/` and `site.yml` lines).
  - `.github/workflows/site.yml` is **not** excluded, so changing it still runs the bench. Excluding it would need its own security sign-off and is not proposed.
- **Repo housekeeping.**
  - `.github/dependabot.yml` gets npm entries for `/site` and `/site/deploy`.
  - `CODEOWNERS` gets `/site/public/_headers`, `/site/scripts/gates.mjs`, `/site/src/docs.config.ts` and `/site/deploy/` (`/.github/` is already covered).
  - `.gitignore` gets `/site/dist/`, `/site/.astro/` and `/site/node_modules/`.
  - `.dockerignore` gets `site/node_modules`, `site/dist` and `site/.astro`.
- **Domain** (Q3/Q5).
  - Same Cloudflare account as the zone: Pages → Custom domains creates the proxied CNAME to `serverdock.pages.dev`.
  - Dedicated account: add a **DNS-only** CNAME in the zone, and Pages validates it. Test this before committing to the dedicated-account option.

## 4. Footprint budget

**Product.** No change: `site/` is not embedded, and no Go code changes. The footprint reviewer confirms that the `go:embed` patterns and the bench inputs do not include `site/`. In CI, site-only PRs **save bench and integration minutes**, but overall CI time still grows by the site job on PRs that touch `site/` or `docs/`.

**Site.** These budgets are **ceilings**. There is one metric everywhere: **each file compressed with gzip -9, summed**.
- **The script: `site/scripts/page-weight.mjs`.**
  - For each HTML page in `dist`, it sums the HTML, every same-site `<link rel=stylesheet>`, every `<img src>`, every `url()` inside the linked CSS, and the favicon.
  - Requests are counted as 1 (the HTML) plus the unique same-site URLs found in those attributes and in CSS `url()`. It uses attribute regexes, which is acceptable here because the input is our own build output; the Playwright check for requests to other hosts backs it up.
  - It prints a table to the job summary.
  - A unit-test fixture exceeds each budget once.
- **Ceilings.**

  | What | Ceiling |
  |---|---|
  | JavaScript | **0 bytes** on every page |
  | Webfonts | 0 bytes |
  | CSS | one file, at most 15 KB |
  | Home, non-image (HTML + CSS + favicon) | at most 80 KB *(unchanged)* |
  | Home, images | *(Revision 3)* at most **190 KB** worst case; **one eager image per page** (≤ 120 KB), the rest `loading="lazy"` |
  | Home, requests on first view | *(Revision 3)* at most **5** (lazy images not counted) |
  | Features, non-image | at most 80 KB |
  | Features, images | *(Revision 3)* at most 700 KB worst case (6 screenshots); the same rule: **one eager image per page** (≤ 120 KB), the rest lazy |
  | One screenshot file | *(Revision 3)* desktop: 1x ≤ 50 KB, 2x ≤ 120 KB; phone: 1x ≤ 25 KB, 2x ≤ 60 KB |
  | Screenshot files, total in `dist` | *(Revision 3)* at most 2 MB raw (24 files) |
  | Any other page | at most 150 KB total; no screenshots |
  | HTML per page | at most 60 KB, **except the named exceptions below** |
  | `dist` total | at most 5 MB and 500 files, in raw bytes on disk (not gzip) |

  Step 6 confirms the current Cloudflare Pages Direct Upload limits (file count and per-file size); our ceiling is far below them.

  **Image metric (Revision 3).** Images are counted in **raw bytes**, because WebP is already compressed and gzip saves nothing. For each `<picture>`, "worst case" means the largest single candidate the browser could fetch: the 2x file of whichever theme is heavier. Browsers fetch one source per `<picture>`, never both themes. Home shows two screenshots: the `deploy-live` hero and the `phone-deploy` view. Its worst-case first view is about **125 KB**: the 4.5 KB of non-image bytes measured in step 2 plus one 120 KB eager image. The 80 KB non-image figure is the ceiling, not the measured value. Its full scroll is about 180 KB of images (120 + 60), under a ceiling of 190 KB for images and 270 KB in total. That is honestly more than the 80 KB of revision 2, and the footprint reviewer must sign it off.

  **Gate 11 (`page-weight.mjs`, Revision 3 review fix):**
  - **Worst case per `<picture>`.** For each `<picture>`, the worst case is the 2x file of the heavier theme. The script does **not** add up every `srcset` and `<source>` candidate.
  - **First view.** Lazy images are left out of first-view bytes and requests. A second eager image on a page fails the gate.
  - **Caps.** The per-file caps and the total screenshot cap above apply.
  - **Fixtures.** One failing fixture each: an over-heavy candidate, a second eager image, too many first-view requests, a file over its cap, and the total over its cap.
  - **Phones.** Step 3b decides whether phones get the `phone-deploy` hero through art direction (`<source media="(max-width: 37.5rem)">`, worst case 60 KB) instead of `sizes` picking the 1600 w desktop file on a 3x phone (worst case 120 KB). It records the chosen worst case here.
  - **Check at 320 px.** Playwright checks that only the eager image loads on the first view at 320 px, because lazy images inside the first viewport still load.
- **Named HTML exceptions.** Listed in `site/budgets.json` with a page, a ceiling and a reason. A new exception needs footprint sign-off.
  - **`/docs/security/`: HTML ceiling 100 KB**, still inside the 150 KB page total. The source is already about 55.5 KB gzip. The threat model is one document, and splitting it would break anchors that other docs link to. Step 3 records the measured value and sets the ceiling to the measured value plus 15%, capped at 100 KB. If the measurement is above about 87 KB (where 15% headroom would pass 100 KB), step 3 has two options: split the doc, keeping the old anchors as links to the new pages, or raise the cap with a written reason and footprint sign-off.
  - **Current state (2026-12-02):** the `/docs/security/` exception in `site/budgets.json` is **85 KB** (footprint sign-off, **the last raise**; measured 78,939 B gzip with the M4a text; it was 79 KB after M3b). Past 85 KB the gate fails and the split happens before any text is added: a model page plus an as-built evidence page, the old anchors kept as stubs, with a test that the old anchors resolve.
  - `/docs/architecture/` and `/roadmap/` are measured in step 3. They get an exception only if they exceed 60 KB, under the same rule.
- **Recorded in step 1.** `npm ls --all | wc -l` and the lockfile size for `site/` and `site/deploy/`, and whether `sharp` was installed.

## 5. Security notes

- **What the token can do** (security B3). An account API token with *Account → Cloudflare Pages → Edit* can, for **every** Pages project in that account:
  - deploy any content, **including Functions and `_worker.js`**;
  - edit project settings, including environment variables and secrets, and probably KV, D1 and R2 bindings (step 6 verifies this);
  - create and delete projects.

  The token cannot be limited to one project. That is why:
  - the choice of account depends on an inventory (Q3);
  - the token reaches only the wrangler step of deploy runs on `main`;
  - the deploy job runs no repo code except two things: `site/scripts/gates.mjs` (only `node:` built-ins, run before the token step, in CODEOWNERS) and the lockfile-pinned wrangler from `site/deploy/`;
  - the deploy job has `permissions: {}`;
  - the deploy job checks the artifact again for Functions before deploying.

  Step 6 confirms that Pages:Edit alone is enough for `wrangler pages deploy`.
- **Required whichever account is used** (Q3):
  - B1 is done;
  - **the token expires after 90 days**, with the renewal date in the maintainer's calendar;
  - the environment `production` uses "Selected branches" = `main` only, with no tag rules;
  - **written assumption:** the `main` ruleset requires a PR with code-owner review for `/.github/` and forbids force-push. The `site.yml` deploy job is only as safe as this rule; step 6 verifies and records it;
  - *optional:* a required reviewer on `production`.
- **Exposure to untrusted code.**
  - The secret is never available to `pull_request` runs.
  - There is no `pull_request_target` and there are no previews (Q4).
  - The artifact comes only from the same run.
- **Supply chain.** Exact versions plus lockfiles, `npm ci --ignore-scripts`, `npm audit` in CI, actions pinned by SHA, and Dependabot for `/site` and `/site/deploy`.
- **Site surface.**
  - Static files only: no forms, no cookies, no JS; `script-src 'none'`; the build gates in section 3.5.
  - The link rewriter rejects paths outside the repo (using `realpath`), so a symlink cannot pull in other files.
  - The last-changed date reads only `%cs`, never names or emails.
- **Cloudflare features that inject code.** These must be off for this hostname, using a Configuration Rule scoped to the hostname: Rocket Loader, Email Address Obfuscation, Zaraz, RUM/Web Analytics, and Cloudflare Apps where present.
  - **Bot Fight Mode** is zone-wide on the free plan and injects challenge and detection scripts. Recommendation: keep it **off** for the zone. This affects the maintainer's other sites, so it is the maintainer's choice (Q5). If it stays on, the step 6 "zero CSP violations" check would falsely fail on `/cdn-cgi/` scripts; that is then recorded as a known exception, not hidden.
- **Privacy.** The site collects nothing. Cloudflare's edge logs are outside our control, and the footer names the host.

## 6. Steps

Each step is one PR into `main` and can be tested on its own.

1. **Scaffold, CI build job, all build gates, and the bench/integration exclusion.**
   - **Work:**
     - `site/` with Astro: the base layout, header and footer with both navs, the skip link, `404`, `_headers`, `robots.txt`, the favicon, `security.txt`, telemetry off, and the passthrough image service;
     - `site/scripts/gates.mjs`, `page-weight.mjs` and `serve.mjs`;
     - `site.yml` with the `build` job only;
     - the `bench-needed.sh` change, its comments, the `ci.yml` comments and the `architecture.md` line;
     - the dependabot, CODEOWNERS, `.gitignore` and `.dockerignore` entries;
     - recording the dependency counts.
   - **Tests:**
     - a unit test for every gate, each with a failing fixture, including the page-weight budgets and the `security.txt` expiry;
     - the build passes;
     - new `bench-needed_test.sh` cases:

       | Change | Result |
       |---|---|
       | site only | skip |
       | `site/x.go` | bench |
       | site + `web/` | bench |
       | site + `.github/workflows/site.yml` | bench |
       | site + `.github/workflows/ci.yml` | bench |
       | `sitex/a` | bench |
       | `web/site/a` | bench |
       | rename `internal/x` → `site/x` | bench |
       | site-only `synchronize` increment after a passing gate | reuse |
       | symlink under `site/` | site only |

     - live checks:
       - a site-only PR skips `bench` and `integration`;
       - a docs-only PR runs the site build;
       - a Go change runs `ci.yml`'s bench and integration, and also the site build if the paths match.
2. **Tokens, components and the axe harness.**
   - **Work:**
     - `tokens.css` for both themes, and the components;
     - `/styleguide/` (test builds only);
     - the contrast and og.html token tests;
     - Playwright + `@axe-core/playwright` against `serve.mjs`, in the section 7 projects;
     - the bounding-box, no-other-host, CSP-console, heading-order, 400% zoom and text-spacing checks;
     - recording the measured job time.
   - **Tests:** zero axe violations on the styleguide and the 404 in every project; the gates still pass.
3. **Docs pipeline and Roadmap.** *Needs P2.*
   - **Work:**
     - the allowlist and the loader, after confirming the out-of-root base and `fs.allow`;
     - title and description extraction;
     - `rewrite-links.mjs`, table wrapping and Prism;
     - the "On this page" nav, "Edit on GitHub" and the last-changed date;
     - the docs index and sidebar, `/security/` and `/contributing/`;
     - `status.json`, and `/roadmap/` with the SVG;
     - the measured HTML budget exceptions.
   - **Tests:**
     - unit tests for each rewrite rule: a published doc, an anchor, an unpublished doc going to GitHub, a folder going to `/tree/`, a missing file, a path outside the repo, a symlink;
     - the allowlist equals the routes;
     - GitHub-slug anchors work on the real docs;
     - axe on every doc page.
3b. **Real screenshots** *(Revision 3)*. Needs step 2 only, and can run alongside step 3. It must land before step 4. See Revision 3.
4. **Home and Features.** *Needs P2 and step 3b.* Use the screenshots from step 3b through the `Screen` component (Revision 3).
   - **Work:**
     - the hero and h1;
     - the deploy card;
     - the meter as an SVG rect with a width attribute;
     - the status callout;
     - the details cards with evidence links;
     - the AI-led section;
     - works today and what's next;
     - Features.
   - **Tests:**
     - axe in all projects;
     - the h1 fits in two lines at 320 px;
     - the Home budget;
     - no `style=` anywhere;
     - reviewer checklist: every "Works today" item is a closed milestone in `roadmap.md`, and the card's stage labels are true for M3a.
5. **Benchmarks.** *Needs P2.*
   - **Work:**
     - `benchmarks.json` with Table A and Table B (section 3.2);
     - the source check (label and value on the same line, plus the anchor);
     - the table regions, sticky first column and scroll cue;
     - "Not measured yet".
   - **Tests:**
     - unit tests of the source check: a missing file, the value on a different line from the label, a missing anchor, and a value that matches only inside a longer number (`54.0` against `154.0`);
     - the stale sentence in research 05 l.182 ("They do not replace the PENDING cells above") is fixed in this step, unless PR #7 already fixed it;
     - axe;
     - a phone-width check that cell labels stay visible.
6. **Deploy, domain, launch check and ADR.** Starts after the maintainer's manual setup (Q3, Q5).
   - **Work:**
     - `site/deploy/` and the `deploy` job;
     - confirm the Cloudflare facts this plan marks "step 6":
       - Pages:Edit is enough for the deploy;
       - `--ignore-scripts` works for `pages deploy`;
       - which bindings the token can edit;
       - the Direct Upload limits;
       - the `_headers` host patterns;
       - a cross-account domain test, if a dedicated account is used;
     - merge, then check production on `serverdock.pages.dev` and on the custom domain;
     - the manual launch checklist file (section 7);
     - the site link in the README and in the repo's "Website" field;
     - an ADR at the next free number, "Public website: Astro static site on Cloudflare Pages, deployed from Actions";
     - update the AI-written Obsidian note (outside the repo).
   - **Tests:**
     - `curl -sI` shows every header on both hostnames, and `noindex` only on `*.pages.dev`;
     - canonical URLs use the custom domain;
     - zero CSP violations in the console on every page type on the custom domain;
     - **ordering:** two quick pushes to `main` that touch `site/` both build. Their deploys run one after the other in `site-deploy-main`, and at the end the newer commit is live (its deployment commit hash matches);
     - a site push followed by a non-site push to `main` still deploys the site change;
     - a unit test shows that `gates.mjs --dist-only` fails on a `dist` with `_worker.js`, `functions/` or `_routes.json` added, or with `_headers`/`security.txt` missing. In CI the gates step comes before the wrangler step, so such an artifact never reaches the token.

## 7. Test plan

- **Unit tests (`node:test`):**
  - every gate in `gates.mjs` and `page-weight.mjs`, with failing fixtures;
  - link rewriting: each rule, outside-repo paths, symlinks, the error path;
  - title and description extraction;
  - the benchmark source check;
  - contrast ratios from `tokens.css`, including Prism;
  - the og.html token match;
  - `bench-needed_test.sh`, with the step 1 cases.
- **Build gates:** section 3.5, items 1–9, plus `astro check`.
- **Accessibility in CI:** Playwright + axe under the real CSP, served by `serve.mjs`.
  - **Pages:** every page in the sitemap, plus the 404 page and (in the test build) `/styleguide/`.
  - **axe settings:**
    - tags `wcag2a`, `wcag2aa`, `wcag21a`, `wcag21aa`, `wcag22aa` and `best-practice`;
    - **zero violations**;
    - a color-contrast result in "incomplete" fails unless it is listed with a reason for the manual pass;
    - a rule may be disabled only with accessibility sign-off.
  - **Projects:**
    - desktop Chromium;
    - phone (Pixel size);
    - 320 px;
    - 200% zoom;
    - 400% zoom (a 1280 px window scaled ×4, which equals 320 CSS px);
    - dark and light;
    - reduced motion;
    - forced colours;
    - `prefers-contrast: more`;
    - WebKit.
  - **Checks on every page:**
    - the skip link is the first tab stop and moves focus to `main`;
    - focus is visible on every link;
    - the `<details>` navs open with Enter and Space;
    - no horizontal scroll at 320 px or at 400%, except inside table regions and code blocks;
    - **heading order**: one h1, no skipped levels;
    - **bounding boxes** on the phone and 320 px projects: every target listed in 3.4 Targets is at least 44×44 px, and in-text links are at least 24 px;
    - **WCAG 1.4.12 text spacing**: the override is injected with `bypassCSP: true` for that test only, and nothing may clip or overlap;
    - **no request to any other host**;
    - **no CSP violation** in the console;
    - unique accessible names for Evidence, Edit and Source links.
  - **Job time.** Ceiling 10 minutes. Step 2 records the measured value here, and the footprint reviewer acts on it at step 2. If it is over, **WebKit only** moves to push-on-`main`, where it **blocks the deploy** (`deploy` has `needs: [build, e2e]`) rather than only warning. Forced colours, 320 px, zoom and reduced motion always run on PRs. (This disagrees with a footprint NIT; see Revision 1.)
- **Not used:** Lighthouse CI. One manual Lighthouse run at launch is recorded for information only.
- **Manual launch checklist** (step 6). A file, `docs/accessibility/site-launch-checklist.md`, with columns for tool, browser, date, result and sign-off. It covers:
  - screen readers:
    - VoiceOver with Safari on macOS and iOS;
    - NVDA with Firefox, or Narrator with Edge;
    - TalkBack on an Android phone;
  - a keyboard-only walk through every page type;
  - zoom and spacing:
    - 200% browser text-only zoom;
    - 400% zoom;
    - a text-spacing bookmarklet;
  - forced colours: Windows high contrast and Firefox forced colours, with screenshots (axe cannot see the visuals);
  - real OS settings:
    - `prefers-contrast: more`;
    - reduced motion turned on in the OS;
  - print preview;
  - "Fast 3G": Home is readable in under 2 s;
  - zero CSP violations on the custom domain.

  A 1 GB VPS check is **not relevant**: nothing runs on the user's server.

## 8. Reviews required

| Reviewer | Required for |
|---|---|
| reviewer | The plan and every step. Checks that the copy matches the README and that no claim goes beyond what the repo shows. |
| accessibility | **Required.** Steps 2–5, step 3b (alt text, captions, `<picture>`), and the launch checklist in step 6. |
| security | Step 1: CSP, `_headers`, gates, `bench-needed.sh`, CODEOWNERS. Step 3b: demo data, excluded screens, the `screens` CI job. Step 6: deployer, token, environment, account choice, Cloudflare settings. |
| footprint | Step 1: the page-weight script, gates and dependency counts. Step 3b: image budgets, encoder, repo growth (**sign-off required**). Steps 3 and 4: budget exceptions and Home. Also confirms the product footprint is unchanged. |
| systems | Not required. The reviewer may ask for it on the `bench-needed.sh` change. |
| design review *(Revision 4, R4-12)* | **Required** before any PR that changes how a page looks merges, starting with R4-B. Before and after screenshots of Home, Features, Benchmarks and one docs page at 1440 and 390 px, posted in the PR. Two passes, both must approve: **accessibility**, and a **visual-quality pass against the mockup by the reviewer**, where drift outside the listed deliberate deviations is a REVISE. |

## 9. Dependencies

Exact versions are pinned in the lockfiles in step 1.

| Package | Where | Why |
|---|---|---|
| `astro` | `site/` (build) | The generator the maintainer chose. Its built-in collections, `glob()` loader, remark/rehype and Prism mean no Markdown plugins are needed. |
| `@astrojs/check` + `typescript` | `site/` (dev) | `astro check` in CI. TypeScript at the same version as `web/`. |
| `@playwright/test` | `site/` (dev) | Chromium and WebKit tests. Same version as `web/`. |
| `@axe-core/playwright` | `site/` (dev) | The axe gate. Same version as `web/`. |
| `wrangler` | **`site/deploy/` only** | Cloudflare's CLI for `pages deploy`. Its own lockfile means the build never installs it and the deploy installs nothing else. |

**Not added:**
- Tailwind or any CSS framework;
- `@astrojs/sitemap`;
- MDX;
- image tooling (passthrough service; `sharp`, if Astro pulls it in as optional, never runs);
- link-check packages;
- a static-server package (`serve.mjs` is local);
- Lighthouse CI;
- font packages.

## 10. Maintainer answers (2026-11-28)

The maintainer accepted every recommendation.

- **Q1:** publish the guides (vision, features, UI), architecture, security, roadmap and the ADRs. Plans and research appear only as GitHub links.
- **Q2:** other panels appear only with idle RAM and official minimums, cited and dated, and no CVE claims.
- **Q3:** the maintainer does the Cloudflare setup by hand. Steps, including the security revisions:
  1. **Take an inventory first.** List the Pages projects in the account that holds the zone. If **any** of them serves a live site or has Functions with bindings, **use a dedicated free Cloudflare account** for ServerDock. In that case, first test the cross-account custom domain (a DNS-only CNAME in the zone, then Pages domain validation). Otherwise the same account is fine.
  2. Create the Pages project `serverdock` as **Direct Upload**. It cannot be switched to Git integration later. Set the production branch to `main` and leave Web Analytics off.
  3. Create an account API token with only *Account → Cloudflare Pages → Edit*, for that one account, with a **90-day expiry**.
  4. In GitHub, create the environment **`production`**: "Selected branches" = `main`, no tag rules, optionally a required reviewer. Add the secret `CLOUDFLARE_API_TOKEN` and the variable `CLOUDFLARE_ACCOUNT_ID`.
  5. Confirm that the `main` ruleset requires a PR with code-owner review for `/.github/` and forbids force-push. Confirm that private vulnerability reporting is on.
- **Q4:** no PR previews in v1.
- **Q5 (still open; recommendation):**
  - add the custom domain through Pages, so Cloudflare creates the CNAME (or a DNS-only CNAME if a dedicated account is used);
  - add a Configuration Rule for the hostname that turns off Rocket Loader, Email Obfuscation, Zaraz, RUM and Apps;
  - **keep Bot Fight Mode off** for the zone, or accept a recorded exception in the CSP check.
- **Q6:** resolved by PR #7 (P2).
- **Q7:** the light theme follows the system setting, with no toggle.
- **Q8:** publish `security.txt`.

## Revision 1 (review fixes)

All four reviews returned REVISE on revision 0. Each item and where it landed:

**Reviewer**

| # | Finding | Where |
|---|---|---|
| 1 | P2 is PR #7: CI figures and the roadmap reorder | Preconditions; steps 3–5 "Needs P2"; Home and Roadmap read the order from `roadmap.md`/`status.json` |
| 2 | Merge to about 6 steps; the exclusion also skips `integration`; step 1 tests | Section 6 (6 steps); 3.5 bench/integration gate; step 1 tests |
| 3 | CSP vs meter; style gate; tests under the CSP; drop `manifest-src` | 3.2 meter (SVG `rect` width attribute); gate 1; `serve.mjs`; CSP updated |
| 4 | Source check by line and anchor; `source_path` vs `primary_url`; Table B rows | 3.2 Benchmarks (table and checks); "0.7–1.2 GB" shown as research 01's conclusion |
| 5/6 | Wrangler isolation; deploy ordering | 3.5 deploy job (`site/deploy/`; ordering reworked in Revision 2) |
| NIT | "We sweat" vs "Few sweat"; 5.3%; dependabot; not a required check; `site.yml` stays bench-relevant; `og.png` copied at build; styleguide not in production; loader and `fs.allow`; Pages:Edit | 3.2 hero and meter; 3.5 housekeeping and workflow; 3.4 meta and styleguide; 3.3 loading; section 5 and step 6 |

**Security**

| # | Finding | Where |
|---|---|---|
| B1 | Separate deployer lockfile, sparse checkout, step-level env, `permissions: {}`, metrics off, dependabot | 3.5 deploy job; section 9; housekeeping |
| B2 | Hidden files in the artifact; asserts before deploy; same gates in build; same-run download | 3.5 gates 2–4 and deploy steps |
| B3 | Full reach of the token; account choice by inventory; required controls | Section 5; Q3 |
| B4 | Exact `':(exclude)site/'`, comments, test cases | 3.5 bench gate; step 1 test table |
| NITs | `:version` noindex; RUM/Apps; Bot Fight Mode; glob = allowlist + route gate; `realpath`; `%cs`; `security.txt` fields and expiry gate; private reporting; `--commit-hash`; `workflow_dispatch` (redeploys from `main` only); CODEOWNERS; `style-src` vs inline SVG | `_headers`; section 5; 3.3; 3.4; 3.5; Q3 |

**Accessibility**

| # | Finding | Where |
|---|---|---|
| 1 | Light values for every token; ratio unit test | 3.4 token table and contrast test |
| 2 | Solid surfaces; axe "incomplete" results | 3.4 surfaces; section 7 |
| 3 | `--border` at least 3:1, `--line` decorative; meter | 3.4 tokens; 3.2 meter |
| 4 | Deploy card as `<ol>` in `<figure>` with state words | 3.2 Home |
| 5 | No-JS nav pattern; named navs; summary | 3.1 |
| 6 | `main` `tabindex=-1`; skip link; sidebar order; no sticky header; focus ring | 3.4 focus and skip link |
| 7 | Table regions; narrow layout; scroll cue | 3.2 tables; 3.3 rehype |
| 8 | Scope of reduced motion; forced colours; `prefers-contrast` | 3.4 motion, forced colours, theme |
| 9 | 400% zoom; text spacing; `rem`; wrapping | Section 7; 3.4 |
| 10 | 44 px targets with a bounding-box check | 3.4 targets; section 7 |
| 11 | axe tags; heading order; unique link names; one h1; "On this page"; GitHub cue | Section 7; 3.2; 3.3 |
| 12 | Pill name; `<time>`; "not measured yet" | 3.1; 3.2 |
| 13 | Manual checklist file with more assistive technologies | Section 7 |
| NITs | SVG alt and forced colours; Prism in the contrast table; 404; `color-scheme`; favicon; unclipped ring; text-only zoom; hook in two lines; styleguide contents; `lang` | 3.2 Roadmap; 3.4; 3.1; section 7; step 4 |

**Footprint**

| # | Finding | Where |
|---|---|---|
| 1 | One metric; named script; request counting; fixtures | Section 4 |
| 2 | `/docs/security/` over 60 KB | Section 4: named exception (100 KB, within the 150 KB total); budgets stated as ceilings |
| 3 | Wrangler out of `site/package.json` | `site/deploy/` |
| NITs | PR cancel; Playwright cache; job ceiling; "saves bench and integration minutes"; `ci.yml`/`architecture.md` comments; `.dockerignore`/`.gitignore`; dependency counts; `sharp` with `--ignore-scripts`; no-other-host check; `dist` total and the Cloudflare limit | 3.5; section 4; section 7; step 1 |

**Where this revision disagrees** (left for the reviewers to decide):
- **Forced colours and WebKit only on `main` (footprint NIT).** I disagree for forced colours. It is an accessibility gate that the product runs on every PR, and moving it to `main` would let regressions merge. Instead, keep every project on PRs under the 10-minute ceiling. If the measured time goes over it, move **WebKit only** to push-on-`main`.
- **Excluding `site.yml` from the bench (reviewer NIT).** Not proposed. Benching a workflow change costs little, and excluding a workflow file from a gate needs its own security review. That can be a separate PR later.

## Revision 2 (deploy job; reviewer and security)

Accessibility and footprint approved revision 1. The reviewer and security asked for changes to the deploy job only.

**Blocking**
1. **Concurrency.** The head-of-main check and "superseded, not deployed" are gone: with the path filter, that check could leave a site change undeployed forever.
   - The workflow group is now `site-${{ github.event.pull_request.number || github.ref }}`, with `cancel-in-progress: ${{ github.event_name == 'pull_request' }}`.
   - The deploy job has its own group, `site-deploy-main`, with `cancel-in-progress: false`.
   - Push and dispatch runs queue in order.
   - The step 6 tests are now: ordering of two site pushes, and a site push followed by a non-site push.
2. **Gates in the deploy job.**
   - The sparse checkout adds `site/scripts/gates.mjs`, which uses only `node:` built-ins and runs before the token step. It is added to CODEOWNERS.
   - The artifact goes to `$RUNNER_TEMP/dist`, and wrangler runs with `working-directory: site/deploy` against that path.
   - Section 5 now names `gates.mjs` and wrangler as the only repo code that runs in the deploy job.
   - Step 6 confirms that checkout works with `permissions: {}`; otherwise the job gets `contents: read`.
3. **Fallback.** A plain `npm ci` of the same lockfile, with no token during the install. `wrangler-action` may only run the wrangler already installed, and needs security sign-off at step 6.

**NITs**
- **Benchmarks:** `match_value` matches on token boundaries, with a unit test. The stale research 05 l.182 sentence is fixed in step 5, unless PR #7 already fixed it.
- **`security.txt`:** `Expires` is at most 11 months ahead (RFC 9116), renewed with every second token rotation.
- **Footprint:**
  - the footprint reviewer acts on the 10-minute ceiling at step 2, and the measured value is recorded;
  - the `dist` total is in raw bytes on disk;
  - if `/docs/security/` measures above about 87 KB, step 3 splits the doc or raises the cap with a written reason.
- **Accessibility:**
  - the meter fill is `--accent-text` in light, and the track has a `--border` outline that also shows in forced colours;
  - the 44 px check covers footer, Evidence/Edit/Source and "On this page" links (in-text links follow the 24 px rule), and runs at 320 px too;
  - the scroll cue always shows below `37.5rem`, and the sticky column takes at most 40% at 320 px;
  - the summary name stays "Menu", with a CSS-only "+"/"−" marker;
  - the GitHub link's hidden text is " (on GitHub)";
  - the pill's name starts with its visible text, using appended hidden text instead of `aria-label`;
  - the Prism tokens are listed explicitly in `tokens.css` before step 2 closes.
- **WebKit:** if it moves to `main`, the deploy has `needs: [build, e2e]`, so a WebKit failure blocks the deploy.

## Step 1 record (implementer, 2026-11-28)

Measured and decided while building step 1. AI-written; the maintainer has not confirmed it.

- **Dependency counts.** `npm ls --all | wc -l` is 558 lines for `site/` and 160 for `site/deploy/`. Lockfiles: 185,581 bytes (`site/`) and 69,060 bytes (`site/deploy/`).
- **`sharp`.** It is installed, because Astro lists it as a dependency. `npm ci --ignore-scripts` skips its install script, and it never runs (passthrough image service). The build works under `--ignore-scripts`.
- **Units.** 1 KB is 1000 bytes in `page-weight.mjs`, like the `web/` size check.
- **`site/deploy/`** is kept in step 1 (the plan said step 6 for the job itself) so its Dependabot entry resolves.
- **Footer.** The footer text ("AGPL-3.0. No tracking…", "Built with AI agents…") sits outside `<nav aria-label="Footer">`, which holds only the links. This is better than the plan's wording.
- **Deviations the reviewers accepted:**
  - placeholder pages for Features, Benchmarks, Roadmap, Docs, Security and Contributing, so gate 7 can pass; steps 3 to 5 replace them;
  - gate 6 uses an empty allowlist until step 3, and fails closed if `src/docs.config.ts` exists;
  - gate 5 fails on any `styleguide/` directory;
  - `src/node-shim.d.ts` declares the few Node APIs `og.png.ts` uses, so `@types/node` is not a dependency.
- **`telemetry: false`** was removed from `astro.config.mjs`: it is not a valid Astro config key. `ASTRO_TELEMETRY_DISABLED=1` in the npm scripts and in `site.yml` turns telemetry off.
- **`_headers`** also sets `Cross-Origin-Resource-Policy: same-origin` and `X-Frame-Options: DENY`, added at security's request in round 1, so the plan's section 3.5 and the file agree.
- **Review round 1 changes.** Gate 1 also catches attributes after `/` or a quote, a stray quote hiding a `<script>`, `javascript:` URLs and meta refresh. Gate 2 parses `_headers` and requires one `/*` CSP with `script-src` and `default-src` exactly `'none'`. Gate 3 also checks `Contact`, a single RFC 3339 `Expires`, and an 11-month maximum. Gate 6 covers nested and flat HTML. Budget exceptions are validated and a bad `budgets.json` exits 2.

## Step 2 record (implementer, 2026-11-28)

AI-written; the maintainer has not confirmed it.

- **Built:** `tokens.css` (both themes, explicit `--prism-*`), `global.css`, `components.css`, the components (chip, card, callout, evidence link, deploy stages, meter, table region, docs nav, "On this page"), the docs layout slot (sidebar before `main`), `/styleguide/` (built only when `SITE_STYLEGUIDE=1`), the placeholder `base.css` removed, and `docs/accessibility/site-launch-checklist.md`.
- **Dependencies:** `@playwright/test` 1.65.1 and `@axe-core/playwright` 4.14.0, the exact versions `web/` pins on `main`.
- **Production CSS:** one file, 11 KB raw and 3.2 KB gzip (ceiling 15 KB). Every page is 4.5 KB gzip over 3 requests.
- **Tests:** `npm test` has 45 unit tests, including the contrast ratios from `tokens.css` (text at least 4.5:1, borders, focus ring and meter at least 3:1, both themes, all Prism tokens), the og.html token match, and a build-twice test of the styleguide switch. `npm run e2e` runs 736 tests (254 skipped by design: each check runs only in the projects it applies to) in 11 projects, against the test build served by `scripts/serve.mjs`.
- **Measured time, local (Apple silicon, browsers already installed):** `astro check`, unit tests, both builds, gates, page weight and Playwright in about 40 s in total (Playwright about 35 s). **CI, measured:** the whole `build` job took **4 min 13 s** (run 46160694236): a cold browser install of 35 s and Playwright 2 min 29 s. That is under the 10-minute ceiling, so nothing moves to `main`. The cost: a docs-only PR now pays about 4 minutes of `site.yml` time.
- **Deviations and findings:**
  - WebKit upgrades `http://127.0.0.1` to https because of `upgrade-insecure-requests` (Chromium exempts loopback). `serve.mjs` drops that one directive when `SERVE_NO_UPGRADE=1`, which only the Playwright config sets. Every other directive is as shipped.
  - Playwright's WebKit does not Tab to links, so the skip-link and focus-ring tests skip WebKit; the other checks and axe run there. Real Safari keyboard behaviour is on the manual checklist.
  - axe reports the "✓" glyph in the stage dots as a colour-contrast "incomplete" (`nonBmp`). The tick is now generated content on an empty `aria-hidden` span, and its colours are covered by the contrast unit test.
  - `<aside>` for callouts fails axe `landmark-unique` when there are two; callouts are plain `div`s with a text label.
  - The e2e files are not type-checked: `@types/node` is not a dependency, and Playwright transpiles TypeScript without checking it.

## Revision 3 (real dashboard screenshots, maintainer requirement 2026-11-28)

**Requirement.** The site shows the real dashboard, using real screenshots that are made automatically. Playwright opens the real ServerDock web UI with demo data and captures the views in dark and light. The site never shows an HTML copy of the dashboard. Each image is labelled "demo data" and compressed. AI-written; the maintainer has not confirmed this beyond the requirement itself.

### Honesty rules
- **Only screens that exist today.** Every capture comes from a route under `web/src/routes/` on `main` (M1–M3a). No mock-ups, no planned screens, and no feature that is not built.
- **Mocks change data, never the UI, and this is enforced** (review fix).
  - Today the `seed.ts` fixtures take `Record<string, unknown>`, and `web/tsconfig.json` covers `src` only.
  - Step 3b types every fixture the capture uses with `satisfies components['schemas'][…]` from `web/src/lib/api-types.ts`, which is generated from `docs/api/openapi.json`.
  - Step 3b also adds `web/tsconfig.e2e.json` (covering `e2e/screens.capture.ts` and `e2e/seed.ts`), with `tsc --noEmit -p tsconfig.e2e.json` as a step in the `web` job.
  - Node types come from a small local shim, like `site/src/node-shim.d.ts`. If the shim gets too large, `@types/node` is added as a pinned dev dependency with footprint sign-off.
  - The result: a mock cannot invent a field or a state the API does not have. Every state shown is one the product really produces.
- **Caption format** (one order, gated): "<What the screen shows>. Captured <time>. Demo data: the states are staged with seeded rows and mocked API responses."
  - The last sentence is exact, and gate 10 checks it.
  - There is **no commit** in the caption or the manifest (review fix): PR runs check out `refs/pull/N/merge`, so a commit SHA would be misleading. The capture date and `inputs_hash` identify the set.
- **Badge.** A "Demo data" badge sits in the figure's frame header, outside the image crop:
  - a solid `--card`/`--bg2` background, a real `--border`, and text at least 4.5:1;
  - it keeps its border in forced colours;
  - it is `aria-hidden="true"`, because the caption carries the words.
- **Route check.** Each manifest entry names its SvelteKit route id (for example `(shell)/services/[project]/[name]/deploys/[number]`). Gate 10 fails if `web/src/routes/<route>/+page.svelte` does not exist. This reads a repo file only and needs no web build.

### Views (v1)

Stage names are the on-screen labels from `STAGE_LABELS` in `web/src/lib/services.ts`. Alt text must use the labels as they appear on screen.

| id | Route | Demo state | Viewports | Used on | Page text that carries the claim |
|---|---|---|---|---|---|
| `deploy-live` | `(shell)/services/[project]/[name]/deploys/[number]` | blue-green deploy #7 of `api`: "Pull the image", "Checks" and "Start the new version" done, "Health check" running, the later stages waiting (the product shows no log while a deploy runs, only a note saying so) | desktop | Home hero, Features | Home: a visible ordered list next to the hero (after the h1 and sub line) of the blue-green stages, in the order the product runs them. The site build does not import `web/`. The list lives in `site/src/data/stages.json`, and a gate (in `gates.mjs`, `node:` built-ins only) fails unless each label exactly matches its key in `STAGE_LABELS` in `web/src/lib/services.ts` (read as text) and the order is the blue-green order. Plus one sentence: traffic switches only after the health check passes. Features: the "Blue-green deploys" sentence |
| `services` | `(shell)/services` | three services: web and api Running (api's deploy #7 Running), worker Unknown | desktop | Features | Features: "Every service shows its true state, including unknown" |
| `service-detail` | `(shell)/services/[project]/[name]/(service)` | live deploy and history, with a rolled-back deploy | desktop | Features | Features: "Deploy history with one-click rollback" |
| `rollback-dialog` | same route, with the existing `ConfirmDialog` open | dialog with the confirm button "Roll back to #5" | desktop | Features | Features: "Rollback asks for confirmation and names the target deploy" |
| `new-service` | `(shell)/services/new` | form filled with a demo image | desktop | Features | Features: "Deploy from a container image" |
| `phone-deploy` | the deploy route | same as `deploy-live` | phone 390×844 | Home "Usable" card, Features | Home: the "Usable" card text ("works on a phone, at 200% zoom…") |

Reviewer checklist item: every figure has the sentence in this column on the same page, and no claim is carried by the image alone.

**Never captured:** `(auth)/setup` (setup token, TOTP secret and QR, recovery codes), `(shell)/settings/security` (API tokens are shown once, TOTP), `(auth)/login/2fa`, and any dialog that shows a token, a secret or recovery codes. That gives 6 views × 2 themes × 2 densities = **24 files**.

### Pipeline
- **The capture spec:** `web/e2e/screens.capture.ts`, run only through its own config, `web/playwright.screens.config.ts`. The main `playwright.config.ts` ignores it in every set, including `E2E_SET` unset/`all`, so `npm run e2e` never runs it. Only the six route ids in an allowlist constant at the top of the spec may be captured. It reuses the existing harness:
  - `server.ts` and `global-setup.ts`: the real binary with `-tags spa`, a temp data directory, signed in;
  - `seed.ts` rows written through `node:sqlite` (`seedService`, `seedHistory`, `seedThreeServices`, `stageRows`, `seedDeployLog`);
  - the API mocks (`mockServiceDetail`, `mockDeployGet` with `deployGetFixture`, `mockAction`) for states that would otherwise need containers.
  - **No Docker and no local registry are needed.** The "running" and "deploying" states come from typed mocks, so the spec runs wherever the UI e2e set runs.
- **Making captures deterministic:**
  - a fixed clock (`page.clock`) and fixed seeded `createdAt` values;
  - `animations: 'disabled'`, `caret: 'hide'`, and `reducedMotion: 'reduce'`;
  - Chromium only;
  - desktop: a viewport of about 1024 px wide at `deviceScaleFactor: 2`, clipped to the main content (about 800 CSS px), so text is shown near 1:1 and stays legible;
  - phone: 390×844 at `deviceScaleFactor: 3`;
  - `colorScheme` set to `dark` and `light` in turn;
  - **clipping is required.** Each capture is clipped to the main content, or to the dialog with its page behind it. The shell's status footer (which shows the capture server's real RAM, CPU and version) stays **outside** the clip. No browser chrome or URL bar appears.
- **Encoding: no new dependency.** The spec loads each PNG into a blank page and draws it on a `<canvas>` at the target widths. `canvas.toBlob('image/webp', q)` exports it, using the libwebp encoder inside Chromium, which is already in use. The starting quality is 0.8, tuned in step 3b to meet the per-file ceilings.
  - Re-encoding through a canvas also drops all metadata.
  - `sharp` stays unused. It is installed in `site/` only, it is not in `web/`, and with `--ignore-scripts` it is not a dependency we want to activate.
  - Fallback, only if canvas output turns out non-deterministic or too large: the runner's apt `webp` package (`cwebp`, a system tool, not an npm dependency). That needs footprint sign-off.
  - Format: WebP only, with no PNG fallback, because every supported browser decodes WebP.
- **Sizes:**
  - desktop display width at most 800 CSS px: files at **800 w (1x) and 1600 w (2x)**;
  - phone display width 300 CSS px: files at **300 w and 600 w**.
- **Output: committed** to `site/public/screens/` as `<id>-<theme>-<width>.webp`, plus `manifest.json`. They go in `public/`, not `src/assets/`, because the site uses no `astro:assets`, so the files are served as they are.
- **The manifest** has a strict schema, and gate 10 fails on unknown keys.
  - Top level:
    - `inputs_hash` (40 hex);
    - `captured_at` (RFC 3339);
    - `run_id` (digits);
    - `runner_image` and `chromium`, each matching `^[A-Za-z0-9._ -]{1,64}$`;
    - `growth`: a list of `{captured_at, bytes_added}` entries, one per regeneration.
  - Each entry:
    - `id`, matching `^[a-z0-9-]+$`;
    - `route` (no `..`, and it must be in the allowlist);
    - `viewport`, one of `desktop` or `phone`;
    - `theme`, one of `dark` or `light`;
    - `files`: names matching `^<id>-(dark|light)-\d+\.webp$`, with `width`/`height`/`bytes`.
  - There is no commit field.
  - The `growth` entries are protected by gate 10's strict schema and by CODEOWNERS on `/site/public/screens/`. Any change to them needs the code owner's review. The `main` slow path also recomputes them.
  - The site build reads the committed files and the manifest only. **It never builds Go or the web UI.**
- **Only the CI artifact may be committed.** Local captures differ in fonts and rendering (for example on macOS). `make screens` is for previewing only.
  - The rule is in CONTRIBUTING.
  - The slow-path byte comparison (below) shows any locally made file as "differs".
- **Make target:** `make screens`. It builds the web UI and the binary, then runs the screens config into a scratch folder, not into `site/public/screens/`.
- **Freshness: the `screens` job in `ci.yml`.**
  - **The hash.** `inputs_hash` is the git tree hash of these inputs (decision per input, review fix):

    | Input | In the hash? | Why |
    |---|---|---|
    | `web/src/**` | yes | the UI itself |
    | `web/e2e/screens.capture.ts`, `seed.ts`, `server.ts`, `global-setup.ts` | yes | they make the demo state and the session |
    | `web/e2e/fixtures.ts` | only if the capture imports it | the hash covers what the capture imports, listed in one constant |
    | `web/playwright.screens.config.ts` | yes | viewports and options. `playwright.config.ts` is **not** an input, because the capture has its own config |
    | `web/package-lock.json` | yes | Svelte, Vite and Playwright/Chromium versions change the rendering. **Dependabot `web` PRs will therefore flag `screens`.** This is accepted: the refresh procedure below adds the artifact commit to the Dependabot PR |
    | `web/vite.config.ts` | yes | build output |
    | `web/svelte.config.js`, `web/static/` | yes if present (neither exists today) | build output |
    | `docs/api/openapi.json` | yes | API shapes, as a proxy for the Go API |
    | Go code behind the seeded views | **no** | too broad. A behaviour change that keeps the schema is caught by the slow-path byte comparison on `main` (below) |

  - **When the job runs.** On every `ci.yml` run, as a first step that takes seconds. A pathspec diff is not used, so site-only refresh PRs are checked too.
  - **The job is split** so the fast path never waits on the `web` job:
    - **`screens-hash`** has no `needs`. It computes the hash and compares it with the manifest. Its output is `stale` or `fresh`, plus `verify` (below).
    - **`screens-capture`** has `needs: [screens-hash, web]` and runs only when `stale` or `verify` is true. Only this job downloads `web-build`.
  - **Fast path.** If the hash matches the manifest and `verify` is false, `screens-hash` passes and `screens-capture` is skipped.
  - **Slow path.** Two cases trigger it:
    - the hash differs; or
    - `verify`: a push to `main` where the `changes` job reports bench-relevant files, or where `site/public/screens/` or `docs/api/openapi.json` changed.

    The nightly `ci.yml` schedule also runs it as a backstop, so a Go-only change that alters a view is caught within a day. Step 3b records the real slow-path time and the number of `main` pushes per week. The job:
    1. downloads the same-run `web-build` artifact;
    2. builds the binary like `e2e-ui` does;
    3. runs the capture;
    4. **compares the new bytes with the committed files.**

    Then:
    - **identical files** are left out of the result;
    - **changed files and the new manifest** go into the `site-screens` artifact. The manifest's `growth` entry gets the `bytes_added` the job **computes itself** from the changed files. On `main`, the job also recomputes the committed manifest's last `growth` entry and reports a mismatch, so it never trusts the manifest's number;
    - the job **reports** "screens are stale: run the refresh procedure";
    - on a push to `main` where the hash matches but the bytes differ, it reports "screens differ with an unchanged hash: an input is missing from the hash, or rendering is not deterministic". During the warning week this is a warning. **After the warning week it fails the job.**
    - Same bytes for unchanged inputs holds only on the same runner image and Chromium version. Both are recorded in the manifest, and a change in either is reported as the cause.
  - **Growth check.** The job fails when one regeneration's `bytes_added` exceeds 2 MB, or when the sum of `growth` over the last 365 days exceeds 50 MB. In that case the maintainer switches the policy to "regenerate at milestone close".
    - The 2 MB cap cannot trigger in practice: 24 files at their caps come to 1.87 MB. **The effective limit is 50 MB a year, about 27 full regenerations.**
    - The expected rate counts UI PRs **and Dependabot `web` refreshes**, since a lockfile change usually changes Chromium and re-renders every file. Step 3b estimates the yearly figure from the Dependabot cadence and the UI PR rate. This replaces the 3-month manual review. Because `site.yml` and `changes` use `fetch-depth: 0`, history growth also costs checkout time; step 3b records the checkout time.
  - **Security of the job:**
    - `contents: read`, `persist-credentials: false`, actions pinned by SHA;
    - artifacts only from the same run, no secrets, no `pull_request_target`;
    - it never pushes commits.
  - **Warning first, then required (maintainer decision 2026-11-28).**
    - For about a week, the job runs with `continue-on-error: true` and writes the stale report to the job summary; it is not a required check.
    - Once the slow path on `main` has shown the same bytes for an unchanged hash every time that week, the maintainer makes `screens` required. If the week shows any differences, the warning period is extended by another week, and the cause is recorded in this plan (a missing input, the runner image, Chromium, or non-determinism). This repeats until a clean week.
    - Why: two UI PRs that merge close together can leave `main` stale, and a required check would then block every PR until it is fixed.
    - When the check becomes required, the plan recommends also turning on "Require branches to be up to date before merging" for `main`. Then the second UI PR must rebase and refresh before it merges.
- **Refresh procedure** (for any UI PR, Dependabot `web` PRs, and a stale `main`). It is written in `CONTRIBUTING.md` ("Refresh screenshots") and in `.claude/agents/implementer.md`, which step 3b edits.
  1. Open the failed or warning `screens` job of the PR's latest run. On a stale `main`, use the latest push run on `main`.
  2. Check that `gh --version` is **2.63.0 or later** (earlier versions are affected by CVE-2024-54132, a path traversal in `gh run download`). Then run `gh run download <run-id> -n site-screens -D site/public/screens`.
  3. Run `git status`. It must show changes **only under `site/public/screens/`**; stop and report anything else. Then commit with the message "Refresh screenshots (run <run-id>)" and push. On a stale `main`, open a PR named "Refresh screenshots" containing only that commit.
  4. The re-run of `screens` takes the fast path and passes.

  **Cost to a UI PR:** the slow path (measured in step 3b, expected 4–6 min), plus the download and commit, plus one more CI run. Step 3b confirms that a cloud agent can run `gh run download`, which needs `actions: read` on its token, and can commit binary files. If it cannot, the maintainer does steps 1–3.
- **`site.yml` paths:** add `web/src/routes/**`, so that a PR that renames or removes a captured route runs gate 10 (the route file check) in that PR.
- **Order against M3b.** Step 3b should land **before** the M3b UI steps. From then on, an M3b PR that changes a captured view includes its refresh commit, and the screenshot diff is part of its review. New M3b screens are not captured until a later plan revision adds them to the allowlist. While the check is still a warning, M3b work is never blocked by it.

### Markup (the `site/src/components/Screen.astro` component)
```html
<figure class="screen">
  <div class="screen-head"><span class="badge" aria-hidden="true">Demo data</span></div>
  <picture>
    <source media="print, (prefers-color-scheme: light)" type="image/webp"
            srcset="/screens/services-light-800.webp 800w, /screens/services-light-1600.webp 1600w"
            sizes="(min-width: 60rem) 50rem, 100vw">
    <img src="/screens/services-dark-800.webp"
         srcset="/screens/services-dark-800.webp 800w, /screens/services-dark-1600.webp 1600w"
         sizes="(min-width: 60rem) 50rem, 100vw"
         width="800" height="500" alt="…" loading="lazy" decoding="async">
  </picture>
  <figcaption>The services list with three services in project demo. Captured <time datetime="2026-11-28">28 Nov 2026</time>. Demo data: the states are staged with seeded rows and mocked API responses.</figcaption>
  <p class="screen-full">
    <a class="only-dark" href="/screens/services-dark-1600.webp">Open the full-size image file<span class="vh">: services list, dark theme (WebP)</span></a>
    <a class="only-light" href="/screens/services-light-1600.webp">Open the full-size image file<span class="vh">: services list, light theme (WebP)</span></a>
  </p>
</figure>
```
- **Full-size link** (desktop figures only).
  - Its text says it opens the image file. It opens in the same tab, is at least 44 px tall, and has a unique name.
  - One link per theme is shown with CSS only (`display:none` on the other), so only one is ever in the accessibility tree.
  - `.screen-full` is hidden in print.
- **Print colours** (step 3b's site work). `.stages .dot` and `.meter .fill` get `print-color-adjust: exact`, plus a printed border, so they don't disappear when the browser drops backgrounds.
- **Print.** The `<source>` uses `media="print, (prefers-color-scheme: light)"`, so printing uses the light image.
- **Order at 320 px.** The h1 and sub line come before the hero image, both in the DOM and visually.
- **Theme.** Dark is the `<img>` default and light is the `<source>`, the same logic as the site CSS (dark default, light under `prefers-color-scheme: light`). It needs no JS.
- **Layout shift.** `width` and `height` come from the manifest. CSS uses `max-width:100%; height:auto`, so there is no layout shift. Gate 10 checks that both themes have the same dimensions.
- **Loading.** Only the hero image (R3-Q1 is yes) is eager, with `fetchpriority="high"` and no `loading`. Every other image is `loading="lazy"`.
- **CSS only, no `style=`.** The frame uses `--border` (at least 3:1, and `CanvasText` in forced colours). It has a solid `--card` background behind the caption. `prefers-contrast` cannot change the images; the text around them carries the meaning.

### Accessibility
- **Alt text** describes what the screen shows and why it matters, using the on-screen labels.
  - Example for `deploy-live`: "ServerDock's deploy page for deploy #7 of service api in project demo: Pull the image, Checks and Start the new version are done, Health check is running, and four stages are waiting."
  - `rollback-dialog` names the dialog's title and its exact target: "…confirm button Roll back to #5".
  - It never says "screenshot" or "image of".
  - The alt text and captions live in `site/src/data/screens.json`, keyed by id, and the accessibility reviewer edits them there.
- **Gate 10 fails** when alt text:
  - is empty, only whitespace, "…" or a file name;
  - matches `/\b(screenshot|image of|picture of)\b/i`;
  - is over 250 characters;
  - is the same as another alt text on the page;
  - is the same as its figcaption.

  It also fails when a caption does not end with the exact "Demo data: …" sentence.
- **Axe cannot judge alt quality.** The manual pass (VoiceOver and NVDA) is the gate for that.
- **Never the only carrier of information.** Every claim the image supports (stages, rollback, phone use) is also stated in the page text. The image adds evidence; it carries no claim alone. There are no text-in-image claims that are not also in HTML text.
- **Captions.** Captions use `--text` or `--muted` on a solid surface, which the contrast unit test already covers. The caption is the `<figcaption>`; it does not repeat the alt text.
- **Forced colours, zoom and print.** Images stay as they are in forced colours, while the frame and badge get real borders. At 320 px and 400% zoom, images scale to the column width with no horizontal scroll. In print, images print at their column width.
- **Tests.**
  - Axe on Home and Features in every project.
  - The existing heading-order, focus, 44 px and no-other-host checks.
  - Step 3b adds these rows to `docs/accessibility/site-launch-checklist.md`:
    - alt text read with VoiceOver and NVDA;
    - images switching with the OS theme;
    - a forced-colours screenshot of a figure;
    - Home at 400% zoom;
    - print preview of Features.

### Security and privacy
- **Demo data only:**
  - project `demo`; services `web`, `api` and `worker`;
  - images `registry.example.test/demo/<name>:<semver>`;
  - hostnames under `example.test`;
  - the admin user `admin`, which is the username the harness creates (`server.ts`);
  - any IP shown taken from RFC 5737 ranges (192.0.2.0/24);
  - image digests and SHAs taken from a fixed list of demo values in the spec;
  - no real tokens, emails or hosts.
- **Leak check before each capture** (the capture fails on any hit). It scans the clip region's `innerText` plus the value and placeholder of every form control on the page.
  - **Layer 1, exact matches against runtime values:**
    - the setup token, TOTP secret and each recovery code (from `server.ts`'s `Admin`);
    - `PASSWORD`;
    - the session cookie value and the CSRF token;
    - the temp data directory path;
    - `os.hostname()` and `os.userInfo().username`;
    - every non-loopback address from `os.networkInterfaces()`.
  - **Layer 2, patterns:**
    - the API token prefix;
    - TOTP, QR or recovery-code elements;
    - `127.0.0.1` and `localhost`;
    - a hostname not under `example.test`;
    - an email address;
    - any string of 32+ characters that looks like a secret and is **not** one of the allowlisted demo digests.
  - **Route check:** the route must be one of the six allowlisted ids.
- **Review of committed images.** GitHub shows image diffs in PRs, so the reviewer looks at every changed screenshot.
- **CSP.** `img-src 'self'` already covers `/screens/`. No CSP change and no third-party request.
- **The `screens` CI job.** No secrets, `contents: read`, `persist-credentials: false`, actions pinned by SHA, artifacts only from the same run, no `pull_request_target`, and the same temp-directory test server as `e2e-ui`.
- **CODEOWNERS** adds `/web/e2e/screens.capture.ts`, `/site/public/screens/` and `/site/src/data/screens.json`.

### Checks (gate 10 in `gates.mjs`, `node:` built-ins only)
- **Manifest.** It passes the strict schema above. Every route is in the **code-owned allowlist of six route ids in `gates.mjs`**, and the gate fails on any route under `(auth)/` or containing `settings/`.
- **Files.** Every file under `site/public/screens/` except `manifest.json` is listed in the manifest, and every manifest file exists.
- **WebP structure.** Each file starts with the `RIFF`/`WEBP` magic and contains only `VP8 `, `VP8L`, `VP8X` and `ALPH` chunks. `EXIF`, `XMP ` and `ICCP` fail the gate.
- **Route files.** The route file exists for each entry.
- **Themes.** Both themes have the same `width`/`height`.
- **Image attributes.** Every `<img>` has `width`, `height`, `alt` and `decoding="async"`.
- **Text rules.** The alt and caption rules above.
- **Ids.** `screens.json` and `manifest.json` have the same ids.
- **Gate 11 (`page-weight.mjs`):** see section 4.
- **Unit tests:** a failing fixture for each check, including a disallowed route, an unknown manifest key, a stray file, a WebP with an EXIF chunk, a duplicate alt text, and alt text equal to its caption.

### Step 3b (new, one PR)
1. **Capture:** `web/e2e/screens.capture.ts` and `web/playwright.screens.config.ts`. This covers the route allowlist, the typed fixtures, `tsconfig.e2e.json` with the `tsc --noEmit` step in the `web` job, the canvas WebP encoder, and the two-layer leak check. The main config must ignore the spec in every set.
2. **`make screens`** (preview only).
3. **The `screens` job in `ci.yml`:** fast path, slow path with byte comparison, growth check, starting as a warning with `continue-on-error`. Also its comment, and `web/src/routes/**` added to `site.yml` paths.
4. **The first committed set** in `site/public/screens/` with `manifest.json`, **taken from the CI artifact**.
5. **Site side:** `site/src/data/screens.json` (alt text and captions), the `Screen` component (badge, full-size links, print source), gates 10–11 with fixtures, and the styleguide entry.
6. **Docs:** the refresh procedure in `CONTRIBUTING.md` and `.claude/agents/implementer.md`, the CODEOWNERS entries, and the checklist rows.
7. **Record:**
   - the real file sizes after WebP quality tuning (raise a cap with a written reason rather than make text unreadable);
   - the total;
   - the phone-hero decision and its worst case;
   - the fast-path and slow-path `screens` job times;
   - the checkout time;
   - whether a cloud agent could download the artifact and commit it.

**Tests:**
- The capture spec's own assertions, including the leak check against a page that contains a planted runtime value.
- `tsc --noEmit` on the e2e config.
- The gate unit tests.
- In CI:
  - changing a file under `web/src/` without refreshing makes `screens` report stale;
  - committing the artifact makes it pass;
  - a push to `main` with an unchanged hash gives identical bytes;
  - `E2E_SET` unset does not run the capture.
- Playwright at 320 px: only the eager image loads on the first view.
- Axe on the styleguide page with a `Screen`.
- No layout shift: every `<img>` has dimensions, checked by the gate.
- Manual: both themes switch with the OS setting, and alt text is read correctly.

**Reviews:**
- accessibility (**required**): alt text, captions, figure.
- footprint (**required sign-off**): budgets, encoder, repo growth.
- security: demo data, excluded routes, the CI job.
- reviewer: honesty, meaning only built screens and typed mocks.

### Maintainer questions (Revision 3)
**Maintainer answers (2026-11-28):**
- **R3-Q1:** yes. The hero shows the real `deploy-live` screenshot.
- **R3-Q2:** strict. A PR whose screenshot inputs changed must commit refreshed screenshots.
- **R3-Q3, replaced by a later decision the same day:** `screens` **starts as a warning** (not required) for about a week. Once the hash and bytes prove stable, it becomes required. A documented "refresh screenshots" PR procedure fixes `main` if it ever goes stale. Reason: two UI PRs merging close together can leave `main` stale, and a required check would then block every PR.

- **R3-Q1. Replace the HTML deploy card in the hero with the real `deploy-live` screenshot?** *Recommendation: yes.* "No HTML replica" suggests it, and the real screen is stronger evidence. The 54 MB meter stays, because it shows site data and is not a copy of the UI. The deploy-stages component from step 2 is reused for the "Built with AI, led by a human" pipeline list.
- **R3-Q2. How strict is freshness?** *Recommendation: fail on every PR whose inputs changed* (true "never out of date"), with the measured repo growth reviewed after 3 months. The alternative is regenerating at milestone close and showing the capture date, which means less repo growth but screenshots that may lag the UI by one milestone.
- **R3-Q3. Make `screens` a required check?** *Recommendation: yes.* It runs on every `ci.yml` run and takes seconds when the screenshots are fresh, so it never blocks as a skipped path-filtered check would. *(Replaced: it starts as a warning; see the maintainer answers above.)*

### Revision 3, review fixes

All four reviewers returned REVISE on Revision 3. Each fix is made in the Revision 3 text above or in section 4.

**Reviewer**
1. **Typed mocks.** Fixtures use `satisfies` against `api-types.ts`, and `tsconfig.e2e.json` with `tsc --noEmit` runs in the `web` job. A local Node shim is preferred over adding `@types/node`.
2. **Stage labels.** The real `STAGE_LABELS` text is used in the views table and the alt examples. Alt text must use on-screen labels. The Home stage list is taken from the code, not typed by hand.
3. **Commit.** **Dropped** from captions and the manifest. The caption shows the capture date; the manifest has `inputs_hash` and `run_id`.
4. **Stale `main`.** The check starts as a warning, then becomes required. There is a refresh procedure and a "Refresh screenshots" PR for `main`, and the plan recommends "require branches up to date" once the check is required.
5. **Freshness inputs.** There is a decision table for each input. The capture has its own Playwright config, so `playwright.config.ts` is not an input. Dependabot `web` PRs will flag `screens`, which is accepted with the refresh procedure. Go code is not hashed but is caught by the byte comparison on `main`. The per-PR cost is stated. The procedure goes into CONTRIBUTING and the implementer agent file. A cloud agent's ability to download and commit is confirmed in step 3b. `E2E_SET` unset or `all` never runs the capture.
6. **Order.** Step 3b goes before the M3b UI steps.
- **NITs:** `web/src/routes/**` is added to the `site.yml` paths. Only the CI artifact may be committed. "Same bytes" is limited to the same runner image and Chromium version, and both are recorded.

**Security**
1. **Leak check.** Two layers: exact runtime values (setup token, TOTP secret, recovery codes, `PASSWORD`, session cookie, CSRF token, data directory, hostname, username, non-loopback addresses) and patterns. It scans the clip's `innerText` plus form values and placeholders. Clipping is required, and the status footer is kept outside the clip.
2. **Allowlist.** The capture spec has a route allowlist, and gate 10 has a code-owned one that rejects `(auth)/` and `settings/`. The manifest schema is strict and fails on unknown keys.
3. **Files.** Gate 10 checks the WebP magic and allowed chunks (rejecting EXIF, XMP and ICCP) and fails on any file not in the manifest.
- **NITs:**
  - the admin is `admin`;
  - exact demo digests are allowlisted;
  - the job settings are hardened;
  - CODEOWNERS entries are added;
  - the self-reported hash is verified by the byte comparison on `main`;
  - only the CI artifact may be committed.

**Accessibility**
- **R1.** A "Page text that carries the claim" column and a reviewer checklist item. The hero gets a visible stage list and a sentence.
- **R2.** Gate 10 alt checks: unique per page, not equal to the caption, not empty, "…" or a file name. The caption has one gated final sentence. The rollback alt names the title and target.
- **R3.** The badge sits in the frame header outside the crop, on a solid background with a border and at least 4.5:1 contrast, and is `aria-hidden`. The caption says the states are staged with seeded rows and mocked responses.
- **NITs:**
  - full-size links: one per theme, CSS-only, at least 44 px, unique names, same tab;
  - desktop capture at about 1024 px clipped to about 800 px;
  - h1 and sub line before the hero at 320 px;
  - a print source;
  - forced-colours frame and badge;
  - `prefers-contrast` noted;
  - checklist rows added;
  - the manual pass is the gate for alt quality.

**Footprint**
1. **Gate 11** is specified: the worst case is the heavier theme's 2x file per `<picture>`, lazy images are left out of the first view, a second eager image fails, per-file and total caps apply, there are failing fixtures, and images count in raw bytes.
2. **Home** images are at most 190 KB with at most 5 first-view requests. Features follows the single-eager rule (one eager image, 120 KB or less). Step 3b makes the phone-hero decision (art direction) and records its worst case.
3. **Growth.** Bytes are compared, and identical files are not committed. The manifest `growth` list is checked by CI (2 MB per regeneration, 50 MB per 365 days). The `fetch-depth: 0` checkout cost is recorded.
- **NITs:** slow-path and checkout times are recorded; a Playwright check at 320 px; WebP quality is tuned, and a cap is raised with a written reason rather than making text unreadable.

**Where I differ, for the reviewers to decide**
- **Slow path on every push to `main`.** This costs one capture run (expected 4–6 min) per `main` push. It is the only way to verify the self-reported hash (security NIT) and to catch Go-side rendering changes (reviewer 5). I kept it. If footprint objects, the alternative is a weekly scheduled run, which already exists as the nightly `ci.yml` schedule. *(Resolved at approval: the slow path runs only on bench-relevant, screenshot or OpenAPI pushes to `main`, plus nightly.)*
- **Go code is not hashed.** Hashing Go packages would make most backend PRs flag `screens`. Catching this through the byte comparison on `main` instead means `main` can briefly go stale after a Go-only change that alters a view. The warning report and the refresh procedure cover that case.

### Revision 3, approval NITs (folded in 2026-11-28)

All four reviewers approved Revision 3 (`94a0493`). These NITs from their approvals are now in the text:

**Footprint**
- `timeout-minutes: 10`.
- One eager image per page on Home and Features.
- 50 MB a year (about 27 regenerations) is the effective growth limit, because the 2 MB cap cannot trigger at 1.87 MB.
- The first view is about 125 KB as measured, not 200 KB.
- The growth estimate includes Dependabot `web` refreshes.
- A warning week with differences extends the warning period, and the cause is recorded.
- The `main` slow path runs only on bench-relevant, `site/public/screens/` or `openapi.json` pushes, with the nightly run as a backstop. Step 3b records the real slow-path time and the number of `main` pushes per week.

**Security**
- The refresh procedure requires `gh` 2.63.0 or later (CVE-2024-54132), and a `git status` check that changes are only under `site/public/screens/`.
- `runner_image` and `chromium` must match `^[A-Za-z0-9._ -]{1,64}$`; `viewport` and `theme` are enums.
- The `main` slow path recomputes `bytes_added` instead of trusting the manifest.

**Reviewer**
- After the warning week, a hash/byte mismatch on a `main` push fails the job.
- The job is split into `screens-hash` (no `needs`) and `screens-capture` (needs `web`, runs only on the slow path), so the fast path never waits on the `web` job.
- Gate 10's strict schema and CODEOWNERS protect the `growth` entries.

**Accessibility**
- `print-color-adjust: exact` and a printed border on `.stages .dot` and `.meter .fill` (step 3b).
- `.screen-full` is hidden in print.
- The full-size link says it opens the image file.
- The Home stage list comes from `site/src/data/stages.json`, gated against `STAGE_LABELS` in `web/src/lib/services.ts`, which the gate reads as text.

## Step 6 inventory and maintainer decisions (2026-11-28)

- **Inventory (read-only, via the Cloudflare API).** The `oday-bakkour.com` zone is in the account that also serves other live Pages sites (two marketing sites and a set of admin redirects; all Git-connected or Direct Upload, none with storage bindings). `serverdock.oday-bakkour.com` has no DNS record yet. Zone settings: Bot Fight Mode off, JavaScript detections on, Rocket Loader off, Email Obfuscation on.
- **Account (Q3): the maintainer chose the same account as the zone**, knowing that a Pages:Edit token can deploy to and change those other Pages projects. Recorded as an accepted risk. The required controls from section 5 all apply: the deploy job as specified (isolated wrangler lockfile, step-scoped token, `permissions: {}`), a 90-day token expiry, and the `production` environment limited to `main` with no tag rules. The `main` ruleset was checked at step 6, but it is not a control today (see below). **Decision: no required reviewer (maintainer, 2026-11-29).** The environment has `can_admins_bypass: true`. The `main` ruleset and CODEOWNERS are not controls today (see "Step 6 review fixes").
- **JavaScript detections (Q5): the maintainer chose to leave it on** for the zone. Its injected script is blocked by the site's CSP; the launch check records the resulting console message as a known, harmless exception rather than failing. Email Obfuscation is turned off for the ServerDock hostname only by the Configuration Rule.
- **Token handling.** The maintainer creates the API token and stores it as the GitHub secret by hand; the assistant creates the Pages project, the custom domain, DNS and the Configuration Rule through the API, and writes the deploy job.

## Step 3b record (implementer, 2026-11-28)

AI-written; the maintainer has not confirmed it. The first numbers below were measured by the CI run that made the first artifact (runner `ubuntu26-20261122.9.1`, Chrome for Testing 159.0.8154.6).

- **Sizes (CI-measured), quality 0.8 for every file:**
  - 24 files, 1,193,278 bytes in total (budget 2 MB).
  - Largest 1600 w file: 96,076 bytes (`rollback-dialog` light, cap 120 KB). Largest 800 w: 43,270 (cap 50 KB). Largest 600 w: 32,802 (cap 60 KB). Largest 300 w: 12,694 (cap 25 KB).
  - The hero (`deploy-live` 1600 w): 86,140 bytes dark, 89,682 light.
  - Home worst case 122,484 bytes against 190 KB. Features worst case 430,386 against 700 KB.
  - No cap was raised, so no text was made less readable to fit.
- **Job times:** `screens-capture` 58 s (Chromium install 13 s, capture 12 s), `screens-hash` 9 s. The `main` slow-path count per week and the checkout time with `fetch-depth: 0` are not measured yet.
- **Phone hero:** the art-direction decision (`<source media="(max-width: 37.5rem)">`) is deferred to step 4, where Home is built. Without it the worst case on a 3x phone is the 1600 w hero, 89.7 KB, inside the 120 KB eager cap.
- **`main` trigger:** the slow path runs only on bench-relevant, `site/public/screens/` or `openapi.json` pushes, plus nightly (accepted by the reviewer and footprint).
- **Determinism:** two local runs gave byte-identical files. Same bytes on CI for an unchanged hash is not shown yet. That is the warning-week criterion: the check stays `continue-on-error` until `main` shows it for a clean week.
- **Cloud agents:** whether a cloud agent can run `gh run download` and commit the binary files is unknown. The maintainer is the fallback for the refresh procedure.
- **What the leak check found:** a real loopback address. The new-service page says "This panel was opened on 127.0.0.1" below the fold, so the check scans only what intersects the clip.
- **Other differences from the plan above:**
  - Chromium's canvas WebP carries an `ICCP` chunk, so the capture rewrites the container without ICCP, EXIF and XMP; gate 10 also reads each file's real size from its header and gate `5 screenshot files` re-checks the chunks on the deploy artifact.
  - The product shows no log while a deploy runs, and the services list has no "needs attention" state; the views table now says what ships.
  - Per-view clip heights are 820, 600, 620, 760, 560 and 560 CSS px; the service detail and phone views scroll to the Deploys and Stages headings first.
  - The `screens` job (always runs) is the one to make required, because a skipped required job counts as passing.
  - Mocked answers are type-checked, and their state, stage, status and kind values are checked at run time against lists copied from `internal/deploy`.
- **First committed set (2026-11-28):** downloaded from run 46166411187 (head `7601e08`) with the refresh procedure (gh 2.104.0; `git status` showed changes only under `site/public/screens/`). 24 files, 1.2 MB. The site build passes gates 1–7, "5 screenshot files", 10 and 10b, and `screens.mjs state` reports the set fresh.
- **Aggregator under `continue-on-error`:** in that run `screens-capture` concluded `failure` (stale, as expected before the first commit) and the `screens` job concluded `success`, confirming that a failed job under job-level `continue-on-error` reads as success in `needs`. This is why both jobs must drop `continue-on-error` at the flip.


## Step 3 record (implementer, 2026-11-29)

AI-written; the maintainer has not confirmed it. Measured and decided while building step 3 (docs pipeline and Roadmap), on Astro 7.4.13 and Node 24.18.

**Loader and renderer**
- **Loader: Astro's built-in `glob()`** with `base: '..'` and the allowlist as `pattern` (`site/src/content.config.ts`). The out-of-root base is accepted. `astro build` needs no setting. `astro dev` served `/docs/*/` and `/roadmap/` without `vite.server.fs.allow`, because the content layer reads the files with Node, not through Vite. The ~30-line `node:fs` fallback loader was not needed and not written. Entry ids keep the repo path (`docs/vision`, `SECURITY`) through `generateId`.
- **Astro 7 renders Markdown with Sätteri, not remark/rehype.** So `rewrite-links.mjs` is a Sätteri mdast plugin (`link`, `image`, `definition` visitors, with `position` for the line number), not a remark plugin. Plugins reach the pipeline through a tiny inline integration in `astro.config.mjs` that adds them to `config.markdown.processor.options` (a hook the pipeline's own source comment names for integrations; it is not in Astro's public docs, so a later Astro major may need this touched). **No dependency was added**: `@astrojs/markdown-remark` (for `unified()`) and a direct import of `@astrojs/markdown-satteri` would both have been new `package.json` entries. `package.json` and the lockfile are unchanged apart from the `test` script (below).
- **Prism**: `markdown.syntaxHighlight: 'prism'` in `astro.config.mjs` (class-based, no inline styles; `@astrojs/prism` is already inside Astro). Smart punctuation is turned off, so doc text is exactly as written and heading ids match GitHub.
- **Heading ids** come from Astro's `github-slugger` and are checked against a second GitHub-slug implementation in `test/docs-build.test.mjs`: all 115 headings of the 20 published files, and every `#anchor` written in a published doc, resolve.
- **Title and description**: `docTitle` (first `# ` heading outside code fences) and `docDescription` (first paragraph after the title, flattened, cut to 160 characters at a word boundary with "…"), in `src/lib/docs.mjs`. Several docs start with a status line ("Draft 1, 2026-11-20. AI-written; not yet confirmed by the maintainer."), so that is their meta description. It is honest, and the plan asked for the first paragraph.
- **Last changed** comes from `git log -1 --format=%cs -- <path>` (date only). A shallow clone gives every file the same wrong date, so `lastChanged` returns null there (checked with `git rev-parse --is-shallow-repository`) and the page shows no date. `site.yml` already has `fetch-depth: 0` in the build job (step 1); nothing to change. The Docker and deploy paths do not build the site.

**Rewrite rules (all six)**: `realpath` on both the repo root and the target; a path outside the repo (lexically, or through a symlink) fails; a missing target fails with `file:line`; an unpublished file goes to `blob/main/`, a folder to `tree/main/`, with a visually hidden " (on GitHub)"; an image under `docs/` is served at `/docs-assets/<path under docs/>` with `width`, `height`, `loading="lazy"` and `decoding="async"` (gate 10 requires the last); an absolute URL is left alone. Stricter than the plan, deliberately: a leading-`/` path, a remote image (the CSP allows `img-src 'self'`) and a reference-style `[x]: url` definition fail the build. Images are copied by a static endpoint (`src/pages/docs-assets/[...path].ts`) that reads the list from the rendered docs and re-checks `realpath` inside `docs/`, so the cached content store cannot hide an asset.

**Pages**: `/docs/` (index with the groups from section 3.2), `/docs/<slug>/` (18 pages: 6 docs and 12 ADRs), `/security/` and `/contributing/` (root files, with a link to the threat model and `security.txt`), `/roadmap/` (status block with `#status`, then the whole `docs/roadmap.md`). The doc's own `# ` heading is the page's single h1; then "Source", "Last changed", "Edit <title> on GitHub" and "On this page" (h2 and h3). The sidebar comes before `main`. Sidebar labels differ from the main nav's ("Feature list", "Roadmap (full text)") so one link name never has two destinations.

**Roadmap honesty**
- `status.json` holds the order M1, M2, M3a (done), then M3b, M4a, M7a (the early usable version), M7b, M5, M6, M4b, M8, M9. A unit test compares it with the "Milestone order" sentence of `docs/roadmap.md`, requires `roadmap.md` to say "built in Mx" for every done milestone and for none of the next ones, and checks "Install script: not yet". As-of date 2026-11-29.
- `docs/roadmap.md` is published twice, at `/roadmap/` and `/docs/roadmap/` (the allowlist and gate 6 require the second). Both are self-canonical; the duplicate is a known cost.
- **The chart is stale, and the page says so.** `docs/diagrams/roadmap-phases.svg` was drawn on 2026-11-20 and still shows Phase 0 "IN PROGRESS". The figure's caption states the drawing date and that the checklists below it are the current record (the date is read from the SVG). The chart is not edited here: it was generated by `make_roadmap.py`, and redrawing it was the maintainer's call. (Retired in leftovers-1: the chart was redrawn by hand as a plain SVG, and the generator and the `.excalidraw` file were deleted.) The figure has a proper alt text, a link to the image file and a "Chart as text" list that links to the phase headings.

**Other rendering choices not named in the plan**
- Task-list checkboxes (`- [x]`) become a hidden word ("Done: " / "Not done yet: ") plus a drawn mark (`aria-hidden`, CSS only, `print-color-adjust: exact`, system colours in forced colours). A disabled `<input>` without a label is an axe error, and the roadmap is mostly task lists.
- Each table gets a visually hidden `<caption>` ("Table 3, under \"Attackers\"") because Markdown tables have none; the region is `aria-labelledby` that caption. `<pre>` gets `tabindex="0"` (axe `scrollable-region-focusable`). The "Scroll sideways" cue and `tabindex` are added to the rendered HTML (`addScrollCue`, `focusablePre`), because a Sätteri plugin cannot both wrap a node and insert a sibling, and the highlighter replaces `<pre>` after the plugins run.
- Prism's mermaid grammar emits `inter-arrow-label`; it now shares the `--prism-string` colour. The contrast test already covered every `--prism-*` token in both themes; a new test checks that every token class in the built docs has a rule.

**Gates and tests**
- **Gate 6 now reads the real allowlist.** `gates.mjs` expands `src/docs.config.ts` itself (a second, independent implementation; the file is plain data and Node 24 loads it directly). It fails on a pattern that matches nothing, a `*` in a directory, a file with no route, a surprise route under `dist/docs`, and a missing `/security/` or `/contributing/`. The old "fails closed while `docs.config.ts` exists" stub is gone. `--dist-only` (the deploy job's run, gates 1 to 5) is unchanged and never reads the allowlist; `gates.mjs` still imports only `node:` built-ins statically.
- `npm test`: **132 tests**, all passing (about 6.6 s locally). New files: `rewrite-links.test.mjs` (16: each rule, an anchor, a symlink inside and one that escapes, a missing file, a path outside, images), `docs.test.mjs` (17: title and description, expansion, the two expansions agreeing, `lastChanged`, `status.json` against `roadmap.md`) and `docs-build.test.mjs` (12: builds the real site and checks routes = allowlist, GitHub anchors, rendering rules, links, Prism, budgets). `npm test` now runs with `--test-concurrency=1`, because three test files run `astro build` and parallel builds raced on Astro's content cache.
- `npm run e2e`: **2650 passed, 705 skipped by design, 0 failed**, 11 projects including WebKit, run locally on macOS (Apple silicon). axe runs on every sitemap page (plus `/docs/roadmap/`, which is canonical to `/roadmap/` and so not in the sitemap). This count is from before the matrix reduction in "Step 3 review fixes"; after it the generated doc pages run in a 5-project subset (desktop, phone-320, zoom-400, dark, light, webkit), except the pages named there. `e2e/docs.spec.ts` adds table regions, focusable code, image sizes, sidebar order, the Source and Edit links, the chart and the task marks. The "same link name goes to the same place" check now covers the site's own links only: inside a rendered doc (`.doc`) the doc's prose reuses names like "security.md" for different anchors.
- Known: in `astro dev`, `/docs-assets/...` images load only with a trailing slash (an Astro dev quirk of `[...path]` endpoints under `trailingSlash: 'always'`); the build writes the files correctly.

**HTML budgets (measured, gzip -9, per page)**

| Page | HTML | Exception |
|---|---|---|
| `/docs/security/` | 58,231 B (180,763 raw; 58.3 KB) | **none**: about 1.7 KB of headroom under the 60,000 B default (see "Step 3 review fixes") |
| `/docs/architecture/` | 19,057 B | no |
| `/roadmap/` | 8,824 B | no |
| `/docs/roadmap/` | 8,527 B | no |
| every other doc page | at most 23.1 KB total page weight (`/docs/architecture/`) | no |

`dist`: 59 files, 1961 KB raw (ceiling 5 MB and 500 files). One CSS file, 3.9 KB gzip (ceiling 15 KB).

**Edits to real docs (minimal, meaning kept)**
1. `CONTRIBUTING.md`, first line: "ServerDock is in **Phase 0 (foundations)**: there is no code yet, only the plan." became "ServerDock is **pre-release, in Phase 1**: deploying from an image is built and tested, and there is no install script yet." The old sentence was false and would now be public.
2. `SECURITY.md`, "Supported versions": "ServerDock is in the planning stage and has no releases yet." became "ServerDock is pre-release (Phase 1) and has no releases yet."

No doc had a broken link, a `style=` or a script, so nothing else needed changing. The link rewriter found no missing target in the 20 published files.

**Deviations and open points**
- Sätteri plugins through an integration, not a "remark plugin" (above). No dependency added.
- The stale phase chart (above) is for the maintainer.
- Not done: no `CODEOWNERS` entry for `src/lib/rewrite-links.mjs` (the plan names only `docs.config.ts`); suggested, since it holds the outside-the-repo check. `package.json` (code-owned) changed by one script flag.
- **CI time:** the first CI run of this PR (46194274456) was cancelled at the 10-minute timeout, so the estimate below that said the ceiling was at risk was right. See "Step 3 review fixes" for the fix and the measured time.

### Step 3 review fixes (implementer, 2026-11-29)

**Security**
- **Symlinks are refused by design.** A listed doc, or a folder on its path, that is a symlink fails the build. `expandPatterns` (build, at config load) and the independent gate 6 expander both use `lstat` on the file and every folder above it and require a regular file; `load()` also checks `realpath` equals the expected path under the real repo root. Tests, each against both expanders: a doc that is a symlink to a file outside the repo, one to an in-repo file that is not allowlisted, a symlinked `docs/decisions`, a symlink matched by `docs/decisions/*.md`, a symlinked root file. `docs.config.ts` says so in a comment. The `load()` check has no unit test of its own (it needs `astro:content`); it is a third layer behind the two tested ones.
- Rule 6 allows only `http`, `https` and `mailto`; any other scheme and protocol-relative `//` fail with file:line.
- `/docs-assets/` endpoint: requires `isFile()` and lower-cases the extension. Deviation: the image list is still read from rendered HTML, now only from `<img src>` and `<a href>` attributes, so prose that mentions the path no longer matters. A Set filled by the rewriter would not work: the rewriter runs in the Astro config's module and the endpoint in a separate bundle, and a cached render skips the rewriter.

**Reviewer**: the lower-bound assertion on the `/docs/security/` ceiling is gone (with the exception); `astro.config.mjs` imports `REPO` from `src/config.ts`; the integration throws a clear error if Astro stops exposing `markdown.processor.options`; the hard-coded done list is gone from `docs.test.mjs`; `/security/` says "The contact details are also in security.txt."; the `/roadmap/` meta description says "there is no install script yet"; `/docs/roadmap/` is canonical to `/roadmap/` (a `canonicalPath` prop in `Base.astro`) and is therefore left out of the sitemap, but still tested through `e2e/pages.ts`; CODEOWNERS covers `site/src/lib/rewrite-links.mjs` and `site/src/pages/docs-assets/[...path].ts` (so the "not done" CODEOWNERS note above no longer applies).

**Accessibility**: `.table-region caption.sr-only { padding: 0 }`; the list-style reset applies only to task lists (`.doc ul[role="list"]:has(> li > .task-mark)`, and `role="list"` is added only to lists that begin with a task item, so prose lists keep their bullets); `role="list"` on `.doc-list`, `.milestones` and task lists; links rewritten to GitHub get a visible arrow (CSS-generated, `aria-hidden`) beside the hidden " (on GitHub)", on every such link (doc links, Source, the header, the footer, the docs index, Evidence), with an e2e test that no "(on GitHub)" link lacks it; the chart caption adds "or pinch to zoom". The "same link name goes to the same place" check covers the site's own links only: inside a rendered doc (`.doc`) the doc's prose reuses names such as "security.md" for different anchors, which is the doc author's wording and passes WCAG 2.4.4 in context; the templates cannot make it unique.

**Footprint**
- The `/docs/security/` exception is removed: `budgets.json` is `{"exceptions": []}`. The page is 58,231 B gzip (58.3 KB), about 1.7 KB under the 60,000 B default. A test asserts that no exception exists and that every page passes without one. An exception is allowed only for a page over 60 KB; if the page crosses it, the gate fails and an exception needs footprint sign-off then.
- Content cache: Astro's cache is keyed by file content, not plugin code, so a changed plugin can serve stale HTML locally. `docs-build.test.mjs` clears `.astro` before it builds. CI starts clean.

**Deviation from section 7: the reduced Playwright matrix.** Section 7 says forced colours, 320 px, zoom and reduced motion always run on PRs, and its fallback was to move WebKit only. Run 46194274456 was cancelled at 10 min (3,071 of 3,355 tests done after 9m16s), so the matrix was cut instead of moving WebKit.
- **Still in all 11 projects:** every hand-written page (Home, Features, Benchmarks, `/roadmap/`, the 404 and the styleguide), `/docs/`, `/docs/security/`, `/docs/architecture/` and `/docs/decisions/0001-license/`.
- **Subset only (desktop, phone-320, zoom-400, dark, light, webkit):** every other generated doc page: the other docs, the other ADRs, `/security/`, `/contributing/` and `/docs/roadmap/`. They share one template, so forced colours, zoom, 400% and reduced-motion regressions show on the pages that run everywhere. Implemented as `runsIn` in `e2e/pages.ts` and a `test.skip` at the start of each test; workers (2), timeout and retries (none) are unchanged.
- Locally: 1,732 tests run (was 2,650), about 1.5 min (was about 2.1 min).
- **Footprint approved this, and accessibility signed off**, on the condition that `zoom-400` stays in the subset (it is: pages such as `/docs/features/`, with 14 tables, need the 400% reflow check). The narrowing, stated plainly: **for the generated doc pages in the subset-only list, forced colours, zoom-200, contrast-more and reduced motion are skipped; desktop, phone-320, zoom-400, dark, light and webkit still run.** (`phone`, the Pixel-size project, is skipped too.)
- **Measured in CI (run 46195790854, success):** the `build` job took **8 min 10 s**; the Playwright step 7 min 5 s; the system-libraries step 28 s. That is 10 s over the 8-minute target, inside run-to-run noise, so WebKit was not moved.

**Footprint's rules for steps 4 and 5**
1. The `build` job stays at **9 minutes or less**.
2. New pages use `runsIn`.
3. Extra per-page specs run on desktop and phone only.
4. If the job goes over 9 minutes, first move WebKit to push-on-`main` (where it blocks the deploy), then apply `runsIn` to layout-only tests.
5. Never raise the timeout and never add retries.

**CI after `zoom-400` was added (run 46197389694): cancelled at the 10-minute timeout.** The Playwright step had run 9 min 7 s (1,913 tests), against 7 min 5 s for 1,732 tests the run before: more than the extra tests explain, so the runner was also slower, and the 9-minute rule had no margin. Footprint's rule applied: **WebKit now runs only on pushes to `main` and manual runs, not on pull requests** (`SITE_E2E_SKIP_WEBKIT=1` in `site.yml` for `pull_request`, read by `playwright.config.ts`). On `main` the same `build` job runs WebKit, and the `deploy` job (step 6) has `needs: [build, e2e]` (the Playwright run moved to the `e2e` job in step 4), so a WebKit failure blocks the deploy as section 7 requires. This uses the plan's own fallback; it is a second step beyond the reduced matrix above. Accessibility should know that PRs no longer run WebKit.

**CI measured with WebKit off on pull requests (run 46198311739, success):** the `build` job took **8 min 14 s** (limit 9 min); the Playwright step took 7 min 15 s for 3,060 listed tests. Runner speed varies by about a minute between runs (the same 1,732 tests took 7 min 5 s; 1,913 tests took 9 min 7 s), so the margin under 9 minutes is about 45 s. The footprint reviewer should watch the next runs.

## Step 4 record (implementer, 2026-11-29)

AI-written; the maintainer has not confirmed it. Home and Features, built on Astro 7.4.13 and Node 24.18. The reviews below are still needed.

**What was built**
- **Home** (`site/src/pages/index.astro`): the hero (h1 "Anyone can build a server manager. We sweat the details.", sub line, three chips, the meter, the real `deploy-live` screenshot through `Screen`, eager); the status callout (names M7a as the early usable version and links to the Roadmap); "How a blue-green deploy runs" (the `Stages` list from `stages.json`, with the plan's caption and one sentence: traffic switches only after the health check passes); the eight "details we care about" cards, each with a unique Evidence link; "Built with AI, led by a human" (an `<ol>` pipeline, the four README bullets, links to `CLAUDE.md` and `.claude/agents/` on GitHub); "What works today (M1–M3a)", with the range computed from `status.json`; "What's next", from `status.json`; and the Build from source line for contributors.
- **Features** (`site/src/pages/features/index.astro`): "Works today (M1 to M3a)" with all six screenshots (only `new-service` is eager) and the README's other items; "Planned", grouped by phase, every item with a text tag "Planned" and no tick; a link to `/docs/features/`.
- **Meter**: `Meter.astro` computes 54/1024 = 5.3. `benchmarks.json` does not exist before step 5, so the 54 MB and 0.00% are two constants in `site/src/config.ts` (source: research 05, S2 live watcher in CI, 2026-11-28). Step 5 replaces them with `benchmarks.json`, whose source check then guards the value.
- **Honesty choices.** The deploy card is the `Stages` list (R3-Q1: the hero shows the real screenshot). Its stage labels come from `stages.json` (gate 10b), and the notes are the generic behaviour roadmap.md lists as built in M3a; no stage claims more. The Light card says the 0.7–1.2 GB figure is the conclusion of our research summary, not our measurement, and links to Benchmarks. "20 deploy stages" is from plan 0004 (the kill -9 suite); its Evidence link goes to the M3a close-out status in the threat model (superseded by "Step 4 review fixes" C: the card says "20 crash points during a deploy" and links to research 05 `#m3a-outage-while-serverdock-is-killed-and-restarted-qm3a-9`). The "Works today" items are all recorded as built in M1, M2 or M3a, but not all are a ticked bullet: stop-first, redeploy and restart, deploy logs and deploy from image are "built in M3a" inside roadmap items that stay open, and public ports, the reconciler and Delete are recorded in security.md (lines 436-438). Nothing depends on the pixel content of the screenshots; `site/public/screens/` was not touched.
- **CSS** (about 1 KB): `.hero`, `.pipeline`, `.tag` and a few list rules. The h1 was `clamp(1.25rem, 6.2vw, 2.75rem)`: at 320 px it was 20 px and fitted two lines on macOS (superseded by "Step 4 review fixes" A: the h1 is now "We sweat the details." at `clamp(1.75rem, 6vw, 2.75rem)`).
- **Phone hero decision** (open from step 3b): no art-direction `<source>`. The worst case on a 3x phone is the 1600 w hero, 89.7 KB, inside the 120 KB eager cap. Home images measure 122.5 KB worst case (budget 190 KB); 4 requests on the first view (budget 5); Features images 430.4 KB (budget 700 KB), 4 requests; Home HTML 4.6 KB gzip, CSS 4.2 KB gzip, total 9.0 KB without images.

**Tests**
- New `site/e2e/home.spec.ts`, run on desktop, phone and phone-320 only (footprint rule 3): the h1 fits two lines at 320 px and is at least 20 px; the h1 and sub line come before the hero image when stacked; the meter (aria-hidden SVG, `width="5.3"`, text "54 MB of 1 GB"); eight cards with eight unique Evidence names, and the Light card's "not our measurement"; callout text, eight stages, the stage caption, the "What works today (M1–M3a)" heading and M3b first in What's next; exactly one eager image per page; no `[style]` in the DOM and no `style=` in the built Home and Features HTML (gate 1 also fails the build on it); Features' Planned tags and six figures.
- Axe, structure, text spacing and the rest already run Home and Features in all 11 projects, through `sitePaths()`; no change.
- Local results (macOS, Apple silicon): `npm run check` 0 errors; `npm test` 141 passed (7.4 s); build, gates (all ok, including 7 links, which checks the new `/docs/security/#m3a-close-out-status` anchor) and `page-weight.mjs` pass; `npx playwright test` (all 11 projects, WebKit included) **1,936 passed, 1,529 skipped by design, 0 failed**, 1.8 min. With WebKit off (the pull request setting), 3,150 tests are listed.

**Deviation: the site Playwright run is sharded (footprint sign-off needed).** The step 3 record left a 45 s margin under the 9-minute rule, so this PR cannot add tests to the single job. `site.yml` now has two jobs:
- `build` (name unchanged): everything it ran before (audit, check, unit tests, build, gates 1–9, the `site-dist` artifact, `build:test`), minus the Playwright install and run. It uploads `dist-test` as the artifact `site-dist-test` (1 day).
- `e2e`, a matrix `shard: [1, 2]`, `needs: build`, `fail-fast: false`, `timeout-minutes: 10` each, no retries. Each shard checks out, runs `npm ci --ignore-scripts`, downloads `site-dist-test`, installs Playwright (cached) and runs `npx playwright test --shard=N/2`. Nothing is built twice; the extra cost per shard is the checkout, setup-node and `npm ci` (cached), which was not measured and is for CI to show. Sharding is Playwright's own, with no new dependency, and it is by test count, so the shards are not equal in time: locally, shard 1 took 100 s and shard 2 84 s with `CI=1` (2 workers), WebKit off.
- Results are now the job `build` plus `e2e (shard 1/2)` and `e2e (shard 2/2)`. None of them is a required check (as before, `site.yml` is not required), so no branch rule needs a change. There is no aggregate job: **step 6's `deploy` job must list `needs: [build, e2e]`** so that a failed shard, and WebKit on `main`, still block the deploy (section 7).
- Failure traces upload as `site-e2e-results-1` and `-2`. `actionlint` passes on the file. `ci.yml` is unchanged.
- The CI time of this PR is not measured here: the first run of the PR must be read for the `build` job and both shards, against the 9-minute rule.

**Footprint's rules for step 4:** per-page specs use `EXTRA` projects (desktop, phone, phone-320, the last because the 320 px check needs it); Home and Features run axe and the shared structure specs in all projects, as the plan requires; no timeout raised, no retries; WebKit stays off on pull requests; no dependency added.

**Not done or open**
- The screenshots on `main` are stale and are being refreshed by the maintainer; their alt text and captions are in `screens.json`, which this step did not change. The text around them does not describe pixels.
- The chips and the Light/Evidence links to Benchmarks point at `/benchmarks/` (a placeholder page until step 5).
- Reviews needed: accessibility (required: UI change, alt and captions in context, h1 size at 320 px), footprint (required: the sharding deviation, Home images 122.5 KB, the CI time on the first run), reviewer (honesty: every claim against roadmap.md and the Light card wording), security (not required; there is no new input path or dependency).

### Step 4 review fixes (implementer, 2026-11-29)

AI-written; the maintainer has not confirmed it. Fixes for review round 1 on PR #21.

**Blocking**
- **A. h1 size and the 2-line check.** The full h1 cannot be two lines at 320 px and also be larger than the 24 px h2: it needed about 20 px, and on Linux fonts even 20 px gave three lines (CI run 46259116739). Decision: the h1 is now **"We sweat the details."**, and "Anyone can build a server manager." is the line just before it (`.eyebrow`, a paragraph). The words and their order on the page are unchanged; this is a deviation from section 3.2, which makes the whole line the h1 (the page `<title>` and og:title are "Home · ServerDock" and the description is the product summary; only `og:image:alt` and the og.png image carry "anyone can build a server manager"). The h1 uses `clamp(1.75rem, 6vw, 2.75rem)`, so it is 28 px at 320 px, larger than the h2 (24 px) and h3 (19.2 px) at every width, and it is one or two lines with margin. New e2e test: h1 font-size > h2 > h3 on Home and Features, in desktop, phone-320 and zoom-400; the 2-line assertion is unchanged except that the h1 must be at least 24 px. Verified on Linux with the official image `mcr.microsoft.com/playwright:v1.65.1-noble` (phone-320, desktop and zoom-400, `home.spec.ts`): 19 passed, 11 skipped by design. No retries.
- **B. Public ports.** Home, Features and the README now say: "A deploy switches traffic without a proxy reload; adding or changing a port does reload it." (the README is the source of truth, so it changed in the same PR).
- **C.** The Crash-safe card's Evidence link goes to research 05 `#m3a-outage-while-serverdock-is-killed-and-restarted-qm3a-9`; the text says "20 crash points during a deploy". The card is titled "Built to recover from crashes".
- **D.** Section 6 step 6 (`deploy` conditions), section 7, the revision 1 WebKit line and the step 3 record now say `needs: [build, e2e]`, with an explicit step 6 acceptance check: a failing `e2e` shard, or a WebKit failure on `main`, stops the deploy.
- **E.** The Step 4 record's "Works today" sentence now says which items are recorded where.

**Accessibility**
- **F.** The Home stage list says "step N:" instead of "done:", and its `<figure>` is named by its caption through `aria-labelledby` (`Stages.astro` takes an optional `captionId`). The list now sits in the hero's text column, after the h1, sub line, chips and meter, and before the image when stacked (the Revision 3 rule); a test checks the order.
- **G.** The meter text is "Idle RAM: 54 MB of 1 GB". `home.spec.ts` computes the expected text and width from `config.ts`.
- **H.** No `aria-labelledby` on any Home or Features section, and the phase groups are plain `div`s. The `h2` ids stay as anchors.
- **I.** In `screens.json`, the captions of `deploy-live` and `services` are shorter ("A deploy in progress: deploy #7 of the demo service api."), so the alt text carries the stage and service states and the caption does not repeat it. The Demo data sentence is untouched.
- **J.** Evidence names: "Evidence for light footprint: benchmarks", "…deploy switching: zero-downtime recording", "…crash recovery: outage measurements", "…honest state: project rules", "…safe operations: threat model", "…keyboard and zoom support: checklist", "…simple design: architecture", "…open source: license". The test checks the pattern and that the 8 names are unique. The visible text is the name's start; external links add the hidden "(on GitHub)".
- **K.** Home says "M1 to M3a". Softened: "Built to drop no requests" (designed to; 0 failed requests and 0 proxy reloads in our tests under load; requests that outlast the drain time end when the old version stops) and "Built to recover from crashes".
- **L.** The "All features" link has `.block-link` (44 px tall).

**Nits**: M, the check stage note is "the image and settings are checked before the new version starts". N, the order test now checks the chips and the stage list against the image. O, the dropped-requests link goes to research 05 `#zero-downtime-recording-plan-0004-exit-evidence`. P, `playwright.config.ts` has `retries: 0`; unchanged.

**Local results**: `npm run check` 0 errors; `npm test` 141 passed; build, gates and `page-weight.mjs` pass (Home images 122.5 KB, 4 requests; Features 430.4 KB); full Playwright, 11 projects including WebKit: 1,939 passed, 1,537 skipped by design, 0 failed.

## Step 5 record (implementer, 2026-11-29)

AI-written; the maintainer has not confirmed it. Benchmarks, built on Astro 7.4.13 and Node 24.18. Reviews below are still needed.

**What was built**
- `site/src/data/benchmarks.json`: Table A (7 rows), Table B (4 rows), `notMeasured` (3 items). Each row has the plan's fields plus an `id`. `source_path` points into the repository; `primary_url` is only displayed.
- **Gate 12** (`gateBenchmarks` in `site/scripts/gates.mjs`, `node:` built-ins, run in the build gates when `siteDir` is known): `source_path` exists inside the repo; `match_label` and `match_value` are on one line, `match_value` on token boundaries (no digit, `.` or `,` directly before or after: `hasValue`); `source_anchor` is a heading of that file (`headingSlug` and `headingAnchors`, GitHub rules: links reduced to their text, punctuation dropped, a repeated heading gets `-1`, code fences skipped); the keys are exact, ids unique, `primary_url` https, dates `YYYY-MM-DD`.
- **Page** (`site/src/pages/benchmarks/index.astro`): Method; Table A (`#table-a`); a "Not measured yet" callout; Table B (`#table-b`). Both tables use `TableRegion` (caption, `scope`, labelled focusable region, sticky first column below 37.5rem, scroll cue). A "Not measured yet" row for each unmeasured item sits at the end of Table A so no cell is blank. Commit and date cells with no value in the source read "Not recorded in the source".
- **Home figures**: `config.ts` now derives `IDLE_RAM_MB` (54) and `IDLE_CPU` (0.00%) from the `idle-ram` and `idle-cpu` rows, through `site/src/lib/benchmarks.ts`, so gate 11 guards them. The JSON import uses `with { type: 'json' }` because Playwright loads `config.ts` as plain ESM.
- **Links**: the Light card's Evidence link goes to `/benchmarks/#table-b` (it quotes the research conclusion); the two chips (our CI numbers) go to `/benchmarks/#table-a`.
- **CSS**: `.table-region { position: relative }`. The sr-only text inside cells is absolutely placed and, without a positioned region, spilled past the page edge (the structure spec caught it at 320 px). This also applies to the docs tables, which have no such text.
- **Research 05**: the stale sentence ("They do not replace the PENDING cells above") was still there; it now reads "They are not release numbers: the release numbers are in the tables above." The one remaining PENDING (the manual VPS check) is true.

**Every number on the page, with its source** (`docs/research/05-phase0-measurements.md` is "r05", `docs/research/01-coolify-dokploy.md` is "r01"; lines as of this commit)
- Table A, idle RAM S2 live watcher **54.0 MB**: r05 l.109 (table "Footprint"), CI run 46147556661, commit `5eded76`, 2026-11-28, median of 3 (54.0, 54.8, 53.8).
- Idle CPU **0.00%**: the same r05 line, same run.
- Idle RAM S4 **46.5 MB**: r05 l.110, same run and commit, 2026-11-28.
- Binary gzip -9 amd64 **20.0 MB**: r05 "Size" table; local cloud container; date 2026-11-27 (section header); the commit is not stated for it, so the cell says "Not recorded in the source".
- SPA first-load JS **41.5 KB**: r05 "Size" table; same remarks.
- Blue-green under load **0 non-2xx, 3 of 3 runs**: r05 "Zero-downtime recording" table (l.171), commit `d5f0327`, 2026-11-27; load 5,043 to 5,184 keep-alive and 3,214 to 3,354 new-connection requests (same line).
- Restart outage **59 to 99 ms** (blue-green stages), stop-first gap stages about 2.4 s, 4 vCPUs, 3 runs: r05 l.134 and the outage section; commit `e76aa77`; the source gives no measurement date, so the cell says "Not recorded in the source".
- Table B (all dated 2026-11-20): Coolify minimum **2 CPU / 2 GB** (r01 l.11); Dokploy minimum **2 GB** (r01 l.42); Dokploy app **800 to 850 MiB, about 1 GB on a fresh install** from issue #3909 (r01 l.46); research conclusion **about 0.7 to 1.2 GB** (r01 l.66), labelled "Research conclusion, not a measurement".
- Not measured yet: a real 1 GB VPS; the arm64 build of this release; image pull buffers.

**Tests**
- `site/test/benchmarks-gate.test.mjs` (14 tests after the review fixes): a good row; a missing file, a path leaving the repo and a missing doc; the value on a different line from the label; a label not in the file; a missing anchor and the `-1` anchor of a repeated heading; `54.0` against `154.0`, `54.05` and `1,54.0`; `hasValue` boundaries; `headingSlug` and fences; bad shapes; and the real `benchmarks.json` against the real research files.
- `site/e2e/benchmarks.spec.ts` (5 tests, desktop, phone and phone-320 only): table regions, captions, scopes, native table display; all rows shown and unmeasured cells say so; Home figures match Table A and Home links to `#table-a` and `#table-b`; scroll cue, sticky first column at most 41% wide and every row label still inside the region after scrolling to the far end (phone widths); no `[style]`, unique source-link names.
- axe, structure and text-spacing specs already cover `/benchmarks/` in every project; no change.
- Local results (macOS, Apple silicon): `npm run check` 0 errors; `npm test` 152 passed; build, gates (all ok, including 12) and page weight pass (`/benchmarks/`: HTML 3.4 KB gzip, CSS 4.2 KB, 0 images, 3 requests); `npx playwright test` with WebKit off and `CI=1` (2 workers): **1,761 passed, 1,449 skipped by design, 0 failed**, 3.3 min for the whole run; WebKit on the Benchmarks specs: 5 passed. In `mcr.microsoft.com/playwright:v1.65.1-noble` (Linux fonts): Benchmarks specs, structure and axe on desktop, phone, phone-320 and zoom-400, 46 passed, 0 failed.
- **CI time**: not measured here. Locally the whole suite is 3.3 min on 2 workers, so a 2-way shard is about half of that plus setup, far below the 7.5-minute line; no third shard is needed on this evidence. The first CI run of the PR must confirm it.

**Deviations**
- Rows have an extra `id` field (the plan lists no id); the Home values are looked up by it.
- The restart-outage date and the binary and SPA commits are not in the source, so they show "Not recorded in the source" rather than a guess.
- The chips link to `#table-a`, not Table B: they quote our own numbers. Only the Light card links to `#table-b`.
- Table A also holds the three "Not measured yet" rows besides the callout, so no cell is blank.
- The "S2 live watcher" scenario is described as "one machine running the server, a local agent and the proxy, with the Docker watcher on" (research 05 gives the scenario and the label, not a one-line definition).

**Reviews needed**: reviewer (honesty: each number against its line; the Method wording); accessibility (required: UI change, two tables, sticky column, scroll cue); footprint (CI time of both shards on the first run; no dependency, no timeout or retry change); security not required (no new input path; gate 11 reads repository files only and confines `source_path` to the repo).

### Step 5 review fixes (implementer, 2026-11-29)

AI-written; the maintainer has not confirmed it. Review round 1 on PR #24 (reviewer and accessibility both asked for changes). The gate is now **gate 12**, because the plan already numbers the page-weight image ceilings 11. In the record above, "gate 11" and the test count 11 read as gate 12 and 10 tests (the first record's number was wrong).

**Accessibility**
- **A1.** The sticky first column had collapsed to about 16 px, and labels wrapped one character per line. Cause: `min-width: 0; max-width: 40cqi` with `overflow-wrap: anywhere` on every cell. Now `.table-region` sets `--first-col: 7rem` below 37.5rem, and the first column has that width as `width`, `min-width` and `max-width`, with `overflow-wrap: break-word` (7rem is 39% of the region at 320 px, so the plan's 40% cap holds). The Benchmarks tables carry `class="bench"`: cells have `min-width: 20rem` on phones and the table `min-width: 40rem`. **This CSS is shared, so it also applies to the docs tables** (same `TableRegion` and rehype wrapper): the same collapse existed there and is fixed there too. The docs specs (regions, text spacing, zoom-400, 320 px) pass with it. The e2e check now fails the old bug: first column at least 96 px, every row under 250 px, every row label under 200 px (it was 7,940 px for Table A).
- **A2.** `scroll-padding-inline-start: var(--first-col)` on the region, and a test that focuses a row's last link and checks it does not sit under the sticky `th`.
- **A3.** Every Table A and Table B link has the visible `ext` arrow, with hidden text "(on GitHub)" or "(external site)" (chosen from the host: coolify.io and docs.dokploy.com are external). A test checks it.
- **A4.** Date and commit cells are `nowrap`; the Benchmarks table has `min-width: 40rem`, so at 600 to 800 px it scrolls instead of crushing. The cue and sticky breakpoint stay at 37.5rem as the plan says.
- **A5 (optional) not done:** the cue text is fixed by the plan and repeated in the docs rewriter and tests; change it with the maintainer if wanted.

**Reviewer**
- **R1.** The Dokploy minimum label is `**Footprint.** 2 GB minimum`, unique to l.42. The gate now **rejects ambiguity**: if `match_label` is on more than one line of the source, the row fails, so a label cannot be satisfied by a different line. Unit tests: a label on two lines fails even if both carry the value; a unique label passes when another line has the same value. All current labels were already unique.
- **R2.** The gate requires the displayed `value` to contain `match_value` (a dash and " to " count as the same). The lead now says only what is checked: "Each row's headline value is checked against a line of our research notes, and the site's CI fails if the two stop matching. The Environment column (run sizes, stage times, ranges) is not checked automatically." The zero-downtime "0" is covered only by "3 of 3"; the Dokploy "about 1 GB on a fresh install" moved from the value into the environment text. Neither is gated, and the lead says so.
- **R3.** Method: "Idle RAM and CPU figures are the median of the per-run medians of 3 runs", and the other rows are described as single recordings or ranges over 3 runs.
- **R4.** The restart-outage environment now follows r05 l.83-91 and l.134: stop-first 58 to 118 ms, except the four stages where a candidate is stopped first, about 2.4 s with the test's 2 s grace (up to the 10 s cap plus the old version's start on a real service).
- **R5.** Zero-downtime environment starts "Integration test rig (-race), not the built binary".
- **R6.** Deviation recorded in the section 3.5 text (the check is gate 12 in `gates.mjs`, run by CI after the build, not inside `astro build`). The `site.yml` step "build gates 1-7" is now "build gates (gates.mjs)"; sharding is untouched.
- **R7.** Fail closed: a `benchmarks.json` that is `null`, a list or a string is an error (not `[]`). `source_path` goes through `realpathSync` before the repo check, so an in-repo symlink that leaves the repo is rejected. Unit tests for both.
- **R8.** `headingSlug` keeps underscores (it strips only `*` and backticks, and the punctuation filter keeps `_`). Test added.
- **R9.** The restart-outage `match_label` is `blue-green 59 to 99 ms at every stage`, so swapped ranges fail.
- **R10.** The arm64 item reads "arm64 numbers for this release": "CI reports arm64 but does not gate it; no arm64 number is recorded for this release."
- **R11.** "Measured by us, and checked against the sources on 2026-11-29"; Dokploy "Reported in a public issue"; the test count is corrected above; the circular Home test now asserts the chip text on `/` shows `IDLE_RAM_MB` MB and `IDLE_CPU`. Row labels were shortened (the longest Table B label made a row 243 px tall).

**Side effect, and its fix.** With the first column fixed at 7rem, the styleguide's example table is shorter at 320 px, so its lazy screenshot came within Chromium's 3,000 px lazy-load distance and the "only the eager image loads" test failed. The test now asserts the lazy figure is more than 3,000 px below the first view (it was checked against 1,136 px), and the styleguide table has three more example rows. No product page changed for this.

**Local results (round 1 fixes):** `npm run check` 0 errors; `npm test` 156 passed; build, gates (12 ok) and page weight pass; Playwright with `CI=1`, WebKit off: 1,769 passed, 1,471 skipped, 0 failed, 3.0 min. In `mcr.microsoft.com/playwright:v1.65.1-noble`: Benchmarks, structure, axe, docs and styleguide specs on desktop, phone, phone-320 and zoom-400: 753 passed, 0 failed.

**Re-review follow-ups (2026-11-29).** The displayed-value check now uses the same token-boundary rule as the source line (`hasValue`), so "154.0 MB" no longer passes against 54.0 (unit test added). The lead says "one figure in each row's headline value is checked"; the zero-downtime row says that only "3 of 3" is checked and the 0 is read from the same table row. The restart-outage environment says it is measured from a kill -9 (SIGKILL) to the first 2xx after the restart (research 05, QM3a-9). Not done, recorded for later: a `min(7rem, 45cqi)` first column for 200% text-only zoom at 320 px (accessibility note A), and the arrow-keys hint in the scroll cue (optional).

**CI fix (run 46271669518, Linux fonts).** The "no row label wraps into a tall strip" check measured the `th` box, which stretches to the row's height; two rows are about 219 px tall on Linux because of their Environment text, so the check failed although the labels are short. It now measures the label's text (a DOM Range), 70 to 119 px on Linux at 320 px; the old one-character collapse gave about 450 px or more, so it still fails that bug. The row-height check (< 250 px) is unchanged. Two labels were also shortened ("Restart outage (blue-green)", "Deploy under load: non-2xx"); the zero-downtime environment now starts "Blue-green deploy with a healthy new version". Verified in `mcr.microsoft.com/playwright:v1.65.1-noble`: benchmarks, home, structure and axe specs on phone, phone-320, desktop and zoom-400, 776 passed, 0 failed.

**Second CI fix (run 46272579639).** On the GitHub runner the restart and zero-downtime rows were 268 px (limit 250, unchanged) because of the longer Environment text added in review. Both Environment texts are trimmed to under 230 characters and keep the facts the review asked for (integration rig, not the binary; kill -9 to first 2xx; the four stop-first stages at about 2.4 s with the 2 s grace and the 10 s cap). Request counts are now "over 5,000" and "over 3,200" (source: 5,043 to 5,184 and 3,214 to 3,354). Tallest row on Linux fonts at 320 px: 169 px.


## Step 6 record (implementer, 2026-11-29)

AI-written; the maintainer has not confirmed it. This is the repo side only. Everything that needs the live deploy is marked **PENDING**.

**Done in the repo**
- **`deploy` job** in `.github/workflows/site.yml`, as section 3.5 specifies: `needs: [build, e2e]`, the main push/dispatch `if`, `environment: production`, `permissions: {}`, job-level concurrency `site-deploy-main` (no cancel), a sparse checkout of `site/deploy/` and `site/scripts/gates.mjs` with `persist-credentials: false`, `npm ci --ignore-scripts`, the artifact from the current run, `gates.mjs --dist-only` before the wrangler step, and wrangler with step-level `env` only (token, account id, `WRANGLER_SEND_METRICS: "false"`) and `--project-name=serverdock --branch=main --commit-hash="$GITHUB_SHA"`. Two final steps write the summary: "deployed ..." only if every step before succeeded (wrangler exit 0), "deploy failed ..." otherwise. `actionlint` passes. The build job already uploads `site/dist` with `include-hidden-files: true`, and the workflow-level concurrency already never cancels runs on `main` (checked, unchanged).
- **Wrangler pin.** The lockfile from step 1 pinned 4.169.0, which was 2 days old. Re-pinned with `npm install --save-exact --ignore-scripts wrangler@4.162.0`: the latest release at least two weeks old (published 2026-11-13; 4.163.0 is 2026-11-16, 4.169.1 is the latest). `npm audit --audit-level=high` on the lockfile: 0 vulnerabilities. Dependabot will move it weekly.
- **`--ignore-scripts` finding: it works.** With `npm ci --ignore-scripts` of the `site/deploy` lockfile, `workerd`'s install script did not run (`node_modules/workerd/bin` does not exist), yet `wrangler --version` and `wrangler pages deploy --help` work, and a real `pages deploy` of a one-file directory (placeholder account id and token, no credentials) reached the Cloudflare API and stopped there with an API error. So `pages deploy` does not need the workerd binary (it only matters for `wrangler dev`/`pages dev`). **The fallback is not needed and was not used.** What is not shown until a live run: an authenticated upload.
- **Node version.** The sparse checkout does not include `site/.nvmrc`, so the deploy job sets `node-version: "24.18.0"` with a comment to keep it equal to `site/.nvmrc`. A small drift risk; the alternative was adding `site/.nvmrc` to the sparse checkout, which the plan says not to do.
- **Tests.** `site/test/deploy-workflow.test.mjs` (6 tests) reads `site.yml` and fails if `needs` loses `e2e`, the `if`, the environment, `permissions: {}`, the non-cancelling group, the sparse paths, `--ignore-scripts`, the gates-before-wrangler order, the wrangler arguments, the single-use token and its step-level env, the hidden-files upload, or an unpinned action. The `gates.mjs --dist-only` unit test (`_worker.js`, `functions/`, `_routes.json` added; `_headers` or `security.txt` missing) already existed from step 1 in `site/test/gates.test.mjs` and still passes. `npm test` in `site`: 162 tests, all passing.
- **Housekeeping already in place from earlier steps (verified, unchanged):** Dependabot npm entries for `/site` and `/site/deploy`; CODEOWNERS for `_headers`, `gates.mjs`, `docs.config.ts` and `site/deploy/` (and more); `.gitignore` and `.dockerignore`; `bench-needed.sh` and `ci-scope.sh` exclude `site/` while `.go` anywhere and `site.yml` still count; the `architecture.md` tree has `site/` and `site.yml`.
- **Launch checklist.** `docs/accessibility/site-launch-checklist.md` has a new section "After-deploy checks" (rows D1 to D14): headers on both hostnames, `noindex` only on `*.pages.dev`, cache headers, `security.txt`, canonical URLs, CSP violations with the JavaScript-detections message recorded as the known Q5 exception, Email Obfuscation, the two ordering tests, a failing `e2e` stopping the deploy, dispatch off `main`, the summary text, and the README link. All results are blank.
- **ADR** `docs/decisions/0013-public-website.md`, with the same-account accepted risk and the token controls.
- **README** has a site link. It is dead until the first deploy and the custom domain work; merge it with the deploy or accept a short dead link. The repo's "Website" field is the maintainer's.

**PENDING (needs the live deploy or the maintainer)**
- Whether the sparse checkout works with `permissions: {}` on a public repo (the plan's open check). If it fails, the job gets `contents: read` only.
- Whether `actions/download-artifact` works with no `GITHUB_TOKEN` permissions (it uses the runtime token and should).
- The first successful `wrangler pages deploy`: that Pages Write alone is enough, the Direct Upload limits, the `_headers` host patterns working on Pages (the `noindex` rules), and a deployment commit hash that matches.
- Every row D1 to D14, and the manual rows 1 to 23.
- The `main` ruleset assumption: it is false in practice (see "Step 6 review fixes"). Required reviewer on the `production` environment: **Decision: no required reviewer (maintainer, 2026-11-29).**
- The Pages project, custom domain, DNS and Configuration Rule (created by the maintainer's assistant through the API, outside this PR).
- The AI-written Obsidian note (outside the repo).

### Step 6 review fixes (implementer, 2026-11-29)

AI-written; the maintainer has not confirmed it. Round 1: security and reviewer both said REVISE; the deploy job's YAML was judged sound.

**Tests (`site/test/deploy-workflow.test.mjs`, now 11 tests; `npm test` 167 pass).** Each mutation was applied to `site.yml` and made exactly one test fail (before the fix, the three e2e/`if` mutations passed):
- T1 the `if` is matched as the whole line and must contain no `always`, `cancelled`, `failure` or `success`. Mutations `&& !cancelled()` and `|| always()`: fail.
- T2 no `continue-on-error` in `build` or `e2e`, and `SITE_E2E_SKIP_WEBKIT` is exactly `${{ github.event_name == 'pull_request' && '1' || '' }}`. Mutations: `continue-on-error: true` on `e2e`, on `build`, and the skip set to always `1`: all fail.
- T3 the text before `jobs:` (comments stripped) and every job before `deploy` may not mention `CLOUDFLARE`, `WRANGLER`, `secrets.` or `vars.`. Mutation: `CLOUDFLARE_ACCOUNT_ID` in the workflow `env`: fails.
- T4 the deploy job's `node-version` equals `site/.nvmrc` trimmed. Mutation `24.17.0`: fails.

**Security**
- **S1 (option chosen: the empty working folder).** Wrangler now runs from a new folder `$RUNNER_TEMP/wrangler-cwd` by `$GITHUB_WORKSPACE/site/deploy/node_modules/.bin/wrangler`, so it cannot read `functions/`, `wrangler.toml` or `.npmrc` from `site/deploy`. Checked locally from an empty folder with a placeholder token and account id: wrangler 4.162.0 starts and reaches the Cloudflare API. `npm ci` still reads a project `.npmrc` in `site/deploy`; npm has no switch to ignore it. That step has no token and runs with `--ignore-scripts`, and a new test requires that `site/deploy` contain only `package.json` and `package-lock.json`, so such a file fails the build job's `npm test`. CODEOWNERS covers `site/deploy/` but is not a control today (D1 below).
- S2 `cooldown: { default-days: 14 }` on the `/site` and `/site/deploy` npm entries of `dependabot.yml` (key `cooldown.default-days`, per GitHub's dependabot options reference; it applies to version updates, not to security updates).
- S3 the "failed" summary runs on `failure() || cancelled()` (tested).

**Docs**
- D1 **Ruleset reality.** `Docker-Hunterpedia` is the only collaborator and an admin. One account cannot approve its own PR, so every merge to `main` uses the admin bypass; CODEOWNERS and the ruleset block nothing today and are not counted as controls. Known gap: whoever controls that account can change `site.yml` or `site/deploy/` and so reach the token. Recommended fix: an agent-only fine-grained token without admin or Workflows permission. **Pending: a maintainer decision.** Recorded in ADR 0013.
- D2 Required reviewer: "Decision: no required reviewer (maintainer, 2026-11-29)", replaced in the ADR and in this plan (Step 6 inventory and the PENDING list); the environment has `can_admins_bypass: true`. Controls that hold: the narrow token, a single step, the isolated lockfile, the `main`-only branch policy, the 90-day expiry, the gates before the token.
- D3 The permission is named "Account → Cloudflare Pages → Edit" (dashboard summary "Pages Write"). D4 the concurrency wording matches section 3.5 (a newer pending run replaces an older pending one). D5 the rollback rule is in the ADR and the checklist: redeploy only by `workflow_dispatch` on `main`, never by re-running an old run (it rolls the site back within the 7-day artifact retention). D6 checklist D11 describes one method: a deliberately failing commit on a fork's `main`, where `deploy` is expected to be skipped; a dispatch on another branch never deploys.

## Revision 4 (visual redesign, maintainer decision 2026-11-29)

**Author:** planner (AI). The maintainer approved the visual direction "A · Quiet dark (product-first)" and asked for this revision. The rest of the text below has not been confirmed by the maintainer, except for the answers recorded in R4-2, R4-3 and P-R4. **Status: APPROVED on 2026-11-29 (see the plan status line at the end of this file); implemented in PR #28.**

**Why.** The maintainer looked at the live site and said the layout, UX and UI are very ugly, and they are right. Revisions 1 to 3 defined content, honesty, accessibility and weight. None of them defined visual quality, and no review checked how the site looks. This revision adds a visual system, maps every page onto it, and adds a design review that can block a merge.

**The spec.** The approved mockup is a full HTML page (Home at 1440 px). Its source and a 1440 px render are committed under `docs/design/` (commit `bfb9cd8`).
- **This revision is the binding spec.** The tokens, type scale, layout rules and section order below are taken from the mockup and corrected where the mockup fails a rule.
- **Definition of drift** (used by the design review, R4-12): a built page **drifts** when it differs from a value or rule in this revision, or, **where this revision is silent**, from the mockup's composition (order, alignment, proportions, spacing rhythm, frame and card treatment). A difference that this revision itself prescribes is not drift; R4-12 lists those differences so that reviewers do not have to search for them.
- **Precondition P-R4: met.** `docs/design/` holds the mockup source and its 1440 render. **There is no phone render**, because the mockup overflows at 390 px (the wireframe grid's `minmax(420px, 1fr)` is wider than the screen). The phone layout is therefore written in this plan (R4-7, "Layout at every width"), and the 390 px review is judged against that text. `docs/design/` is not in the docs allowlist, so it is never published. The mockup's Google Fonts link does nothing in the repo, and the site never loads it.

**Unchanged from Revisions 1 to 3:** the honesty rules, the CSP (see R4-2), no JavaScript, the gates, the screenshot pipeline and its captions, the evidence links, the table semantics and sticky-column rules, focus and target sizes, no sticky header, forced colours and the print stylesheet.

### R4 decisions

**R4-1. Visual language: Quiet dark.** There is a near-black ground, one accent (green) for things that work today, and amber for anything pre-release or not built yet. Text sits only on solid surfaces. The single glow, behind the hero screenshot, sits in an area without text. Two visual rules carry meaning, and the page text always says the same thing in words:
- **solid frame, green** = built and working today (screenshots, feature cards);
- **dashed frame, amber label** = not built yet (wireframes, "Planned" tags, the pre-release band).

**R4-2. Fonts: a system font stack, no web fonts.** *Decided (maintainer answer 3, 2026-11-29).*

| Option | Bytes | Requests | CSP | Review |
|---|---|---|---|---|
| **A. System stack (chosen)** | **0** | **0** | unchanged (`font-src 'none'`) | none extra |
| B. Self-hosted woff2 subsets | Inter variable (wght 400–800), Latin subset: about 35–48 KB. JetBrains Mono 400, Latin subset: about 20 KB. **About 55–70 KB in total.** These are estimates from published subset sizes, not measured here. | +2. Home's first view would go from 4 to 6, over the 5-request ceiling. | `font-src 'self'` | security (CSP, `_headers`), footprint (webfont ceiling 0 → 70 KB) |

- **Stacks:**
  - `--font-sans: "Inter", "InterVariable", system-ui, -apple-system, "Segoe UI Variable Text", "Segoe UI", Roboto, "Helvetica Neue", Arial, sans-serif;`
  - `--font-mono: "JetBrains Mono", ui-monospace, "SF Mono", "Cascadia Mono", Menlo, Consolas, "Liberation Mono", monospace;`
- These names only use fonts already installed on the visitor's machine. There is no `@font-face`, so nothing is downloaded and the CSP does not change. If a visitor has Inter installed, they see exactly the mockup. On macOS and iOS, SF Pro is close to Inter. On Windows the stack falls back to Segoe UI Variable, and on Android and Linux to Roboto or the distribution's sans.
- **Rationale.** Option B breaks the 5-request ceiling, adds 55–70 KB to every first view (the measured first view without images is 9 KB today), and needs a CSP change with a security review. All of that buys a closer match on non-Apple systems only. The look comes from the scale, the weights, the spacing and the colours, and a system stack keeps all of them.
- **Consequence.** The CI runners use Linux fonts, which are wider. The layout tests below are written for that worst case, and the visual review (R4-12) is judged on macOS, with one Linux shot to check the fallback.

**R4-3. Light mode: dropped. The site is dark only, and print stays light.** *Decided (maintainer answer 1, 2026-11-29). This supersedes Q7.*
- **Why.** The approved direction is dark, and the mockup has no light version. A second theme doubles the design work and the visual review, and it doubles the contrast pairs to test. A dark-only site meets WCAG; a light mode is not required. The product's own web UI keeps both themes. Only the marketing site changes.
- **What it costs, stated plainly.** Some people read better on a light background: people with photophobia who still prefer light pages, some people with dyslexia, anyone reading in bright sunlight, and some people with astigmatism, who see halation (light text bleeding into a dark ground). The site no longer follows their system setting.
- **What a visitor who prefers light still gets:** a dark page that declares itself dark (`color-scheme: dark` on `:root` and `<meta name="color-scheme" content="dark">`, so browser UI, scrollbars and form controls match); full browser zoom and text-only zoom; browser reader mode, which shows the content in the reader's own colours; the light print theme; and `prefers-contrast: more`, which removes every grey (below).
- **Follow-up:** a light theme comes back if anyone asks for it in a GitHub issue. It is a new plan revision, not a toggle.
- **What changes:**
  - `:root { color-scheme: dark; }` and `<meta name="color-scheme" content="dark">` in `Base.astro`;
  - one `theme-color` (`#0A0C0F`);
  - the `prefers-color-scheme: light` block in `tokens.css` is removed;
  - the `@media print` block stays, as the print theme: black on white with its own tokens, tested in the contrast test.
- **Screenshots.** In `Screen.astro` the default `<img>` is the **dark** capture (`src` the 800 w dark file, `srcset` the dark 800 w and 1600 w files). The light files appear only in a `<source media="print">`, so printing still uses the light image and no screen ever shows it. The light files stay in the capture set (the pipeline is unchanged). The "Open the full-size image file" link keeps only the dark copy, so the `only-light` link goes. A test checks this markup (R4-11).
- **Playwright.** The `dark` and `light` projects go. `desktop` already emulates `light` (Playwright's default), and the site now looks the same under any setting. `structure.spec.ts` asserts, on Home, that the body background is `--bg` under `colorScheme: 'light'`, under `'no-preference'` and under forced colours (where it is the system `Canvas`, so the check there is only that nothing forces a light theme of our own). That leaves 9 projects instead of 11 (see R4-11).

**R4-4. Design tokens** (`site/src/styles/tokens.css`, replacing the current values; one `--name: value;` per line, so the contrast test can parse it).

| Token | Value | Used for | Rule |
|---|---|---|---|
| `--bg` | `#0A0C0F` | page ground | surface |
| `--surface` | `#0D1014` | cards, wireframe frames, table regions | surface |
| `--surface-2` | `#0F1318` | screenshot frames, code blocks, the pre-release band | surface (also replaces `--code-bg`) |
| `--line` | `#1A1F26` | card borders, header and footer rules, the number band's dividers (each item's own border, R4-7) | **decorative only** |
| `--line-frame` | `#1F252D` | screenshot frames and the window frame's header rule (the mockup's frame colour) | **decorative only** |
| `--line-2` | `#2A313B` | the hero pill outline (not a control), the window-frame dots | **decorative only** |
| `--line-dashed` | `#3A4350` | dashed wireframe frames | **decorative only**; the "Not built yet" text carries the meaning |
| `--border` | `#5B6B80` | boundaries that matter: `<summary>`, table region outline, **the secondary button and the header GitHub button**, the "Planned" tag | ≥ 3:1 on every surface |
| `--text` | `#E8ECF1` | body text, headings | ≥ 4.5:1 |
| `--muted` | `#A6B0BC` | leads, card text, nav links | ≥ 4.5:1 |
| `--faint` | `#7D8896` | source lines, captions, the footer, mono labels | ≥ 4.5:1. **The mockup's `#6B7684` fails: about 4.25:1 on `--bg` and 4.0:1 on `--surface-2`.** `#7D8896` gives about 5.4:1 and 5.2:1 and looks almost the same. This is a deliberate deviation from the mockup |
| `--accent` | `#3DDC97` | the h1's second line, links, icons, primary button fill | ≥ 4.5:1 as text on every surface (about 10:1) |
| `--on-accent` | `#06110C` | text on the primary button | ≥ 4.5:1 on `--accent` |
| `--amber` | `#F5B83D` | pre-release dot, "Not built yet" and phase labels, the "Planned" tag, the "Design preview" badge | ≥ 4.5:1 on every surface; replaces `--warn-text` |
| `--focus` | `#E8ECF1` | the focus ring: always `outline: 2px solid`, `outline-offset: 2px` (also on `.btn-primary`), never a box-shadow, so it survives forced colours | ≥ 3:1 on every surface. A light ring stays distinct from the green primary button |
| `--glow` | `0 2.5rem 7.5rem -2.5rem rgb(61 220 151 / 0.25)` | box-shadow behind the hero screenshot only | not text; behind no text |
| `--prism-*` | kept, re-checked | code tokens | ≥ 4.5:1 on `--surface-2` and `--bg`. `--prism-comment` becomes `--muted` |

- **Removed:** `--bg2`, `--card`, `--code-bg`, `--accent-text`, `--accent2`, `--accent2-text`, `--warn-text`, `--meter-track` and `--meter-fill`. The implementer renames them in the CSS; no aliases are kept.
- **Print block** (`@media print`): `--bg #ffffff`, `--surface #ffffff`, `--surface-2 #f4f6f8`, `--text #0b0f14`, `--muted #3d4a5c`, `--faint #52627a`, `--accent #0a6b45`, `--amber #7a4f00`, `--border #7a8899`, and the light Prism values from today's file. All of them are tested on white and on `--surface-2`.
- **`prefers-contrast: more`:**
  - `--text` is the only text colour: `--muted`, `--faint`, `--accent-ink` and `--amber-ink` all take `--text`. (`--accent-ink: var(--accent)` and `--amber-ink: var(--amber)` are the text-colour aliases; CSS uses them for text and the base tokens for fills, borders and dots, so the primary button keeps its green fill.) Links stay underlined, so they are still distinguishable;
  - `--border` becomes `#8A9BB0` (stronger), and `--line`, `--line-frame`, `--line-2` and `--line-dashed` take it (dashed frames stay dashed);
  - the glow is removed.
- **Forced colours** (section 3.4's rules still apply, plus these):
  - every divider and frame is a real `border` or `outline` on its own element, never a gap that shows a coloured background through it (backgrounds are replaced in forced colours, so such dividers vanish). This applies to the number band, the cards, both frame types, the pre-release band, the badge and the "Planned" tag;
  - every dot (the hero pill, the header "Pre-release" link, the window-frame dots, the stage dots) is drawn with a **border** (for example `inline-size: 0; block-size: 0; border: 0.25rem solid var(--amber); border-radius: 50%`), not a background, so it becomes `CanvasText` instead of disappearing;
  - buttons have a real border (the primary button gets `border: 1px solid var(--accent)`), so their shape stays visible;
  - the focus ring is an `outline` (above);
  - the amber and green meaning is always in text too.
  - An automated check runs this (R4-11).

**R4-5. Type scale and layout** (in `rem`, root 16 px; tokens in `tokens.css`).

| Token | Value | px range | Used for |
|---|---|---|---|
| `--fs-hero` | `clamp(1.75rem, 0.6rem + 6vw, 4.75rem)` | 28.8 at 320 → 76 | Home h1 |
| `--fs-h1` | `clamp(1.75rem, 1.2rem + 3vw, 3rem)` | 28 → 48 | h1 on every other page |
| `--fs-h2` | `clamp(1.625rem, 1.1rem + 2.4vw, 2.75rem)` | 26 → 44 | section headings |
| `--fs-h3` | `1.1875rem` | 19 | card titles |
| `--fs-stat` | `clamp(2rem, 1.5rem + 1.5vw, 2.5rem)` | 32 → 40 | the number band |
| `--fs-lead` | `clamp(1.0625rem, 1rem + 0.5vw, 1.25rem)` | 17 → 20 | leads |
| `--fs-body` | `1rem`; prose `1.0625rem` | 16; 17 | text |
| `--fs-small` | `0.875rem` | 14 | captions, footer, nav, **the "Design preview" badge, wireframe phase labels, the band's "Pre-release" label, the "Planned" tag** (anything that carries meaning is at least 14 px) |
| `--fs-label` | `0.8125rem` | 13 | **decorative, `aria-hidden` text only**: the window frame's path and its "Demo data" badge (the caption carries those words) |

- **Weights:** 400 text, 600 links and buttons, 700 h3, 800 h1, h2 and stats. Where a system font stops at 700 (Segoe UI Variable), 800 renders as 700, which is accepted.
- **Line height:** hero 1.05, headings 1.15, body 1.6.
- **Letter spacing:** −0.035em on the hero, −0.03em on h2 and stats. Text containers have no fixed heights, so the WCAG 1.4.12 override cannot clip.
- **Spacing:** `--space-1` to `--space-9` = 0.25, 0.5, 0.75, 1, 1.5, 2, 3, 4.5 and 6 rem. Sections are 6 rem apart on wide screens and 3.5 rem below 48 rem.
- **Radii:** `--r-sm` 0.625rem (inner images), `--r-md` 0.75rem (buttons), `--r-lg` 1rem (cards and the band), `--r-xl` 1.125rem (figure frames), `--r-pill` 999px.
- **Container:** `--container: 75rem` (1200 px) with `--gutter: clamp(1rem, 4vw, 2rem)`. Prose pages use `--prose: 44rem` (about 70 characters, under the 75-character limit of the review checklist). `main`'s old `max-inline-size: 64rem` goes.
- **Measures (max widths), from the mockup:**
  - the Home h1: **no max width** (it spans the container). The mockup's `max-width: 900px` is not used, because at 1440 it breaks each sentence onto two lines and leaves "server." and "apps." alone on a line;
  - the hero lead: `40rem` (640 px), centred;
  - section leads: `35rem` (560 px) under "Built for the small box."; `40rem` (640 px) for the "Where it's going." intro; the section 6 text column follows its grid column;
  - the pre-release band text: `40rem`.
- **Wrapping:** `text-wrap: balance` on h1, h2 and h3, and `text-wrap: pretty` on leads, so no heading line holds a single word where the browser supports it. Figures with units use a non-breaking space: `1&nbsp;GB`, `{N}&nbsp;MB`, `{N}&nbsp;KB`. Components that print a figure insert the ` ` themselves.
- **The Home h1 at 1440 px: one line per sentence.** The target is `--fs-hero`'s maximum, 76 px, across the full container (1,136 px of content). Step B3 measures it on macOS (the system font, SF Pro). If either sentence still breaks there, step B3 lowers the clamp's maximum to the largest size that fits, but not below `4.25rem` (68 px), and records the value here. The drift pin (R4-12) then uses the recorded value. CI's Linux fonts are wider, so CI does not assert one line (R4-11).
- **Rule: h1 > h2 > h3 at every width.** At 320 px the hero is 28.8 px, h1 28.8 px (1.2rem + 3vw), h2 26 px and h3 19 px. The existing test (desktop, phone-320, zoom-400) stays.
- **Resize text (WCAG 1.4.4).** Every `clamp()` has a `rem` minimum, a `rem` maximum and a `rem` term in the preferred value, so text grows with browser text-only zoom as well as page zoom.
- **Motion.** The glow and the frames are static. Any new `transition` or `animation` (for example a hover colour change) sits inside `@media (prefers-reduced-motion: no-preference)`. A CSS text test fails on any `transition` or `animation` declaration outside that query (R4-11).
- **Links not identified by colour alone (WCAG 1.4.1).** Links in prose are always underlined. Links outside prose that are not buttons ("All features →", "The full roadmap →", the band's source link, card Evidence links) are weight 600 **and** underlined. Header nav links are identified by their position in the nav, as before.
- **Targets.** These are at least 44 × 44 px, through `display: inline-flex; align-items: center; min-block-size: 2.75rem` and padding: the header "Pre-release" link, the CTAs (48 px), card Evidence links, "All features →", "The full roadmap →", the band links ("See the roadmap", "Build from source (contributors only)"), the band's source link, the "Built with AI" GitHub links on Features, and any link inside a Planned card. They are added to the bounding-box target list of section 3.4 and to the structure spec's target test.

**R4-6. Header and footer (every page).**
- **Header** (not sticky, as before):
  - the logo and "ServerDock". The current mark from og.html is kept, because it is shared with `og.png` and the GitHub social preview. Changing the logo is out of scope;
  - `<nav aria-label="Main">` with Features, Benchmarks, Roadmap, Docs (in `--muted`, `aria-current="page"` in `--text`), and the GitHub link styled as the mockup's outlined button (with the GitHub icon, the hidden " (on GitHub)" and the `ext` arrow that the step 3 test requires);
  - the narrow `<details>` "Menu" pattern is unchanged. The GitHub button's outline uses `--border` (≥ 3:1), not the mockup's `#2A313B`.
- **Pre-release link: a deliberate deviation from the mockup.** The mockup moves the status pill out of the header into the Home hero. Section 3.1 requires the status to be visible on every page, and the honesty rule wins. So the header keeps a small link after the logo: an amber dot (drawn with a border, `aria-hidden`) plus "Pre-release", linking to `/roadmap/#status`. It is at least 44 px tall, and its name starts with its visible text, followed by hidden ". See project status". It is `--fs-small` in `--muted`. **It is never inside the Menu:** it stays visible at every width without opening anything. (Decided: maintainer answer 2, 2026-11-29, in "Revision 4: maintainer answers".)
- **Header layout by width:**
  - **≥ 48rem:** one row: logo, "Pre-release", then the nav and the GitHub button pushed to the end.
  - **30rem to 48rem:** one row: logo, "Pre-release", then the "Menu" summary pushed to the end. The open menu drops below as a full-width list.
  - **Below 30rem (320 px, and 400% zoom):** two rows, by `flex-wrap` only. Row 1: the logo and "Pre-release" (about 150 + 110 px, which fits in 288 px; the logo text may drop to `1rem` here). Row 2: the "Menu" summary at the start, and the open menu below it. The DOM order is logo, "Pre-release", menu at every width, and no CSS `order` is used, so the visual order and the tab order always match. Nothing overlaps, and the header never scrolls sideways. If the logo and the link do not fit on one row in Linux fonts, the link wraps to row 2 before "Menu"; that is accepted, still in DOM order.
  - A test checks this at phone-320 and zoom-400 (R4-11).
- **Footer:** one row on wide screens and stacked on phones, in `--faint` at `--fs-small`. It holds the same content as section 3.1 (AGPL-3.0, no tracking, hosting, Security, Contributing, source on GitHub, "Built with AI agents, led by a human"), inside `<nav aria-label="Footer">`. Footer links use `--muted` and are underlined on hover and focus; their targets stay 44 px.

**R4-7. Home, in this order, mapped to components.**

| # | Section | Built from | Component |
|---|---|---|---|
| 1 | Header | R4-6 | `Header.astro` (**rewritten**) |
| 2 | Centred hero: pill, h1, lead, two CTAs | `status.json`, `benchmarks.json` | new markup in `index.astro`; buttons as classes `.btn-primary`/`.btn-secondary` |
| 3 | The hero screenshot `deploy-live`, in a window frame with the glow, eager | `screens.json`, manifest | `Screen.astro` (**rewritten**: `frame="window"` variant) |
| 4 | The number band: 4 figures joined by 1 px gaps, with a source line | `benchmarks.json` rows by id | new `StatBand.astro` |
| 5 | "Built for the small box.", 6 feature cards with inline stroke icons and Evidence links | page data | new `FeatureCard.astro` (replaces `Card.astro`); `Evidence.astro` (**kept**, restyled) |
| 6 | Split: "One screen for every service." with text and the `services` screenshot, lazy | `screens.json` | `Screen.astro` (plain frame) |
| 7 | "Where it's going.": a section badge, intro, 3 wireframe figures, a roadmap link | `wireframes.json` (R4-8) | new `WireframeFigure.astro`, `PreviewBadge.astro` |
| 8 | Pre-release band | `status.json` | `Callout.astro` is not used here; new `.band` markup |
| 9 | Footer | R4-6 | `Footer.astro` (**rewritten**) |

- **Removed from Home:**
  - the eyebrow and old h1;
  - the three chips (`Chip.astro` **deleted**);
  - the meter (`Meter.astro` **deleted**, with its CSS, its print rule and its tests);
  - the stage list (`Stages.astro` **kept** and moved to Features, R4-9);
  - the status callout (replaced by the band);
  - the eight cards that stretched to the tallest one (and the phone screenshot inside the "Usable" card);
  - "Built with AI, led by a human" (moved to Features, R4-9);
  - the "What works today" and "What's next" lists (moved to Features, and replaced on Home by section 7 and the band);
  - the "Build from source" line (moved to the pre-release band as a secondary link, "Build from source (contributors only)").
- **Section 1's hook moves.** The hook "AI can build what you ask for, but someone has to lead it and check the work" stays on the site, in the Features "Built with AI" section (R4-9) and in the README. Home leads with the product line instead. Section 1's goal is otherwise unchanged.

**Wording and sourcing rules for Home** (the reviewer checks them; the tests named here enforce the ones that can be checked mechanically):
1. **Pill:** "Pre-release · Phase 1 · not ready for production yet", with the phase taken from `status.json`. It is a `<p>` with an amber dot (drawn with a border, `aria-hidden`) and a `--line-2` outline; it is not a control. The header link and the band carry the link to the status.
2. **h1:** "Ship apps to your own server." then "Keep the server for the apps." in `--accent`. Each sentence is a `<span class="h1-line">` with `display: block`, and there is no `<br>`.
3. **Lead:** "A self-hosted server manager that idles at about {IDLE_RAM_MB}&nbsp;MB in our CI benchmark, built to run on a 1&nbsp;GB VPS next to what you run. Open source, AGPL-3.0."
   - The figure comes from `benchmarks.json` through `config.ts`, which gate 12 already guards.
   - **The mockup's "so it fits on a 1 GB VPS" is not used.** The real 1 GB VPS check is still "not measured yet" on Benchmarks, so the site may say "built to run on" but not "fits".
4. **CTAs:** "Read the docs" (`/docs/`, primary) and "See the benchmarks" (`/benchmarks/`, secondary). Both are at least 48 px tall.
5. **Hero screenshot:**
   - The window frame's header holds three decorative dots (drawn with borders) and the mono path "serverdock / demo / api / deploy #7", all `aria-hidden`, and the existing "Demo data" badge (`aria-hidden`). The frame border is `--line-frame`. The frame may use `overflow: hidden` to clip the image to its radius, because it contains nothing focusable; the full-size link and the caption sit outside the frame, so no focus ring is ever clipped.
   - The figure keeps its `<figcaption>`, ending with the exact Demo data sentence, below the frame in `--faint` `--fs-small`. Gate 10 requires it. The mockup has no caption, so this is a deliberate deviation.
   - **Display width: at most 50rem (800 CSS px), centred.** The captures are 800 CSS px wide (Revision 3). Showing them at the mockup's roughly 1,136 px would scale UI text by 1.4 and soften it on 2x screens. A wider capture would be a change to the capture pipeline, which needs its own plan revision (see "Out of scope").
6. **Number band:** each figure is derived from a row of `benchmarks.json` by id, never typed by hand.

   | Figure shown | Derived how (one function each, in `src/lib/benchmarks.ts`, unit-tested) | Label | Row |
   |---|---|---|---|
   | "54&nbsp;MB" | `IDLE_RAM_MB` (already `Math.round(parseFloat(value))` of "54.0 MB"), then ` MB` | "idle RAM: panel, agent and proxy" | `idle-ram` |
   | "0.00%" | the row's `value`, unchanged | "idle CPU" | `idle-cpu` |
   | "0" | `leadingInteger(value)`: the integer at the start of "0, in 3 of 3 runs" (the regex `^\d+`; it throws if there is none, which fails the build) | "failed requests in **blue-green** deploys under load, 3 of 3 runs" | `zero-downtime` |
   | "20" | `leadingInteger(value)` of the new row's value, "20 stages, 3 runs" | "crash points tested across blue-green and stop-first deploys; each recovers" | **new row `crash-points`** (step R4-A4) |

   - **Why "blue-green" is in the label.** The `zero-downtime` row is the healthy blue-green case only. Stop-first deploys deliberately serve a maintenance page with 503s while the old version is down (plan 0004 l.1159), so "0 failed requests in deploys" without the strategy would be false. A test asserts that the label contains "blue-green".
   - **Why "across blue-green and stop-first".** The 20 crash points are 9 blue-green and 11 stop-first stages (research 05, the QM3a-9 table, l.68–89).
   - **The source line is a fixed map from row id to phrase.** Only the dates come from the data:
     - `idle-ram`, `idle-cpu` → "Idle figures: our CI benchmark, {date}";
     - `zero-downtime` → "Blue-green deploys under load: our integration test rig, {date}";
     - `crash-points` → "Crash points: our kill -9 test suite, 3 runs" (plus ", {date}" only if the row has a date);
     - then "Sources and method: Benchmarks" (link to `/benchmarks/#table-a`, weight 600 and underlined, 44 px target).
     Dates are `<time datetime>`. A row id with no phrase in the map fails the build. The mockup's "Measured in CI on 2026-11-27 and 28" is **not** used, because the zero-downtime row comes from the integration test rig, not the CI benchmark.
   - **Known limit, stated as Step 5 did:** gate 12 checks "3 of 3" on the zero-downtime row, and the "0" is read from the same table row without being checked. The band label contains "3 of 3", so the checked figure is on the page.
   - **The `crash-points` row:** `source_path` `docs/plans/0004-m3a-deploy-from-image.md`, `match_label` "The kill -9 suite ×3", `match_value` "20" (not "20 stages": gate 12's token-boundary rule rejects a match followed by ",", on the source line and in the displayed value) (l.1158: "**The kill -9 suite ×3** (20 stages, with the two-versions sampler)"), `value` "20 stages, 3 runs", and the anchor of the heading above that line. Research 05 has no single line that states 20, so plan 0004 is the source. Step R4-A4 confirms that the label is unique in the file (gate 12 rejects an ambiguous label). The row also appears in Benchmarks Table A, with the environment "kill -9 at every blue-green (9) and stop-first (11) stage; research 05, QM3a-9".
   - **Markup** (accessibility A3): `<ul class="band" role="list">` with four `<li>`. Each `<li>` holds one `<p>`: `<strong class="stat">54&nbsp;MB</strong> <span>idle RAM: panel, agent and proxy</span>`. So the number comes first in the DOM and the label follows in the same sentence. The items are not links and not focusable; only the source-line link is.
   - **Dividers:** each `<li>` draws its own border in `--line` (for example `border-inline-start` and `border-block-start`, with the outer frame on the `<ul>`), not a 1 px gap over a coloured background (R4-4, forced colours).
   - `home.spec.ts` asserts each figure equals the derived value, each `<li>` contains a figure and a label, and the list has 4 items.
7. **Section 5:**
   - The lead is **"Everything in this section works today. Planned work is marked as planned."** The mockup's "What is planned is on the roadmap, not on this page" would be false, because section 7 shows planned designs on the same page.
   - **Rule: every card's text must be supported by the README or by the page its Evidence link targets.** These are the final texts:

     | Title | Text | Source | Evidence link (name; target) |
     |---|---|---|---|
     | Blue-green deploys | "Traffic moves to the new version only after its health check passes. A failing new version never takes traffic." | README l.29 and l.59 | "Evidence for blue-green deploys: zero-downtime recording" → research 05 `#zero-downtime-recording-plan-0004-exit-evidence` (on GitHub) |
     | Automatic rollback | "If the health check fails, the old version keeps serving and the deploy rolls back on its own. You can also roll back to an earlier deploy in one click." | README l.59 ("automatic rollback when the health check fails, one-click rollback to an earlier deploy") | "Evidence for automatic rollback: threat model, M3a" → `/docs/security/#m3a-surface-as-built-with-the-tests-that-pin-it` |
     | Survives a crash | "In our tests, ServerDock is killed at {crash-points} stages of blue-green and stop-first deploys, and it comes back to a correct state: finished, rolled back or cleaned up." | README l.30 and l.61; the number from the `crash-points` row (never typed) | "Evidence for crash recovery: outage measurements" → research 05 `#m3a-outage-while-serverdock-is-killed-and-restarted-qm3a-9` (on GitHub) |
     | Safe by default | "Typed Docker API calls, never shell strings. 2FA for dangerous actions, an audit log, and secrets kept out of logs." | README l.32 | "Evidence for safe operations: threat model" → `/docs/security/` |
     | Honest status | "The UI says unknown when it doesn't know, and never reports success before the work is done." | README l.31 | "Evidence for honest state: project rules" → `CLAUDE.md` (on GitHub) |
     | Works anywhere you are | "Works on a phone, at 200% zoom, with forced colours and with a keyboard only." | README l.33 | "Evidence for keyboard and zoom support: checklist" → `docs/accessibility/m3a-screen-reader-checklist.md` (on GitHub) |

     The reviewer checks the line numbers when the README changes. If the `crash-points` row is ever removed, the "Survives a crash" card drops the number and says "at each tested stage of blue-green and stop-first deploys" (not "every stage", which no source states).
   - The Evidence links are a deliberate deviation: the mockup's cards have no links, but section 3.2 requires evidence. They are weight 600, underlined, 44 px tall, with the `ext` arrow for GitHub targets.
   - **Markup** (accessibility A3): `<ul class="features" role="list">` with six `<li>`. Each `<li>` holds the icon, an `<h3>` title, the text `<p>` and the Evidence link. Only the Evidence link is focusable. Tests check 6 `li` and 6 `h3` inside the list.
   - Icons are inline `<svg aria-hidden="true">` using `stroke="currentColor"`, with the colour from CSS (`--accent`), so they stay visible in forced colours. No `style=`.
   - Cards hold no images, so cards in a row may share a height without the old stretching problem.
8. **Section 6:**
   - The copy may only use README "works today" claims. "Deploy from an image, watch each stage live, and see every service's true state, including unknown" is fine. **"The page tells you what happened and what to do next" is not allowed:** that is the `DeployFailed` wireframe, which is not built yet.
   - The services screenshot keeps its caption and the Revision 3 claim sentence ("Every service shows its true state, including unknown") on the page.
   - "All features →" goes to `/features/`, is weight 600 and underlined, and is 44 px tall.
9. **Section 7 (wireframes):** see R4-8.
10. **Pre-release band:**
    - The label "Pre-release" (mono, amber, `--fs-small`, upper case through CSS only, so screen readers read the word, not the letters) is a `<p>` before the h2.
    - The h2 is "Not ready for your production server yet."
    - The text is "There is no install script yet. The first usable release comes with milestone {early.id}: {early.title}." It is built from `status.json`'s `early_usable` milestone; the mockup's hand-typed feature list is not used.
    - The links are "See the roadmap" (`/roadmap/#status`, a secondary button with a `--border` outline) and "Build from source (contributors only)" (`/contributing/`, a weight-600 underlined link). Both are at least 44 px tall.
    - **The background is solid `--surface-2`.** The mockup's `linear-gradient` is not used, because axe reports text over a gradient as "incomplete" for colour contrast, and section 3.4 fails the build on that.
11. **The deploy-live claim on Home.** Revision 3 put the stage list beside the hero as the page text that carries the hero's claim (accessibility R1). With the list moved to Features, the hero's claim on Home is carried by the "Blue-green deploys" card ("Traffic moves to the new version only after its health check passes.") together with the caption. The Revision 3 views table is updated: `deploy-live` on Home is carried by the Blue-green card, and the stage list goes with Features. `phone-deploy` is no longer used on Home; it stays on Features. Accessibility re-reviews this mapping.

**Layout at every width** (the mockup has no phone render, so this text is the spec below 1440 px). Breakpoints: `30rem` (480 px), `40rem` (640 px), `48rem` (768 px) and `64rem` (1024 px). Grids use explicit column counts per breakpoint, **never `auto-fit`**: at 820 px the mockup's `auto-fit` band breaks into 3 + 1, and its `minmax(420px, 1fr)` wireframe grid overflows at 390.

| Part | ≥ 64rem | 48–64rem | 30–48rem | < 30rem (390, 320) |
|---|---|---|---|---|
| Gutter, section gap | 2rem; 6rem | 2rem; 4.5rem | 1.5rem; 3.5rem | 1rem; 3.5rem |
| Hero | centred; padding-top 6rem; h1 one line per sentence at 1440 (R4-5) | centred; padding-top 4.5rem | centred; padding-top 3.5rem | centred; padding-top 2.5rem; h1 28.8 px, each sentence at most 2 lines |
| CTAs | side by side, centred | side by side | side by side | **stacked**, each full width, 48 px tall, 0.75rem apart, primary first |
| Hero figure | ≤ 50rem, centred | ≤ 50rem | full width | full width; the frame's path text truncates with an ellipsis (it is `aria-hidden`), the "Demo data" badge stays |
| Number band | 4 columns, one row | 2 × 2 | 2 × 2 | 1 column (4 rows) |
| Feature cards | 3 columns (2 rows of 3) | 2 columns | 1 column | 1 column; card padding 1.25rem instead of 1.75rem |
| Section 6 split | 2 columns, `minmax(0, 5fr) minmax(0, 7fr)`, gap 3rem, text first; image fills its column (about 40rem) | stacked: text, then image at full width | stacked | stacked |
| Wireframes | overview full width; the other two in `repeat(2, minmax(0, 1fr))`, `align-items: start` | overview full width; the other two stacked | stacked | stacked; frame padding 0.75rem |
| Pre-release band | text and the two links side by side | side by side | stacked: text, then links | stacked; links full width, "See the roadmap" first |
| Footer | one row | one row, wrapping | stacked | stacked |

- **Unequal wireframe heights:** `servers` is 1440 × 1261 and `deploy-failed` 1440 × 1000, so the pair has unequal heights. With `align-items: start`, each frame is as tall as its own image and caption, and the shorter one ends early. That is accepted and listed in R4-12, and is better than stretching an empty frame.
- No horizontal scroll at any width or at 400% zoom, except inside table regions and code blocks (unchanged rule).

**R4-8. "Where it's going": the three wireframes.**
- **Content.** From `docs/wireframes/`: `Main.png`, `DeployFailed.png` and `Servers.png`. They are approved designs for the target product, drawn in grey on purpose (their README). No other wireframe is added without a plan revision.

  | id | Title | Text | Phase label (amber, mono) | `phase_refs` |
  |---|---|---|---|---|
  | `overview` | Overview | Every server and service on one screen, with what needs attention first. | "Not built yet · Phase 1 to 2 · multi-server is Phase 2" | `Phase 1`, `Phase 2` |
  | `deploy-failed` | A failed deploy explains itself | The log, the likely cause and the fix, next to proof that your app kept serving. | "Not built yet · Git builds: Phase 1 (M5) · AI help: Phase 3" | `M5`, `Phase 3` |
  | `servers` | Add more servers | A small agent dials out from each server, so nothing new is exposed to the internet. | "Not built yet · Phase 2" | `Phase 2` |

- **Wording rules:**
  1. The section starts with the badge "Design preview · the target product, not built yet" (amber, dashed amber border, `--fs-small`, so at least 14 px). It is real text, not `aria-hidden`, and it sits before the h2 "Where it's going." in the DOM.
  2. The intro is fixed: "These are the approved wireframes for the finished product: layout and flows, drawn in grey before the visual design. Each one says which phase brings it. **Names and numbers in them are placeholders, not measurements.** What works today is shown above."
     - The last-but-one sentence is required. The wireframes show invented figures, such as "52 MB RAM · 0.3% CPU" in the sidebar, which differ from the measured 54 MB and 0.00%. They also show a placeholder enrolment token and an install command for a feature that does not exist.
  3. **Every figure carries its own "Not built yet" and a phase label** in its `<figcaption>`, so a figure found alone (by a screen reader's figure navigation, or a search snippet) is still honest. The mockup shows only the phase per figure; adding "Not built yet ·" in front of it is a deliberate, required deviation.
  4. **Alt text starts with "Design preview of"** (changed in PR #28 review, accessibility): "Not built yet" is carried by the caption and the section badge, not the alt. It describes the layout, says the data shown is placeholder data (it contains the word "placeholder"), and never quotes the placeholder numbers or the token. It follows the Revision 3 alt rules (not empty, no "screenshot", ≤ 250 characters, unique on the page, not equal to the caption). Example for `overview`: "Design preview of the overview page: three servers, a needs-attention banner for a failed deploy, a services table and recent activity, all with placeholder data." The figcaption stays as well. The wireframes contain images of text; that is acceptable here, because each is an illustration of a design whose particular presentation is the point (WCAG 1.4.5), and nothing in them is needed to use the site.
  5. **Within `wireframes.json` (every field) and every wireframe `<figcaption>`**, the text never says "available", "works", "today" or "now", and never contains a tick (✓, ✔, ☑). This rule does not apply to the fixed section intro, which says "What works today is shown above." Gate 13 item 4 checks it.
  6. A wireframe is never inside `figure.screen`, never carries the "Demo data" badge or sentence, and a screenshot is never inside `figure.wireframe`.
  7. A phase label may name only phases and milestones that are not done: each `phase_refs` milestone id must be in `status.json` and not done, and each "Phase N" must match the start of a heading in `docs/roadmap.md` with `^## Phase N\b` (so "Phase 1" does not match "Phase 10", and a mention in body text does not count). A label that only says "Phase 1" is not allowed, because Phase 1 is partly built; the overview label names Phase 2 for the part that makes it a target.
  8. The section ends with "The full roadmap →" (`/roadmap/`, 44 px).
- **Markup.** `<figure class="wireframe">` inside a dashed `--line-dashed` frame on `--surface`, with padding and `--r-xl`. Inside it, an `<img>` with `width`, `height`, `alt`, `loading="lazy"` and `decoding="async"` (or a `<picture>` with one `srcset`), then a `<figcaption>` with a `<strong>` title, the text, and the amber mono phase label at `--fs-small` (at least 14 px). The frame is a real dashed `border`, so it stays in forced colours. The layout is the overview at full container width, then the other two in `repeat(2, minmax(0, 1fr))` with `align-items: start` at 64rem and up, stacked below (see "Layout at every width" in R4-7).
- **The wireframes are light-grey images on a dark page.** That is intended: it makes them look different from the dark, real screenshots, which supports the honesty rule. In forced colours they stay as they are, and the frames keep borders.

**R4-9. Features, Benchmarks, docs and the other pages in the same system.**
- **Features** (`features/index.astro`):
  - A page header with the h1 "Features" (`--fs-h1`) and a lead.
  - **"Works today (M1 to M3a)"** as split rows: the claim text (h3 plus sentence) on the left, and the screenshot in its frame on the right; stacked on phones, text first. **The stage list moves here,** beside the `deploy-live` figure, with its caption and the health-check sentence; gate 10b is unchanged. The other README items go in a card grid with no images. `new-service` stays the one eager image. Images are unchanged (430.4 KB).
  - **"Planned"**, grouped by phase, as compact cards. Each carries the amber dashed text tag "Planned" (a text tag, never a tick, as section 3.2 says).
  - **"Built with AI, led by a human"** (moved from Home): the pipeline as a wrapping row of numbered steps, then the four bullets and the GitHub links. The hook sentence from section 1 opens it.
  - **"What's next"** (moved from Home): from `status.json`, linking to `/roadmap/#status`.
  - The link to `/docs/features/`.
- **Benchmarks:**
  - A page header and Method as prose at `--prose` width, with `--muted` for secondary text.
  - **Tables in the new look:** `th` in `--muted` at `--fs-small` weight 600, row rules in `--line`, numbers in `--text` weight 600 with `font-variant-numeric: tabular-nums`, a region outline in `--border` (it marks a scrolling, focusable area, so it is a boundary that matters), and `--r-lg` corners.
  - **The sticky-column rules from Step 5 are kept exactly:**
    - `--first-col: 7rem` below 37.5rem;
    - an opaque `--surface` background on the sticky cell;
    - `scroll-padding-inline-start`;
    - the "Scroll sideways for more columns" cue;
    - `min-width` on `.bench` tables;
    - native table `display`;
    - the row-height (< 250 px) and label checks.
  - The "Not measured yet" callout uses an amber left border and an amber label on `--surface`.
  - Table A gains the `crash-points` row.
- **Docs pages** (`docs/[...slug].astro`, `/security/`, `/contributing/`, `/docs/`):
  - the new header, footer and tokens;
  - prose at `--prose` width and `1.0625rem`/1.7;
  - h2 with `--space-8` above it;
  - links in `--accent`, always underlined in prose;
  - the sidebar in `--muted` with `aria-current` in `--text` and a 2 px accent bar;
  - "On this page" in a `--surface` card.
  - **Code blocks:** `--surface-2`, a 1 px `--line` border, `--r-md`, `--font-mono` at 0.875rem, `tabindex="0"` (as now), and a horizontal scroll inside the block only. Inline `code` gets a `--surface-2` chip.
  - Tables use the same `TableRegion` look as Benchmarks.
- **Roadmap, 404 and the styleguide:** same header, footer and tokens. The Roadmap status block becomes a `--surface` card with the phase, "done" and "next" in two columns. The roadmap SVG keeps its solid light panel (section 3.2). The styleguide shows every new component (buttons, the band, the feature card, both frame types, the wireframe figure, the badge, the pill and the header link) and drops the meter and chips.

**R4-10. Wireframe assets.**
- **Location:** `site/public/wireframes/<id>-<width>.webp` plus `site/public/wireframes/manifest.json`. They are separate from `public/screens/`, because they are not screenshots.
- **Pipeline: the same encoder as the screens, but run by hand.**
  - A new script, `site/scripts/wireframes.mjs` (`npm run wireframes`), launches the Chromium that Playwright already installs in `site/` (no new dependency).
  - It follows the screens encoder in `web/e2e/screens.capture.ts` (l.302–330) as its pattern: the page is `about:blank`; the PNG **bytes** are passed in (not a `file://` URL, which taints the canvas and makes `toBlob` fail); the page decodes them with `createImageBitmap`, draws them on a `<canvas>` at each target width with `imageSmoothingEnabled = true` and `imageSmoothingQuality = 'high'`, and exports with `toBlob('image/webp', q)`, starting at 0.8 and stepping down by 0.05 until the file is under its cap, never below 0.4 (the same loop and floor as the screens encoder). Below 0.4 it fails with the screens encoder's message (raise the cap with a written reason instead of making the text unreadable), and the quality chosen for each file is written to the step A5 record (F-B).
  - It rewrites the RIFF container without `ICCP`, `EXIF` and `XMP `, using a small `node:`-only helper, `site/scripts/webp.mjs`. The site cannot import from `web/`, so this is a copy of the screens rewrite; the unit tests are shared in spirit and written fresh.
  - It **never upscales**: a target width larger than the source is dropped, and the largest file is at most the source width.
  - It writes the manifest. Unlike screenshots, the input is a committed PNG and no fonts are involved, so a local run is allowed (the screens' "CI artifact only" rule exists because of font rendering).
- **Widths:**
  - `overview`, shown at the full width inside its frame (at most about 70rem, 1,120 CSS px): 720 w and 1440 w, `sizes="(min-width: 75rem) 70rem, 100vw"`.
  - `deploy-failed` and `servers`, shown at up to about 34rem in the two-column grid (64rem and up) and at full width below: 540 w and 1080 w, `sizes="(min-width: 64rem) 34rem, 100vw"`.
  - The sources are 1440 px wide (`servers` 1440 × 1261, `deploy-failed` 1440 × 1000). Step R4-A2 records all three. If a source is narrower than its 2x width, the largest file is the source width, and that is recorded.
- **Per-file caps (raw bytes):** 1440 w ≤ **55 KB** (tightened from 60 KB at footprint's condition F-A, so the caps add up to under 300 KB); 1080 w ≤ 40 KB; 720 w ≤ 30 KB; 540 w ≤ 20 KB. All wireframe files together: ≤ 250 KB in `dist`. Quality is tuned in R4-A2. A cap is raised with a written reason rather than making text unreadable (the Revision 3 rule).
- **Manifest (strict schema; unknown keys fail):**
  - top level: `{ "entries": [...] }`;
  - each entry: `id` (`^[a-z0-9-]+$`), `source` (one of the three allowlisted paths under `docs/wireframes/`), `source_blob` (the 40-hex git blob hash of the source PNG), and `files` (`name` matching `^<id>-\d+\.webp$`, `width`, `height`, `bytes`).
- **Gate 10 does not cover wireframes.** Gate 10 reads only `public/screens/`, and its rules (CI capture, route allowlist, Demo data caption) do not apply to a design. Wireframes get their own gate, gate 13, below. They are listed in their own manifest and in `site/src/data/wireframes.json`, never in `screens.json`.
- **Gate 13, "wireframes"** (`gates.mjs`, `node:` built-ins only):
  1. The manifest passes the schema. Every `source` is in the **code-owned allowlist of three paths** in `gates.mjs`.
  2. **Freshness.** `source_blob` equals the git blob hash of the current source file. The gate computes `sha1("blob <len>\0" + bytes)` with `node:crypto`, so it needs no git binary. A mismatch fails with "wireframes are stale: run npm run wireframes". So when `tools/export.sh` changes a PNG, the site build says so.
  3. **Files.** Every file under `public/wireframes/` except the manifest is listed, and every listed file exists. Each file has the WebP magic, only the allowed chunks (as gate 10), and real dimensions equal to the manifest's. The widths are allowed ones, and the caps hold.
  4. **Data.** `wireframes.json` has exactly the manifest's ids. Each entry has exactly `title`, `text`, `alt`, `phase_label` and `phase_refs`. The alt rules are R4-8 rule 4 (starts "Design preview of", contains "placeholder" (changed in PR #28 review, accessibility)). `phase_label` starts with "Not built yet · ", and every `phase_refs` item passes R4-8 rule 7 (it reads `src/data/status.json` and `docs/roadmap.md` as text; phases match `^## Phase N\b`). **No field contains "available", "works", "today" or "now" as a whole word (case-insensitive), or a tick character** (R4-8 rule 5).
  5. **Built pages** (when `dist` is given): every `<img>` or `<source>` that names `/wireframes/` sits inside a `<figure class="wireframe">`. That figure's `<figcaption>` contains "Not built yet" and its entry's `phase_label`, contains none of the banned words or ticks of rule 5, and does not contain "Demo data". The `<img>` alt starts with "Design preview of" (changed in PR #28 review, accessibility). The figure sits after the badge text "Design preview · the target product, not built yet" within the same `<section>`. Wireframe images appear only on `/` (and on `/styleguide/` in test builds). No `figure.wireframe` holds a `/screens/` image. Every wireframe `<img>` is `loading="lazy"`.
  - **Gate 5 (`--dist-only`, run again in the deploy job)** extends its WebP chunk check from `dist/screens/` to `dist/wireframes/`.
  - **Fixtures:** one failing fixture each for a stale source hash, an unknown manifest key, a stray file, an EXIF chunk, a caption without "Not built yet", a missing phase label, a done milestone in `phase_refs`, "Phase 1" matched only by a "Phase 10" heading or by body text, "works today" in a `text` field, a tick in a figcaption, an alt that does not start with "Design preview of", a wireframe outside `figure.wireframe`, a wireframe on another page, and an eager wireframe.
- **~~R4-A puts the files live before any page links them.~~ Superseded (one PR, 2026-11-29):** R4-A and R4-B now ship as one PR, so no deploy serves the files without a page that shows them. The designs are in any case public as PNGs on GitHub in `docs/wireframes/`, and nothing in them is secret (R4 security notes).
- **Footprint decision (2026-11-29, F-B fix).** `servers` is the tallest source (1440 × 1261), and its 1080 w file does not fit 40 KB at any quality of at least 0.4 (40,890 B at 0.4, 44,056 B at 0.5, 46,886 B at 0.6). Footprint approved these exact caps in raw bytes, enforced by gates 11 and 13: `overview-1440` 55,000; `overview-720` 30,000; `deploy-failed-1080` 40,000; `deploy-failed-540` 20,000; `servers-1080` **48,000** (a per-id override); `servers-540` 20,000. The per-file quality floor for wireframes is **0.5** (the encoder's tooling floor stays 0.4; the wireframe script uses 0.5), so no file is made less readable than 0.5. The total cap stays 250,000 B and the Home image ceiling stays 300,000 B. `servers` keeps the widths 540 and 1080 (no 720 w file). Home's `services` screenshot offers only its 800 w files in `srcset` (with `sizes` of about 34rem); the 1600 w files stay on Features. Gate 11 counts the largest candidate, so the `services` worst case on Home is about 29 KB. Expected Home worst case: about 259 to 262 KB; over 290 KB stops the work.
- **Gate 11 (`page-weight.mjs`) counts wireframes.**
  - Images under `/wireframes/` are added to the image worst case for each `<picture>` or `<img>` (raw bytes, largest candidate).
  - They count as lazy, so they are left out of first-view bytes and requests.
  - The per-file caps and the 250 KB total above are checked.
  - A wireframe on any page but Home (or the test-only styleguide) fails.
- **Home image budget.** This is honestly over 190 KB. **Footprint approved 300 KB in review round 1, with conditions F-A to F-D.**

  | Image | Worst case (raw) |
  |---|---|
  | `deploy-live` hero, eager (heavier theme: light, the print source) | 89.7 KB (measured) |
  | `services`, lazy | 70.8 KB (measured) |
  | `overview` 1440 w, lazy | ≤ 55 KB (cap) |
  | `deploy-failed` 1080 w, lazy | ≤ 40 KB (cap) |
  | `servers` 1080 w, lazy | ≤ 40 KB (cap) |
  | **Total** | **≤ 295.5 KB at the caps; expected about 260–280 KB** |

  - **Decision: the Home image ceiling goes from 190 KB to 300 KB worst case** (full scroll).
  - **F-B.** Step A5 records the measured size of each of the six wireframe files and the Home total. If the Home total is over 290 KB, or a file fits its cap only with unreadable text, it goes back to footprint before R4-B. No further raise of this ceiling without a written reason and footprint sign-off. The **first view is unchanged:** one eager image ≤ 120 KB, about 125 KB in total, and **4 requests** (HTML, CSS, favicon and the hero), under the ceiling of 5. Inline SVG icons add no requests.
  - **Rationale:** the extra bytes are all lazy and below the fold, and the site is not the product, so idle RAM and CPU on a user's server do not change. Features' ceiling is already 700 KB.
  - **Fallbacks, if F-B sends it back:** first, `services` drops to its 800 w file only (it is shown at about 40rem at most, so 800 w is about 1x to 2x there): about −42 KB (70.8 → 28.7). If that is not enough, each wireframe goes to one width only (`overview` 1080 w, the others 720 w), which gives about 89.7 + 28.7 + 3 × about 25 ≈ 190 KB. The cost is softer images on 2x desktop screens.
  - **F-C. Chromium lazy loading, stated honestly.** Chromium starts loading lazy images within a distance of the viewport (the styleguide fix measured 3,000 px). On Home, the `services` image may load with the first view on some screens. **The budget is defined by attributes**, as in Revision 3, and the page-weight summary says so in one line under its table. The 320 px check changes to: "the eager image is the only image without `loading="lazy"`, and no image farther than 3,000 px below the first viewport loads before scrolling". Gate 11's code comment keeps the 3,000 px note.

**R4-11. Tests that change.**
- **`home.spec.ts` (rewritten; it still runs only in desktop, phone and phone-320):**
  - **The h1 at 320 px and at 400% zoom** (phone-320 and zoom-400; the h1 test adds the `zoom-400` project to its list): each `.h1-line` takes at most 2 lines (its height ÷ line height, rounded), so the h1 has at most 4 lines, which accessibility accepted. The h1 is at least 28 px. This replaces "the h1 fits in two lines": the new copy is two sentences, and at 320 px with Linux fonts each sentence needs two lines at a readable size. At desktop width, each `.h1-line` takes at most 2 lines. One line per sentence at 1440 px is checked on macOS by the visual review and the drift pin's recorded size (R4-5, R4-12); CI does not assert it, because its Linux fonts are wider.
  - **"h1 > h2 > h3 at every width"** stays (desktop, phone-320 and zoom-400, on Home and Features).
  - **Order:** the DOM order and the vertical positions follow R4-7: the pill, h1, lead and CTAs, then the hero figure, then the band, then the h2s "Built for the small box.", "One screen for every service.", "Where it's going." and "Not ready for your production server yet.", then the footer. The h1 and lead come before the hero image at every width (the Revision 3 rule).
  - **Band:** `ul.band[role=list]` with 4 `li`; each `li` contains a `strong.stat` followed by its label in the same `<p>`. Each figure equals its derived value (`src/lib/benchmarks.ts`). The `zero-downtime` label contains "blue-green", and the `crash-points` label contains "blue-green and stop-first". The source line has `<time>` elements, one phrase per row from the fixed map, and a link to `/benchmarks/#table-a`. Nothing in the band is focusable except that link.
  - **Feature grid:** `ul.features[role=list]` with 6 `li` and 6 `h3`; the texts equal the R4-7 table; 6 unique Evidence names matching `^Evidence for .+: .+`; the number in "Survives a crash" equals the `crash-points` value; the lead text "Everything in this section works today."
  - **Wireframes:** 3 `figure.wireframe`, each with a visible "Not built yet" and its `phase_label` from `wireframes.json`, an alt starting "Design preview of" (changed in PR #28 review, accessibility), and `loading="lazy"`. The section badge text is visible before the h2. No "Demo data" text inside any `figure.wireframe`. Badge and phase labels compute to at least 14 px.
  - **Layout at every width** (R4-7 table), in desktop, phone and phone-320: the band has 4 items in one row at desktop, 1 column at 320; the feature grid has 3 columns at desktop and 1 at 320; the CTAs are stacked at 320; no element's right edge is past the viewport.
  - **Band:** text from `status.json`'s early-usable milestone, plus links to `/roadmap/#status` and `/contributing/`.
  - **Removed elements:** zero `.chips`, `.meter`, `.stages` and `.callout` on Home.
  - **Images:** exactly one eager image; no `[style]`; the lazy-distance check (R4-10).
  - The meter, chip, eight-card and callout tests are deleted.
- **Stage-list tests** move to the Features block of `home.spec.ts`: 8 stages, "step 1: " hidden text, the figure named by its caption, and the stage list before the `deploy-live` image when stacked.
- **Features:** the existing tests stay (Planned tags, six figures, one eager image), plus the "Built with AI" pipeline list and "What's next" with M3b first (moved from Home).
- **Benchmarks:** the existing tests stay. Table A expects one more row (`crash-points`). The row-height (< 250 px) and label checks still apply to it.
- **`contrast.test.mjs` (rewritten):**
  - It parses the dark `:root` and the `@media print` block; there is no light block.
  - Text tokens (`--text`, `--muted`, `--faint`, `--accent`, `--amber`, every `--prism-*`) must be ≥ 4.5:1 on `--bg`, `--surface` and `--surface-2`.
  - `--on-accent` on `--accent` must be ≥ 4.5:1.
  - `--border` and `--focus` must be ≥ 3:1 on every surface.
  - The print block must pass the same rules on its own surfaces.
  - `--line`, `--line-frame`, `--line-2` and `--line-dashed` are decorative and not tested, but a test asserts that the `<summary>`, `.table-region`, `.btn-secondary` and header GitHub button rules use `--border`, never a decorative token.
  - The `prefers-contrast: more` block sets `--muted`, `--faint`, `--accent-ink` and `--amber-ink` to `--text`, and its `--border` (`#8A9BB0`) is ≥ 3:1 on every surface.
  - **Motion text test:** no `transition` or `animation` declaration in the built CSS outside `@media (prefers-reduced-motion: no-preference)`.
  - **Large text:** the h1's accent line and the stats are large, but they are held to 4.5:1 anyway (they pass at about 10:1), so there is no separate 3:1 list to keep in sync.
  - **The og.html token-match test is replaced** by a pin test: the dark values equal the R4-4 table, written in the test. `og.png` keeps its own palette, which is out of scope.
  - The Prism "used and defined" test is unchanged.
- **Axe:** harness unchanged; zero violations; "incomplete" colour contrast still fails. The solid band background (R4-7 rule 10) is there for this reason.
- **Playwright projects:** `dark` and `light` are removed (R4-3), leaving 9 projects. The `runsIn` subset for generated doc pages loses `dark` and `light`. Accessibility signs off on that, because the site has one theme and `desktop` covers it.
- **`structure.spec.ts`:**
  - **colour scheme:** on Home, the body background is `#0A0C0F` under `colorScheme: 'light'` and under `'no-preference'`; the `<meta name="color-scheme">` is `dark`;
  - **screenshot markup:** every `figure.screen` has its default `<img>` pointing at a `-dark-` file, and every light file appears only in a `<source media="print">`;
  - **header at phone-320 and zoom-400:** the header's `scrollWidth` is not larger than its `clientWidth`; the "Pre-release" link is visible without opening the menu and is at least 44 × 44 px; the boxes of the logo, the link and the "Menu" summary do not overlap; the tab order is logo, "Pre-release", "Menu";
  - **targets:** the new targets from R4-5 are added to the bounding-box list.
- **Forced colours on Home** (a new test in the `forced-colors` project, Home only): each band `li`, one feature card, one wireframe frame (dashed), the hero frame, `.btn-primary` and `.btn-secondary` have a computed border (or outline) with a width above 0 and a style other than `none`; the pill dot and the header dot have a non-zero border width; a focused button shows an `outline`, not a box-shadow.
- **`styleguide.test.mjs` and `styleguide.spec.ts`:** updated component list (R4-9); the lazy-distance assertion is kept.
- **Unit tests:** gate 13 and the gate 5 and gate 11 extensions (R4-10), and `webp.mjs` (chunk rewrite: drops ICCP, EXIF and XMP, keeps VP8, VP8L, VP8X and ALPH, fixes the RIFF size).

**R4-12. Design review (new).**
- **When it is required (mechanical trigger):** before merging any PR that changes a file under `site/src/styles/**`, `site/src/components/**`, `site/src/layouts/**` or `site/src/pages/**`, starting with R4-B. The reviewer checks the PR's file list; content-only edits to those paths still trigger it.
- **Shots.** Full page, of the new version only (maintainer decision, 2026-11-29: no "before" set), of **Home, Features, Benchmarks, Roadmap and `/docs/architecture/`**, at **1440 × 900, 820 × 1180 (mid width) and 390 × 844**: 5 pages × 3 widths = 15 images. Plus these accessibility shots of Home: **320 px**, **200% zoom** (640 × 400 at scale 2), **forced colours** (desktop), and **keyboard focus** (desktop, with focus on the GitHub button, a primary CTA, a card's Evidence link and the band's source link, one shot each).
  - Taken with a new local script, `site/scripts/shots.mjs` (`npm run shots -- <base-url> <out-dir>`), which uses Playwright (already a dependency) against `serve.mjs`. The shots are of a build of the PR head.
  - **Primary set on macOS** (the system font is close to Inter). **Plus a Linux set** of Home at 1440 and 390, from the official Playwright image, to show the fallback font.
  - The script is not part of `npm test` or CI, so it costs no CI time.
- **Where they go: always** pushed to a throwaway branch `design-shots/pr-<N>` (never merged, deleted after merge), so that every reviewer can open them, and linked from a PR comment, one link per image with its page and width in the link text. They are never committed to `main`.
- **Automated drift pin** (a new Playwright test, `design.spec.ts`, desktop project only, so it adds a handful of tests to CI). On Home at 1280 × 800 (the desktop project's size) and at 1440 × 900 (set in the test):
  - the hero h1's computed `font-size` equals `--fs-hero`'s maximum (76 px, or the value R4-5 records after step B3);
  - an h2's computed `font-size` is 44 px;
  - the `main` content box is at most 1,200 px wide;
  - the hero figure is at most 800 px wide (plus its frame);
  - the band's 4 items share one row (same `top`);
  - the feature grid has 3 columns (3 distinct `left` values among the cards);
  - the section 6 split has 2 columns.
  It reads computed values, not pixels, so fonts do not make it flaky.
- **Two review passes, and both must approve:**
  1. **accessibility** (required): the usual pass, plus contrast in context, focus visibility on the new buttons and cards, the wireframe wording, reading order at 390 and 320, the forced-colours and 200% shots. **An accessibility fix never needs the deviation list, and the accessibility pass wins any tie with the visual pass.**
  2. **Visual quality**, by the `reviewer`, with `docs/design/` (the mockup source and the 1440 render) next to the "after" shots at 1440, and the R4-7 "Layout at every width" table next to the 820, 390 and 320 shots. It checks:
     - section order;
     - the type scale and weights;
     - the spacing rhythm;
     - colours used only as R4-1 says;
     - alignment and the container width;
     - frames, glow and dashed styling;
     - the header and footer;
     - the mid-width and phone layouts.

     **Drift is a REVISE.** Drift is defined at the top of this revision: a difference from an R4 value or rule, or, where R4 is silent, from the mockup's composition. The maintainer sees the same shots and may overrule either way.
  - **"Ugly even if it matches" checklist** (also a REVISE, at any of the three widths):
    - a heading line that holds a single word;
    - a grid row with uneven heights that leaves an empty-looking frame (except the accepted wireframe pair, below), or a lone item in a last row;
    - prose lines longer than about 75 characters;
    - targets or text crowded against each other (less than `--space-2` between targets, or text touching a frame edge);
    - anything that scrolls sideways outside a table or code block;
    - images visibly upscaled or soft at 1x.
- **Differences this revision prescribes** (listed so reviewers need not search; they are not drift):
  1. the header "Pre-release" link (R4-6);
  2. Demo data captions under screenshots (R4-7 rule 5);
  3. Evidence links in feature cards (R4-7 rule 7);
  4. the hero image at most 800 CSS px wide (R4-7 rule 5);
  5. the kept logo (R4-6);
  6. "Not built yet ·" in front of each wireframe's phase, and alt texts starting "Design preview of" (R4-8; changed in PR #28 review);
  7. `--faint` lightened to `#7D8896` (R4-4);
  8. a solid band background instead of a gradient (R4-7 rule 10);
  9. the corrected leads and card texts: "built to run on", not "fits"; the section 5 lead; the six card texts; the section 6 copy; the band labels with "blue-green"; the source line; the section 7 intro; the band text from `status.json` (R4-7, R4-8);
  10. system fonts instead of Inter and JetBrains Mono (R4-2);
  11. the `ext` arrow on the GitHub button, and `--border` outlines on the secondary and GitHub buttons (R4-6);
  12. the h1 spanning the container, one line per sentence at 1440, instead of the mockup's 900 px measure; `text-wrap: balance`; non-breaking spaces in figures (R4-5);
  13. the unequal heights of the two wireframe frames, top-aligned (R4-7 layout);
  14. explicit grid columns instead of `auto-fit`, and the whole phone layout (R4-7 layout);
  15. the footer content of section 3.1 instead of the mockup's three links (R4-6);
  16. 14 px minimum for the badge and phase labels (R4-5);
  17. forced-colours borders and border-drawn dots, which look identical in normal colours (R4-4).

**R4-13. CI time** (footprint's rules from step 3 and step 4 stay: 2 shards, the 9-minute rule per job, `timeout-minutes: 10`, no retries, WebKit off on pull requests and on for `main`).
- **The longest WebKit-on shard is 6 m 08 s today.**
- Expected effect:
  - removing the `dark` and `light` projects cuts about 2/11 of the per-project tests;
  - the rewritten `home.spec.ts` has about the same number of tests as now;
  - the new wireframe tests run in the 3 `EXTRA` projects only;
  - the new header, forced-colours and drift-pin tests are a handful, each in one or a few projects;
  - gate 13 runs in the `build` job (milliseconds);
  - the shots script is not in CI.
- **Expected: equal or shorter.**
- **F-D.** R4-B records the `build` job and **both shard times** from its first CI run on the PR, and again from the first `main` run with WebKit on. It also checks that the 9 projects split evenly across the two shards (the shard times within about a minute of each other); if not, it records why. If a shard passes 7.5 minutes, the step 3 order applies: `runsIn` for layout-only tests first. A third shard needs footprint sign-off.

### Out of scope (Revision 4)
- Redrawing `og.png`/`og.html`, the favicon or the logo in the new palette (a follow-up; `og.png` keeps its own palette).
- A wider hero capture (for example 1,200 CSS px) or any change to the screenshot pipeline, its views or its allowlist.
- New wireframes, or editing the wireframe sources. The site shows the committed PNGs as they are.
- Web fonts (R4-2), a theme toggle, and a light theme (R4-3).
- Any JavaScript, animation beyond the existing reduced-motion rules, or third-party requests.
- Rendering `docs/wireframes/` as pages. Three images on Home are not a wireframes page; section 2's exclusion stands.

### Security notes (Revision 4)
- **No CSP change** (system fonts) and no new third-party request. `img-src 'self'` covers `/wireframes/`.
- **New inputs:** three committed PNGs from `docs/wireframes/`. They are re-encoded through a canvas, which drops metadata. Gate 13 rejects metadata chunks and any file not listed, and gate 5 re-checks the files in the deploy job.
- The wireframes contain placeholder secrets by design ("sd_enroll_7Q2K…X9", a `curl | sh` line). They are not real, and the intro and the alt rules forbid quoting them.
- **CODEOWNERS** adds `/site/public/wireframes/`, `/site/src/data/wireframes.json`, `/site/scripts/wireframes.mjs` and `/site/scripts/webp.mjs`. CODEOWNERS is not a control today (Step 6 review fixes, D1), so the gates are what hold.
- **The security review is not required**, because the CSP and fonts do not change (maintainer answer 3: system fonts).

### Footprint budget (Revision 4)
- **Product:** no change. `site/` is not embedded.
- **CSS:** one file, from 4.2 KB gzip to an expected 6–8 KB (ceiling 15 KB). **Web fonts:** 0 bytes.
- **Home without images:** HTML from 4.6 KB to an expected 6–7 KB gzip (inline icons about 1.2 KB raw), and the total non-image weight is about 15 KB (ceiling 80 KB).
- **Home images:** ceiling 190 → **300 KB** worst case (R4-10; approved by footprint with conditions F-A to F-D; caps sum to 295.5 KB). The first view is unchanged at about 125 KB and 4 requests.
- **Features:** unchanged (430.4 KB of images). **Benchmarks and docs:** no images added.
- **`dist` and repo:** 6 wireframe files, expected about 150–200 KB raw (cap 250 KB). Each refresh happens only when a source PNG changes.
- **CI:** R4-13.

### Steps (one PR)

**One PR (maintainer decision, 2026-11-29),** committed in logical steps (R4-A first, then B1 to B6). It was two PRs in the first approved text, so that the invisible part (encoder, gates, budget sign-off) could be reviewed alone. The live site must never show half a redesign: every merge to `main` deploys, so the whole look lands at once. The R4-A commits stay separate, so the reviewer can still read them alone.

**R4-A: "Site: wireframe assets and gates" (first commits of the PR; no visual change except one Benchmarks row).**
1. **A1.** P-R4 is met (`bfb9cd8`). Record the three source PNGs' pixel sizes.
2. **A2.** `site/scripts/webp.mjs` and `site/scripts/wireframes.mjs` (`npm run wireframes`); generate `public/wireframes/` and `manifest.json`; tune the quality to the caps; record the file sizes.
   - *Test:* `webp.mjs` unit tests; running it twice gives identical files on the same machine.
3. **A3.** `src/data/wireframes.json` (titles, texts, alt, phase labels and refs as in R4-8); gate 13; gate 5 extended; gate 11 extended, with the Home image ceiling set to 300 KB (approved by footprint, conditions F-A to F-D) and the 1440 w cap at 55 KB; fixtures; CODEOWNERS.
   - *Test:* `npm test` with every new fixture failing as designed; gates pass on the real build.
4. **A4.** The `crash-points` row in `benchmarks.json`, sourced from plan 0004 l.1158 as R4-7 rule 6 specifies (the label must be unique in the file, as gate 12 requires), shown in Table A. `leadingInteger()` and the band's source-line map in `src/lib/benchmarks.ts`, with unit tests (a value without a leading integer throws; a row id without a phrase throws).
   - *Test:* gate 12 unit test against the real file; the `benchmarks.ts` unit tests; `benchmarks.spec.ts` row count and row height.
5. **A5.** Record in this plan ("Revision 4, step A record"): the six wireframe files' sizes and chosen qualities, the Home image total (F-B: over 290 KB goes back to footprint), the gate times and the CI times.
- **Reviews:** reviewer; footprint (the F-B record); accessibility (alt text, captions and phase wording in `wireframes.json`, before they appear on a page).

**R4-B: "Site: Quiet dark redesign" (the rest of the PR).** It needs R4-A committed first and P-R4 met.
1. **B1. Tokens, type and global.**
   - Work: `tokens.css` (R4-4, dark plus print), the type scale and layout tokens (R4-5), `global.css` (reset, container, buttons, focus, skip link, header and footer base), `color-scheme: dark`, one `theme-color`, the `contrast.test.mjs` rewrite, and removing the `dark` and `light` Playwright projects plus the new light-emulation check.
   - *Test:* `npm test`, axe on every page (the old Home layout still renders in the new tokens inside this PR), and the gates.
2. **B2. Components.**
   - Work: `Header`/`Footer` (R4-6); `Screen` (window frame, dark-only plus print source, one full-size link); `FeatureCard`, `StatBand`, `WireframeFigure` and `PreviewBadge`; restyled `Callout`, `Evidence` and `TableRegion`; delete `Meter`, `Chip` and `Card`; update the styleguide and its tests.
   - *Test:* axe and structure on the styleguide in all projects; no `style=`.
3. **B3. Home** as R4-7 and R4-8, plus the `home.spec.ts` rewrite (R4-11).
   - Also: measure the h1 at 1440 on macOS and record the final `--fs-hero` maximum (R4-5); add `design.spec.ts` (the drift pin, R4-12) and the forced-colours Home test (R4-11).
   - *Test:* `home.spec.ts`, `design.spec.ts`, the forced-colours test, axe, page weight (≤ 300 KB images, 1 eager, ≤ 5 requests), gate 13 on the built page, and gate 10 captions.
4. **B4. Features and Benchmarks** (R4-9): the stage list, the AI section and "What's next" moved to Features; the table look; the moved tests.
   - *Test:* the Features and Benchmarks specs, including the sticky-column and row-height checks, in Linux fonts (the Playwright noble image) at phone-320 and zoom-400.
5. **B5. Docs, Roadmap, security, contributing and 404** (R4-9): prose width, code blocks, sidebar and the status card.
   - *Test:* `docs.spec.ts` (regions, focusable code, sidebar order, links), axe on the doc pages in their `runsIn` projects, and `docs-build.test.mjs`.
6. **B6. Design review pack and record.**
   - Work: `site/scripts/shots.mjs`; the 15 shots of the new version, the Linux set and the accessibility shots, pushed to `design-shots/pr-<N>` and linked from the PR (R4-12); a record in this plan of the CSS and HTML sizes, the page weight table, the CI times of the `build` job and both shards on the PR and on the first `main` run (F-D), and any drift fixed after the visual pass.
- **Reviews:** reviewer (honesty rules R4-7 and R4-8, **plus the visual-quality pass**), accessibility (**required**), footprint (CSS size, page weight, CI time). Security is not required (no CSP or font change).

### Test plan (Revision 4)
- **Unit:** gate 13 and its fixtures; gate 5 and gate 11 extensions; `webp.mjs`; the contrast and token-pin tests; gate 12 with the `crash-points` row.
- **Build gates:** 1–13, plus page weight with the new Home ceiling.
- **E2E (9 projects, WebKit off on pull requests):** axe and structure on every page, the rewritten `home.spec.ts`, and the Features, Benchmarks, docs and styleguide specs as in R4-11.
- **Manual:** the design review (R4-12). Add rows to `docs/accessibility/site-launch-checklist.md` for the redesign: VoiceOver on Home (wireframe figures are read with "Not built yet"), forced colours on Home (frames, badges, band), 200% text-only zoom at 320 px on Benchmarks, and print preview of Home (light print theme, light screenshots).
- **1 GB VPS:** not relevant; nothing runs on the user's server.

### Maintainer questions (Revision 4)
The next subsection, "Revision 4: maintainer answers", was added to this file in `bfb9cd8` and records answers to all three. P-R4 is resolved: the mockup source and its 1440 render are committed in `docs/design/` (`bfb9cd8`), and there is no phone render, so the phone layout is the R4-7 table.

### Revision 4: maintainer answers (2026-11-29)

1. **Light mode: dropped.** The site is dark only; print stays light (R4-3). This replaces answer Q7.
2. **Pre-release link in the header on every page: yes**, a small amber item linking to the roadmap status.
3. **Fonts: system fonts** (R4-2). No `@font-face`, CSP unchanged, no security review.

### Superseded by Revision 4

An implementer reads Revision 4 instead of these earlier passages (line numbers as of `bfb9cd8`):

| Where | What it said | Now |
|---|---|---|
| §2, l.31 | "a theme toggle (Q7)" as out of scope, with light following the system | still out of scope, and there is no light theme at all (R4-3) |
| §3.1, l.59 | the header status pill "Pre-release · Phase 1" | the header "Pre-release" link (R4-6); the full pill text is on Home only (R4-7 rule 1) |
| §3.2, l.82–105 | the Home outline: og.html h1, chips, deploy card, meter, status callout, eight cards, AI section, works today, what's next, closing line | R4-7 and R4-8 |
| §3.4, l.192–214 | the token table (og.html values, light column, `--accent2`, `--meter-*`), the contrast test for both themes, and the og.html token-match test | R4-4 and the R4-11 contrast and token-pin tests |
| §3.4, l.217 | og.html's radial glows and 40 px grid in the hero margins | one glow behind the hero screenshot only (R4-1, `--glow`); no grid |
| §3.4, l.219–221 | `color-scheme: dark light`; light under `prefers-color-scheme: light` | `color-scheme: dark`; print is the only light theme (R4-3) |
| §3.4, l.229 | the focus ring in `--accent2-text` | `--focus`, an `outline` (R4-4) |
| §3.4, l.233 | the target list naming the pill and the chips | the list minus the chips, plus the R4-5 targets |
| §3.4, l.243 | the component list (chip, card, stage list, meter, …) | R4-7 and R4-9 (chip, card and meter deleted; stage list on Features) |
| §3.4, l.248 | `theme-color` for both schemes | one `theme-color` (R4-3) |
| §4, Home images row | at most 190 KB worst case | at most 300 KB (R4-10) |
| Revision 3, views table | `deploy-live` carried on Home by the stage list; `phone-deploy` on Home | R4-7 rule 11 |

### Revision 4 review fixes (round 1, 2026-11-29)

Reviewer and accessibility said REVISE; footprint approved with conditions. Each fix is made in the R4 text above, so the R4 sections are the single spec; this list says where.

**Reviewer**
1. **Band "0":** the label is "failed requests in blue-green deploys under load, 3 of 3 runs", with the reason (stop-first deliberately serves 503s); a test asserts "blue-green". R4-7 rule 6, R4-11.
2. **"20 crash points":** "across blue-green and stop-first deploys" (9 + 11, research 05 l.68–89). Source is plan 0004 l.1158 (×3 runs); "prefer research 05" is dropped. The card's number comes from the row, or the card drops it. R4-7 rules 6 and 7, step A4.
3. **Card texts:** all six final texts with their README line or Evidence target are in a table; the rule is "README or the card's Evidence target". R4-7 rule 7.
4. **Band derivation:** `IDLE_RAM_MB` for RAM, the value unchanged for CPU, `leadingInteger()` for the other two; the source line is a fixed map from row id to phrase, with only dates from the data. R4-7 rule 6, step A4.
5. **Banned words:** limited to `wireframes.json` fields and figcaptions, in gate 13 item 4 and 5, with fixtures. R4-8 rule 5, R4-10.
6. **h1:** one line per sentence at 1440 (spanning the container, 76 px, stepping down to at least 68 px if needed and recorded); `text-wrap: balance`; measures for the hero lead (640 px) and section leads (560/640 px); non-breaking spaces in figures; listed in R4-12. R4-5.
7. **Drift:** defined once at the top of the revision (an R4 value or rule, or the mockup's composition where R4 is silent); the deviation list became "differences this revision prescribes"; `--line-frame` (`#1F252D`) added for frames. Top of R4, R4-4, R4-12.
8. **Phone layout:** a per-breakpoint table (explicit columns, never `auto-fit`; band 4 → 2×2 → 1; features 3 → 2 → 1; CTAs stacked below 30rem; section 6 split 5fr/7fr; wireframe pair 2 columns at 64rem, stacked below). R4-7 "Layout at every width".
9. **Header at 320:** logo and "Pre-release" on row 1, "Menu" on row 2, DOM order kept, no CSS `order`; the link is never in the menu; a phone-320 and zoom-400 test. R4-6, R4-11.
10. **Design review:** mechanical trigger on `styles`, `components`, `layouts` and `pages`; an 820 px width and the Roadmap page added; the `design.spec.ts` drift pin; an "ugly even if it matches" checklist; shots always on `design-shots/pr-<N>`. R4-12. (Later: one PR, and no "before" shots; see Steps.)
11. **Maintainer answers:** the R4-2 and R4-3 headings say decided; P-R4 is recorded as met, with no phone render. Top of R4, R4-2, R4-3, maintainer questions.
12. **Superseded list:** added above.
13. **Phase match:** `^## Phase N\b`. R4-8 rule 7, gate 13 item 4, with a "Phase 10" fixture.
14. **Encoder pattern:** `web/e2e/screens.capture.ts` l.302–330 named, with the bytes-on-`about:blank` rule (a `file://` URL taints the canvas), `createImageBitmap`, high smoothing and the 0.8 → 0.4 step-down. R4-10.
15. **Unequal wireframe heights:** `align-items: start`, accepted and listed. R4-7 layout, R4-8 markup, R4-12 item 13.
16. **Unlinked files live after R4-A:** accepted, because the PNGs are already public on GitHub. R4-10.

**Accessibility**
- A1. **Forced colours:** own borders on every band item and frame, border-drawn dots, real borders on buttons, `outline` focus rings, and an automated forced-colours test on Home. R4-4, R4-7 rule 6, R4-11.
- A2. **Wireframe alt** starts "Not built yet. Design preview of" and mentions placeholder data; the figcaption stays; the 1.4.5 note is added. R4-8 rule 4, gate 13.
- A3. **Markup:** the band is `ul[role=list]` > `li` > `p` with `strong` then label; the cards are `ul[role=list]` > `li` with `h3`; only links are focusable; tests count them. R4-7 rules 6 and 7, R4-11.
- A4. **Dark only:** what is lost and what light-preferring users still get; `<meta name="color-scheme" content="dark">`; a light theme as a follow-up on request; `prefers-contrast: more` uses only `--text` and a `#8A9BB0` border, through the `--accent-ink`/`--amber-ink` aliases. R4-3, R4-4, R4-11.
- A5. **44 px targets** for Evidence, band, AI-section and Planned links, added to the target test; the header test (as reviewer 9). R4-5, R4-11.
- A6. **h1 test** adds zoom-400; the 1.4.4 note on `rem` terms. R4-5, R4-11.
- A7. **Focus offset** kept on `.btn-primary`; frames with `overflow: hidden` hold nothing focusable. R4-4, R4-7 rule 5.
- A8. **Secondary and GitHub buttons** use `--border`. R4-4, R4-6, R4-11.
- A9. **Motion:** transitions only inside `prefers-reduced-motion: no-preference`; a CSS text test. R4-5, R4-11.
- A10. **14 px minimum** for the badge, phase labels, band label and Planned tag; 13 px for `aria-hidden` decoration only. R4-5, R4-8.
- A11. **Standalone links** are weight 600 and underlined. R4-5, R4-7.
- A12. **Accessibility shots** (320, 200%, forced colours, keyboard focus); the accessibility pass wins any tie and needs no list. R4-12.
- A13. **Colour-scheme checks** under `light`, `no-preference` and forced colours on Home; the dark 800 w capture is the default `<img>`, and light files appear only in `media="print"`, with a test. R4-3, R4-11.

**Footprint conditions**
- F-A. The 1440 w wireframe cap is 55 KB; the caps sum to 295.5 KB. R4-10.
- F-B. Step A5 records the six files and the Home total; over 290 KB or unreadable text goes back to footprint; no further raise without a written reason. R4-10, step A5.
- F-C. The 3,000 px lazy-distance note is kept, and the page-weight summary says the budget is by attributes. R4-10.
- F-D. Both shard times are recorded on the first PR run and the first `main` WebKit-on run; an even split across the 9 projects is checked; over 7.5 min means `runsIn` first, and a third shard needs sign-off. R4-13, step B6.
- The "services to 800 w (about −42 KB)" fallback is kept as the first fallback. R4-10.


### R4-A record (implementer, 2026-11-29)

- **A1. Source PNGs** (`docs/wireframes/`): `Main.png` (overview) 1440 × 1000; `DeployFailed.png` 1440 × 1000; `Servers.png` 1440 × 1261. All three are at least as wide as their 2x width, so no width was dropped.
- **A2. Measured files** (`npm run wireframes`, Chromium from `site/node_modules`; a second run gave byte-identical files):

| File | Size | Raw bytes | Cap | Quality chosen |
|---|---|---|---|---|
| `overview-720.webp` | 720 × 500 | 23,198 | 30,000 | 0.80 |
| `overview-1440.webp` | 1440 × 1000 | 53,600 | 55,000 | 0.70 |
| `deploy-failed-540.webp` | 540 × 375 | 13,704 | 20,000 | 0.80 |
| `deploy-failed-1080.webp` | 1080 × 750 | 39,422 | 40,000 | 0.80 |
| `servers-540.webp` | 540 × 473 | 18,938 | 20,000 | 0.80 |
| `servers-1080.webp` | 1080 × 946 | 47,588 | 48,000 | 0.65 |

  All six files together: **196,450 B** (cap 250,000). Deviation: footprint's note said to encode `servers-1080` at q0.6 (46,886 B); the step-down loop (0.8, 0.75, ... down to the 0.5 floor, first fit) chose 0.65, which fits the cap with better quality. Nothing is below the 0.5 floor.
- **A3.** `src/data/wireframes.json`, gate 13, gate 5 for `dist/wireframes/`, gate 11 (Home ceiling 300 KB, per-file caps with the `servers-1080` override, 250 KB total, Home only, eager/lazy by attributes, the summary line and the 3,000 px note), fixtures for every case named in R4-10, and CODEOWNERS.
  - One interpretation: R4-10 says wireframes "count as lazy". Gate 11 counts them by their attributes, like screenshots, so an eager wireframe counts as a second eager image and fails; gate 13 also fails it.
- **A4.** `crash-points` row (Table A, after `zero-downtime`): `match_label` "The kill -9 suite ×3", `match_value` "20", source plan 0004 l.1158 (unique in the file), anchor `revision-16-step-10-implementation-notes`, `commit` and `date` null. `leadingInteger()`, `BAND_SOURCE_PHRASES` and `bandSources()` in `src/lib/benchmarks.ts`, with unit tests.
- **A5. Home image total.** Projected from the built files: `deploy-live` hero 89.7 KB (eager, heavier theme) + `services` 800 w only (about 29 KB) + 53.6 + 39.4 + 47.6 = about 259 KB, under the 290 KB line of F-B. The real built total is recorded after the Home markup lands (see "R4-B record").

### R4-B record (implementer, 2026-11-29)

One PR with R4-A (maintainer decision). Commits: `c61980a` (R4-A), then the R4-B commits on `public-site-redesign`.

- **Home image total (F-B), measured from the built `dist`:** 258.9 KB worst case (`deploy-live` 89.7 + `services` 800 w only + `overview-1440` 53.6 + `deploy-failed-1080` 39.4 + `servers-1080` 47.6), under the 290 KB line and the 300 KB ceiling. The first view is unchanged: one eager image and 4 requests.
- **Page weight (gate 9):** CSS 6.2 KB gzip in one file (ceiling 15 KB); Home HTML 4.6 KB gzip, Home total 11.0 KB gzip; Features images unchanged at 430.4 KB.
- **The h1 at 1440 (R4-5), measured on macOS (system font, SF Pro) in Chromium:** 76 px (`--fs-hero` maximum, `4.75rem`), each sentence on one line. The same holds in the Playwright noble image (Linux fonts). So the clamp is not lowered, and `design.spec.ts` pins 76 px.
- **Deviations from the plan text:**
  1. Under forced colours Chromium keeps the author colour in `-webkit-text-fill-color` while it forces `color`, and axe reads the fill, so it reported every text as light on white. With the light theme gone this showed up in the `forced-colors` project. Fix: `:root { -webkit-text-fill-color: CanvasText; }` inside `@media (forced-colors: active)`. Real rendering was already black on white.
  2. The text-spacing test (WCAG 1.4.12) skips `aria-hidden` decoration, because the window frame's path is truncated with an ellipsis by design (R4-7).
  3. The stage dot is a ring (a real `border`) with a tick inside, not a filled disc, so that it survives forced colours.
  4. The band's dividers are `border-inline-end` and `border-block-end` on each item, with the outer top and left edges on the `<ul>`, so every item has a computed border.
  5. The styleguide fixtures use plain file names (`dark-800.webp`); the full-size link test matches that.
  6. The `design-shots` branch name is `design-shots/public-site-redesign` until a PR number exists; rename it to `design-shots/pr-<N>` when the PR is opened.
- **Tests (local):** `npm test` 193 passed; Playwright on all 9 projects (Chromium, forced colours, contrast, WebKit) 1585 passed, 0 failed; Playwright noble image (Linux fonts), desktop, phone-320 and zoom-400: 905 passed; gates 1-13 ok; page weight ok.

### Review fixes (round 1) (implementer, 2026-11-29)

PR #28, review round 1: footprint APPROVE; reviewer and accessibility REVISE. The fixes:

1. **Forced colours (accessibility wins the tie).** The `-webkit-text-fill-color: CanvasText` rule is deleted (it overrode the user's link colours). `axe.spec.ts` disables only the `color-contrast` rule in the `forced-colors` project, with a comment: axe reads the author colour and does not model forced colours; token contrast is covered by `contrast.test.mjs`. **Deviation:** the requested assertion "a nav link's `webkitTextFillColor` equals its `color`" cannot hold in Chromium: under forced colours `color` is the system link colour (`rgb(0, 0, 159)`), while the computed `-webkit-text-fill-color` keeps the author value (`rgb(166, 176, 188)`), yet the page paints the forced colour (checked by screenshot). Replaced by two checks: the forced-colours test asserts the nav link's computed `color` is not the author's `--muted`, and `contrast.test.mjs` fails if any stylesheet sets `-webkit-text-fill-color` or `forced-color-adjust`.
2. **Current page without colour.** `a[aria-current="page"]` in the main nav is bold with a 2px underline (hover stays a thin underline). In the docs sidebar only the current link has a border (2px, plus bold); non-current links have none, so forced colours show no stray borders. A new test runs in `desktop`, `forced-colors` and `contrast-more`.
3. **`shots.mjs`** scrolls the page top to bottom and back and decodes every image before the full-page shot. Both sets were re-shot and opened.
4. **Benchmarks Source column:** `nowrap` is on the `<time>` and the commit link only; the Source cell is `white-space: nowrap`. "Not recorded in the source" can wrap.
5. **Number band:** the `<ul>` has a full border (closed corners); each item draws its own start and top border, pulled over the list border by -1px under `overflow: hidden`.
6. **"Not measured yet" callout** is `kind="warn"` (amber).
7. **Services screenshot:** the real cause is in the web UI. `web/src/lib/ResponsiveTable.svelte` set `overflow-wrap: anywhere` on every th/td, which broke headings mid-word ("Nam e"). It is now `break-word`, with `anywhere` kept only for `<code>` in a cell (long image references). This makes the committed screenshots stale; they are refreshed from the CI artifact (below).
8. **Stage ring** shows the step number, matching the hidden "step N" word. The tick is gone.
9. **Wireframe caption and alt (accessibility reviewer decision, supersedes A2 and R4-8 rule 4):** the caption title ends with a period; the alt text starts "Design preview of" and says the data is placeholder data; "Not built yet" is carried by the badge and by the caption's phase label (gate 13's caption check, unchanged). Gate 13 and its fixtures now require "Design preview of" in the alt and "Not built yet" in the caption.
10. **Wireframe full-size link:** each figure has an "Open the full-size image file" link (44 px) to its largest file.
11. **`.toc`** has `margin-block-end: var(--space-5)`.
12. **Evidence link:** the label is one span and the `ext` arrow is a separate flex item.
13. **Cleanups:** the forced-colours test also asserts the focus ring has `box-shadow: none`; the dead styleguide allowance in gate 13 and gate 11 is dropped (the styleguide exists only in test builds, which these gates do not read); the text-spacing skip is narrowed to `.frame-path`; the stale status lines at the top of the plan and of Revision 4 are updated.

**Tests after the fixes:** `npm test` 194 passed; Playwright on all 9 projects 1587 passed and 1 failed (the nav fill assertion above, replaced); noble image (Linux fonts), desktop, phone-320, zoom-400 and forced-colors: 992 passed.

**Plan status (2026-11-29):** Revision 4 is APPROVED by reviewer (after the `crash-points` `match_value` fix), accessibility and footprint (with conditions F-A to F-D, folded in). Implementation starts with PR R4-A.

## Follow-ups (site-followups PR)

Three items approved on PR #28 by the reviewer and accessibility:

1. **Evidence link arrow:** `.evidence` is now `display: inline-block` (44 px from `padding-block` plus `line-height`, with `min-block-size`). The arrow stays inline right after the last word, joined to it with a word joiner so it never wraps alone, and only the label span is underlined. New e2e check: the arrow is within 24 px of the end of the last text line and on that line.
2. **Long service names in panel tables:** only `a.long-name` (names over 16 characters) in a row header in `web/src/lib/ResponsiveTable.svelte` uses `overflow-wrap: anywhere` (as `td code` does); other names are never split. New web e2e: a 63-character service name at 900 px gives no sideways page scroll and no header word is split.
3. **Plan wording:** R4-8 rule 4, gate 13 items 4 and 5, deviation 6 (Revision 4 list, "Not built yet ·" and alt texts), the fixture list and the Home test text now say the wireframe alt starts "Design preview of".

Review fixes (PR #29):

- A first fix (`th[scope='row']` with `min-inline-size: 12ch`) made the tablet overflow worse (97 px at 768, 45 at 820) and squeezed the Image column, so it was removed.
- Ordinary names keep `overflow-wrap: break-word` and are never split.
- Only names longer than 16 characters get the class `long-name` (set by the services page, data-driven) and `overflow-wrap: anywhere` in `ResponsiveTable.svelte`.
- Web e2e: at 1040 px, web, api and worker are one line each.
- Web e2e: at 900 px with a 63-character name there is no overflow (it fails without the class, at 432 px).
- Web e2e, short names: the Name column is under 110 px wide at 820 px (87 px on CI, 134 px with the 12ch minimum), and there is no page overflow at 900 px (the 12ch version still overflowed by 13 px on CI).
- A first version asserted 0 overflow at 820 px, which is 46 px on CI and failed there. No single width separated the two builds on every font, so that PR guarded the column width plus the 900 px overflow, and 320 px with the long name (no overflow, link at least 44 px).
- Also added: the Evidence accessible-name and no-U+2060 checks, and a CSS comment on the 44 px.

**Tablet table overflow (leftovers-1, fixed 2026-12-01):** the panel tables overflowed the page between 768 and about 860 px (before, page overflow in px, short names: CI on Linux 98 at 768, 66 at 800, 46 at 820, 32 at 834, 6 at 860, 0 from 900; macOS 43, 11, 0, 0, 0, 0 at 768, 800, 820, 834, 860, 900).

- Cause: the table's minimum content width (it depends on the system font) is wider than the content area right after the 768 px switch, where the 15rem side nav takes space. The table then spilled out of `main` and scrolled the page.
- Decision: wrap the table in `.table-wrap` (`overflow-x: auto`, `max-inline-size: 100%`), so it scrolls inside its own box. The card/table switch stays at 768 px.
- Why not move the switch up: the width at which the table fits depends on the font and on the data (a long image reference or name), so any breakpoint would be a margin that fails on some font. The wrapper removes the page overflow by design at every width and font.
- Accessibility (corrected in round 1 below): the box is a focusable, named group (`tabindex="0"`, `role="group"`, `aria-labelledby` the table caption), so the arrow keys scroll it. An earlier version claimed row links are enough to reach every column; they are not (focusing a link does not scroll sideways in every browser, and the Settings tables have no link in column 1). Tables are exempt from the reflow rule (WCAG 1.4.10).
- Tests: the short-name and 63-character e2e check page overflow of 0 at 768, 800, 820, 834, 860 and 900 px on desktop and WebKit. Both fail on the old build (43 px at 768 on macOS) and pass now.

**Review fixes (round 1), PR #30:** reviewer and accessibility asked for changes.

- Table box: it is now `tabindex="0"` with `role="group"` (not `region`, so many tables do not become landmarks) and `aria-labelledby` its own caption, with an id per instance (`$props.id()`; the Services page has one table per project). The global focus ring shows, with `outline-offset: -2px` on the box.
- Scroll cue: "Scroll sideways for more columns" (the public site's wording) shows only while `scrollWidth > clientWidth` (a small `ResizeObserver` on the box and the table), is text so forced colours cannot remove it, and is the box's `aria-describedby` only while shown.
- e2e: at 768 and 800 px on desktop and WebKit, Tab to the box, ArrowRight scrolls it (`scrollLeft > 0`), the cue is visible and is the description; the same on the Settings > Security Sessions table (no link in column 1); no cue and no description at 1280 px; the left-edge room for a row link's focus ring. To make the overflow font-independent the test forces the table's `min-width` through the CSSOM. WebKit drops the first arrow key after a focus change, so the helper presses until the box moves.
- Roadmap chart: capped at `max-inline-size: 40rem`, centred, with `filter: brightness(0.92)` on the dark site (none in print). M3b reads "in progress, PR #15, not merged" (also added to `docs/roadmap.md`), Phase 0 reads "DONE (one review item moved to Phase 1)", and M7a no longer implies it is the early usable version alone ("M1 to M7a is the early usable version"). The Exit lines use 20 px for wider fallback fonts. The alt text is built from the SVG `<desc>`.
- `docs/diagrams/make_roadmap.py` deleted (retired generator).
- Launch checklist: D2 is PARTIAL, D3 states which hosts were checked, and the summary and notes were corrected.

**Review fixes (round 2), PR #30:**

- Bug found by the reviewer: the overflow observer was created in `onMount` only if the box existed then. A table that first renders with 0 rows (API tokens on a fresh install) was never observed, so after the first token the cue and `aria-describedby` stayed off; the same after rows went to 0 and back. The observer is now a Svelte `{@attach}` on `.table-wrap`, so it lives exactly as long as the box and disconnects when the box is destroyed. New e2e (`security.spec.ts`, API tokens, 768 px): 0 tokens, create the first, force the width, the cue shows and describes the group; then the list comes back empty (the box is gone), a real list returns, and the cue shows again.
- `fixtures.ts` comments say the dropped first ArrowRight and the Alt+Tab need are seen in Playwright's macOS WebKit and not verified in Safari itself. `security.spec.ts` uses the `tab` helper in the dialog focus-trap test. The services focus-ring check now asserts at least 6 px of room left of the link.
- **Open follow-up:** three e2e tests fail in macOS WebKit only, also on main: `deploy-detail-log.spec.ts` lines 99 and 139, and `deploy-detail-review.spec.ts` line 121. Linux CI is unaffected.
