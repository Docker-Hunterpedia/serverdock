# Plan 0075 — The "not available" page reloads by itself (Phase 3B: B14)

**Status:** systems review worked in on 2027-01-02 ([last section](#changes-of-the-systems-review-2027-01-02), which wins over older text); security review worked in the same day. **APPROVED.** Built in v0.4.0. **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), B14. **Builds on:** plans 0004, 0037, 0040, [0052](0052-stop-and-start.md).

The maintainer: *"The page visitors see while an app is not available or in maintenance reloads by itself, spread out so that many visitors do not come back in the same second. No reload for API clients or when the request was not a page view."*

## Goal and out of scope

A visitor who meets a deploy, a stopped app or maintenance sees a readable page that comes back by itself when the app does.

**Not here:** own texts and logos per app (Phase 4; D7 keeps the way open), a page that knows when the app is back, a count of waiting visitors, other languages, the app's **own** error answers (never touched), and the guard's refusals, the browser check, sign-in and "HTTPS isn't ready yet".

## What exists (`internal/agent/proxy`)

| Case | Today |
|---|---|
| Maintenance, and a stopped service (sent as maintenance) | `writeMaintenance`: 503, a page or plain text by `Accept`, `Retry-After: 300`, `no-store`, a CSP without scripts |
| Deploying, stop-first; a domain that moved away | `writePage`: 503, **plain text for everybody**, `Retry-After: 10` |
| No running container | `writePage`: 503, plain text, no `Retry-After` |
| The container does not answer | Caddy's 502 or 504 **with an empty body** |
| Telling a page view | `pageView` in `challenge.go`: `Sec-Fetch-Mode: navigate` **or** `Accept: text/html`. Too loose for a reload |

## Design

**D1. Two separate questions.** *Page or plain text?* As today: a page when `Accept` holds `text/html`. *Does it reload?* Only when **all** of these hold: method `GET`; `Sec-Fetch-Mode: navigate`; `Sec-Fetch-Dest: document`; `Accept` holds `text/html`; no `Upgrade`; no `Sec-Purpose` (a page fetched ahead). JavaScript cannot set `Sec-Fetch-*` ([MDN](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Sec-Fetch-Dest)).

**Anything unknown means no reload.** Browsers do not send these headers over plain HTTP, and old ones never do. Those visitors get the same page with "Reload this page to try again." So an app on a public port without HTTPS never reloads by itself. `HEAD`, `POST`, frames, images, `fetch` and `curl` never do.

**D2. How.** `<meta http-equiv="refresh" content="N">` in the page, without an address, so the browser asks for the same one again. No script. The page's CSP stays `default-src 'none'` with its style; it must not get `sandbox`, which would stop the reload (*to be proven, U2, in Chromium, Firefox and WebKit*). The `Refresh` header does the same, but could end up on an answer that is not this page.

**D3. The delay** is a whole number of seconds, drawn at random for **each** answer (`math/rand/v2`):

| Case | Seconds |
|---|---|
| Deploying (the kind with `Retry-After: 10`) | 20 to 35 (was 10 to 25: the first reload came before a reader reached "Stop reloading"; accessibility review of v0.4.0) |
| All others | 30 to 90 |

Each reload draws again, so visitors who came together drift apart. When the app is back, 1,000 open pages arrive over up to 90 seconds, about 17 a second at the start, instead of at once. **It does not grow and does not stop:** growth would need a cookie or a mark in the address, and the longest wait is already the cheap one.

**D4. `Retry-After`** stays as it is today for every client: 10, 300, or none when ServerDock knows nothing. It is not randomised: clients that obey it are few, and search engines read it. `Cache-Control: no-store` on all, so no CDN keeps one delay for everybody.

**D5. Accessibility.** A page that reloads by timer **fails WCAG 2.2.1 unless the visitor can turn it off** ([F41](https://www.w3.org/WAI/WCAG22/Techniques/failures/F41)); saying so is not enough. 3.2.5 (level AAA) asks for the same control. So the page has the sentence "This page reloads by itself in about a minute." (or "in about half a minute") and the link **"Stop reloading"**. It leads to `/.well-known/serverdock/wait?to=<path>`, a page of the proxy itself: "This page does not reload by itself", with the link "Try again" to the address asked for. It repeats the words of the page the entry answers with at that moment (the maintenance message, a deploy, not running), and says "Use Back to read the message again." where the entry alone cannot tell (accessibility review of v0.4.0). It needs no cookie, nothing of it reaches the app, and no word of it comes from the address. `to` passes today's `safePath` (a path of this site only) and is escaped; it is a link that a person presses, never a redirect. The path is answered after the guard and before sign-in, with 200, `no-store` and `noindex`.

Heading, language, contrast and 320 px as in today's maintenance page. The title does not change between reloads.

**D6. A person who fills a form.** The form's own page is the app's and is never touched. When the form is **sent** while the app is away, the answer to the `POST` does not reload: a reload would ask for the address without what was typed. The page says: "What you sent may not have arrived. Go back in your browser: your text is often still there. Then try again." It says "may", because after a 502 nobody knows.

**D7. One writer.** `writeUnavailable(w, r, kind, status, message)` in a new file replaces `writeMaintenance` and the two plain-text answers of a page view. The frame (status, headers, reload, sentence, "Stop reloading") is ServerDock's; the middle is a heading and a text. **In Phase 4 an app's text and logo replace only the middle**, without scripts; the CSP then gets one `img-src` for the logo. An owner cannot take away the "Stop reloading" link or add a second reload.

**D8. When the container does not answer.** For a page view by D1, an error 502, 503 or 504 of **our** reverse proxy, before any byte was written, gets the page with the **same status**: "This app is not answering right now." All other requests get what they get today. The error is still handed to the request log and the guard. An answer that came from the app, also a 502, passes unchanged. *To be proven (U3): Caddy reports such errors before it writes headers.*

**D9. Search engines.** The status stays 503 (or 502, 504), never 200, except on the waiting page. The reload names no other address, so a crawler cannot take it for a redirect. The guide says that days of 503 can cost places in search results.

## Data, agents, security

No migration, no action, no setting, no protocol change: the proxy decides alone. A connected server with `--proxy` has the new page after its agent is updated; until then it shows today's.

| Threat | Answer |
|---|---|
| Something from the request ends up in the page | Only the checked path in `to` and in the link, escaped. The host is never printed |
| The wait page used to send people elsewhere | `safePath`; no redirect, no script, `frame-ancestors 'none'` |
| A reload loop with the browser check or a sign-in | Those pages are not changed. The reload asks as any visit does and counts against the same limits |
| It says too much about the server | The words name no version, server or reason |

## Footprint and load

Idle memory and CPU: **0**; no timer, no map, nothing kept per visitor. Program about +3 KB gzip. A page is about 1.5 KB and is written from memory; the app is not asked. The cost is the TLS handshake of a returning browser. *To be measured (U4), on 1 vCPU and 1 GB:* 5,000 open pages, about 85 requests a second, for 10 minutes, with CPU and memory of the proxy; then the app comes back. If it takes more than a quarter of the core, "all others" becomes 60 to 180.

## Steps

| Step | Content | Proof |
|---|---|---|
| **U1** (S) | `reloads(r)` for D1, `writeUnavailable`, delays, POST words | A table with every header missing, wrong or doubled; all methods; 10,000 draws stay in range and spread; plain text for API clients is byte for byte today's |
| **U2** (S) | The wait page, "Stop reloading" | Hostile `to`: `//host`, `\`, `%0d`, quotes, 5,000 characters. Real browsers: reload happens, CSP allows it, it stops, "Try again" leads back; axe; keyboard; 320 px |
| **U3** (S) | D8 | A dead container, one that breaks off midway, an app that answers 502 itself, a WebSocket; the request log has the same line as before |
| **U4** (S) | Load test, guide with picture, website data, Guide link, release notes | Numbers written here; the website builds |

U1 and U2 are merged together: without the link the page fails WCAG. U3 can move out if Caddy does not allow it cleanly. All four fit two implementer sessions.

**Tests on real Docker:** a stop-first deploy, watched by a browser that is not touched, ends on the new version; the same for Stop and Start, maintenance on and off, a static site and the tunnel. **Only a person can test:** a screen reader on the page for two minutes.

## Guide and reviews

New `docs/guides/when-an-app-is-not-available.md`, with its entry in `site/src/data/guides.ts` and a picture: what visitors see in each case, when it reloads and when not (no HTTPS, API clients), the forms, search engines. A Guide link beside Maintenance on the service's page. `stop-and-start.md` gets one sentence.

**Reviews required:** `reviewer`, `accessibility` (D5, D6, U2), `security` (D1, the wait page, D8), `systems` (D3, D8, U4), `footprint` (U4).

**Risks:** the page reloads for as long as a tab is open; browsers slow hidden tabs down, but how much is not checked. An owner's "back on Monday" also reloads, which is cheap. **Questions for the maintainer:** none.

## Changes of the systems review (2027-01-02)

**This section wins over the text above.**

1. **D3.** An answer that reloads sends `Connection: close`. The proxy keeps an idle connection for 2 minutes and every delay is shorter, so open tabs would never let go of theirs, and memory is what a small server lacks. U4 proves that it also ends HTTP/2 connections, and records open connections and memory.
2. **D8.** For a request whose `Accept` holds `text/html`, an error 502 or 504 of our own reverse proxy gets the page with the same status. It reloads only under D1. So a form that was sent, and plain HTTP, get a readable page too.
3. **D8.** The handler writes the page, logs the error once and returns nil; returning the error would make Caddy write the header a second time. The request log takes the status from the recorder. U3's open point is settled: Caddy 2.11.9 reports such an error before any header is written.
4. **D5.** The waiting page is answered in `answerHost` and `answerPort`, before `e.rules.answer`, so maintenance does not swallow it and it works for apps without the guard. It honours `to` only when `ownNavigation(r)` holds, as the browser check's page does.
5. **U4** is one run.
6. The guide says plainly: an app on a public port without HTTPS never reloads by itself.

### Security review (2027-01-02, approved with these)

1. The waiting page answers only `GET` and `HEAD` (else 405), on the exact path. `to` is escaped for the query, then for HTML, and the page is rendered with `html/template`.
2. The page for 502 and 504 has the same frame as the one for 503 (`no-store`, `nosniff`, `noindex`, CSP) and takes no text from the error.
3. The new log line holds the status and the app, no query and no request headers.

Tests must also prove: a hostile `to` ends at `/`, and so does a link from another site; the 502 page names no host, container address or error; an error after the headers were sent adds nothing to the answer; an app behind a sign-in or maintenance never receives the waiting path.

## U4: numbers of the first load run (2027-01-02)

Only a rough figure: a local proxy and a fake backend in one test process on an Apple M5 Pro (15 cores), not the 1 vCPU, 1 GB server asked for above. **That run is still to be made.** 85 new TLS connections a second for 60 seconds, each one request for a page over HTTP/2 (5,100 requests, none failed), with the internal CA's certificate and full handshakes (no session resumption). The load program never closes a connection by itself.

| | Page that reloads (`Connection: close`) | Same page, no reload |
|---|---|---|
| Open connections after 60 s | 0 at every sample | 5,100 |
| Resident memory of the process | 44 MB at the start, 45 to 48 MB under load | 34 MB at the start, up to 240 MB |
| CPU time of the process in the 60 s | 3.3 s (about 5.5 % of one core) | 3.4 s |

`Connection: close` therefore ends HTTP/2 connections too. On this processor the quarter of a core is not reached, so the delays stay at 30 to 90 seconds; a slower virtual core could use several times this share.

