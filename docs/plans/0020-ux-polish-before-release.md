# Plan 0020 — UX polish before v0.1.0

**Status:** APPROVED (reviewer, 2026-12-11), Revision 1 with review round 1 resolved (see "Review round 1" at the end).

**Author:** planner (AI) · **Date:** 2026-12-11

**Source:** the maintainer's review of the live panel (2026-12-11, items 1 to 9), three items from a comparison with another self-hosted PaaS (items 10 to 12), and a cursor fix (item 13). **The maintainer accepted the recommended defaults**, so this plan makes decisions. QUX-1 is settled (refuse an upload when the passphrase is weak or its strength is unknown) and so is QUX-2 (a visible on/off switch for off-site copies, on by default). Where a request cannot be met as written, the plan says so and proposes the closest honest alternative (D12).

**Mockups:** [`docs/design/ux-polish/`](../design/ux-polish/index.html), one HTML file per changed screen, each in light and dark, static, in the panel-v2 style. **The coordinator revised 01 (collapsible projects, filter row, fixed shared column widths) and 03 (Running now grouped into Deploy, Health and Usage with a memory bar).** Those revisions are binding and this plan follows them. The mockups are binding for layout and wording once the maintainer approves them (step 0). Where a mockup draws a control under 44 px (the filter chips, the search box, the Expand and Collapse links, the service name link in 01), the build uses 44 px; `docs/ui.md` wins over the drawing.

**Roadmap items served** (`docs/roadmap.md`, Phase 1):
- "Accessible, phone-usable UI for all of the above" (line 61): items 1 to 8, 10, 11 and 13.
- "Docs site with first-deploy guide; in-UI docs links and empty-state hints" (line 55): item 8.
- "ServerDock state backup + rehearse restore … archives stay on the server until M6" (line 56): item 9 takes the archives off the server now that M6's S3 target exists.
- "Web terminal" (Phase 2, line 76): item 11 is a stop-gap until it arrives, not the terminal itself.

**Binding inputs:**
- `CLAUDE.md`, `docs/ui.md` (tokens only, one 900 px breakpoint, no inline styles, word plus glyph for every state, 44 px targets, WCAG 2.2 AA), `docs/architecture.md` (footprint budgets, Background work), ADR 0014 (Compose), ADR 0015 (backups), plan 0010 (state backups), plan 0017 (Overview), plan 0016 (panel v2).
- `web/scripts/size-limits.mjs`: `BUDGET` 251,500 B, 251,487 B used. The maintainer approved a measured raise for this plan (Footprint).
- **Plan 0019** ([versions kept and disk use](0019-versions-kept-and-disk-use.md)) and **plan 0018 / ADR 0022**, in flight in the same period. See "Files shared with plans 0019 and 0022" below.
- Code at `main` (`9819485`), read for this plan:
  - web: `routes/(shell)/services/+page.svelte`, `(service)/+layout.svelte` (the three top cards), `(service)/+page.svelte`, `lib/ResponsiveTable.svelte`, `lib/UsageCard.svelte`, `routes/(shell)/+layout.svelte` (sidebar), `routes/(shell)/settings/+layout.svelte` (no `+page`, hence "Page not found" at `/settings`), `routes/(shell)/databases/+page.svelte`, `databases/[project]/[name]/+page.svelte` (the cron field, lines 196–210), `lib/overview.ts` (`attentionEntries`), `lib/maintenance.ts`, `app.css` (cursor rules at 190, 385, 397, 769, 945), `app.html`;
  - Go: `internal/api/spa.go` (the CSP hashes every inline `<script>` of `index.html` on first use), `cmd/serverdock/maintenance.go` (`status` 370–447, `attention` 457–489, `taskStateBackup` 216–237, `setPassphrase` 523–560 with its `WriteTx` at 548–555), `internal/housekeeping/housekeeping.go` (`Run` 189–227 records the message and the error, `TaskTimeout` 10 min at 231, `Enabled`: an absent switch row means on), `internal/housekeeping/actions.go`, `internal/statebackup/` (key.go: argon2id → X25519 public key kept; the archive MAC key derived from the same seed, `NewKey` 163–184, kept **sealed with the master key** in `meta`), `internal/backup/stream/s3.go` (`NewUpload`, `GetObject`, `DeleteObject`; `S3Config` redacts in `String`/`GoString`/`Format`), `internal/backup/backup.go:93-94` (`backups.target_get` is `ScopeAdmin`), `internal/backup/cron.go` (accepts `*/6`), `internal/agentops/handlers.go` (`containerName` regex and `maxContainerName` 87–92; `inspect` 655–680 returns `restart_count` and `started_at`), `internal/deploy/spec.go:51` (`ContainerName` = `sd-<project>-<service>-d<deploy id>-a<attempt>`; **the `d` number is the internal deploy id, not the per-service "#N"**), `internal/deploy/metricsaction.go`;
  - e2e: `web/e2e/services.spec.ts`, `overview.spec.ts`, `service-detail.spec.ts`, `m6.spec.ts`, `maintenance.spec.ts`, `shell.spec.ts`, `screens.capture.ts`.

### Files shared with plans 0019 and 0022

| File | Who else changes it | Rule |
|---|---|---|
| `internal/agentops/handlers.go`, `internal/agent/protocol.go` | 0019 (a `disk_usage` op and its op-table entry) | This plan only adds an optional result field to `container_inspect`; no op-table change. Rebase on whichever lands first; no reordering of the table. |
| `web/src/routes/(shell)/+layout.svelte` | 0019 and 0018/0022 screens | This plan adds `ThemeSwitch` above the status aside only. |
| `docs/architecture.md` (line 342 budget row, Background work, lazy list) | 0019 | The second plan to merge rewrites line 342 so it lists every raise (Footprint). |
| `docs/security.md` | 0019, 0022 | Separate rows; no shared row edited. |
| `web/e2e/screens.capture.ts` | 0019 | Separate views and mocks. |
| `web/scripts/size-limits.mjs` | 0019 | Each plan adds its own `JS_TRACKS` entry; `BUDGET` by the shared rule (Footprint). |
| `docs/api/openapi.json`, `web/src/lib/api-types.ts` | 0019, 0022 | **Generated. Never merged by hand:** after a merge or rebase, run `make openapi` and `make web-types` and commit the result. |
| `CHANGELOG.md` `## Unreleased` | 0019, 0022 | Each plan its own `###` section. |

## Out of scope

- A browser terminal or any new way to run commands in a container (item 11 only shows a command to copy).
- Running `docker compose`, or generating a Compose command or file (D12).
- In-panel restore of a state archive from S3, and `serverdock state fetch` (D9: v0.1.0 ships upload, verify, retention and a documented manual restore).
- A separate S3 target for state archives (they use the one database-backup target).
- Per-user preferences on the server (the theme and the collapsed projects are per browser).
- Server-side changes to the backup schedule model (presets are a UI over the cron field).
- Changes to the Deploys tab, the service Settings tab or Settings › Housekeeping (plan 0019 owns them).
- New polling, auto-refresh, ticking clocks, or relative times that update by themselves.
- New background work: no goroutine, ticker, timer or wakeup. Item 9 adds work inside the existing daily housekeeping job only.
- Server-side filtering or search of services (the list filter is in the browser).
- A database migration. **There is none:** the new stores are `meta` rows.
- Multiple servers (Phase 2).

## Design

### D1. Services list: collapsible projects, filter, compact rows (item 1; mockups 01, 02)

**Header.** Unchanged actions (Refresh, Compose stack, New service). The subtitle: "5 services in 2 projects · relative times are from 12:23 UTC, when the list was loaded".

**Filter row** (a `role="group"` named "Filter services"), above the projects:
- A search field, label "Filter by name or image" (visually hidden label, visible placeholder), matching the service name and image reference, case-insensitive, as you type.
- Chips, one chosen at a time: **All** · **Needs attention** · **Deploying** · **Not deployed**, each with its count. They are buttons with `aria-pressed`. "Needs attention" uses the same rules as the Overview's service entries (`attentionOf`), so the two pages agree.
- **Expand all** and **Collapse all** at the right.
- Everything happens in the browser on the list already loaded. **No request.** A status line (polite live region) says "Showing 2 of 5 services" when a filter is active and "No services match. Clear the filter" (a button) when none do.
- The filter is not remembered across visits; the collapsed state is (below).

**Projects are native disclosures** (`<details class="proj">`), open by default:
- The `<summary>` holds the project name as an **`<h2>` "Project shop"** (the word "Project" visually hidden; HTML allows heading content inside `summary`), the service count, and summary pills: "● 3 running", "… 1 deploying", "▲ 1 failed deploy", "▲ 1 out of memory", "◌ 1 unknown". **A problem pill has a 2 px `--text` border**, so a collapsed project never hides a problem. Pills are words plus glyphs.
- **Collapsed state per browser:** `localStorage['sd-services-collapsed']` holds the names of collapsed projects (JSON array, at most 100 names; unknown names dropped on load). Every access is in `try/catch`; blocked storage means every project opens on each visit. Toggling a project, Expand all and Collapse all write it.
- While a search or a chip other than All is active, projects with a match are shown open and projects without one are hidden, **without changing the stored state**. Clearing the filter restores it.
- If the accessibility review finds that a screen reader reads the heading inside the summary badly, the fallback is a visually hidden `<h2>` just before each `<details>` and plain text in the summary. Test ids and the heading name stay the same either way.

**Columns, from eight to four,** with **fixed shared widths** so columns line up across projects (`table-layout: fixed`, one `<colgroup>`: Service 30 %, State 17 %, Address 26 %, Last deploy 27 %):

| Column | Content |
|---|---|
| Service (row header) | The name as a 44 px link, then the image reference as a quiet second line. Long values are cut with "…" (`text-overflow: ellipsis`); the full value is in visually hidden text and in `title`. |
| State | `StateBadge`. An out-of-memory event stays as a bold second line, "▲ Out of memory 02:23 UTC". |
| Address | The primary domain with its HTTPS state and "and N more", else the public port address with "Plain HTTP, public port", else "Not exposed". Cut with "…" like the image. |
| Last deploy | One line: "#128" (link to the deploy page), the glyph and word ("▲ Failed", "✓ Succeeded"), then a relative time. A failed deploy that left the old version serving adds "#127 still serving". A running deploy keeps the "… Deploying #32" badge with its stage. |

Every cell has a main line and at most one quiet second line.

**Memory and Live deploy leave the list.** Both are on the service page's Running now card (D2).

**Relative time, and why it is allowed here.** `docs/ui.md` prefers absolute times. The maintainer asked for "2 h ago" in this one column, so:
- it is computed once from the list's load time, never ticks, and changes only on Refresh;
- each one is a `<time datetime>` followed by visually hidden text ", finished 2026-12-09 12:05 UTC";
- in the card layout (below 900 px) the full time is **visible** on the second line;
- wording: "just now" under 1 min, "N min ago", "N h ago" under 48 h, "N days ago" (a pure function in `lib/time.ts`, unit-tested);
- `docs/ui.md` records this as the one exception.

**Width.** With fixed layout the table cannot be wider than its card, so from 900 px up nothing scrolls sideways and the scroll cue never shows; long values are cut, not wrapped. Below 900 px the existing card list applies (`ResponsiveTable` cards inside each open `<details>`).

**E2e changes (`web/e2e/services.spec.ts`):**

| Test (line) | Asserts today | Change |
|---|---|---|
| 9 (empty server) | "No services yet" on Overview and Services; axe | Unchanged: with no services there are no projects, no `<details>` and **no filter row** (the filter row is shown only with at least one service). The Overview also shows Getting started now; the test's headings still match (D8 mocks). |
| 22, 72 (seeded, grouped by project) | `heading` "shop"/"blog" level 2; rows by `[data-row]:visible`; tables named "Services in shop" | Pass unchanged: the `<h2>` is inside the summary; projects are open by default in a fresh context. |
| 90 (scroll box at 900 and 960 px) | The table overflows, ArrowRight scrolls it, the cue shows | **Rewritten.** At 900, 960 and 1456 px: no page or box overflow, the cue is hidden, the group has no `aria-describedby`, the box is still a named focusable group, the row link's focus ring is not clipped. **Fallback** if CI fonts still make a fixed-layout header word split at 900 px (test 138): turn on `cardsWhenTight` for this table, and this test then accepts either "table fits" or "cards shown, no visible table" at 900 px, never a scrolled table. The overflow-and-cue path stays covered by `security.spec.ts` (Sessions table), so it is not lost. |
| 138 (63-character name, header words) | No page overflow 900–1040 px; header words whole | Unchanged; the long name is cut with "…" and its accessible name is whole (new assertion). |
| 164 (63-character name at 320 px) | No overflow; link 44 px | Unchanged; also asserts the project summary does not overflow at 320 px. |
| 178 (Name column < 110 px at 920 px) | Name column as narrow as its content | **Replaced:** the four column widths are equal across two projects (same `x` and `width` for each `th`, ±1 px) at 920 and 1456 px. |
| 200 (one-line names at 1040 px) | Short names on one line | Unchanged. |
| 222, 242, 255 | State words and glyphs, `:8081`, `#3`, Refresh, load failure | Unchanged. |
| 425–448 (Overview with services) | Fact "1 of 4 running"; each state word on `/services`; activity | Unchanged. |
| 450–538 (Overview Needs attention, OOM, exposure) | Entry texts by `getByTestId('needs-attention')` and `attentionKind` | Unchanged texts: problems get no tag word (D7), so `toContainText` matches as before. Each test now mocks `overview.setup` hidden (D8) so no extra card appears. |
| 552 (idle 30 s) | No requests from Services and Overview | Unchanged; typing in the filter and toggling projects send nothing (new assertion). |
| 646 (44 px targets) | New service, Refresh, name link | Adds: search field, each chip, Expand all, Collapse all, a project summary, each 44 px. |
| 768 ("Project shop" headings; no regions) | | Unchanged. |

**New tests:** the four headers in order and no Memory or Live deploy column; the OOM line; relative time with its hidden full time (fixed clock) and the visible full time at 390 px; "#127 still serving"; search narrows rows and announces "Showing N of M"; each chip; "No services match" and its Clear button; collapsing a project hides its rows and keeps its summary pills, with a problem pill present when collapsed; the collapsed state survives a reload and is ignored when `localStorage` throws; Expand all and Collapse all; keyboard: Enter and Space on a summary toggle it.

### D2. Service detail top cards (item 2; mockup 03)

The three cards become **Running now**, **Traffic** and **Runtime** (D10 to D12). The Strategy card's facts move into Traffic, so the row stays at three cards.

**Even heights.** The `.row.three` grid keeps `align-items: stretch`; each `Card` in it gets `height: 100%` and a column flex body, so the footer line sits at the bottom. Below 900 px the cards stack in source order (Running now, Traffic, Runtime), so reading and visual order match.

**Running now** (`data-testid="card-running"`, kept), grouped as in mockup 03. Each group has a small `h4`-level heading under the card's heading (level one below the card title, whatever `Card` gives it) and a `<dl>`:

| Group | Rows | Source | Unknown |
|---|---|---|---|
| **Deploy** | Live "#127", "since 2026-12-09 09:11 UTC"; Image | `services.get` (today) | — |
| **Health** | Up "3 h 12 min", "since 09:11 UTC"; Restarts "0" | `services.runtime` live container `started_at` (against `sampled_at`) and `restart_count` | "◌ Unknown" with the reason |
| **Usage** | CPU "1.4 %", "of one core"; Memory "212 MiB / 512 MiB limit" with a bar | `services.runtime` `cpu_pct`, `mem_bytes`, `mem_limit_bytes` | "◌ Unknown, no sample in the last minute yet"; the limit alone still shows |

- **The memory bar** is a `<meter min="0" max="limit" value="used">` (the CSP forbids the mockup's inline `style` width, and `docs/ui.md` says bars are `<meter>`). It has `aria-hidden="true"` because the figures beside it are the text; it appears only when both the value and a limit are known. No colour change at any level.
- **Restarts wording:** Docker's `RestartCount` counts restarts since the container was **created**, while `StartedAt` moves on each restart. The second line therefore reads "since this deploy's container was created", not "since container start" as drawn; this is a wording correction, not a layout change.
- The card header says "read 12:23 UTC" (`sampled_at`). The footer points to the Usage card on the Deploys tab for history.
- The state warnings (missing, exited, restarting, unknown) and the pending-changes line stay, under the groups. With no live version the card stays as today and `services.runtime` is not called.

**One read, on request only: `services.runtime`** (new, read scope, read risk).
- Input `{service}`. Output: `{service, sampled_at, cpu_pct?, mem_bytes?, mem_limit_bytes?, containers: [{name?, role, state, started_at?, restart_count?}], note?}`. An absent field means unknown, never 0.
- CPU and memory: the newest point of the last minute from `Collector.Fine` through the existing `toPoint`, **the same figure `metrics.service` returns as `latest`**, without sending up to 240 points on every service page and tab.
- Containers: the service's entries in the deploy state map (normally one; two during a blue-green switch; at most three), each with one `container_inspect` (existing local-only op, short timeout). `role` is `live` (the active deploy), `candidate` (newer) or `old`. A failed inspect leaves that container's optional fields out and sets `note`.
- Called by the layout when the service loads and on Refresh, never on a timer. The layout loads once per service, not per tab.
- Considered: calling `metrics.service` from the card. Rejected: it sends up to 240 points and gives no uptime or restarts.

**Traffic** (`data-testid="card-traffic"`, kept): Address, Health check, then a **Strategy** row (the word, the consequence sentence, "Drain 10 s · stop grace 10 s") and the forced stop-first hint (`data-testid="strategy-forced"`). `data-testid="card-strategy"` moves to the Strategy `dd`, so `service-detail.spec.ts:78` keeps working.

**The shared-address warning** (`data-testid="sec6"`, kept on the element) becomes a `<details>`:
- `<summary>`: "▲ Shares the panel's address" with "Why?" at its end; at least 44 px tall; the warning word and glyph are visible while closed.
- Body: today's `sharesPanelText` and the "Read about this (opens GitHub)" link.
- Closed by default. The text is in the DOM while closed, so `service-detail.spec.ts:77, 254, 446` still pass.
- Route errors and stale-route warnings stay as visible lines (they need action).

### D3. `/settings` redirects to `/settings/security` (item 3)

`web/src/routes/(shell)/settings/+page.ts` with `redirect(307, '/settings/security')` in `load`. No Go change (the SPA fallback serves `index.html`). Test: `/settings` lands on Security with its h1 focused; Back does not loop.

### D4. Theme switch: System, Light, Dark (item 4; mockup 04)

**Placement:** the sidebar footer, above "ServerDock itself"; on phones, in the open menu before "ServerDock itself". Not in Settings: Settings holds server-wide settings, and this choice belongs to one browser.

**Control:** a `<fieldset>` with the legend "Theme" and three native radios drawn as a segmented control (each part 44 px). The chosen one has a 2 px `--text` border and bold text.

**Storage:** `localStorage['sd-theme']` = `light` or `dark`; System removes the key. Every access is in `try/catch`.

**CSS (`app.css`):**
1. `:root { …light… }` (unchanged);
2. `@media (prefers-color-scheme: dark) { :root:not([data-theme='light']) { …dark… } }`;
3. `:root[data-theme='dark'] { …dark… }` (the same tokens again);
4. `:root[data-theme='light'] { color-scheme: light }` and `:root[data-theme='dark'] { color-scheme: dark }`;
5. the `prefers-contrast: more` dark sub-block gets the same two selectors.

Forced colours are untouched and still win. `web/scripts/contrast-check.mjs` learns the selectors and checks all four token sets. `light-dark()` was rejected (Safari 17.5+ only, with broken tokens below that).

**No flash:** one inline script in `web/src/app.html`, before `%sveltekit.head%`:

```html
<script>try{var t=localStorage.getItem('sd-theme');if(t==='light'||t==='dark')document.documentElement.dataset.theme=t}catch(e){}</script>
```

CSP-safe with no policy change: `spa.go` hashes every inline `<script>` of the embedded `index.html`. Only the two literal values are accepted. The `theme-color` meta tags still follow the system (cosmetic).

**Component:** `web/src/lib/ThemeSwitch.svelte` (about 40 lines), in the shell, so it is first-load JS.

### D5. Database backup schedule presets (item 5; mockup 05)

The "Schedule (cron)" field becomes a fieldset "When to back up":

| Choice | Saved as |
|---|---|
| Daily at 03:00 | `0 3 * * *` |
| Every 6 hours (00:00, 06:00, 12:00, 18:00) | `0 */6 * * *` |
| Weekly on Sunday at 03:00 | `0 3 * * 0` |
| Off | `""` (as today) |
| Custom (cron) | the field's value; the field appears under the choice |

- Times are in the timezone field, which stays.
- On load, an exact match selects the preset; anything else, `@daily` included, selects Custom with the expression. Nothing is rewritten silently.
- Custom's validation is today's; its error selects Custom and is linked from the summary.
- Server and `backups.schedule_set` unchanged. The Databases list uses the same words.
- `lib/databases.ts` gains `PRESETS` and `presetOf(cron)`, unit-tested.

### D6. Databases: "New database" page (item 6; mockup 06)

- `/databases` shows only the list, with a primary **New database** button in the header; the empty state says "Create one with New database".
- The form moves unchanged to `/databases/new` (breadcrumb, engine as three radio cards, Create database and Cancel). No clash with `/databases/[project]/[name]`.
- On success: `goto('/databases/<project>/<name>')` with the server's notice handed over through `flow.svelte`, shown once there. On error: stay, keep values, focus the summary.
- A dialog was rejected: the create needs a step-up prompt after submit.
- **E2e (`m6.spec.ts:25, 34`):** open `/databases/new` before filling; after create, expect the database page and the notice.

### D7. Needs attention: Dismiss for notices (item 7; mockup 07)

**Rule:** an item is a **notice** if the server gives it severity `info`; only notices can be dismissed. Every problem (severity `warning`, and every service, domain, check, ShieldDock, exposure, Docker and proxy entry) has no Dismiss button and leaves only when fixed. **Only notices get a tag word**, "Notice" (dashed border). Problems keep their existing text, which already begins with its own word ("Problem: Free disk space", "Last deploy #3 failed"), so no line reads "Problem Problem:".

**Severity and text changes in `cmd/serverdock/maintenance.go` `attention()`:**
- `update_rolled_back`: `warning` → **`info`**. The previous version came back on its own, so nothing has to be fixed to keep ServerDock running. The text keeps saying that changes made during the trial were discarded, so the user can check them before dismissing; the Updates page keeps the full record.
- `state_backup_local_only`: stays `info`. With no target: "State backups are stored only on this server. Save an S3 target to keep copies off it." With off-site copies switched off (D9): "Off-site copies of state backups are switched off." With a target and copies on, it is replaced by D9's items.

**Storage: on the server.**
- One `meta` row, `attention_dismissed`: a JSON list of `{key, at}`. **At most 64 entries, `getting_started` never counted or evicted**; beyond 64 the oldest other entry is dropped.
- **Every change is one read-modify-write inside a single `WriteTx`** (read the row, change the list, write it back), so two dismissals at once cannot lose one.
- Each `AttentionOut` gains optional `dismiss_key`, set only for `info` items. Keys name the instance:
  - `update_rolled_back:<to>:<at>`, where `<at>` is `UpdateLastOut.At` in UTC, RFC 3339 to the second. (`At` is `EndedAt` when set and `StartedAt` otherwise, `maintenance.go:433-436`; `EndedAt` alone can be zero, so it is never used directly.)
  - `state_backup_local_only`, `state_backup_remote_off`;
  - `getting_started` (D8).
- **Filtering:** `status` computes each item's `dismiss_key` and leaves out an item only if that computed key is in the list. Warnings have no key, so they can never be hidden, whatever the list holds.
- **New action `attention.dismiss`:** input `{key}` or `{clear: true}`; mutate risk, admin scope, **session only** (API tokens and MCP clients are refused, so an AI client cannot hide a notice from the human), no step-up. Audited with the key as target. The server accepts only `getting_started` or the `dismiss_key` of an item it would show now. **Dismissing a key that is already dismissed succeeds** (idempotent; no second list entry, still audited). `{clear: true}` removes every entry, `getting_started` included; it is behind "Show dismissed notices" on Settings › Backups and updates.
- Per-browser storage was rejected: the maintainer prefers it to hold across browsers, a server row is tiny, and the audit row explains a "missing" notice.

**UI (`lib/overview.ts`, Overview card):**
- `Entry` gains `dismissKey?` and `notice: boolean` (true only for maintenance entries sent with severity `info`).
- A 44 px Dismiss button whose `aria-describedby` is the notice text.
- On success: the entry leaves, the status says "Dismissed: "…". It stays hidden in every browser.", and focus moves to the next Dismiss button, else the card heading, else the page h1. Refresh's count drops.
- On failure: an alert "Not dismissed: …", the entry stays, focus stays.

### D8. Getting started checklist (item 8; mockup 08)

A card at the top of the Overview, under the header and above the usage rings, until all steps are done or it is hidden.

| Step | Done when | Shown fact | Link |
|---|---|---|---|
| Deploy your first service | a service exists | "shop/api is running." (the first service and its state word) | `/services/new` |
| Give the panel a domain | `panel.status` has a domain | the domain | `/settings/panel` |
| Save an S3 target | the backup target is configured | **"Saved"** (nothing about the target) | `/settings/backups` |
| Add a notification channel | at least one channel exists | — | `/settings/notifications` |
| Set the backup passphrase | the state backup passphrase is set | — | `/settings/maintenance#backups` |

**"2FA set up" is not a step:** two-factor is required when the admin account is created (plan 0003), so it would always be ticked. The footer says so, and the backup passphrase takes the slot.

**Data: one new read, `overview.setup`, session only** (read risk; tokens and MCP refused). Output `{hidden bool, steps: [{id, done}], facts?: {service?, service_state?, domain?}}`.
- **It never returns the target's endpoint, bucket, region or access key.** `backups.target_get` is admin scope (`backup.go:93-94`), and this action must not widen it.
- The channel step reads only whether a channel exists, from the same table `notify.list` (write scope) reads; that is why the action is session only rather than readable by tokens. A signed-in session already sees all of this on the Settings pages.
- Five indexed `EXISTS` or single-row queries plus the dismissal row. Called with the Overview's other loads and on Refresh. Hidden or all done → no card.
- Considered: deriving it in the browser. Rejected: two more calls (`backups.target_get`, `notify.list`), and the hidden flag must come from the server anyway.

**Hiding:** "Hide this checklist" calls `attention.dismiss {key: 'getting_started'}`; focus goes to the h1 and the status says "Checklist hidden." "Show dismissed notices" brings it back.

**Progress:** "2 of 5 done" as text in the heading; a labelled `<meter>` as decoration.

### D9. Panel (state) backups to S3 (item 9)

**Scope for v0.1.0: upload, verify, keep N remote copies, a documented manual restore,** behind a visible switch that is on by default (QUX-2). In-panel restore comes later. Recorded in **ADR 0023, `docs/decisions/0023-state-archives-off-site.md`**.

**Key facts.**
- A state archive is encrypted to an X25519 public key derived from the backup passphrase by argon2id (ephemeral key per archive, ECDH, HKDF-SHA256, chunked AES-256-GCM). It holds the database snapshot (every sealed secret, the S3 secret among them), `DATA/keys` (the master key) and `DATA/pki`.
- **The server keeps two things:** the public key, and the **archive MAC key, sealed with the master key** (`statebackup/key.go:176-180`, `maintenance.go:542-555`). Every archive carries a MAC tag checked before restore writes anything.
- So: **someone who can only write to the bucket cannot forge an archive** (no MAC key), and cannot read one without the passphrase. **Root on the server can forge one** (it can open the MAC key with the master key) — but root on the server already owns everything the archive protects.
- **Upload the archive file unchanged; do not re-encrypt it.** Re-encrypting under the master key would make the copy useless when the server and its master key are lost. The passphrase is the root of recovery. This closes ADR 0015's consequence "Losing the master key loses every backup".
- **Key fingerprint:** each remote entry records `key_fp`, the first 16 hex characters of SHA-256 over the stored public key JSON. The Off-site row and the guide show which passphrase each copy needs ("needs the passphrase set on 2026-12-01, key `a1b2c3d4e5f6a7b8`"). Settings › Backups and updates shows the current key's fingerprint beside "Change passphrase".

**QUX-1 (settled): fail closed, atomically.**
- `state.set_passphrase` writes `meta` `state_backup_key_strength` = `strong` or `weak` **in the same `WriteTx`** as `metaBackupKey` and `metaBackupMAC` (`maintenance.go:548-555`): strong when `CheckPassphrase` returned no warnings, weak when it was set with `accept_weak`. A new strong passphrase overwrites `weak`.
- **No row means "strength unknown"** (every passphrase set before this change). Upload is refused for `weak` and for unknown, with the warning item `state_backup_passphrase_unverified`: "Off-site copies wait for a stronger backup passphrase. Set it again in Settings › Backups and updates." (warning, not dismissible). Local archives continue as before.

**QUX-2 (settled): a visible switch, on by default.**
- Settings › Backups and updates gets "Copy state backups to the S3 target", on by default, with this sentence: "Each copy holds everything needed to rebuild this server, including its master key and every secret, encrypted with your backup passphrase. Anyone who can read the bucket and knows the passphrase can open it."
- Stored with the other task switches: `housekeeping.set_task {task: "state_backup_upload"}` (an absent row means on, `housekeeping.Enabled`). `set_task` is already `Sensitive`, so turning it off needs a fresh two-factor code and is audited. `SetTaskIn.Validate` accepts the new name; it is not a separate task in `tasks()`, the state backup task reads it.

**Flow, inside the state backup task (daily housekeeping job and Back up now), after `statebackup.Create` succeeds:**
1. If no target is configured, the switch is off, or the strength is not `strong`: stop; the message says why ("stored on this server only", "off-site copies are switched off", "waits for a stronger passphrase").
2. Open the target as database backups do (`stream.NewS3`, the outbound-policy dialer, the sealed secret opened in memory only).
3. Upload `DATA/backups/state/<name>` to `<prefix>serverdock-state/<name>` with `stream.NewUpload` (one 8 MiB part in flight), hashing SHA-256 and counting bytes as it reads.
4. **Verify:** `GetObject`, hash it, compare size and SHA-256. A mismatch deletes the object and fails the upload. (The MAC cannot be checked without the passphrase; a byte-exact copy of a file the local step already verified is enough.)
5. Record the entry in `meta` `state_backup_remote`: `{name, key, endpoint, bucket, prefix, size, sha256, key_fp, uploaded_at, kept_by_bucket?}`, newest first. **The list holds at most 32 entries**; beyond that the oldest entries leave the list (never deleted from the bucket by this rule).
6. **Target change:** entries whose `endpoint`, `bucket` or `prefix` differ from the current target are **dropped from the list without deleting anything**, and the message says so ("The S3 target changed: 5 copies at the old target were left there and are no longer tracked."). Only entries for the current target are counted, pruned and reported.
7. **Retention:** keep the newest `statebackup.Keep` (7) entries for the current target that are not `kept_by_bucket`. For each older one, `DeleteObject` by its recorded key:
   - success → leave the list;
   - **access denied, or an object-lock or retention refusal** → mark `kept_by_bucket: true`; **no retry, and the task does not fail**; the message says "N older copies are kept by the bucket's lock or lifecycle rule";
   - any other error → keep the entry unmarked and try again next run.
   Objects ServerDock did not record are never touched (no bucket listing).
8. **Messages and outcome (honest):**
   - Success: "Archive X written and verified on this server. Uploaded to S3 and verified; 7 copies kept there." plus any target-change or lock sentence.
   - **Upload failure: the task returns the message "Archive X written and verified on this server. Upload to S3 failed: <reason, redacted>" together with the error**, so `housekeeping.Run` records outcome `failed` with that message (`housekeeping.go:206-214`). The local archive stays.
   - The upload **shares the task's 10-minute `TaskTimeout` with `Create`**. A timeout aborts the multipart upload (best effort) and is reported as an upload failure with "timed out". Archives are a few MiB, so this is far from the limit on a normal link; the guide mentions it for very slow links.

**Status in `system.maintenance` (read scope, so split by actor):**
- `local_only` becomes true only when no verified upload exists for the current target.
- New optional `remote`:
  - for **every actor**: `{enabled, target_configured, copies, newest?, kept_by_bucket_count}`;
  - **only for admin-scope or session actors**: `location` (`s3://<bucket>/<prefix>serverdock-state/`), `last_error`, and per-copy `key_fp`. Read tokens and MCP get counts and times only.
- New attention items, all warnings and not dismissible, with **generic text** (the reason is only in `last_error`): `state_backup_upload_failed` ("The newest state backup could not be copied to S3. The copy on this server is kept. See Settings › Backups and updates."), `state_backup_remote_stale` (newest remote copy older than 48 h while copies are on), `state_backup_passphrase_unverified` (above).
- Settings › Backups and updates: the switch and its sentence, an "Off-site copies" row (location, count, newest upload, which key each needs, last error, "kept by the bucket" count), the restore guide link, and "Show dismissed notices" (D7).

**Restore in v0.1.0: `docs/guides/restore-from-s3.md`.**
1. Install ServerDock on the new server (do not complete setup) and stop it: `sudo systemctl stop serverdock`.
2. Download an archive with any S3 tool (`aws s3 cp`, `mc cp`, the provider's console). Pick one whose key fingerprint matches the passphrase you have (the Off-site row and the file's entry show it).
3. `sudo serverdock state restore --rehearse <archive>` (checks the passphrase, the MAC and the archive; changes nothing), then `sudo serverdock state restore <archive>`.
4. Start ServerDock, sign in with the old account, then restore databases from their own S3 backups.
- **The guide notes that the off-site list itself (`state_backup_remote`) comes back from the archive.** It shows the copies known when that archive was made, not the archive's own upload or later ones. Untracked objects are never deleted by retention, so nothing is lost; they can be removed by hand.
- It recommends bucket versioning or object lock and a lifecycle rule (ADR 0015), and a long random passphrase kept off the server.
- Step 9's manual drill runs the guide end to end on a fresh VPS; if `state restore` cannot run on a never-set-up data directory, the guide or the command is fixed there and the plan records which.

**Where the upload runs:** in the control-plane process. ADR 0015 put database uploads on the agent because the dump comes from `docker exec`; the state archive is a file in `DATA` on the control plane's disk, and Phase 1 is one process. ADR 0023 records this, the key layout, retention by recorded key, lock handling, the target-change rule, the fail-closed strength rule, and the Phase 2 consequence (a remote agent never receives state archives). ADR 0015's consequences get a one-line pointer to it.

### D10. Runtime card: real Docker names (item 10; mockup 03)

The third card, **Runtime** (`data-testid="card-runtime"`), from `services.runtime`:
- One row per container: the name (`code`) with a **Copy** button, then "Live · ● running · up 3 h 12 min · 0 restarts". During a switch: Candidate and Live rows.
- "Every container of project shop": a copyable **`docker ps --filter 'name=^sd-shop-'`** (quoted, so the shell never touches `^`). The hint says "names that start with sd-shop-" (a project named `shop-x` would match too).
- **Where the name comes from:** `container_inspect` gains an optional `name`. The agent **matches the raw `info.Name` (leading `/` removed) against the existing strict `containerName()` regex and `maxContainerName` (`agentops/handlers.go:87-92`) before any cleaning**, and sends it only if it matches; otherwise the field is absent. Additive field on an existing local-only op (op protocol v1); no op-table change; `TestRemoteOKAllowlistIsHelloAndLogs` unchanged.
- **`services.runtime` checks again:** a name is returned only if it starts with `sd-<project>-<service>-d` for the requested service and the rest matches `[0-9]{1,18}-a[0-9]{1,9}$`. Otherwise `name` is absent and `note` says the name could not be confirmed.
- The `d` number is the internal deploy id, not the "#N" users see; the card never claims they are the same. (Mockup 03's `d127` beside "#127" is illustrative.)
- **Copy:** `navigator.clipboard.writeText` (the panel is always HTTPS). The status says "Copied the container name." or "Could not copy: select the text and copy it yourself." Text is always selectable; each Copy button has hidden text naming its target.

### D11. "Open a shell" bridge (item 11; mockup 03)

In the Runtime card, for the live container only:
- A copyable `docker exec -it <live container name> sh` (the name is regex-checked, D10, so it needs no quoting).
- Hint: "Run it on the server after you connect with ssh (root or the docker group). It is not recorded in ServerDock's audit log, and the name changes with each deploy. If the image has no `sh`, try `bash`. A browser terminal is planned."
- No ssh host or user is shown. No new endpoint or permission. With no live container or no confirmed name: "◌ No running container to open a shell in."

### D12. Effective Compose command (item 12): not built as asked; an honest note instead

**Finding:** ServerDock does not run `docker compose` (ADR 0014). It reads the file with its own allowlist reader and turns each Compose service into an ordinary ServerDock service in one project, with its own container names and labels. **There is no Compose project name (`-p`) and no `docker compose … up` command to show.** Showing one would be false, and running it by hand would start a second, unmanaged copy of every service.

**Built instead** (mockup 03, Compose example): the Runtime card carries a two-line note: "From a Compose file? ServerDock does not run `docker compose`. It reads the file and makes each Compose service a ServerDock service in project shop, with containers named `sd-shop-<service>-d<deploy id>-a<try>`. So `docker compose -p shop ps` finds nothing, and `docker compose up` by hand would start a second copy that ServerDock does not manage." with a link to the Compose guide section. Services carry no "came from Compose" marker, so the note is on every service. The `docker ps --filter 'name=^sd-<project>-'` command is the reproducible view of a stack.

**Follow-up (Phase 2, not built):** "Export the Compose model ServerDock applied" (resolved services, images, ports, volumes and limits, variable names but never secret values).

### D13. Pointer cursor on every clickable control (item 13)

Buttons and `a.button` have `cursor: pointer` (`app.css:190`, `:385`), and so do `.rows summary` (`:769`) and the summary at `:945`. Radios, checkboxes and their labels, selects, other summaries, file inputs and role-based controls do not. One global rule after the button rules:

```css
input[type='radio'],
input[type='checkbox'],
label:has(> input[type='radio'], > input[type='checkbox']),
select,
summary,
input[type='file']::file-selector-button,
[role='button'],
[role='tab'] {
	cursor: pointer;
}
:disabled,
label:has(> input:disabled) {
	cursor: not-allowed;
}
```

The existing `button[aria-disabled='true'], button:disabled { cursor: not-allowed }` rule stays. Without `:has()` support a label keeps the default cursor (the input still gets the pointer). The filter chips and Expand/Collapse are `<button>`s and already covered. About 120 B of CSS.

**Test** (`cursor.spec.ts`, desktop project): `getComputedStyle(el).cursor` is `pointer` for an Engine radio and its label and the "Start it now" checkbox and its label on `/databases/new`, a project `<summary>` on `/services`, the "Why?" summary, a theme radio and a `<select>` (Settings › Builds or Notifications); `not-allowed` for an `aria-disabled` button and a `:disabled` input.

### API, RPC and message summary

| Change | Kind |
|---|---|
| `services.runtime` | new action, read scope |
| `overview.setup` | new action, read risk, **session only**; no target details |
| `attention.dismiss` | new action, mutate, admin, session only, audited, idempotent |
| `system.maintenance` | `attention[].dismiss_key?`; dismissed items left out; `update_rolled_back` becomes `info`; `backup.remote?` (location, `last_error`, `key_fp` admin or session only); `local_only` narrowed; new attention codes `state_backup_upload_failed`, `state_backup_remote_stale`, `state_backup_passphrase_unverified` |
| `state.set_passphrase` | writes `state_backup_key_strength` in the same transaction |
| `housekeeping.set_task` | accepts `state_backup_upload` |
| `container_inspect` op result | + optional `name`, strict regex on the raw name (local-only op, additive, op protocol v1) |
| State backup task | uploads, verifies and prunes remote copies when allowed |

The remote op allowlist is unchanged. `docs/api/openapi.json` and `web/src/lib/api-types.ts` are regenerated (`make openapi`, `make web-types`), never merged by hand.

## Footprint budget

| Item | Expected | Gate |
|---|---|---|
| Idle RAM (S2, S4) | **No change.** No goroutine, ticker, timer or cache. A few small `meta` rows. | ADR 0008 bench, batch 1 |
| Idle CPU | **No change.** Item 9 runs inside the existing daily job. | bench |
| Daily job (item 9) | One 8 MiB part buffer and a 32 KiB read buffer while uploading, for seconds. The verify download doubles the transfer (the ADR 0015 trade-off). Peak RSS during the job rises by about 9 MiB at most and returns. | Fake-S3 test asserts one part in flight; bench peak in the PR |
| Per request | `services.runtime`: one indexed query, one collector lock, at most three short `container_inspect` ops (page load and Refresh only). `overview.setup`: five `EXISTS`-style queries. `attention.dismiss`: one `WriteTx`. | `EXPLAIN QUERY PLAN` in the PR |
| Go binary | About +25 KB gzip, no new module. Ceiling 22 MB gzip; 21.79 MB measured. | PR states the delta |
| `index.html` | About +150 B for the theme script (not in the JS budget). | — |
| SPA JS | **Estimate +6.0 KB gzip.** Theme switch +0.5 (first load); services list with filter, chips, collapse and storage +0.8 (net of removed columns); Running now groups, meter and Runtime with Copy +1.5; `/settings` redirect +0.1; schedule presets +0.6; New database route +0.4; Dismiss +0.5; Getting started +1.0; Settings › Backups switch, off-site row and "Show dismissed notices" +0.6. | `size-check.mjs` |
| SPA CSS | About +1.5 KB gzip: the duplicated dark tokens (about 0.3), the filter row, project summaries, Runtime and checklist styles, the cursor rule. Must fit `CSS_ALLOWANCE`; otherwise the PR measures the excess and asks the maintainer (the approval covers JS). | `size-check.mjs` |
| Browser | No timers or polls; filtering and collapsing send nothing. The idle request count stays at zero (30 s) on the Overview, Services and a service page. | e2e |

**Recording the JS raise (maintainer-approved; the same rule as plan 0019).** Step 9 measures after every web step and:
1. adds **`JS_TRACKS.uxPolish` = E**, the measured delta rounded **up** to the next 100 B, with a comment naming plan 0020, its screens and the measured figure;
2. sets **`BUDGET` = the smallest multiple of 500 B at or above `JS_BASELINE + JS_ALLOWANCE`** (with `uxPolish` included, and with plan 0019's entry if it has merged);
3. **hard rule: `BUDGET` is at most 7,000 B above the `BUDGET` this plan started from** (the value at the moment step 9 rebases: 251,500 if plan 0019 has not merged, or plan 0019's value if it has). Over that, the implementer cuts code before asking again;
4. a unit test in `web/scripts` checks `JS_BASELINE + JS_ALLOWANCE ≤ BUDGET` and that `BUDGET` is a multiple of 500;
5. **rewrites three comments so each lists every raise**: the comment above `BUDGET` (`size-limits.mjs:6-10`), the `shieldPhase1` comment (`:46-48`, which today says the budget "is not raised again"), and the "SPA first load" row at `docs/architecture.md:342`. Each lists: 250 KB → 251.5 KB (plans 0017 and 0018, maintainer 2026-12-11); plan 0019's raise if merged; then "plan 0020: the UX polish before v0.1.0 (services list filter and collapse, service runtime card, theme switch, Getting started, Dismiss, off-site state copies UI), maintainer approved 2026-12-11".

Trimming comes first: the removed list columns, the Strategy card and the Databases page form are in the measurement.

**Docs.** `docs/architecture.md` Background work, housekeeping row: "the state backup task also copies the new archive to the S3 target when allowed, downloads it to verify it, and deletes tracked copies beyond 7; no extra wakeup." The lazy list adds `services.runtime` and `overview.setup` (on request only).

## Security notes

**Item 9, state archives in S3 (security review required):**
- **Contents:** the master key, every sealed secret (app secrets, the S3 secret, the GitHub App key, TOTP seeds, certificate keys) and the audit log. Confidentiality rests on the passphrase; integrity on the MAC key, sealed with the master key on the server. A bucket-only writer cannot forge or read; root on the server can forge (it already owns everything).
- **No re-encryption** (D9).
- **Passphrase strength fails closed** (QUX-1): written atomically with the key, unknown treated as weak, upload refused until a strong one is set.
- **Visible switch, on by default** (QUX-2), with a plain sentence on what the archive holds; turning it off needs fresh 2FA and is audited.
- **Credentials:** the S3 secret is opened in memory and never logged; `S3Config` redacts. Task messages, `last_error` and attention text never contain credentials or signed URLs (sentinel test). Attention text is generic; the reason is in `last_error`, which only admin or session actors receive.
- **Read-scope split:** read tokens and MCP see counts and times only; `location`, `last_error` and `key_fp` are admin or session only.
- **Same bucket and credentials as database backups:** root on the server can delete remote copies. The guide recommends versioning or object lock; with a lock, deletes are refused, recorded as "kept by the bucket", never retried and never failing the task.
- **Retention deletes only recorded keys for the current target**, never by listing; a changed target leaves old copies untouched.
- **Outbound policy:** the existing dialer with `netpolicy`, https unless `allow_http`, no redirects.
- **Verification** by SHA-256 of the exact bytes; a mismatch deletes the bad object.
- **Rollback to an older genuine archive** (a bucket writer swaps in an older copy) is possible; the guide tells the user to check the date and SHA-256 against the Off-site row.

**Read-scope leaks closed in this revision:**
- `overview.setup` is session only and returns no endpoint, bucket, region or access key (`backups.target_get` is admin scope; the channel flag comes from data `notify.list`, write scope, guards).
- `system.maintenance` `remote.location`, `remote.last_error` and `key_fp` are for admin or session actors only.

**Dismissal storage (D7):** server-side, admin, **session only**; idempotent; one `WriteTx` per change; audited with the key; only current `info` keys or `getting_started` accepted; filtering by each item's own computed key, so warnings can never be hidden; key validated (`^[a-z_]{1,40}(:[A-Za-z0-9._:+-]{1,80})*$`), list capped at 64 with `getting_started` exempt.

**Container names, commands and copy (D10 to D12):**
- Names match the strict `containerName()` regex on the raw value at the agent and the `sd-<project>-<service>-d` prefix at the control plane, or are dropped. No label value, environment value or path can travel in them.
- Commands are built from that name and fixed text only; the `docker ps` filter is single-quoted. No environment value, secret, host address, ssh user or token appears. Svelte escapes everything; no `{@html}`.
- `services.runtime` is read scope: read tokens and MCP see container names, uptime and restart counts, facts of the same kind as `metrics.service` and `services.get`. Listed in `docs/security.md`.
- The shell hint says `docker exec` bypasses ServerDock's audit log and needs root or the docker group. ServerDock grants nothing.

**Theme script:** a fixed inline script, hashed by the server from the embedded file; accepts only `light` and `dark`. No CSP change.

**Services list filter and collapse:** client-side only; `localStorage` holds project names the user already sees; no server input.

**Other:** `/settings` redirect is a fixed internal path.

## Accessibility notes

- **Services list:** each project is a `<details>` whose `<summary>` contains the `<h2>` (fallback: a hidden `<h2>` before it) and the summary pills with words and glyphs; a problem pill has a 2 px border and stays visible when collapsed. Filter: a named group, a labelled search field, chips with `aria-pressed`, a polite live region with "Showing N of M" and "No services match" with a Clear button. All controls 44 px in the build, even where the mockup draws them smaller. Four real columns with `<th scope>`; fixed shared widths; cut values keep their full text for screen readers; relative times always with the full time.
- **Service top cards:** card headings keep their `Card` level; group headings one level below; `<dl>` rows; "◌ Unknown" with a reason, never 0; the memory `<meter>` is `aria-hidden` because the figures are text. The "Why?" summary keeps the "▲" word visible, is 44 px, and opens with Enter or Space. Even heights keep reading order.
- **Copy buttons:** visible "Copy" plus hidden target text; result in the status region; failure says what to do; text selectable.
- **Theme switch:** fieldset and legend, native radios, chosen state by border and bold, 44 px; works in forced colours and more contrast; contrast-check covers all four token sets.
- **Schedule presets:** a fieldset of radios with hints; Custom's field is the next Tab stop; errors select Custom and are linked.
- **New database page:** h1 focused on arrival, breadcrumb, error summary focus.
- **Dismiss:** button described by the notice text; focus moves sensibly; "Notice" is a word; problems keep their own words.
- **Getting started:** an ordered list with "Done" and "To do" as words; links with hidden context; the count in the heading; a labelled `<meter>`.
- **Settings › Backups and updates switch:** a labelled checkbox-style switch with the sentence as its description; turning it off opens the existing step-up dialog.
- **Cursor:** cosmetic; the e2e check prevents regressions.
- Every changed screen: zero axe violations in all eight projects, no overflow at 320 px, 44 px targets. The maintainer's screen-reader pass for these screens is added to `docs/roadmap.md` line 61.

## Steps

Three batches, each one PR with one combined review (the lighter review process; parallel branches are merged locally into one combined PR when the coordinator says so). Each step fits one implementer session. **Step 0 first: the maintainer approves the mockups** (mockups first, then a visual review with screenshots). Every PR updates the website data and screenshots it affects.

### Step 0. Mockup approval
- The maintainer reviews `docs/design/ux-polish/` (light and dark), including the coordinator's revisions of 01 and 03.

### Batch 1 — server (Go)

**Step 1. `services.runtime` and the inspect name.**
- Do: the `name` field on `container_inspect` (strict regex and length on the raw name); the client decode; `services.runtime` (state-map containers, roles, inspect per container, the newest collector point through `toPoint`, `sampled_at`, unknowns absent, the prefix check); regenerate OpenAPI and types; the `docs/security.md` read-action line; the lazy-list line.
- Test: Go items 1–3.

**Step 2. Dismissal store, `attention.dismiss`, `overview.setup`.**
- Do: the `meta` list in one `WriteTx` per change, the cap with `getting_started` exempt; `dismiss_key` on `info` items, the rollback key from `UpdateLastOut.At` in UTC; `update_rolled_back` to `info`; the new `state_backup_local_only` texts; filtering by computed key; `attention.dismiss` (session only, admin, idempotent, key validation, current keys or `getting_started`, `{clear}`); `overview.setup` (session only, no target details); regenerate.
- Test: Go items 4–6.

**Step 3. State archives to S3, ADR 0023, restore guide, CHANGELOG.**
- Do (D9): the strength row in `setPassphrase`'s transaction; the `state_backup_upload` switch; upload, verify, the 32-entry list with target fields and `key_fp`, the target-change rule, retention with lock handling, the honest failure message returned with the error; `remote` in `status` split by actor; the three warning items; ADR 0023 and the pointer in ADR 0015; `docs/guides/restore-from-s3.md`; the Background work row; `docs/security.md` rows (state archives off-site; `attention.dismiss`; `overview.setup`); the CHANGELOG section (below).
- Test: Go items 7–11. Then the batch bench: S2 and S4 idle RSS and CPU against `main` (median of 3), the binary delta, the daily-job peak with a fake S3.

### Batch 2 — global and list screens (web, independent of batch 1)

**Step 4. Theme switch, cursor rule, `/settings` redirect.**
- Do (D3, D4, D13): `app.html` script; token blocks; `contrast-check.mjs` and its test; `ThemeSwitch.svelte`; the cursor rule and `cursor.spec.ts`; `settings/+page.ts`.
- Test: e2e items 1–3, 15.

**Step 5. Services list.**
- Do (D1): projects as `<details>` with the summary heading and pills; collapsed state in `localStorage`; the filter row (search, chips, Expand and Collapse all, live status); four fixed-width columns; the relative-time helper; the `services.spec.ts` changes in D1's table.
- Test: e2e item 4.

**Step 6. Databases: New database page and schedule presets.**
- Do (D5, D6): `/databases/new`; the list header button and empty state; the flow notice; `PRESETS` and `presetOf`; the fieldset; preset words in the list; `m6.spec.ts` updates.
- Test: e2e items 5–6.

### Batch 3 — screens that use batch 1, budget, docs (web)

Batch 1 must be merged first.

**Step 7. Service detail top cards and Runtime.**
- Do (D2, D10, D11, D12): Running now groups with `services.runtime` and the `<meter>`; Traffic with Strategy and the `<details>` warning; Runtime with Copy, the quoted project command, the shell block and the Compose note; even heights; `service-detail.spec.ts` updates (`card-strategy` moves; `sec6` stays on the `<details>`).
- Test: e2e items 7–9.

**Step 8. Needs attention Dismiss, Getting started, Settings › Backups and updates.**
- Do (D7, D8, D9 UI): `Entry.dismissKey` and `notice`, the Dismiss button and focus rules, the Notice tag; the Getting started card with Hide; on Settings › Backups and updates: the off-site switch with its sentence, the Off-site copies row with key fingerprints, the current key fingerprint, "Show dismissed notices"; the `overview.spec.ts` and `maintenance.spec.ts` changes below.
- Test: e2e items 10–13.

**Step 9. Budget, docs, website, screenshots, manual checks.**
- Do: the Footprint budget rule and the three rewritten comments; CSS within its allowance or measured and raised with approval; `screens.capture.ts` mocks (`services.runtime`, `overview.setup`, the new `system.maintenance` fields) and views (services list desktop and 390 px, service page top, Overview with Getting started, Settings › Backups and updates) in light and dark; batch screenshots to `docs/design/ux-polish/shots/`; docs and website below.
- Test: e2e item 14, the capture, the manual checks.

**`overview.spec.ts` changes (step 8):**

| Test (line) | Change |
|---|---|
| Every Overview test (the shared `healthy()` and `open()` helpers) | **Mock `overview.setup`** with `{hidden: true}` by default, so no Getting started card appears unless a test asks for it. Tests that use a real server without the helper get the real answer, and assert only by test id or text. |
| 280–296 (heading outline) | The expected list at **:287** stays `['Overview', 'Server usage', 'CPU', 'Memory', 'Disk', 'Swap', 'Needs attention', 'Busiest services', 'Recent activity']` with the hidden mock. A new copy of the test with the card shown expects `['Overview', 'Getting started', 'Server usage', …]` with no level jump. |
| 298–318 (one entry per cause) | Unchanged texts. Adds: `attentionKind(page, 'check')` does **not** contain "Problem Problem" (next to **:309**), and no problem entry has a Dismiss button. |
| New | Dismiss (D7), Getting started (D8), and a maintenance-notice entry with the Notice tag. |

**`maintenance.spec.ts`:** the mocked `update_rolled_back` item becomes severity `info` with a `dismiss_key`; the `state_backup_local_only` mock text changes; new cases for the switch, the Off-site row, the read-token view (no location), and "Show dismissed notices".

**Docs, website and changelog:**
- `docs/ui.md`: the relative-time exception; collapsible projects and the per-browser state; the theme switch; "notices can be dismissed, problems cannot"; the Runtime card and Copy; the cursor rule.
- `docs/features.md`: theme switch; off-site state archives (P1); Getting started; the shell-command bridge (P2 terminal noted); services filter.
- `docs/roadmap.md`: line 56 (copies go to S3 when a target is set and the switch is on; in-panel restore later); line 61 (the screen-reader pass for the new screens is open).
- `docs/security.md` (steps 1–3), `docs/architecture.md` (Background work, lazy list, line 342).
- **ADR 0023** `docs/decisions/0023-state-archives-off-site.md` (step 3) and the pointer from ADR 0015.
- `docs/guides/restore-from-s3.md` (step 3), linked from Settings › Backups and updates and from the first-deploy guide.
- A "How Compose files are applied" section (the Runtime note links to it).
- Website `site/src/pages/features/index.astro`: light and dark themes, off-site encrypted ServerDock backups, Getting started, in the existing cards; updated screenshots. Site gates must pass.
- **`CHANGELOG.md` `## Unreleased`, a new `### UX polish before v0.1.0 (plan 0020)` section:**
  - **Breaking (API):** `system.maintenance` `update_rolled_back` is now severity `info` (it was `warning`); `backup.local_only` now means "no verified off-site copy for the current target" rather than "always"; `attention[].dismiss_key` is new, and dismissed notices are left out of `attention`.
  - **State backups now go to the backup S3 target automatically** when one is saved: uploaded, downloaded again and checked, 7 copies kept. A switch on Settings › Backups and updates turns this off (on by default); each copy holds everything needed to rebuild the server, including the master key and every secret, encrypted with the backup passphrase. Copies wait until the passphrase is set again if it was set before this version or accepted as weak.
  - New actions `services.runtime` (read), `overview.setup` (session only) and `attention.dismiss` (session only); `container_inspect` reports the container name.
  - Panel: services list with filter and collapsible projects; service Runtime card; theme switch; Getting started; Dismiss for notices; backup schedule presets; New database page; `/settings` opens Security.
  - No new dependency, goroutine or timer.

## Test plan

**Go unit and integration** (`go test ./...`, `make lint`, OpenAPI golden):
1. `container_inspect` `name`: the leading `/` removed; a raw name failing the strict `containerName()` regex (control characters, uppercase, `--`, too long) is absent, checked before cleaning; the remote allowlist test unchanged.
2. `services.runtime`: one live container → one `live` row with `started_at`, `restart_count`, `name`; a switch → candidate and live; a name without the `sd-<project>-<service>-d` prefix (another service's container in the map) is absent with a `note`; a failed inspect leaves only that row's optional fields out; CPU NaN and memory −1 → absent (never 0); no collector → absent CPU and memory; a sample older than one minute unused; no live version → no containers; unknown service → not found; read token allowed; goroutines stable over 100 calls.
3. `services.runtime` cost: at most three inspect calls per request, each with the op's short timeout.
4. Dismissal list: `update_rolled_back` is `info` with key `update_rolled_back:<to>:<At UTC>`, also when `EndedAt` is zero; warnings have no key; a dismissed key hides only the item whose computed key matches (a planted warning code in the list hides nothing); a new rollback shows again; 65 dismissals keep 64 plus `getting_started`; two concurrent dismissals both land (one `WriteTx` each); `{clear}` restores all.
5. `attention.dismiss`: API token and MCP refused; a warning's code, an unknown key and a malformed key refused; `getting_started` accepted; **dismissing an already-dismissed key succeeds** without a duplicate entry; an audit row per call; no step-up.
6. `overview.setup`: each step false then true as its data appears; `hidden` after dismiss; tokens and MCP refused; **the output contains no endpoint, bucket, region or access key** (sentinel values seeded in the target); `EXPLAIN QUERY PLAN` uses indexes.
7. Strength and switch: `set_passphrase` writes `strong` or `weak` in the same transaction as the key and MAC (a failure injected after the key write leaves neither); a strong passphrase replaces `weak`; no row → upload refused with `state_backup_passphrase_unverified`; switch off → no upload and the message says so; `set_task state_backup_upload` needs fresh 2FA.
8. **Retention and locks (fake S3):** an eighth upload deletes the oldest recorded key for the current target and no other object; a 403 or object-lock refusal marks `kept_by_bucket`, is **not retried** on the next run and **does not fail** the task, and the message counts it; any other delete error is retried next run; the list never exceeds 32 entries; objects not in the list are never deleted.
9. **Target change:** after changing the bucket or prefix, entries for the old target leave the list, no delete is sent for them, the message says how many were left, and counts and `local_only` reflect the new target only.
10. Upload and verify: object key `<prefix>serverdock-state/<name>`; one part in flight; a corrupted download deletes the object and fails; **on failure the recorded result is outcome `failed` with the message "Archive X written and verified on this server. Upload to S3 failed: …"**; a fake clock past `TaskTimeout` aborts the upload and reports "timed out"; the local archive always stays; `key_fp` recorded.
11. Status and secrets: `local_only` false only after a verified upload to the current target; `remote` for a read token has counts and times but no `location`, `last_error` or `key_fp`, and an admin session has them; the three warning items appear when they should, carry generic text and no `dismiss_key`; task messages, `last_error` and attention text contain neither the secret key nor a signed URL (sentinel).

**Playwright** (all eight projects, zero axe and zero CSP violations unless noted):
1. Theme: System follows emulated `prefers-color-scheme`; Light on a dark system sets `data-theme="light"` and survives a reload **with no dark frame** (an init script records the attribute at `DOMContentLoaded`); Dark likewise; System removes the key; throwing storage still switches for the page; keyboard arrows; 44 px; phone menu; forced colours shows the border.
2. CSP: `index.html` has two inline scripts and the CSP lists two hashes; no violation in light, dark and System.
3. `/settings` lands on `/settings/security`, h1 focused; Back does not loop.
4. Services list: D1's changed and new tests.
5. New database: list page has the button and no form; `/databases/new` creates (stubbed step-up) and lands on the database page with the notice; errors keep values; Cancel returns; `m6.spec.ts` passes.
6. Schedule presets: each preset saves its exact cron (request body asserted); `0 3 * * *` loads as Daily, `@daily` as Custom; a bad Custom shows the linked error; keyboard order.
7. Service top cards: same top and bottom at 1280 px; one column below 900 px in source order; the three groups and their rows from a mocked `services.runtime`; unknowns show "◌ Unknown" with a reason and never "0"; the `<meter>` only with a value and a limit; `services.runtime` once on load, once per Refresh, zero while idle for 30 s.
8. "Why?": closed by default with "▲ Shares the panel's address" visible; Enter and Space open it; text and link inside; `sec6` tests pass.
9. Runtime: names and roles for one and two containers; Copy writes the exact text (Chromium with permission; WebKit asserts the fallback status); the project command is quoted; the shell block only with a live container; the Compose note; hidden text on each Copy; nothing in the card matches a seeded secret value.
10. Needs attention: notices have Dismiss and the Notice tag, problems have neither; Dismiss sends the key, removes the entry, announces and moves focus; a failed dismiss keeps it; Refresh's count drops; "Show dismissed notices" brings it back.
11. Getting started: five steps from a mocked `overview.setup`; the target step says "Saved"; links and hidden text; "2 of 5 done"; the labelled meter; absent when all done or hidden; Hide calls the action, focuses the h1, announces; 390 and 320 px.
12. Settings › Backups and updates: the switch with its sentence and step-up when turning it off; the Off-site row (configured, not configured, error, kept by the bucket, key fingerprints); the restore guide link.
13. Read-token view (API-level check in the same spec): `system.maintenance` with a read token has no `location` or `last_error`.
14. Size and idle: `size-check` passes with `uxPolish` and `BUDGET` per the rule; the `web/scripts` test of `JS_BASELINE + JS_ALLOWANCE ≤ BUDGET` passes; the 30 s idle test passes on Overview, Services and a service page.
15. Cursor (desktop): the D13 sample computes `pointer`, the disabled ones `not-allowed`.

**Visual:** desktop 1456, 1280 and 900 px and phone 390 and 320 px, light, dark and forced colours, beside the mockups; in the batch 2 and 3 PRs.

**Manual check on a 1 GB VPS** (after batch 3):
- Services list at 1456 px: no sideways scroll; filter, chips, collapse and reload keep the collapsed projects.
- A service page: Up and Restarts against `docker inspect -f '{{.State.StartedAt}} {{.RestartCount}}' <name>`; the copied shell command opens a shell over ssh; CPU and memory against `docker stats --no-stream`.
- Theme: Dark on a light OS, reload, no flash.
- Off-site copies: set a new strong passphrase, save a MinIO or S3 target, Back up now: the object appears under `serverdock-state/` with a matching `sha256sum`; the eighth run deletes the oldest; with object lock on the bucket, the delete is reported as kept and the task succeeds; change the prefix and see the "no longer tracked" message.
- **Restore drill:** on a second fresh VPS, follow `docs/guides/restore-from-s3.md` end to end and sign in with the old account; record any fix.
- `serverdock bench` S2 idle RSS and CPU unchanged within noise; the daily-job peak noted.

## Recommended defaults (accepted by the maintainer)

| Item | Default |
|---|---|
| 1 Services list | Collapsible projects (`<details>`, open by default, collapsed state per browser), a summary of states on each project, a client-side filter (search and four chips), Expand and Collapse all, four fixed-width columns, relative time from load time with the full time for screen readers and on phones. |
| 2 Service top cards | Running now (Deploy, Health, Usage with a memory meter), Traffic (with Strategy), Runtime; even heights; one `services.runtime` read on load and Refresh; the shared-address warning as a one-line "Why?" disclosure. |
| 3 `/settings` | 307 to `/settings/security`. |
| 4 Theme | System (default), Light, Dark at the foot of the sidebar; `localStorage` in try/catch; a hashed inline script prevents the flash. |
| 5 Backup schedule | Daily at 03:00, Every 6 hours, Weekly on Sunday at 03:00, Off, Custom (cron); exact-match mapping on load. |
| 6 Databases | "New database" button and a `/databases/new` page. |
| 7 Dismiss | Server-side, session only, idempotent, audited; only `info` notices; `update_rolled_back` becomes `info`; keys name the instance; "Show dismissed notices" restores them. |
| 8 Getting started | First service, panel domain, S3 target ("Saved"), notification channel, backup passphrase; `overview.setup` session only; hideable. |
| 9 State backups to S3 | Upload the encrypted archive unchanged, verify by SHA-256, keep 7 tracked copies per target (list capped at 32), honour bucket locks, drop other targets from tracking without deleting, honest failure message, manual restore guide, ADR 0023. **QUX-1:** refuse when the passphrase is weak or its strength unknown. **QUX-2:** a visible switch, on by default. |
| 10 Runtime card | Strictly checked container names with Copy; role, state, uptime, restarts; a quoted `docker ps --filter 'name=^sd-<project>-'`. |
| 11 Shell bridge | A copyable `docker exec -it <name> sh` with the ssh, audit and "terminal is planned" notes. |
| 12 Compose command | Not built as asked (there is none); an honest note; export proposed for Phase 2. |
| 13 Cursor | One global rule; one e2e check. |
| JS budget | Own `uxPolish` entry; `BUDGET` the smallest multiple of 500 at or above baseline plus allowances, at most +7,000 B over the starting `BUDGET`; three comments rewritten to list every raise. |

## Reviews

| Batch | Steps | Required reviews |
|---|---|---|
| 0 | mockups | maintainer design sign-off |
| 1 | 1, 2, 3 | `reviewer`; **`security`** (state archives off-site: contents, no re-encryption, the MAC key on the server and what a bucket writer or root can do, QUX-1 fail-closed and atomic, QUX-2 switch and wording, credential handling and redaction, retention by recorded key, locks, target change; **read-scope leaks: `overview.setup` returns no target details and is session only; `system.maintenance` `remote.location`, `last_error` and `key_fp` only for admin or session actors**; `attention.dismiss` scope, session-only rule, idempotence, key validation, computed-key filtering, audit; the inspect `name` regex and what read tokens see through `services.runtime`); **`systems`** (the upload inside the daily job and the shared 10-minute timeout, failure and retry paths, the 32-entry list as the source of truth, lock handling, target change, the list restored from an archive, the restore guide as the recovery path); **`footprint`** (daily-job peak, request costs, `EXPLAIN` results, bench, binary delta) |
| 2 | 4, 5, 6 | `reviewer`; **`accessibility`** (theme switch; the services `<details>` with a heading in the summary and its fallback, summary pills, filter group, chips, live status, fixed widths with cut values, relative times; cards at 390 and 320 px; schedule presets; New database page; cursor); **`security`** light pass on the inline theme script and the CSP hash (may be waived); **`footprint`** (CSS token duplication, first-load JS of the switch, the list's JS); **visual design review with screenshots** against mockups 01, 02, 04, 05, 06 |
| 3 | 7, 8, 9 | `reviewer`; **`accessibility`** (top cards, groups and meter, even heights, the disclosure, Copy and live region, Dismiss focus, Getting started, the off-site switch); **`footprint`** (the measured `uxPolish` entry, the `BUDGET` rule and the three rewritten comments, CSS, idle requests); **visual design review with screenshots** against mockups 03, 07, 08, signed off by the maintainer |

## Review round 1

| # | Finding | Change | Where |
|---|---|---|---|
| — | Coordinator revised mockups 01 and 03 | D1: collapsible projects (`<details>`, `<h2>` in the summary with a fallback), summary pills with problems in a heavy border, filter row (search, chips, Expand and Collapse all) in the browser, collapsed state in `localStorage` with try/catch, fixed shared column widths with cut values; e2e table rewritten. D2: Running now in Deploy, Health and Usage groups with a `<meter>` memory bar (no inline style); Restarts wording corrected. Build targets stay 44 px where the mockup draws less. | D1, D2, Accessibility, e2e |
| 1 | Read-scope leaks | `overview.setup` is session only and never returns `endpoint_host` or other target details (mockup 08 now says "Saved"). `system.maintenance` `remote.location`, `last_error` and `key_fp` only for admin or session actors; read tokens get counts and times; attention text generic. Both in the security review list. | D8, D9, Security, Reviews, Go 6, 11, e2e 11, 13 |
| 2 | Object lock retention | List capped at 32. A denied or locked delete is "kept by the bucket's lock or lifecycle rule": no retry, task does not fail, counted in the message. Go test 8. | D9 step 5, 7; Go 8 |
| 3 | Target change | Each entry records endpoint, bucket, prefix; only current-target entries are counted, pruned and reported; others dropped from the list without deleting, and the message says so. The guide notes the list comes back from the archive. | D9 steps 5, 6, restore; Go 9 |
| 4 | QUX-1 fail closed and atomic | Strength row written in the same `WriteTx` as `metaBackupKey` and `metaBackupMAC`, replaced on a strong passphrase; no row = unknown = refused until set again. | D9 QUX-1; Go 7 |
| 5 | D9 key facts | The server keeps the archive MAC key sealed with the master key; a bucket-only writer cannot forge, root can. `key_fp` per remote entry; the guide and the Off-site row say which passphrase each copy needs. | D9 key facts, restore; Security |
| 6 | Honest failure | Upload failure returns "Archive X written and verified on this server. Upload to S3 failed: <redacted>" with the error, so the outcome is `failed`; the upload shares the 10-minute `TaskTimeout` with `Create`. | D9 step 8; Go 10 |
| 7 | D7 dismiss | Idempotent; one `WriteTx` read-modify-write; `getting_started` never evicted; rollback key from `UpdateLastOut.At` in UTC; wording fixed; filtering only by each item's computed key. Problems get no tag word. | D7; Go 4, 5 |
| 8 | D10 container name | Strict `containerName()` regex and `maxContainerName` on the raw `info.Name` before cleaning; `services.runtime` checks the `sd-<project>-<service>-d` prefix; the `docker ps` filter is quoted (mockup 03 updated); the `d` number is the deploy id. | D10, D11, D12; Go 1, 2 |
| 9 | E2e tables | `overview.spec.ts` table (heading order at :287, `overview.setup` mocked everywhere, no "Problem Problem:" by :309); `services.spec.ts` rows for :9, :164, :450–538; a fallback for :90 at 900 px (`cardsWhenTight`; the overflow path stays tested by `security.spec.ts`). | D1, step 8 |
| 10 | JS budget | Plan 0019's rule: `BUDGET` the smallest multiple of 500 at or above `JS_BASELINE + JS_ALLOWANCE` after `uxPolish`, at most +7,000 over the starting `BUDGET`; the `BUDGET` comment, the `shieldPhase1` comment and `architecture.md:342` rewritten to list every raise. | Footprint; e2e 14 |
| 11 | ADR number and shared files | ADR 0023 fixed at `docs/decisions/0023-state-archives-off-site.md`. New "Files shared with plans 0019 and 0022" table; generated files never merged by hand. | Binding inputs, D9 |
| 12 | CHANGELOG | A `## Unreleased` section with the breaking API notes (`update_rolled_back` info, narrower `local_only`, new `dismiss_key`), automatic off-site copies, the QUX-2 switch and its sentence. QUX-2 designed in D9. | D9 QUX-2, step 3, Docs |
