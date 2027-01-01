# Plan 0072 — Live demo of the dashboard (website, W1)

**Status:** APPROVED by the maintainer 2027-01-01; built ([ADR 0066](../decisions/0066-live-demo.md)). The demo is online since 2027-01-02, and the home page has its button. **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), "Website, right after v0.3.0 is published", W1. **Builds on:** [ADR 0013](../decisions/0013-public-website.md), [ADR 0005](../decisions/0005-sveltekit-spa.md), [plan 0014](0014-public-website.md).
**When:** not before v0.3.0. Part 1 of one website pull request, with plan 0073 (compare page).

## Goal

A visitor presses "Try the dashboard" on the home page and clicks through the real dashboard with sample data: no backend, no sign-in, no password. The demo shows the published version, always says that it is a demo, and sends nothing a person types.

## Out of scope

- Any change to v0.3.0, to `release.yml` or to signing. Any change under `web/src`: the demo is added around the app.
- A demo with a server, accounts, saved changes, a terminal, or several versions side by side.
- Analytics, cookies, other languages, installing the demo as an app, notifications.

## What exists (read, not run)

| What | Where | What it means here |
|---|---|---|
| Requests of the dashboard | one `fetch` in `web/src/lib/api.ts`; two `WebSocket` (live logs, `TerminalView.svelte`) | A small surface. `EventSource` is not used |
| Outside `fetch` | app logos (`AppIcon.svelte`); `/sw.js`, registered when alerts are switched on (`push.ts`) | Sample templates have no logo, so the page shows two letters. The worker must not be registered |
| Sample data | `web/scripts/demo-api.mjs` starts a Node server as soon as it is imported; `demo-server.mjs` is pure data | It cannot be loaded in a browser before it is split |
| **Gaps in the sample data** | no `templates.list`, for example. A missing **read** gets the same "nothing was changed" as a change | Pages would show errors |
| **It pretends too much** | every job in `demo-server.mjs` "succeeds" after 3 s: removing an SSH key, time zone, swap. The header `SD-Dry-Run` is ignored | Only the common buttons may play, and a dry run must play nothing (D3) |
| **Live logs, version** | the local demo answers with an event stream, the dashboard opens a WebSocket; `0.1.1` is written by hand in several samples | Live logs cannot work there today. The version becomes one parameter |
| Action list | `docs/api/openapi.json` marks each action with `x-sd-risk` (`read`, `mutate`, …); `web/e2e/routes.json` lists every page | Both let a test find gaps |
| Published version | `release.version` in `site/src/data/status.json`, changed on `main` after publishing (RELEASING.md, step 7) | The right moment to build the demo |
| Shipped files | `.js` and `.css` are in the program only as gzip | **Searching the program for a text finds nothing.** The proof must look before packing, or unpack |

## Design

**D1. How requests are answered: replaced inside the page.**

| | Service worker | Replaced `fetch` and `WebSocket` (**chosen**) |
|---|---|---|
| Live logs | A service worker never sees a WebSocket, so the page needs a replacement anyway | One way for both |
| First visit | The worker must be installed and in control before the first request | Runs before the app |
| Private windows, iOS, strict settings | Can be missing or cleared; then nothing answers | Ordinary JavaScript |
| The dashboard's own `/sw.js` | Two workers for one address | None at all |
| Policy | Needs `connect-src 'self'`: a missed request could reach the host | `connect-src 'none'`: a missed request is blocked |

`web/demo/install.ts` sets `globalThis.fetch` and `globalThis.WebSocket`. A Vite plugin puts its import first in `src/hooks.client.ts`, which runs before the router. If that file is not found or changed, the build fails, as `announcerWithoutInlineStyle` does today. Replacing the globals also catches a request nobody listed. The replacement never keeps or calls the browser's own functions.

**D2. One source of sample data.** Everything lives in `web/demo/`. `data.mjs` and `data-server.mjs` hold today's samples, made by `createDemo({ version, now })`, with state only in memory. `answer.mjs` has `answer(method, path, headers, body)`, which gives status and JSON and contains no Node and no browser code. Beside them: the browser layer (`install.ts`, `bar.html`, `demo.css`) and the build (`vite.config.ts`, `build.mjs`, `gates.mjs`).

| User | How |
|---|---|
| This demo | `install.ts` calls `answer()` |
| Local demo (`npm run demo`) | `web/scripts/demo-api.mjs` stays as a thin Node server that calls the same `answer()` |
| Guide pictures | `site/scripts/guide-screens.mjs` against the local demo, unchanged. It replaces some answers on the network, so the Node server must stay |

**D3. What each request gets.** Refusing is the default; reads and playing buttons are two written lists.

| Request | Answer |
|---|---|
| A read with a sample | The sample |
| A read without one | "The demo has no sample for this page." Never "nothing was changed". The tests allow none |
| Deploy, restart (an app or a system service), install system updates, free space | Plays with sample progress, 3 to 10 s, through the pages' own steps. State, list, activity and numbers follow. Reload forgets it. A system update ends as succeeded and says that no restart ran. An update of ServerDock is not offered |
| The same as a dry run | The plan's text; nothing plays |
| Every other change | "This is the demo: nothing was changed" as an error, beside the button |
| Terminal, app or server | "The terminal is not in the demo." |
| Live logs | A made-up line about every second until Stop or leaving. The first says "Sample output of the demo" |
| Session | Always signed in. After Sign out, one press leads back. Join, setup and reset are refused |
| Alerts on this device | The button is disabled: otherwise the browser would ask for permission first |

**D4. The bar.** `build.mjs` writes it as plain HTML into `index.html`, before the app. It is there before any script and cannot be closed.
- Text: "Demo with sample data. Nothing here is real", with an **Install** button to the website's install page.
- **No bar, no success.** Before the app starts, and before every playing answer, `install.ts` checks that the bar is in the page and visible. If not, every request is refused.
- **Dialogs.** An open dialog lies above everything. `demo.css` starts the dialog and its dark background below the bar, so a success inside a dialog also shows the bar. While a dialog is open the Install button cannot be pressed; that is normal for a dialog.

**D5. Accessibility of the bar.**
- `<aside aria-label="Demo">`, first in the page. No live region: it never changes, and sample progress uses the dashboard's own status lines. The Install link is the first tab stop, "Skip to main content" the second.
- `position: sticky`, top 0. Its real height is measured (`ResizeObserver`). The dashboard's own sticky bar and the skip link move below it, and the scroll padding is the sum of both, so focus is never hidden (WCAG 2.4.11).
- At 320 px and with 200 % text the words wrap and nothing is cut. On a low window (under 30 rem) only the demo bar stays fixed.
- Contrast 4.5:1 for text and 3:1 for the edge, light and dark; a border in forced colours; the button at least 44 px on touch. No animation, so reduced motion needs nothing.

**D6. Fields for secrets.** `install.ts` disables, also for fields that appear later: `type=password`, one-time codes, every file field, private keys and certificates, SSH keys, secret variables, and the variable editor as text with its `.env` import. They are emptied and show "Not in the demo", also as their description for screen readers. A test finds fields whose label says password, token, secret, key, passphrase or code and are still enabled; exceptions are listed with a reason.

## Nothing typed leaves the browser

| Way out | Closed by |
|---|---|
| `fetch`, XHR, WebSocket, EventSource, beacon | Replaced (D1), and blocked by `connect-src 'none'` |
| Forms, also the one that posts to GitHub under Settings > Builds | `form-action 'none'` |
| Pictures, styles, frames, workers, scripts | Only the demo's own address, or none at all |
| The address bar: a reload would send it to the host | Only the name of a new project goes there: at most 30 letters, digits and hyphens. The browser test looks on every page |
| Links to other sites | Policy cannot stop a click. The test checks that no link carries typed text. `no-referrer` keeps the page's address back |

**The test.** On every page of `routes.json`, type a unique word into every enabled field and press Enter (built so; it does not press every button). Record all requests of the browser context, new windows and links. Allowed: `GET` for files of the build, without a query. The word may appear in no address, header, body, cookie or browser storage. Then reload and look again. A second run tries `fetch`, XHR, a beacon, a form and a picture to a listening address on purpose: the policy must block each, so the test itself is proven.

## Policy and headers

One rule for `/*` in `_headers`, written by `build.mjs`. The two hashes are computed from the finished `index.html` (theme and SvelteKit's start script):

```
Content-Security-Policy: default-src 'none'; script-src 'self' 'sha256-…' 'sha256-…'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'none'; worker-src 'none'; manifest-src 'none'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; upgrade-insecure-requests
X-Robots-Tag: noindex, nofollow
```

- The other seven headers are exactly the website's (`site/public/_headers`): `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Permissions-Policy: camera=(), microphone=(), geolocation=(), usb=(), payment=()`, `Cross-Origin-Opener-Policy: same-origin`, `Cross-Origin-Resource-Policy: same-origin`, `Strict-Transport-Security: max-age=31536000`.
- No `unsafe-inline`, no `unsafe-eval`. The website's own `_headers` do not change.
- `robots.txt` must **not** forbid the pages: a search engine that may not read them never sees `noindex`.
- The build removes the manifest link, `sw.js` and the offline page. No long cache rule: Cloudflare Pages checks with an ETag, and a wrong answer is never kept for a year.
- Pages sends `index.html` for an unknown path when there is no `404.html` at the root, which the app's routes need. `_app/404.html` keeps a missing script from being answered with a page ([Cloudflare's docs](https://developers.cloudflare.com/pages/configuration/serving-pages/)).

## No demo code in the program

1. **By place.** Nothing in `web/src` or `web/vite.config.ts` names `web/demo/`; a test checks it. `build.mjs` works in a temporary copy and writes `web/demo-dist/` (ignored by git), so a local Go build cannot pick it up from `web/build`.
2. **By build.** `web/scripts/no-demo.mjs` runs inside `npm run build`, before the plain files are removed. It searches every file of `web/build` for the marker `sd-demo-layer`, the two demo sentences and sample names that occur only there. The release build runs the same command, so **a release with demo code cannot be built**, and `release.yml` does not change.
3. **In the program.** `web/ui_spa_test.go` already unpacks every embedded file; it searches for the same list.
4. **The check is checked.** The demo build must contain every marker, and a planted file must make both checks fail. The size limits (`size-limits.mjs`, 40 MB for the program) stay as they are.

## From the release tag to the page

New `.github/workflows/demo.yml`, on `main` only:
- **By itself** on a push to `main` that changes `site/src/data/status.json`, which happens after publishing. The tag is its `release.version`.
- **By hand**, with the optional inputs `tag` and `demo_ref`. Without `tag`, as above.

It does not start on the tag or the release itself: a draft is not published yet, and the `production` environment accepts only `main` (ADR 0013). No new right is needed.

**Job `build`** (`contents: read`, no secret, no cache): accept only `vX.Y.Z`, from v0.3.0 on, whose GitHub release is published and not a pre-release; turn it into a commit and check that commit out without stored credentials; `npm ci --ignore-scripts` with the tag's lockfile; build; run the gates and the browser tests; upload the files. The tag and the commit go into the summary and into `version.txt`.

**Which demo layer?** The tag's own `web/demo/`. **v0.3.0 has none**, because the demo comes after it: then `web/demo/` comes from the `main` commit of the run, around the unchanged app of the tag. `demo_ref` (only a commit on `main`) does the same to repair the demo of a published version. The summary names both commits.

**Job `deploy`** (`permissions: {}`, environment `production`): as in `site.yml`. A sparse checkout of `site/deploy/` and `web/demo/gates.mjs`; the gates again; wrangler from its lockfile, in an empty folder; the token in that one step. Its own Pages project and concurrency group. It says "deployed" only after wrangler ends with 0.

**The gates** (Node only): exactly the policy above, with hashes that fit `index.html`; the bar is there; no function, worker, redirect or manifest; only known file types; `version.txt` equals the tag. **An older tag:** run by hand with `tag`. The next change of `status.json` brings the newest back. If the build or a test fails, the page that is live stays.

## What the maintainer must create

1. A second Pages project (Direct Upload, production branch `main`), proposed name `serverdock-demo`, in the same account.
2. The address: a subdomain connected to that project.
3. Email Obfuscation off for that address, as for the website (ADR 0013, point 6).
4. Afterwards: run `demo.yml` once by hand, look at it on a phone, then switch the button on (question 2).
5. **No new secret** is proposed: the existing token can already write every Pages project of the account, so a second one would limit nothing and expire separately. The security review confirms or changes this.

## Home page

"Try the dashboard" stands next to **Install ServerDock**, which stays the main button, and before "Read the docs". Below it: "Sample data in your browser. No sign-in." The address comes from `site/src/data/demo.json`; while it is `null` there is no button.

## What goes stale, and who notices

| What | Who notices |
|---|---|
| A new action without a decision, or a sample that no longer fits the API | `npm run check` in the pull request that adds it: each action the dashboard calls must be a read with a sample, a playing button, or on the refused list; samples are type-checked against `api-types.ts` |
| A new page, or a demo that no longer builds | `ci.yml`, job `web`: the demo build and its gates on every change of `web/`. `demo.yml` opens every page of `routes.json` in all browsers |
| The demo shows an older version than the website | A red `demo.yml`, mailed by GitHub to the person who pushed. RELEASING.md step 7 gets the line "the demo shows the new version" |
| Expired token (90 days) | The deploy fails and says so; the old demo stays |

## Footprint

The program and an idle server: **0**. The demo's own code and data: at most 60 KB gzip above the app of the tag, held by `gates.mjs` (an estimate, measured in S4). Nothing runs in an open tab but the dashboard's own polling, answered from memory, and one timer while live logs are open. CI: one more short build for changes in `web/`.

## Risks

| Risk | Answer |
|---|---|
| The demo is taken for a real panel, or used to imitate one | The bar, `noindex`, no frames, no field for a password |
| A harmful npm package in the build | The build job has no secret; the policy lets a page send nothing by request. The packages are the ones the release itself was built with |
| The demo shares a parent domain with other sites | It sets no cookie and can make no request to them. No panel may run on that parent domain with cookies for the whole domain |
| A sample success looks real in a cropped picture | Names are `example.com`, the server is `demo-server` |
| A tab open during a new deploy asks for a file that is gone | The dashboard's error page with "Try again", which reloads. Accepted |

**To be proven in S4, before the rest:** SvelteKit starts, changes pages and shows its error page with `connect-src 'none'`; the wrapped `vite.config.ts` of v0.3.0 builds without a change; Pages sends the headers also for paths it answers with `index.html`; the bar above a dialog in Safari on iOS. If SvelteKit needs `connect-src 'self'`, stop and ask security: the host could then receive a request.

## Steps (one session each; sizes are estimates with tests)

| # | Step | Size | Proof |
|---|---|---|---|
| S1 | Split the sample data (D2), version as a parameter, the thin Node server | 250 lines, mostly moved | `npm run demo` and `guide-screens.mjs` work as before; unit tests of `answer()` |
| S2 | Samples for every read, the refused list, type check, the check of all actions | 600 lines, mostly data | A removed sample and an unknown action each fail |
| S3 | Playing buttons, dry run, live logs, terminal | 350 lines | Unit tests with a fake clock: each step, the end, forgotten on a new start, a dry run changes nothing, timers end |
| S4 | Browser layer, build, headers, gates; **the proofs above first** | 400 lines | The page opens under the real policy without a violation |
| S5 | Bar, dialogs, disabled fields | 250 lines | Accessibility tests below |
| S6 | `no-demo.mjs`, the Go test, planted files | 120 lines | Both fail with the planted file and pass without |
| S7 | "Nothing leaves" and all pages in the browser | 300 lines | As described; the attempts on purpose are blocked |
| S8 | `demo.yml`, the demo build in `ci.yml`, CODEOWNERS for `demo.yml` and `web/demo/gates.mjs`, workflow tests | 200 lines | `actionlint`, `TestWorkflow*`; a draft, a pre-release, an old tag and a foreign commit are refused |
| S9 | Home page button behind `demo.json`, RELEASING.md, `architecture.md`, a new ADR that adds to 0013. No dashboard page is new, so no new guide: the first-deploy guide gets "Try it first" with the link | 120 lines | Site gates and tests, with and without the address |

## Test plan

- **Unit** (`node --test`, Go): `answer()`, the lists, the gates with one broken example each, `no-demo`, the embedded files.
- **Browser**, on the finished build with its real headers: Chromium at 1280, 390 and 320 px and at 200 % zoom, dark, forced colours, reduced motion; WebKit; Firefox for start, logs and a deploy. `site/scripts/serve.mjs` gets an option for the fallback page.
  - Every page: no violation, no error, no missing sample, axe clean, bar visible, focus never covered. It also starts without storage, as in a strict private window.
  - Deploy, restart, updates and free space from press to end, also by keyboard only and in a dialog; reload brings the first state back. With the bar removed or hidden by the test, nothing plays.
- **After the first deploy:** `curl` the headers of `/`, of a deep path and of a domain page with dots.
- **By a person:** a real iPhone, normal and private, and an Android phone; a screen reader through one deploy. No 1 GB server test: nothing runs on a server.

## Reviews required

`security`: this plan before code, then S4 to S8 (policy, "nothing leaves", the proof, workflow and token). `accessibility`: S5 and S9. `footprint`: S6, the demo's own size and the CI time. `reviewer`: this plan and every diff. `systems` is not needed: no server and no kept state.

## Questions for the maintainer

1. **Do Stop and Start play too?** They are not in your list, but the sample data already plays them. *Recommendation: yes*, with the same rules; without them, the buttons next to Restart would answer differently. Until you say so, they are refused.
2. **May the button come one small change after the pull request?** The demo can only be deployed once `demo.yml` is on `main`, so a button in the same merge would lead nowhere for some minutes, or longer if the first run fails. *Recommendation: yes*: merge with `demo.json` empty, look at the demo, then one line switches the button on.
