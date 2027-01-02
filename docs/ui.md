# ServerDock — UI

*Draft 1, 2026-11-20. AI-written; not yet confirmed by the maintainer.*

How the dashboard looks, and why: [design system](design-system.md). The wireframes below are older than it: they show the screens, not the style.

Wireframes: [PNG gallery in the repo](wireframes/README.md). The interactive canvas is a private claude.ai artifact.

The wireframes show the target product across all phases (e.g. Overview shows 3 servers, which needs Phase 2). Items that land after Phase 1 are labelled with their phase where it matters.

## Screens

| # | Screen | Purpose |
|---|---|---|
| 1 | Overview | All servers and services at a glance; "needs attention" banner; recent activity |
| 2 | Service detail | Live version (deploy #, SHA, image digest), tabs, deploy history with one-click rollback |
| 3 | Failed deploy | Stage-by-stage result, "your app is safe" message, log tail, likely cause, fix button |
| 4 | Phone incident | Alert with cause and 2–3 bounded actions, each confirmed by exact target |
| 5 | New service | Pick source (git, image, Compose, database, template) → form → create & deploy |
| 6 | Servers | One panel for every server; add a server with a one-time join command (agent connects out). Built in M10b at `/servers` (see below) |
| 7 | Domains | HTTPS status; diagnostics that say exactly what's wrong (DNS, port, rate limit) |
| 8 | Logs | Search across services + proxy, context lines, request tracing; live tail only while open |
| 9 | Databases & backups | Backup health proven by restore tests; restore with typed confirmation + 2FA + rehearse |
| 10 | AI & MCP | Approval queue with dry-run diff; MCP tokens; AI activity |
| 11 | First run | Setup token → admin + 2FA → server checks → connect GitHub → first deploy |
| 12 | Updates | ServerDock update (channel, release notes, signature, safe handover); Docker engine versions; app updates with policy and safe steps |
| 13 | Settings | General (timezone, builds, cache), users, security & tokens (expiry, key backup), backup storage, notifications, update policy, privacy (no telemetry), danger zone (backup, restore, uninstall) |
| 14 | Docker | Everything Docker runs here, ServerDock's or not (Containers, Images, Volumes, Networks); read-only, with clean-up previews that need a typed confirmation in a signed-in session (plan 0022; mockups in `docs/design/docker-page/`) |

Gap-check features shown in the wireframes: local-folder source, registry login, volumes, web + worker processes, MongoDB/ClickHouse (New service); Docker resources view, disk cleanup preview, Cloudflare Tunnel, security checks (Servers); vulnerability scan and project export (Service detail); tunnel exposure (Domains); disk alert (Overview).

## Principles (shown in the wireframes)

- State is the product: show host, version, SHA, time; say `unknown` when unknown.
- State uses a word plus a symbol, never colour alone. The status symbols are the five icons of `StatusIcon.svelte` (plan 0025), one meaning each: error (`--red`), warning and high (`--amber`), info (`--info`) and ok (`--ok`). Other glyphs (● ◆ ◇ ◌ …) stay until a follow-up. Field errors use no icon: red text (`--red`, semibold), a red 2 px border, `aria-invalid` and `aria-describedby`. Only `--red` may colour text; amber, info and ok colour icons and borders only (`web/scripts/contrast-check.mjs` enforces it), and a triangle glyph may not appear in `web/src` (`scripts/no-triangle.test.mjs`). A badge is an outlined pill that keeps the symbol and the word; a strong state has a 2 px border, an unknown one a dashed border. Background-painted dots are not used (forced colours drop them).
- Failures always come with evidence and a next step.
- Destructive actions name the exact target; restore, terminal and secret reveal need a signed-in session (ADR 0052).
- The sidebar always shows ServerDock's own RAM, CPU and version ("ServerDock itself") at its bottom, on every page; on a phone they are the last item of the menu. They say "unknown" when a figure cannot be read.
- Works on a phone; 44 px touch targets; WCAG 2.2 AA.

## The look (Panel v2, plan 0016)

The approved mockups are in [docs/design/panel-v2/](design/panel-v2/) (HTML, with PNG shots in `shots/`; each batch's own screenshots are in `shots/batch-a` to `batch-g`).

- **Tokens only.** Colours come from the custom properties in `web/src/app.css` (`--bg`, `--surface`, `--surface-soft`, `--surface-2`, `--line`, `--line-2`, `--field`, `--text`, `--muted`, `--faint`, `--accent`, `--code-bg` and the rest). No literal colour appears in a component (`web/scripts/contrast-check.mjs` enforces it and checks the contrast of the pairs that matter). A dark variant maps the same tokens; increased contrast and forced colours have their own blocks.
- **Colours (December 2026 clean-up, replaces the blue-black rebrand in the panel).** Neutral greys: dark page `#0A0A0B`, light page `#FAFAFA`. The primary button is near-white on dark and near-black on light; every other button is quiet. Lime (dark) and deep green (light) mark only what is running or measured: the Running dot and the usage bars. Amber is never text. `web/src/app.css` holds the values and the contrast check covers every pair in all four themes.
- **Borders.** A `--line` border is decoration and never carries meaning. State uses a 2 px `--text` border plus a word (the selected kind, the current stage, an invalid field, a strong badge).
- **One breakpoint, 900 px.** Below it the menu is behind a Menu button, two-card rows become one column, and tables become lists of short lines (`ResponsiveTable`: a real `<ul>`). On a service page the bar shows the service's name (a `<p>`, not a heading) and its state.
- **No inline styles.** The Content-Security-Policy forbids them; bars are `<meter>`, layout is classes.
- **Usage bars.** `Ring.svelte` (the name is from plan 0017) draws a horizontal bar as inline SVG (CSP-safe): one image named by a sentence that says the whole reading, with the numbers beside it as ordinary text. A missing figure says "◌" and the reason, never 0.
- **A threshold is a word.** From 90 % a bar says "High" with the high icon (hidden from screen readers, because the image label already ends ", high"). Colour never carries the level.
- **Targets.** Every control is at least 44 px on phones and touch screens, and 36 px with a mouse on a desktop (`--target`; sidebar links are 32 px there). No page scrolls sideways at 320 px.
- **Finding your way.** Home is the first page (`/`), and the projects are at `/projects`. The menu has Home, Projects, Databases and Templates, then Infrastructure, then Settings in four groups that fold. A service has its tabs in one row directly under its name: General (what runs now, traffic, container, usage, image updates, then the settings), Domains, Deploys, Builds, Logs, Monitoring, Environment, Protection and Jobs. See [design-system.md](design-system.md#the-dashboard).
- **Adding something.** Four tiles, the same on each create page: Docker image, Git repository, Docker Compose, Database. The form asks only for what is needed; public port, health check, strategy and timings are under Advanced, and variables have their own closed section.
- **Code and long names** wrap at spaces, `/`, `:` or `.`, never in the middle of a word.
- **Fonts and icons.** System fonts only; icons and the logo are inline SVG in `currentColor`.

### Sign-in, setup and status icons (plan 0025)

Mockups: [docs/design/auth/](design/auth/index.html) and [docs/design/icons/](design/icons/index.html).

- **One card.** Sign-in, two-factor, setup and signed-out share `AuthCard.svelte`: a 400 px card (560 px for setup) centred in the window, the 40 px mark and the name above a centred heading, labels above full-width 44 px controls. The footer of the sign-in page shows the address the page was reached on (`location.host`) and a link to the certificate check. It never prints a certificate fingerprint: a page can print any value.
- **Status icons.** `StatusIcon.svelte` draws error, warning, high, info and ok (and the passkey fingerprint) inline in `currentColor`; the tone comes from `--red`, `--amber`, `--info` and `--ok` (`.icon-*` in `app.css`). Data-layer marks are `{ symbol?, icon?, word }` (`lib/mark.ts`); `Mark.svelte` draws one. Server headings still start with a glyph: `splitHeading` (`lib/heading.ts`) maps a leading ▲ to warning, ✕ to error and ● to ok, and the codes `proxy_config_failed`, `cert_key_lost` and `cert_put_refused` to error. Icons are `aria-hidden`; the word beside them is the meaning. `data-icon="<name>"` is the hook for tests.
- **Password field.** `PasswordField.svelte` has a Show/Hide button inside the right edge (`aria-pressed`, `aria-controls`, a visible word, 44 px) that goes back to hidden after a submit or a failure, and a Caps Lock hint (the warning icon and words) linked by `aria-describedby`, never a live region.
- **One-time code.** `OtpInput.svelte` is ONE real `<input inputmode="numeric" autocomplete="one-time-code" maxlength="7">` over six drawn cells in two groups of three (48 x 56 px, 42 x 52 px under 360 px). Paste and autofill fill all six; the code is never sent before Verify and is cleared after a failure. The active cell has a 2 px `--accent` ring and a caret that blinks only without `prefers-reduced-motion`; an invalid code turns every cell border `--red`.
- **Passkey waiting state.** While the browser's passkey sheet is open the page shows the fingerprint, "Waiting for your passkey…" and a Cancel button. Cancel calls `abort()` with no reason, so the browser rejects with an `AbortError`; `getPasskey` also treats any rejection after an abort as a cancel. The page says "The passkey request was cancelled. Nothing was sent." as a polite status (not an alert), and focus returns to the passkey button.

### Settings home, sub-pages and dialogs (plan 0027)

Mockups: [docs/design/settings/](design/settings/index.html).

- **A home, not a second sidebar.** `/settings` is a grid of cards in four groups. A card is one link (icon box and chevron decorative); its status line is always a status icon plus words and comes from `settings.summary`, read once on load and on Refresh. A section that could not be read says "Status unavailable" and its card still opens. A "Needs action" strip repeats the worst warning or error. The main sidebar links to the home ("All settings") and to each section.
- **Breadcrumb and back.** Every section page starts with `SettingsSection`: a breadcrumb (`Settings › Security › Sessions`, the last item `aria-current="page"`), the page's one `<h1>` (it takes focus on arrival and sets the tab title "Sessions · Security · Settings · ServerDock") and a description. Under 900 px the breadcrumb is one 44 px "Back to Settings" link with the section name beside it, and the `<h1>` stays in the page, visually hidden, with the full "Security: Sessions".
- **The sub-page rule.** A section gets sub-pages only when it would otherwise scroll past about two screens at 1280 x 800. Sub-pages are `SubPages` links, never ARIA tabs, so Back, bookmarks and deep links work: the current link has `aria-current="page"` and a filled, bordered tab (`.tabstrip`, shared with the service tabs); a count is written as text; a page with a problem shows the warning or error icon and the hidden words "(problem)". Security has six pages, Backups three; every other section is one page.
- **Forms are dialogs.** A form that changes something opens in `Dialog.svelte` (native `<dialog>`: focus trap, Escape, focus back on the opener; full screen on a phone with the buttons pinned at the bottom). A label ending "…" still means a step-up follows. Errors inside the dialog use the dialog's own alert; what a dialog holds (a private key, a token shown once, a passphrase) is wiped by its `onclose`. A dialog with codes that are not saved yet is not dismissable by Escape. `FormDialog` stays the one-field confirmation.
- **Old URLs.** `redirectFor` (`lib/settings.ts`) maps `/settings/security#sessions-heading` and its siblings, `/settings/backups#target` and `/settings/maintenance` to the new pages. The redirect runs in the browser, on mount and after every navigation, because the hash is not sent to the server.
- **Certificates.** The list (`/settings/certificates`) and the detail page (`/settings/certificates/<name>`) show a status that is always icon plus words: Valid, Expires in N days (30 or fewer), Expired N days ago. Browsers reject it, Not used. The Add and Replace dialog reads the chain 400 ms after it stops changing (`certificates.inspect`, no key, no step-up); the key goes only with Save, lives only in the dialog and is wiped on close, on `pagehide` and after every Save. Delete is `aria-disabled` while a domain uses the certificate, with the reason as its description, and stays focusable. A domain's Certificate page is a choice between Let's Encrypt and a stored certificate that covers it.

### UX polish before v0.1.0 (plan 0020)

Mockups: [docs/design/ux-polish/](design/ux-polish/).

- **Relative times, once.** The Services list's Last deploy column says "18 min ago" under the result, measured from when the list was loaded (it never ticks, and the header says when that was). The full UTC time stays beside it: hidden text in the table, a visible second line in the card layout. Every other time in the panel is still an absolute UTC time.
- **Collapsible projects.** Each project on the Services list is a `<details>` with its heading in the summary. A collapsed project keeps a summary of pills (words first; a problem has a 2 px border), so a problem is never hidden. Which projects are collapsed is kept in this browser only (`localStorage`, in `try/catch`, at most 100 names); a filter opens the projects that match and hides the rest without changing what was stored. The filter (search, four chips, Expand all, Collapse all) works on the loaded list and sends no request.
- **Theme.** System, Light or Dark in the sidebar footer; it is per browser. A two-line script in `index.html` sets the choice before the first paint (the Content-Security-Policy allows it by hash).
- **Notices and problems.** A notice (something that happened and needs nothing from you) has a "Notice" tag and a Dismiss button; a problem has neither and leaves only when it is fixed. Dismissals are stored on the server, so they hold in every browser; Settings › Backups › Show dismissed notices brings them back. The Getting started checklist is hidden the same way.
- **Runtime card.** The service's General tab shows the real Docker container names with a Copy button, and under "Commands for the server" a copyable `docker exec -it <name> sh` and `docker ps --filter 'name=^sd-<project>-'`. Copy reports "Copied the container name." or says it could not; the text is always selectable. Nothing here runs a command for you.
- **Pointer cursor** on every control you can use (radios, checkboxes, their labels, selects, summaries); `not-allowed` on a disabled one.

### Servers (plan 0031, M10b)

- **`/servers`** (Infrastructure › Servers in the sidebar) replaces Settings › Servers; `/settings/servers` redirects in the browser and focus goes to the new `h1`. A table with Name, Status (icon plus word), Projects, Services, Agent (version, an upgrade flag), Certificate (expiry) and Last seen; "This server" is the first row. "Add server" is the existing dialog. `/servers/[name]` shows the status as a definition list (unknown values say why), Needs attention with a fix per line, the server's projects and services, and Check now (announced), Re-enroll and Revoke. Nothing polls.
- **New service.** For an image source, the project field picks an existing project (its server shows read-only) or names a new one, which shows a "Server" select when a server is enrolled. A project's server is fixed. Choosing a remote server hides Public port and Bind mounts with a one-line reason.
- **Banners.** Project and service pages show "on web1" in the header. When that server is offline, revoked, checking or too old, a banner states what is known and since when, and the deploy buttons are disabled with the reason as visible text. Metrics read "Not available for servers other than this one yet", never zero.
- **Registries.** The list has a "Sent to" column ("This server only", or this server and the servers allowed), and a checkbox group "Servers allowed to use these credentials" edits it. The re-enroll dialog names the registries whose permission will be cleared.
- **Overview › Needs attention** has one entry per server reason.
