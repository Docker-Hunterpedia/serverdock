# Public website: manual launch checklist (plan 0014, step 6)

**Result: PENDING (maintainer).** No one has run this checklist. The automated checks (axe, keyboard, focus, 44 px targets, zoom, text spacing and forced colours in Playwright, under the real CSP) do not replace it: axe cannot hear a screen reader and cannot see forced-colour or print rendering. Fill in a row only with a tester name and a date. Never mark a row done without both.

This is AI-written and has not been confirmed by the maintainer.

## What the automated tests already cover

Playwright with `@axe-core/playwright` runs against `site/scripts/serve.mjs`, which sends the production CSP. It runs every page in the sitemap, the 404 page and (in the test build only) `/styleguide/`, in 9 projects: desktop, phone, 320 px, 200% zoom, 400% zoom, reduced motion, forced colours, `prefers-contrast: more` and WebKit (the dark and light projects went with the light theme, plan 0014 R4-3).

- zero axe violations (tags `wcag2a`, `wcag2aa`, `wcag21a`, `wcag21aa`, `wcag22aa`, `best-practice`), and no colour-contrast "incomplete" result;
- no CSP violation in the console, and no request to any other host;
- skip link first in tab order and moving focus to `main`, and visible focus on every link and summary: Chromium projects only, plus WebKit on Linux CI. Playwright's WebKit on macOS does not Tab to links, so Safari on macOS is manual (row 17). The narrow menu opening with Enter and Space runs in every project;
- one `h1` and no skipped heading levels; no horizontal scroll at 320 px or 400% zoom; no sticky header;
- 44 by 44 px targets and 24 px in-text links at phone, 320 px and 400% zoom widths;
- text-spacing override (WCAG 1.4.12) with nothing clipped.

## Set-up

- Production build from the commit under test, served from the real host (`https://serverdock.oday-bakkour.com`) and from `https://serverdock.pages.dev`.
- A separate browser profile with no extensions.
- Page types to walk: Home, Features, Benchmarks (tables), Roadmap, a doc page with a table of contents, Security, 404.

## Checks

| # | Check | Tool and browser | Date | Result | Sign-off |
|---|---|---|---|---|---|
| 1 | Read every page type top to bottom: headings, landmarks, the two navs (only one is announced), the "Pre-release" header link name, the Evidence links, the stage list on Features as a list with "done" words, the number band as a list of four sentences, table captions and cells | VoiceOver, Safari on macOS | | | |
| 2 | The same on a phone: the Menu summary, the Docs pages summary, table regions reachable and named | VoiceOver, Safari on iOS | | | |
| 3 | The same walk | NVDA with Firefox, or Narrator with Edge | | | |
| 4 | The same walk on a phone | TalkBack, Chrome on Android | | | |
| 5 | Keyboard only through every page type: skip link, order, no trap, focus ring never hidden, table regions scrollable with the arrow keys, Menu opens with Enter and Space | Keyboard, any desktop browser | | | |
| 6 | 200% browser text-only zoom: nothing lost or overlapping | Firefox (text zoom) | | | |
| 7 | 400% zoom: one column, no horizontal scroll except in table regions and code | Chrome or Firefox | | | |
| 8 | Text-spacing bookmarklet (WCAG 1.4.12): nothing clipped | Any browser | | | |
| 9 | Windows high contrast: borders, header link dot, pill, band items, feature cards, wireframe frames, callouts, table regions, stage ticks all visible; screenshots attached | Windows, Edge | | | |
| 10 | Firefox forced colours with the same screenshots | Firefox | | | |
| 11 | `prefers-contrast: more` turned on in the OS: muted text and lines become stronger | OS setting | | | |
| 12 | Reduced motion turned on in the OS: nothing moves, no smooth scrolling | OS setting | | | |
| 13 | Print preview: light colours, no nav, link addresses after links | Any browser | | | |
| 14 | "Fast 3G": Home is readable in under 2 s | Chrome DevTools throttling | | | |
| 15 | Zero CSP violations in the console on every page type, on the custom domain | Chrome DevTools | | | |
| 16 | One Lighthouse run, recorded for information only | Lighthouse | | | |
| 17 | Safari on macOS with Option+Tab (or Full Keyboard Access): the skip link comes first and moves focus to `main`; the focus ring is visible on every link and summary, on every page type | Keyboard, Safari on macOS | | | |
| 18 | Screenshot figures: alt text of every figure read (Home and Features) so it names the on-screen labels and says nothing the page text does not | VoiceOver, Safari; NVDA, Firefox | | | |
| 19 | The site stays dark when the OS theme is light, and the screenshots stay the dark image (the light image is for print only) | OS setting, any browser | | | |
| 20 | A forced-colours screenshot of a figure: the frame and the "Demo data" badge keep their borders | Windows high contrast, Edge; screenshot attached | | | |
| 21 | Home at 400% zoom: the hero image scales to the column, no horizontal scroll, the h1 and sub line come first | Chrome or Firefox | | | |
| 22 | Print preview of Features: the light images are used, the full-size links are hidden, the stage ticks keep their border | Any browser | | | |
| 23 | The full-size link under a desktop figure: its name says it opens the image file; it opens the bare image in the same tab; the browser's Back returns to the page with focus on the link | Keyboard, Safari and Firefox | | | |

| 24 | Home with VoiceOver: each wireframe figure is read with "Not built yet" first (alt text and caption), and the section badge "Design preview" comes before the heading | VoiceOver, Safari on macOS | | | |
| 25 | Forced colours on Home: the hero frame, the number band, the feature cards, the dashed wireframe frames, the pre-release band, both buttons and the amber dots keep visible borders; screenshots attached | Windows high contrast, Edge; Firefox | | | |
| 26 | 200% text-only zoom at 320 px on Benchmarks: the sticky first column keeps labels readable, nothing is lost | Firefox (text zoom) | | | |
| 27 | Print preview of Home: the light print theme, light screenshots, no navigation, wireframe captions still say "Not built yet" | Any browser | | | |

A 1 GB VPS check is not relevant: nothing runs on the user's server.

## After-deploy checks (step 6; need the live deploy)

**Result: PARTLY RUN (2026-12-01).** D1, D3 to D6, D8 and D14 passed; D2 and D7 partial; the rest pending (AI-checked against main 3456d3a, deployed; not confirmed by the maintainer). They can only be checked once the `deploy` job has succeeded on `main` and the custom domain is attached. Record the commit, the date and the tester; never mark a row done without both. This is AI-written and has not been confirmed by the maintainer.

| # | Check | Tool | Date | Result | Sign-off |
|---|---|---|---|---|---|
| D1 | `curl -sI https://serverdock.oday-bakkour.com/` shows every header in `site/public/_headers` for `/*`: Content-Security-Policy, Referrer-Policy, X-Content-Type-Options, Permissions-Policy, Cross-Origin-Opener-Policy, Cross-Origin-Resource-Policy, X-Frame-Options, Strict-Transport-Security. Repeat for `/docs/security/`, `/404` and a missing path | curl | 2026-12-01 | PASS: all 8 security headers on the custom domain (main 3456d3a, deployed); `/docs/security/`, `/404` and a missing path also had 8 of 8 | AI-checked (Claude), not yet confirmed by the maintainer |
| D2 | The same on `https://serverdock.pages.dev/`, and the same on a preview hostname (`<id>.serverdock.pages.dev`) | curl | 2026-12-01 | PARTIAL: serverdock.pages.dev has 8 of 8. The preview hostname was not checked: no preview deploys exist, because main-only deploys use `--branch=main` | AI-checked (Claude), not yet confirmed by the maintainer |
| D3 | `X-Robots-Tag: noindex` is present on the `*.pages.dev` hostnames and **absent** on the custom domain | curl | 2026-12-01 | PASS: `X-Robots-Tag: noindex` on the production pages.dev host (serverdock.pages.dev; preview hostnames were not checked), absent on the custom domain | AI-checked (Claude), not yet confirmed by the maintainer |
| D4 | `/_astro/*` has `Cache-Control: public, max-age=31536000, immutable`; HTML does not | curl | 2026-12-01 | PASS: `/_astro/*.css` is `public, max-age=31536000, immutable`; HTML is `public, max-age=0, must-revalidate` | AI-checked (Claude), not yet confirmed by the maintainer |
| D5 | `https://serverdock.oday-bakkour.com/.well-known/security.txt` is served, and `/_worker.js`, `/_routes.json` and `/functions/` are 404 | curl | 2026-12-01 | PASS: security.txt returns 200; `/_worker.js`, `/_routes.json` and `/functions/` return 404 | AI-checked (Claude), not yet confirmed by the maintainer |
| D6 | The canonical URL of Home, Features, Benchmarks, a doc page and `/docs/roadmap/` (canonical to `/roadmap/`) uses `https://serverdock.oday-bakkour.com`, and `sitemap` and `robots.txt` use the same host | curl, view source | 2026-12-01 | PASS: canonicals for /, /features/, /benchmarks/, /docs/architecture/ use the custom domain; /docs/roadmap/ points to /roadmap/; robots.txt has the sitemap on the custom domain; all 25 sitemap `<loc>` entries use the custom host | AI-checked (Claude), not yet confirmed by the maintainer |
| D7 | Zero CSP violations in the console on every page type on the custom domain. **Known exception (Q5):** the zone keeps JavaScript detections on, so Cloudflare injects a script that the CSP blocks. That one console message is recorded as known and harmless; any other violation fails the check | Chrome DevTools | 2026-12-01 | PARTIAL: the Chrome extension console capture showed no CSP messages on Home, Benchmarks, /docs/architecture/ or the 404 page. The expected JavaScript-detections message did not appear either, so that tool may not capture violation reports. A manual DevTools check is still needed | AI-checked (Claude), not yet confirmed by the maintainer |
| D8 | Email Obfuscation is off for this hostname: no `/cdn-cgi/l/email-protection` rewriting of any address on the page | curl, view source | 2026-12-01 | PASS: no `email-protection` rewriting in Home, /security/ or /contributing/ | AI-checked (Claude), not yet confirmed by the maintainer |
| D9 | Ordering: two quick pushes to `main` that each touch `site/` both build; their deploys run one after the other in `site-deploy-main`; at the end the newer commit is live (the deployment's commit hash matches) | GitHub Actions, Cloudflare dashboard | | | |
| D10 | Ordering: a site push followed by a non-site push to `main` still deploys the site change | GitHub Actions | | | |
| D11 | A failing `e2e` shard (or a WebKit failure) stops the deploy: on a fork's `main`, push a deliberately failing commit; `deploy` is expected to be skipped and the last good version stays live. (A `workflow_dispatch` on another branch never deploys, so it cannot test this.) | GitHub Actions, fork | | | |
| D12 | `workflow_dispatch` on a branch other than `main` builds and does not deploy | GitHub Actions | | | |
| D13 | The deploy job's step summary reads "deployed ..." after a good run, and "deploy failed ..." after a failed one | GitHub Actions | 2026-12-01 | PENDING. Note: deploy job succeeded in runs 46281863600 and 46299641683; summary text not yet read | AI-noted (Claude), not yet confirmed by the maintainer |
| D14 | The README site link opens the live site | Browser | 2026-12-01 | PASS: the README link returns 200 | AI-checked (Claude), not yet confirmed by the maintainer |

**Rule:** redeploy only by `workflow_dispatch` on `main`, never by re-running an old run. Re-running an old `main` run within the 7-day artifact retention redeploys that old build and rolls the site back.

## Results

Record the commit, the date and the tester for each row above, and attach screenshots for rows 9 and 10.
