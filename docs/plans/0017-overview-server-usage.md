# Plan 0017 — Overview: server usage at a glance

**Status:** APPROVED, Revision 1 (2026-12-11).

**Author:** planner (AI) · **Date:** 2026-12-11

## Revision 1 (review round 1)

| ID | Change | Where |
|---|---|---|
| R1 | The Overview now follows mockup A exactly. The Server checks card, the Services table, the ShieldDock card, the "This server" card and the "Domains setting up" card all leave the Overview. What they did goes elsewhere: <br>• ShieldDock checks at Warning or Problem, and open ShieldDock alerts, become Needs attention entries that link to `/shield`. A pre-28 Docker engine becomes an entry too. <br>• The Server checks list and the exposure row, with its per-container list, move to the ShieldDock page. The exposure entry now links to `/shield#exposure-row`. <br>• The Overview e2e tests for the removed cards are deleted or moved, and the Domains "Retry" button is tested on each service's Domains tab. | D5, D7, Out of scope, step 4 |
| R2 | The JS budget entry `overviewUsage` records the measured net change, which is expected to be negative (a credit). It is no longer a fixed +1,000. | Footprint |
| R3 | Busiest services: <br>• adds a Status column and an "All N services" link; <br>• the collector's unknown values (CPU NaN, Mem −1) become absent fields; <br>• deleted services are dropped; <br>• Go tests cover both. | D4, test plan Go 5 |
| R4 | Backup and certificate times show a date when they are not today. This is tested. | D5, e2e 5 |
| R5 | `panel.status` gains `not_after`. Decided from the code: `panelStatus` already calls `domainOuts`, whose `DomainOut.NotAfter` carries the date. With no panel domain, the date comes from `system.panel_cert`. | D4 |
| R6 | Ring geometry is fixed: viewBox 96, r 40, stroke 9 normally and 14 when High. The outer edge is at most 47 of 48. The e2e test checks `r + stroke/2 ≤ 48`. | D6, e2e 4 |
| R7 | Host CPU is now read on the M8 collector's existing 15 s tick. The 250 ms cold path is gone, and there is no new wakeup. With no collector, CPU is shown as unknown. The ring note shows the averaging window. | D2, Footprint |
| R8 | The visible "▲ High" is `aria-hidden`, because the SVG label already ends in ", high". | D6 |
| R9 | `accessibility` reviews the Needs attention change. Step 5 copies the approved mockup into the repo. | Reviews, step 5 |

**Roadmap:** plan 0002 Part C item **23** (an accessible, phone-usable UI), and the "server summary" row of wireframe 1, which plan 0016 D9 and D13 filled with a plain "This server" card.

**Binding inputs:**
- **Mockup option A**, approved by the maintainer on 2026-12-11. The source is `/private/tmp/claude-501/s/221044591860/scratchpad/rings/project/Main.dc.html`; step 5 copies it to `docs/design/overview-usage/`. From top to bottom it has:
  - a header;
  - four rings;
  - a facts strip;
  - Needs attention;
  - Busiest services, with Service, Status, CPU and Memory columns and an "All N services" link;
  - Recent activity.

  It has no Server checks, Services table, ShieldDock or Domains card. Its inline styles and literal colours are mockup-only. The build uses tokens and classes (CSP; plan 0016 D1).
- **`docs/ui.md`** and **plan 0016**:
  - tokens only, one 900 px breakpoint, no inline styles;
  - a word plus a glyph for every state, and "◌ Unknown" when a value is not known;
  - 44 px targets, WCAG 2.2 AA;
  - eight e2e projects, with zero axe and zero CSP violations.
- **`docs/architecture.md`**: the footprint budgets and the Background work table.
- **`web/scripts/size-limits.mjs`**:
  - hard budget 250 KB;
  - baseline 178.4 KB plus 70.2 KB of allowances, so 248.6 KB effective;
  - about 247.5 KB in use.
- **Code at `main` (`9819485`)**:
  - `internal/deploy/syshost.go`, `internal/checks/parse.go`, `internal/metrics/metrics.go` (Tick, `Point`: CPU NaN and Mem −1 when unknown);
  - `internal/deploy/metricsaction.go` (`toPoint`), `internal/deploy/panelactions.go` (`panelStatus` → `domainOuts`), `internal/actions/builtin.go`, `internal/databases/databases.go`;
  - `web/src/lib/overview.ts` (`attentionEntries`, lines 88–111), `web/src/lib/shield.ts`, `web/src/routes/(shell)/+page.svelte`, `web/src/routes/(shell)/shield/+page.svelte`;
  - `web/e2e/overview.spec.ts`, `server-checks.spec.ts`, `services.spec.ts`, `services.docker.spec.ts`, `settings-m3b.spec.ts`, `domains-settings.spec.ts`, `shield.spec.ts`, `screens.capture.ts`.
- **Branch `fix-realhost-panel`**: it caps Recent activity and collapses repeated events. This plan reuses that work and adds no activity code of its own.

## Out of scope

- History or charts of host usage, and alerts on host CPU, load or swap.
- New polling, auto-refresh or ticking clocks in the browser.
- New background work in the server, meaning any new goroutine, ticker, timer or wakeup. The one addition is a single file read on the collector's existing tick (D2).
- Usage figures for each container ServerDock did not create, and cgroup-limited figures when ServerDock runs in a container (D3).
- Changes to how Recent activity collapses events. That belongs to `fix-realhost-panel`.
- Restyling the ShieldDock page beyond adding the moved Server checks section (D7).
- Changes to the Services list page or the service Domains tab. The tab's Retry is only tested, not changed.
- Multiple servers (Phase 2).
- A database migration. **There is none.**

## Design

### D1. `system.host` gains the usage fields (no new host endpoint)

Every new field is optional. **An absent field means unknown, never 0.** The one exception is swap, where a known total of 0 means no swap is set up.

| Field | Source | Rule |
|---|---|---|
| `sampled_at` (always present) | when the answer was read | The UI's "updated" time and "since" times use this value, not the browser clock, so screenshots stay stable. |
| `os_name` | `/etc/os-release`: `PRETTY_NAME`, else `NAME`. Read at most 4 KiB. | Cleaned with `agent.CleanText`, at most 64 characters. **Left out in a container.** |
| `uptime_seconds` | `/proc/uptime`, first field | Absent if it does not parse or is negative. |
| `cpu_count` | `/sys/devices/system/cpu/online`, for example `0-3,6` (a tiny file) | Absent if it does not parse. |
| `cpu_used_pct`, `cpu_window_ms` | the collector's last two `/proc/stat` readings (D2) | Both or neither. `cpu_used_pct` is a share of all CPUs, 0–100, one decimal. |
| `load_avg` | `/proc/loadavg`, first three fields | Exactly three finite numbers, each ≥ 0, or absent. |
| `swap_total_bytes`, `swap_free_bytes` | `/proc/meminfo` `SwapTotal`, `SwapFree` | Both or neither. Free is clamped to the total. A total of 0 is a real value. |

Implementation notes:
- `checks.ParseMeminfo` gains `SwapFree`.
- New pure parsers go in `internal/checks/procparse.go`: `ParseLoadavg`, `ParseUptime`, `ParseOSRelease` and `ParseCPUList`.
- The `/proc/stat` parser `ParseProcStatCPU` lives in `internal/metrics/hoststat.go`, because the collector uses it. It reads only the first, aggregate `cpu` line:
  - busy time is user + nice + system + irq + softirq + steal;
  - idle time is idle + iowait;
  - guest time is already counted inside user.
- Fixtures go in `testdata/`.
- **The cache TTL drops from 30 s to 5 s**, so Refresh shows current memory and load. A cache miss costs one hostname call, five tiny file reads and one statfs, which is tens of microseconds. That happens at most once per 5 s. The semaphore and the lazy age check stay. The summary and doc strings change to say 5 s.

### D2. Host CPU is read on the M8 collector's existing 15 s tick (R7)

The approach:
- `metrics.Collector` keeps two host readings, `{busy, total uint64; at time.Time}` (about 48 bytes, under its mutex).
- `Run` takes one reading at start, before entering its ticker loop. Each `Tick` then takes another before it reads the targets.
- The reading is one open, read and close of `/proc/stat`, using the collector's existing 8 KiB buffer. Only the first line is parsed, so a long `intr` line further down does not matter.
- `Config.ProcStat` (default `/proc/stat`) lets tests point the collector at a fixture.
- `Collector.HostCPU() (pct float64, window time.Duration, ok bool)` returns `ok` only if all of these hold:
  - both readings exist;
  - the newer one is at most 45 s old (three intervals), so a stalled collector shows unknown rather than an old figure;
  - neither counter went backwards;
  - the total grew.
- `system.host` takes this as a dependency, `HostCPU func() (float64, time.Duration, bool)`, wired in `cmd/serverdock/server.go`. `cpu_window_ms` is the gap between the two readings, about 15,000 ms.

**Fallback:**
- With no collector (`HostCPU` is nil: tests, or any future mode without the collector), or when `ok` is false, the CPU fields are absent.
- The ring then shows "◌ Unknown" with the note "Not measured yet (ready 15 s after start) or could not be read."
- `system.host` itself never waits and never samples.

**Why this replaces the request-time design, and what it costs:**
- The collector already wakes every 15 s in server mode, the only mode that serves the panel. The added work is one read of a small file on that existing wakeup: about 20 µs every 15 s, roughly 0.0001 % of one CPU.
- It removes the 250 ms wait on a cold load, the previous-sample state in `system.host`, and the window rules that depended on how often someone loads the page.
- I found no concrete reason it is worse:
  - The figure can be up to 15 s old. The note says so.
  - The collector does not run in agent mode (S4), but `system.host` is not served there either.
  - It ties the host CPU figure to the collector's lifetime, which is already true of every per-service figure.

**Ring note:** "average over N s", where N is `cpu_window_ms` rounded to whole seconds (normally 15). "Over the last N s" would overstate it, because the reading can be up to one interval old, so the note says "average over". The SVG label says the same.

### D3. When ServerDock runs in a container

`/proc/stat`, `/proc/loadavg`, `/proc/uptime` and `/proc/meminfo` show host-wide values unless the host uses lxcfs. Memory already behaves this way today. Only `os_name` is left out in a container, as `hostname` already is. `docs/security.md` and the field docs say so.

### D4. The other facts come from the actions that own them

| Fact (mockup text) | Source | Change |
|---|---|---|
| Services: "6 of 7 running", with "1 not deployed" below | `services.list` (already loaded) | none. The second line counts the states that are not running, by their state word. It is left out when everything is running. |
| Databases: "3", with "Last backup 10:04" below | `databases.list` | Each item gains optional `last_backup_at`: the newest `finished_at` of a `verified` backup. It comes from one grouped query on index `backups_service`, and is absent when the database has never been backed up. |
| Docker: "29.7.2", with "9 containers" below | `system.docker` | Gains optional `containers_running` and `containers_total`, from one short Docker `GET /info` (`dockerapi.readInfo` already parses `/info`), behind a separate optional `Counts(ctx)` interface. If it fails, both are absent and nothing else changes. Only page loads call `system.docker`. |
| Panel: "HTTPS", with "Cert until 11 Mar" below | `panel.status`, `system.panel_cert` | **`panel.status` gains optional `not_after`** (RFC 3339), copied from `o[0].NotAfter` in `panelStatus`. `panelStatus` already calls `domainOuts`, and `DomainOut.NotAfter` holds the proxy's certificate date, or the uploaded certificate's date. It is absent when the proxy does not know the date. With no panel domain, the fact reads "HTTPS · self-signed" with "Cert until …" from `system.panel_cert.not_after`. |
| Uptime: "3 d 4 h", with "Since 8 Dec 08:11" below | `system.host` | The "since" time is `sampled_at − uptime_seconds`. |

**New read action `metrics.top`.** The only alternative is one `metrics.service` call per service, each returning an hour of points.
- Read risk, read scope, no input.
- Output: `{collected bool, note?, items: [{service, cpu_pct?, mem_bytes?, mem_limit_bytes?}]}`, at most **5** items.
- Sort: CPU descending, unknown CPU last, memory descending as the tie-break.
- `Collector.Latest(since)` returns the newest point of each series newer than one minute ago, under one lock (at most 64 series).
- **Unknown values (R3):** each point goes through the existing `toPoint`. CPU NaN becomes no `cpu_pct`, and Mem −1 becomes no `mem_bytes`. Neither is ever 0.
- **Deleted services (R3):** the names come from one query, `SELECT s.id, p.name, s.name, s.memory_mb FROM services s JOIN projects p … WHERE s.id IN (…)`. An id with no row (a deleted service whose series has not been dropped yet) is skipped before sorting and capping, so 5 live services still fill the list.
- With no collector: `collected: false` and the existing note "Metrics are not collected on this server."

### D5. Overview layout (mockup A)

1. **Header subtitle:** "srv · Ubuntu 24.04 · up 3 days 4 h · updated 12:23".
   - It replaces "N services · Loaded 10:04".
   - Unknown parts are left out. Each ring and fact says unknown in its own place.
   - If `system.host` fails, the subtitle reads "Loaded 10:04".
2. **Usage row:** a `section` with a visually hidden `h2` "Server usage", holding four ring cards, each with an `h3` (D6).

   | Ring | Value | Note |
   |---|---|---|
   | CPU | "2 cores" | "Load 0.24 · 0.31 · 0.28" and "average over 15 s" |
   | Memory | "1.2 of 3.8 GiB" | "2.5 GiB available" |
   | Disk | "18.1 of 22.9 GiB" | "4.8 GiB free" |
   | Swap | "0.2 of 1.0 GiB" | — |

   - Swap with a total of 0: no arc, the note "No swap set up", and the label "Swap: no swap set up".
   - The Disk label is "Disk holding ServerDock's data". No path is shown.
   - Units are GiB, as in the mockup.
3. **Facts strip:** a `<dl>` with five `div > dt + dd` groups, following D4.
   - Services links to `/services`, Databases to `/databases`, Panel to Settings › Panel address. Each link is a 44 px target.
   - **Times (R4):** a backup or certificate time from today reads "10:04". Any other day reads "8 Dec, 10:04" (backups), or "11 Mar" for a certificate, with the year added when it is not the current year.
   - The full time is in `<time datetime>`.
   - "Today" is the day of `sampled_at` in the browser's time zone (or the page load time if `system.host` failed), so screenshots are stable.
   - If any database has no verified backup, the Databases fact adds "· 1 never backed up".
   - An unknown fact reads "◌ Unknown".
4. **Needs attention:** the existing card, shown only when it has entries, now with the extra entries described in D7.
5. **Busiest services:** a `Card` holding a `ResponsiveTable` with these columns:
   - Service: a link.
   - Status: a `Badge` for the service's state, joined client-side from `services.list`. "◌ Unknown" if the service is not in the list.
   - CPU: "1.4 %", with a hidden-text suffix "of one core".
   - Memory: "412 MiB", or "412 of 512 MiB" when the service has a limit.

   An unknown value shows "◌". The footer link is "**All N services**", where N is `services.list` length, and goes to `/services`. Other states:
   - Empty: "Not collected on this server." (`collected: false`) or "No samples yet: nothing ran in the last minute."
   - Failure: the usual "◌ Status unknown: could not read …".
6. **Recent activity:** the `fix-realhost-panel` version, as merged.

No other card follows. The Overview's Services, Server checks, ShieldDock, This server and Domains setting up cards and their code are deleted (D7 says where each one's job goes). The empty state "No services yet" stays where the Services card was, under Needs attention, when there are no services. In that case Busiest services is not shown.

All loads use the page's existing `soft()` pattern: a failure marks only its own ring, fact or card.

### D6. `Ring.svelte`: inline SVG and CSS, CSP-safe (R6, R8)

- **Geometry:** `<svg viewBox="0 0 96 96" width="96" height="96" role="img" aria-label="CPU: 12 percent used, average over 15 s">` with two `<circle cx="48" cy="48" r="40">` elements, a track and an arc.
  - The stroke width comes from CSS: **9 normally and 14 at High**. The outer edge is then at most 40 + 7 = **47, inside the 48 half-width**, so nothing is clipped and `overflow` stays at its default.
  - The arc uses `stroke-linecap="round"`. Round caps extend along the circle, not outward. With round caps a 0 % arc would draw a dot, so the arc is drawn only when the rounded percent is ≥ 1.
  - The arc length is the SVG presentation attribute `pathLength="100" stroke-dasharray="{p} 100"`, and the rotation is `transform="rotate(-90 48 48)"`. These are attributes, not `style`, so the CSP allows them.
- **Percent text:** an SVG `<text>` with presentation attributes (`font-size`, `font-weight`, `fill="currentColor"`), as in the mockup. The children of a `role="img"` element are not exposed to assistive technology, so the percent is read once, from the label.
- **Text column beside the ring:**
  - an `h3` with the ring name;
  - the value line and the note line, both ordinary text that is read out;
  - at High, the `h3` is followed by "▲ High" with **`aria-hidden="true"`**, because the SVG label already ends in ", high".

  A screen reader hears: heading "CPU", image "12 percent used, average over 15 s", "2 cores", "Load 0.24, 0.31, 0.28".
- **Thresholds without colour:** at ≥ 90 % (one constant in `overview.ts`) three things happen: the visible "▲ High" appears, the label says ", high", and the arc gets the 14-unit stroke. Colour never carries the level.
- **Unknown:** no arc, a dashed track (`stroke-dasharray="4 4"`), "◌" as the centre text, the label "CPU: unknown", and a note explaining why.
- **Colours** are tokens only: the arc is `--text`, the track is `--line-2` (decorative). In forced colours the arc is `CanvasText` and the track `GrayText`.
- **Layout:**
  - Above 900 px: four columns, each card with the ring on the left and the text on the right, as in the mockup.
  - Below 900 px: `grid-template-columns: repeat(auto-fit, minmax(max(10rem, calc(50% - 0.375rem)), 1fr))`. That gives at most two columns: 2×2 at 390 px and at 200 % zoom, and one column at 320 px. In a narrow card the text wraps under the ring (`flex-wrap`).
  - The single 900 px breakpoint is kept.

### D7. Where the removed Overview cards' jobs go (R1)

| Removed from the Overview | New home |
|---|---|
| Server checks list (`checks-card`, including the clock, which is never in Needs attention) | A **"Server checks" section on the ShieldDock page** (`/shield`). It is the same markup moved, with the same `data-testid="checks-card"` and `li[data-check]`. The page loads `system.checks` and `system.exposure` itself. Checks that are not OK still feed Needs attention through `attentionChecks`, as today, but their entries now link to `/shield#check-<id>`. Each moved row gets `id="check-<id>"` for that link. |
| Exposure row and its per-container list (`#exposure-row`, `<details>`) | Moved, unchanged, into that section as `id="exposure-row"`. The Needs attention exposure entry links to **`/shield#exposure-row`** with the text "See the exposure row on ShieldDock". Opening that link opens the `<details>`: the ShieldDock page opens it when the URL hash is `#exposure-row`. |
| ShieldDock card (checks, panel IP allowlist, open alerts) | **Needs attention** gets new entries: <br>• one entry for each ShieldDock check whose state is `warning` or `problem` (the same set as `shield.ts:49`): "▲ Warning: {title}." or "▲ Problem: {title}.", linking to `/shield` as "Open ShieldDock"; <br>• one entry "N open ShieldDock alerts" when `shield.alerts.length > 0`, also linking to `/shield`. <br>Unknown checks and the allowlist stay on the ShieldDock page; a courtesy read that failed is not an attention item (overview.ts:85). `AttentionInput` gains `shield?: ShieldStatus`, and both callers, the card and Refresh's count at `+page.svelte:148`, pass it. |
| This server card: pre-28 Docker warning | A Needs attention entry, "◆ Docker {engine} is older than 28: other machines on your network may reach app ports directly.", with a link to the existing docs anchor (N13). |
| This server card: bind-mount warnings (admin only) | The ShieldDock page's Server checks section, under the checks, unchanged. |
| Services table and its filter | The Services page (`/services`), which already lists every service. "All N services" links there. |
| Domains setting up card and its Retry button | Domains that need action already appear in Needs attention (`domainEntries`). Retry stays on each **service's Domains tab** (`(service)/domains/+page.svelte:85`) and on the domain details page (`domains/[domain]/+page.svelte:148`). Step 4 adds a test that Retry is reachable on the tab. |

### API and RPC summary

| Action | Change |
|---|---|
| `system.host` | + `sampled_at`, `os_name`, `uptime_seconds`, `cpu_count`, `cpu_used_pct`, `cpu_window_ms`, `load_avg`, `swap_total_bytes`, `swap_free_bytes`. TTL becomes 5 s. |
| `system.docker` | + `containers_running`, `containers_total` |
| `databases.list` | + `last_backup_at` on each item |
| `panel.status` | + `not_after` |
| `metrics.top` | new, read scope |

No agent ↔ control-plane messages change, and the remote op allowlist is unchanged. Regenerate the OpenAPI golden and `api-types.ts` with `make openapi` and `make web-types`.

## Footprint budget

| Item | Expected | Gate |
|---|---|---|
| Idle RAM (S2, S4) | **No change.** No goroutine, ticker or timer is added. The collector gains two host readings (about 48 bytes). S4 is untouched, because the collector never runs in agent mode. | ADR 0008 bench, batch 1 |
| Idle CPU | **No measurable change.** One `/proc/stat` read of about 1–3 KB on the collector's existing 15 s wakeup, about 20 µs. | bench, idle CPU |
| Per request | A `system.host` miss: a hostname call, `/etc/os-release`, `/proc/meminfo`, `/proc/loadavg`, `/proc/uptime`, `/sys/devices/system/cpu/online` and one statfs, at most once per 5 s, with no wait. <br>`metrics.top`: one lock over at most 64 series and one indexed query. <br>`databases.list`: one grouped query on `backups_service`. <br>`system.docker`: one more short Docker GET. | Unit tests pin the TTL and the caps. `EXPLAIN QUERY PLAN` goes in the PR. |
| Go binary | About +20 KB gzip, no new module. The ceiling is 22 MB gzip; 21.79 MB measured. | The PR states the delta. |
| SPA JS | **Expected net: negative.** <br>Added: `Ring.svelte`, the facts strip, Busiest services and the ShieldDock attention entries, about +2 KB. <br>Removed from the Overview: the Services table and filter, Server checks, the ShieldDock card, This server and Domains setting up with its Retry handler. <br>Moved to the ShieldDock chunk: Server checks and the exposure row, about the same size. <br>No chart library is added. | `size-check.mjs` fails CI over either limit. |
| SPA CSS | About +0.6 KB for the rings and the strip, minus the removed card styles. It stays inside the existing allowance. | `size-check.mjs` |
| Browser | No new timers or polls. The idle request count stays at zero (existing 30 s test). | e2e |

**Recording the JS change (R2).** Step 5 adds `JS_TRACKS.overviewUsage` with the **measured net change**. A negative value is a credit, like `sharedLibChunk`. If the measured net is positive, it may be at most +1,000 bytes; over that, the implementer cuts code rather than raising the limit. The 250 KB hard budget is never raised.

**Docs.** In the `docs/architecture.md` Background work table, the Metrics collector row adds: "each tick (and once at start) also reads `/proc/stat` once for the host CPU figure (`system.host`); no extra wakeup." The lazy list adds: "`system.host` (kept 5 s)".

## Security notes

- **New inputs: none.** All new data comes from root-owned `/proc`, `/sys` and `/etc/os-release` files, read with size caps. Every parser returns `ok` and never panics (table tests with junk input).
- **New things read tokens and MCP clients can see:**
  - OS name, uptime, load, CPU, swap;
  - container counts;
  - the last backup time for each database;
  - the panel certificate's end date;
  - current CPU and memory for each service.

  These are facts about a server the token holder manages, of the same kind `metrics.service`, `system.exposure` and `system.panel_cert` already return. The `system.host` line in `docs/security.md` lists the new fields.
- **Text taken from files:** `os_name` goes through `CleanText` and is capped at 64 characters. Svelte escapes all output and the page uses no `{@html}`. ShieldDock check titles in Needs attention are server-supplied text, rendered escaped as they are on the ShieldDock card today.
- **Errors are never returned**, because they contain paths. No path appears in the UI.
- **The exposure details move but stay admin-visible only where they are today.** `system.exposure` keeps its scope, and the ShieldDock page already requires a signed-in session.
- **The CSP is unchanged.** SVG presentation attributes are not inline styles.
- **Screenshots:** every new field is mocked (step 5), so the leak check never sees the real host.

`security` review is not required. There are no new inputs, secrets or auth changes, and the exposure list moves without any change to its scope. `reviewer` checks the `docs/security.md` line and may bring in `security`.

## Steps

There are two batches. Each batch is one PR with one combined review (the lighter review process), and each step fits one implementer session.

### Batch 1 — server reads (Go only)

**Step 1. Parsers, host CPU in the collector, `system.host`.**
- Do (D1–D3):
  - the parsers and fixtures, and `SwapFree`;
  - the collector's host readings (`Config.ProcStat`, the start reading, the Tick reading, `HostCPU`);
  - the new `system.host` fields and the `HostCPU` dependency wired in `server.go`;
  - TTL 5 s, and the container rule for `os_name`;
  - the doc strings, the OpenAPI golden and `api-types.ts`;
  - the `docs/security.md` line, and the Background work and lazy-list lines in `architecture.md`.
- Test: Go items 1–4.

**Step 2. `metrics.top` and the other facts.**
- Do (D4):
  - `Collector.Latest` and `metrics.top`, with `toPoint` mapping and deleted-service filtering;
  - `databases.list` `last_backup_at`;
  - the `system.docker` counts;
  - `panel.status` `not_after`;
  - regenerate the golden and types.
- Test: Go items 5–8. Then run the batch bench: S2 and S4 idle RSS and CPU against `main` (median of 3), plus the binary delta.

### Batch 2 — the Overview (web)

Before batch 2 starts, `fix-realhost-panel` must be merged to `main`. If it is not, the batch waits, so the Overview is never edited on two branches at once.

**Step 3. Rings, header, facts strip.**
- Do (D5 items 1–3, D6):
  - `web/src/lib/Ring.svelte`;
  - the `overview.ts` view models (ring data, the 90 % level, unknown rules, fact texts, the today-or-date formatter);
  - the new loads in `+page.svelte`;
  - delete the This server card and its code;
  - record the JS figure.
- Test: e2e items 1–5.

**Step 4. Needs attention entries; move Server checks and exposure to ShieldDock; remove the other cards.**
- Do (D7):
  - `attentionEntries` gains `shield` (checks at warning or problem, and open alerts) and the pre-28 entry. The exposure and check entries are re-pointed at `/shield`. Both callers pass `shield`.
  - Move the Server checks list, the exposure row and the bind warnings into the ShieldDock page, with the same test ids, the page's own `system.checks` and `system.exposure` loads, and the opens-on-`#exposure-row` behaviour.
  - Delete the Overview Services table and filter, Server checks, the ShieldDock card and Domains setting up, with their code.
  - **E2e changes:**

    | Spec | Change |
    |---|---|
    | `overview.spec.ts` | Delete the tests for the This server card (`server-card`, lines 33, 111–166), the Services table (lines 201–257, 378) and Domains setting up (line 58). Rewrite the heading-order test (line 60) to `['Overview', 'Needs attention', 'Server usage', 'CPU', 'Memory', 'Disk', 'Swap', 'Busiest services', 'Recent activity']`, using the levels the test reads. Delete the two-card row test (line 70). Move the exposure and checks tests (lines 173–190, 421–429) to `shield.spec.ts`. |
    | `server-checks.spec.ts` | Go to `/shield` instead of `/`. Keep the `checks-card` selectors. The "not in Needs attention" assertions stay on `/`. |
    | `services.spec.ts` | Lines 432 and 552 move to the Services page or are deleted. Lines 649 and 443–518 move to `/shield`. Line 687 is checked on `/shield`. **Line 503 expects the link "See the exposure row on ShieldDock" with `href="/shield#exposure-row"`**, and following it opens the `<details>`. |
    | `services.docker.spec.ts:41` | Assert the Services fact "1 of 1 running". |
    | `services.docker.spec.ts:42` | Assert the `/services` row. |
    | `settings-m3b.spec.ts:402` | Assert the matching fact in the strip. |
    | `domains-settings.spec.ts:235` | Assert "setting up HTTPS" on the service's Domains tab. |
    | `shield.spec.ts:30,56` | The ShieldDock card is gone. Assert the same check rows on `/shield` and the new Needs attention entries on `/`. |

  - **New test:** with a paused domain mocked, the service's Domains tab shows a "Retry" button, 44 px high and keyboard-reachable, that sends `domains.retry` with that name and shows the result.
- Test: e2e items 6–8.

**Step 5. Busiest services, activity check, screenshots, budget, mockup.**
- Do (D5 items 5–6):
  - The Busiest services card.
  - Confirm that Recent activity is the merged `fix-realhost-panel` version, with no code added here.
  - **`screens.capture.ts`:**
    - mock the new `system.host` fields (demo values, a fixed `sampled_at`), `metrics.top`, `databases.list` with `last_backup_at`, the `system.docker` counts, and `panel.status` with `not_after`;
    - the overview view waits for the "Server usage" section instead of `services-card` (line 586);
    - re-measure the view's `clipHeight` (900 today) for the shorter page and set it to show the header through Recent activity at 1440 × 1060, the mockup's frame;
    - no ShieldDock view exists, so nothing else changes.
  - Add `JS_TRACKS.overviewUsage` with the measured net.
  - Add two lines to `docs/ui.md`: the rings, and "a threshold is a word and a thicker arc".
  - **Copy the approved mockup** from `/private/tmp/claude-501/s/221044591860/scratchpad/rings/project/Main.dc.html` to `docs/design/overview-usage/main.html`, and put the batch screenshots in `docs/design/overview-usage/shots/`.
- Test: e2e item 9, and the capture.

## Test plan

**Go unit** (`go test ./...`, `make lint`, OpenAPI golden):

1. **Parsers:**
   - `ParseProcStatCPU`: fields for kernels with 4, 7, 8 and 10 columns; a missing first line; junk.
   - `ParseCPUList`: `0`, `0-3`, `0-3,6,8-9`, junk.
   - `ParseLoadavg`: normal input; junk, negative and `NaN` values give no result.
   - `ParseUptime`: normal input and junk.
   - `ParseOSRelease`: quoted, unquoted, escaped, `NAME` only, missing, control characters, more than 64 characters.
   - `ParseMeminfo`: `SwapFree` present or missing; `SwapTotal: 0`; free greater than total.
2. **Collector host CPU** (fake clock, fixture `Config.ProcStat`):
   - after the start reading and one Tick, `HostCPU` matches a hand-computed value, with a window of 15 s;
   - with no Tick yet, `ok` is false;
   - counters going backwards, or a total delta of 0, give `ok` false;
   - a newest reading older than 45 s gives `ok` false;
   - the goroutine count is unchanged, and Run adds no ticker or timer beyond its existing one (the existing collector goroutine test).
3. **`system.host`:**
   - with a fake `HostCPU`, the CPU fields come out as given;
   - a nil `HostCPU`, or `ok` false, leaves the CPU fields absent while everything else is present;
   - each failed read leaves out only its own fields, with no key present at all (never 0);
   - swap total 0 is present as 0;
   - inside a container there is no `os_name`.
4. **`system.host` cache and scope:**
   - within 5 s the answer is identical and no files are read; after 5 s it reads again; a clock that goes backwards triggers a read;
   - no call ever waits (a fake clock shows no sleep);
   - the goroutine count is stable over 100 calls;
   - a read token is allowed.
5. **`metrics.top` (R3):**
   - a nil collector gives `collected: false` plus the note;
   - with 8 services the result has 5 rows, in order, with unknown CPU last and the memory tie-break;
   - **a sample with CPU NaN has no `cpu_pct` key, and one with Mem −1 has no `mem_bytes` key; neither shows as 0**;
   - samples older than 1 minute are left out;
   - **a series whose service row was deleted is left out, and the next live service fills its place**;
   - `mem_limit_bytes` comes from `memory_mb`;
   - a read token is allowed.
6. **`databases.list`:**
   - `last_backup_at` is the newest verified backup; failed and running backups are ignored; with none, the key is absent;
   - `EXPLAIN QUERY PLAN` shows `backups_service` is used.
7. **`system.docker`:** the counts come from a fake `/info`; if `/info` fails, the counts are absent and the rest is unchanged.
8. **`panel.status`:**
   - `not_after` equals the date `domainOuts` gives, both for an automatic certificate and an uploaded one;
   - it is absent when the proxy status has no date, and absent when no panel domain is set;
   - a panel domain cannot carry an uploaded certificate (`domainroutes.go:300`), so the uploaded case is untestable.

**Playwright** (mocked actions, all eight projects, zero axe and zero CSP):

1. **Rings, names and text:**
   - there are four `img` roles named "CPU: 12 percent used, average over 15 s", "Memory: …", "Disk holding ServerDock's data: …" and "Swap: …";
   - the value and note lines are visible text;
   - the `h3` headings sit under the hidden `h2` "Server usage".
2. **Rings, unknown and swap:**
   - with fields absent, or the action failing, each ring shows "◌" with its label set to "…: unknown", and the usage row never shows "0 %" or "0 B";
   - swap total 0 gives "No swap set up";
   - with `cpu_window_ms` 15000 the note reads "average over 15 s".
3. **Rings, High:**
   - at 92 %, "▲ High" is visible and `aria-hidden`, the label ends in ", high", and the accessible text of the ring card contains "high" exactly once;
   - at 89 % none of this appears.
4. **Rings, geometry and layout:**
   - for every ring at High, `r` plus half the computed `stroke-width` is at most 48, and the arc's stroke box (`getBBox()` grown by half the stroke) stays inside the viewBox;
   - at 1280 px all four rings share one top coordinate;
   - at 390 px and at 200 % zoom they form 2×2;
   - at 320 px they form one column, and the page does not scroll sideways;
   - in forced colours the arc's stroke is not `none` and the level word is present.
5. **Header and facts:**
   - the subtitle is built from `sampled_at`, and falls back to "Loaded …";
   - each fact and its unknown state, the "never backed up" text, both Panel variants, and 44 px links;
   - **R4 times:** a backup from today shows "10:04", from yesterday "8 Dec, 10:04", from last year with the year; the certificate shows "11 Mar", plus the year when it is next year; each has a `<time datetime>`.
6. **Needs attention:**
   - one entry per ShieldDock check at warning or problem, plus an open-alerts entry, each linking to `/shield`;
   - an unknown ShieldDock check adds no entry;
   - the pre-28 entry appears;
   - the exposure entry links to `/shield#exposure-row`, which opens the `<details>`;
   - Refresh's "M items need attention" count includes the ShieldDock entries;
   - the clock never appears in Needs attention.
7. **Removed cards and moved content:**
   - the Overview has no Services table, Server checks, ShieldDock or Domains setting up card, and the heading order matches step 4;
   - `/shield` shows Server checks, the exposure row with its container list, and the bind warnings, with axe passing;
   - the service Domains tab Retry test passes.
8. **Busiest services:**
   - the Service, Status, CPU and Memory columns;
   - the order and the cap of 5;
   - "◌" for an absent figure;
   - "All N services" links to `/services`;
   - the not-collected, no-samples and failure states;
   - the card list at 390 and 320 px with `dt` labels;
   - the existing Recent activity tests from `fix-realhost-panel` pass unchanged;
   - zero requests while idle for 30 s.
9. **Screenshots and size:** `make screens` preview runs with the new mocks, the leak check passes, and `size-check` passes with the `overviewUsage` entry.

**Visual:** desktop 1440 and 1280, and phone 390 and 320, in light, dark and forced colours, set beside the mockup, plus the ShieldDock page with its new section. All go in the batch 2 PR.

**Manual check on a 1 GB VPS** (the maintainer's test host, after batch 2):
- Compare against the host's own tools:
  - `nproc` and `uptime`;
  - `free -m`;
  - `df -h` for the data directory;
  - `/etc/os-release` and `uptime -s`;
  - `docker ps -q | wc -l` and `docker ps -aq | wc -l`.
- `yes > /dev/null` on one vCPU: within about 15 s CPU passes 90 % and shows "▲ High". After stopping it and pressing Refresh about 15 s later, it falls.
- On a host with no swap: "No swap set up".
- Restart ServerDock and open the Overview at once: CPU shows "◌ Unknown, not measured yet", and Refresh after 15 s shows a figure.
- The ShieldDock page shows Server checks and the exposure row.
- `serverdock bench` S2 idle RSS and CPU are unchanged within noise.

## Open question (with a recommended answer)

- **QOU-1. How are Busiest services ranked?** **Recommended: by CPU, with memory as the tie-break.** One list, no sort control, no extra JS. The cost is that a service with a lot of memory but little CPU can drop out of the top 5. The alternative is to rank by memory, or to add a toggle, which costs a few hundred bytes.

QOU-2 (the cards mockup A leaves out) is resolved by R1 and D7: they leave the Overview.

## Reviews

| Batch | Steps | Required reviews |
|---|---|---|
| 1 | 1, 2 | `reviewer`; `footprint` (the extra read on the collector tick and the Background work row, the TTL, request cost, `EXPLAIN` results, bench, binary delta) |
| 2 | 3, 4, 5 | `reviewer`; `accessibility` (ring roles and labels, the High state without colour and announced once, forced colours, the 2×2 and one-column layouts, headings, targets, **the new Needs attention entries and links, and the moved Server checks and exposure markup on `/shield`**); `footprint` (the measured JS net and the `overviewUsage` entry, CSS); and a **visual design review with screenshots**, where the maintainer signs off against mockup A |

`security` and `systems` are not required: no new inputs, secrets, auth changes or distributed state, and no new wakeups. `reviewer` may bring either one in.
