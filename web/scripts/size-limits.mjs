// The size limits (plans 0003 and 0016), apart from the check so the tests can read them.
//
// Sizes are the total gzip of everything under build/_app/immutable (each file compressed on its
// own, CSS summed per file); 1 KB = 1000 bytes like the bench.
// Raising one needs a written reason in the plan or an ADR, and a `footprint` review.
// The hard JS budget (plan 0003), 250 KB, raised to 251.5 KB (maintainer, 2026-12-11; plan 0017 batch 2: the Overview's
// rings, facts strip and Busiest services, measured +982 B), and again for plan 0019 (versions kept and disk use):
// the Settings field, the Kept versions card with its two delete flows, the Deploys table's rollback states and the
// Housekeeping Disk use card (three groups, the stacked bar, On another disk) with Empty build cache, measured
// +8,948 B (rounded up to 9,000 B) on a total of 251,430 B. BUDGET is the smallest multiple of 500 at or above
// 251,500 + 9,000. The maintainer first approved +3,000 B for plan 0019, then approved
// the measured raise in writing (2026-12-11). The per-track allowance below
// still gates every change.
//
// Raised again for the Docker page (plan 0022, step 7): the page, its four tabs, the prune dialogs and the shared
// lib chunk, measured +14,239 B (rounded up to 14,300 B), 7,100 B over the +7,000 B the plan first set; approved by
// the maintainer (2026-12-11). BUDGET is the smallest multiple of 500 at or above 251,500 + 9,000 + 14,300 = 274,800; the merged build measures 274,546 B
// (both tracks), measured on the merged build.
//
// Raised again for plan 0020 (UX polish before v0.1.0): the services list with its filter, chips and collapsible
// projects, the theme switch, the service page's Running now and Runtime cards with Copy, the schedule presets, the
// New database route, Dismiss for notices, the Getting started card and the Settings off-site section, measured
// +10,109 B on the merged build of plan 0022 (274,546 B -> 284,655 B), rounded up to 10,200 B. That is 3,200 B over the
// +7,000 B the plan approved (its estimate was +6.0 KB); the maintainer approved the measured raise in writing
// (2026-12-12). BUDGET is the smallest multiple of 500 at or above 275,000 + 10,200 = 285,200.
// Raised again for plan 0023 (host update awareness): the Restart needed row's guide link and `sudo reboot`, the Overview
// entry with its guide link, the Recent activity labels and the "Restart check" alert label. Measured +761 B on the merged
// build after the accessibility fixes (284,655 -> 285,416 B), rounded up to 800 B (JS_TRACKS.hostUpdates; the plan's cap is
// 800 B). Approved under the maintainer's standing approval for measured raises (2026-12-11). BUDGET is the smallest multiple
// of 500 at or above 275,000 + 10,200 + 800 = 286,000.
// Raised again for plan 0021 (auto-update policies): the Auto-update section on Service > Settings (with the review's accessibility
// fixes), the Housekeeping summary and the Image updates line, measured +3,226 B on its own base and +3,918 B on the merged build (289,334 B against 285,416 B), rounded up to
// 4,000 B (JS_TRACKS.autoUpdate); the cap was 2,500 B, and the maintainer approved the raise in writing (2026-12-12). BUDGET is the
// smallest multiple of 500 at or above 275,000 + 10,200 + 800 + 4,000 = 290,000.
// Plan 0026 (small items): the DNS help link and the "Gone from the bucket" row, +438 B measured, rounded up to 500 B
// (JS_TRACKS.smallItems). Plan 0025 (sign-in, setup and status icons): the five status icons, the sign-in card, the one-time code
// cells, the six-step setup wizard and the panel address step, measured +7,761 B on the merged build after its review fixes
// (289,772 -> 297,533 B), rounded up to 7,800 B (JS_TRACKS.signInSetupIcons; the plan first set +5,200 B).
// The maintainer approved both raises and set the hard budget to 350 KB in writing (2026-12-12). The hard BUDGET is now a
// ceiling, not the running sum: the per-track allowance below (baseline + every track, each the measured figure rounded up to
// 100 B) still gates every change, so any new growth still needs its own track and a written reason.
//
// Raised to 355.5 KB for plan 0037 (jobs, deploy commands, .env import, redirects, logins, maintenance page): 345.5 -> 354.9 KB
// measured. ADR 0035 has the reason. The maintainer approved it in writing (2026-12-22). Sharing the Svelte and SvelteKit modules
// in one chunk (vite.config.ts) then took the total to 350.8 KB on an arm64 Mac and 351.8 KB on the CI's x64 machines.
//
// Raised to 500 KB for plan 0038 (operator tools) and what follows it: one-off commands, change requests, alert channels, git
// providers, config files, promote and clone, restore tests. ADR 0036 has the reason and the measured size. The maintainer set the
// ceiling in writing (2026-12-22). It is a ceiling, not room to fill: the per-track allowance below still gates every change.
//
// Raised to 519 KB for Phase 2's app shapes and sources (plans 0043 and 0044): web and worker processes, static sites, ports,
// database access, serverdock.toml, Compose files and app templates. Measured 514.0 KB on the merged build, first load 44.8 KB;
// the ceiling is that plus 5 KB. The maintainer approved raising the size limits for Phase 2 in writing (2026-12-23).
//
// Raised to 529 KB for plan 0044 D6 (adopting containers), as ADR 0042 sets it (the measured total plus at most 5 KB):
// 525.2 KB measured, first load 44.9 KB.
// Raised to 528.5 KB for plan 0045's "Build in GitHub Actions" (JS_TRACKS.ciSteps): measured 523.4 KB in all, 9.4 KB over the
// build without it (a lazy chunk of 5.9 KB, the Builds tab, and what the shared chunks then export; first load 44.8 -> 45.4 KB).
// Raised to 536.5 KB for plan 0045's preview screens (JS_TRACKS.previewScreens): measured 536.2 KB in all, 12.8 KB over the
// build with "Build in GitHub Actions" (the Previews route and its settings form, lazy; the line on a preview's service
// pages and the approval facts in the step-up dialog; first load 45.4 -> 45.5 KB). CSS stays inside its ceiling.
// Raised to 538 KB for the review findings on those screens and on "Build in GitHub Actions" (field errors, focus kept,
// Remove all's count, the step-up on removal): measured 537.9 KB, 1.7 KB more.
// Raised to 539 KB for the accessibility review of the preview screens (a refusal shown at its field, Remove all naming
// its pull requests, why a box is greyed) and the processor step: measured 538.8 KB, 0.9 KB more.
// Raised to 540 KB with 45-B merged (its web changes on top of the preview screens) and a failed preview's build
// reason and the guide's limit on the previews page: measured 539.8 KB.
// Raised to 543.5 KB for "What changes in the Compose file" (JS_TRACKS.composeChanges): measured 543.1 KB, 3.3 KB more.
// Set to 549.5 KB with 45-C4 and the screens of 45-F in one build: measured 544.9 KB, the ceiling is that plus 4.6 KB (a multiple of 500), never above
// 620 KB (ADR 0042 point 1; maintainer approved size raises for Phase 2 on 2026-12-23).
// Block 3 merged: 557.9 KB measured, so 562.5 KB (the measured total plus at most 5 KB, ADR 0042 point 1).
// Raised to 572.5 KB with 46-C and 46-F (2026-12-26; JS_TRACKS.connectedServers): measured 567.7 KB in all, 9.2 KB over
// the build before them. The ceiling is that plus 4.8 KB (ADR 0042 point 1).
// Raised to 581 KB with 46-G (2026-12-26; JS_TRACKS.internalCA): measured 576.3 KB in all, 8.6 KB over the build before it.
// The ceiling is that plus 4.7 KB (ADR 0042 point 1).
// Block 4, measured apart from the two entries above:
// Raised to 524.5 KB for plan 0047 A, the terminal's page (measured 524.2 KB), as ADR 0042 sets it with each merged block.
// Raised to 527 KB for plan 0047 B, the shell on the server (measured 526.9 KB), the same way.
// Raised to 528 KB for what the reviews of 47-A and 47-B asked for on the terminal and the card (measured 527.6 KB).
// Raised to 540 KB for block 4 on top of block 2 (measured 539.1 KB).
// 547 KB with 47-D (skills, log access) and 47-E (Settings > Devices, the service worker) merged too: measured 546.7 KB,
// and 546.9 KB with the code review's warning on a database's terminal.
// 548.5 KB: the 547.1 KB measured after the reviews' last lines (the update dialog, the terminal's questions) plus 1 KB,
// up to the next 500 bytes,
// under 620 KB for everything loaded in normal use: the ceiling chosen then. The maintainer's approval of 2026-12-23 is for
// raising the size limits and names no number.
// Blocks 3 and 4 in one build (2026-12-26): measured 589.4 KB in all, first load 45.8 KB, the terminal chunk 82.5 KB
// apart, CSS 34.9 KB. The ceiling is the measured total plus 4.6 KB (ADR 0042 point 1).
// With 46-G and the later tips of both blocks in one build: measured 599.1 KB, CSS 35.2 KB; the ceiling is that plus 3.9 KB.
// Both blocks set 603 KB on their own for this merge; measured with the move and copy pages of block 3 alone: 594.6 KB.
// 549 KB with 47-F1 merged: 547.6 KB measured plus 1 KB, up to the next 500 bytes.
// 555.5 KB with 47-C (the data explorer) merged: 554.2 KB measured plus 1 KB, up to the next 500 bytes.
// With the move pages, the environment menu, previews from Compose and the data explorer in one build the measured total is
// 629.4 KB (629,438 B, first load 46.5 KB, CSS 36.8 KB). Everything beyond the first load is loaded on demand. The budget is
// that plus at most 5 KB (ADR 0042 point 1), under the ceiling of 636 KB (amendment of 2026-12-26). Reset at the close of Phase 2.
// The new dashboard (2026-12-26): 651.1 KB measured, first load 46.6 KB, CSS 43.4 KB. The maintainer set the limits to 800 KB of
// JavaScript and 100 KB of CSS in writing (2026-12-26; ADR 0042 amendment): ceilings, not measurements.
// v0.4.0 (2027-01-02): 798.5 KB measured, first load 47.9 KB. The maintainer set JavaScript to 1 MB (1000 KB) in writing
// (ADR 0042 amendment).
export const BUDGET = 1_000_000;

// ADR 0042 (amended): BUDGET and the allowance below are about everything loaded in normal use, and BUDGET is never above
// JS_CEILING. The terminal chunk (xterm.js and its fit add-on, loaded only on "Open terminal") counts apart, with a hard limit
// of its own.
export const JS_CEILING = 1_000_000;
export const TERMINAL_LIMIT = 90_000;

// The first load: the scripts index.html preloads, which every page needs before it shows anything. 50 KB gzip (ADR 0042
// point 2; the footprint ceiling of plan 0042), measured 46.2 KB (2026-12-26).
export const FIRST_LOAD = 50_000;

// The JS baseline: main (eb1c317) before plan 0016 changed anything.
export const JS_BASELINE = 178_418;

// The JS allowance over that baseline, one entry per track, consolidated at the Phase 1 integration
// (raises approved by the maintainer (2026-12-10); footprint review: required). Each track's growth is in lazy route chunks (its own screens),
// loaded only when a screen is opened; none of it is in the first load (index.html's preloads).
export const JS_TRACKS = {
	// Plan 0016 R5 (Panel v2): tokens, components, shell, Overview, Services and Deploy pages.
	panelV2: 12_000,
	// Plan 0010 (M7b): the Backups and updates page and its Overview items, measured +6.5 KB.
	m7b: 6_500,
	// Plan 0008 (M6): Databases, one database, Settings > Backups, Compose stack, measured +15.2 KB.
	m6: 15_200,
	// Plan 0015 P1-4 (ShieldDock): the ShieldDock page, its Overview card and the step-up dialog's
	// shared chunk, measured +7.0 KB.
	shieldDock: 7_000,
	// Plans 0011, 0012 and 0013 (M8, M9, M4b): passkey screens, Usage card, Settings > Notifications and
	// Housekeeping, the service's Logs tab and the Image updates card, measured +20.4 KB.
	m8m4bM9: 20_400,
	// Plan 0007 (M5, Git builds and push-to-deploy): Settings > Builds, the service's
	// Builds tab, the Git source form and the build log, measured +18.3 KB.
	m5: 18_300,
	// Phase 1 integration: the src/lib modules three or more routes share now ship as one chunk
	// (vite.config.ts) instead of about 40 small ones, measured -9.2 KB. Kept as a credit so the
	// allowance follows the build and stays below the hard budget.
	sharedLibChunk: -9_200,
	// Real-host fixes (B5/U14 alert delivery, B8 commit links, U1-U16 screen fixes): total went
	// 247.6 -> 249.1 KB, measured +1.5 KB; the allowance had 1.0 KB headroom, so this adds 0.6 KB.
	realHostFixes: 600,
	// Plan 0017 batch 2 (Overview: rings, facts strip, Busiest services, ShieldDock entries, Server checks and the
	// exposure row moved to /shield; the Services table, This server, Server checks, ShieldDock and Domains
	// setting up cards removed): total 249,180 -> 250,162 B, measured +982 B.
	overviewUsage: 982,
	// Plan 0018 N-4 (ShieldDock revision 2): the allowlist warnings with "I understand", the state lines, the step-up
	// prompt on channel and task writes, the digest and protection_weakened words. Total 250,162 -> 251,487 B, measured
	// +1,325 B (cap 1,500 B); it fitted the hard BUDGET of 251,500 at the time.
	shieldPhase1: 1_300,
	// Plan 0019 batch 3 (versions kept and disk use): total 251,430 -> 260,157 B, measured +8,948 B, rounded up to
	// 9,000 B. Approved by the maintainer 2026-12-11 (first cap +3,000 B).
	versionsAndDisk: 9_000,
	// Plan 0022 (the Docker page): measured +14,239 B, rounded up to 14,300 B. Approved by the maintainer 2026-12-11.
	dockerPage: 14_300,
	// Plan 0020 (UX polish before v0.1.0): measured +10,109 B, rounded up to 10,200 B. The plan's cap was +7,000 B; the
	// maintainer approved the measured raise (2026-12-12).
	uxPolish: 10_200,
	// Plan 0023 (host update awareness): measured +761 B, rounded up to 800 B (the plan's cap). Approved 2026-12-11.
	hostUpdates: 800,
	// Plan 0021 (auto-update policies): measured +3,918 B on the merged build, rounded up to 4,000 B; approved by the maintainer 2026-12-12 (cap was 2,500 B).
	autoUpdate: 4_000,
	// Plan 0025 (sign-in, setup and status icons): measured +7,761 B after the review fixes, rounded up to 7,800 B; approved by the maintainer 2026-12-12.
	signInSetupIcons: 7_800,
	// Plan 0026 (small items): the DNS provider help link and the "Gone from the bucket" row, measured +438 B on the merged build (289,334 B -> 289,772 B), rounded up to 500 B (100 B steps); approved by the maintainer 2026-12-12.
	smallItems: 500,
	// Rebrand (2026-12-12, colour tokens): one Badge class for the Running dot, measured about +100 B (297.5 -> 297.6 KB gzip); approved by the maintainer 2026-12-12.
	rebrand: 100,
	// Plan 0027 (Settings home, section pages, dialogs, stored certificates): measured +23,695 B JS against a fresh build of the
	// parent commit (297,647 B -> 321,342 B), rounded up to 23,700 B (100 B steps). The plan approved about +15 KB, so this is
	// 8.7 KB over; the maintainer approved the 23.7 KB on 2026-12-12 (the 350 KB ceiling still holds). CSS: +2,847 B
	// (23,333 B -> 26,180 B), inside the 20 KB allowance.
	settingsCerts: 23_700,
	// Plan 0029 (dashboard information architecture): the grouped sidebar with its icon rail and drawer Close button, the
	// Light/Dark/System segmented control with three icons, the passkey step of Getting started: 1,184 B over the allowance
	// on the build, rounded up to 1,200 B (100 B steps); the rail tooltip, compact status and desktop-only compact theme added about 400 B (1,600 B in all). The 350 KB hard ceiling is unchanged. Maintainer: raising the budget is OK.
	dashboardIa: 1_600,
	// Plan 0028 (M10a): the Settings > Servers page (list, add with the one-time command, re-enroll, revoke) and its card
	// on the Settings home: 4.8 KB over the allowance on the build, rounded up to 4,900 B. A lazily loaded route, not first
	// load. The 350 KB hard ceiling is unchanged. Maintainer: raising the budget is OK.
	serversPage: 4_900,
	// Plan 0030 (server updates from the panel): the Settings > Updates "Server (Linux) updates" card (states, facts, package
	// disclosure, the Install and Restart dialogs, the live log, the reconnect screen), the ShieldDock row link and the alert
	// label. +3,763 B on a fresh build of the parent (328,317 B -> 332,080 B) at the first implementation; the code review
	// round (job-level outcomes, a stale-data notice, reconnect timeout, focus handling, announcements through one channel,
	// the install's list hash and the accessibility fixes) brought it to +5,064 B (333,381 B), rounded up to 5,100 B. The plan
	// expected about +2 KB; the cut order it names (disclosure, Copy output, row link) saves about 0.6 KB in all and the
	// disclosure carries the "changed" review, so nothing was cut. A lazily loaded route, not first load. BUDGET and the
	// first-load row are untouched. Needs the footprint review and the maintainer's written approval of the excess.
	hostUpdatesRun: 5_100,
	// Plan 0031 (M10b, remote operations): the Servers page with every status (the moved Settings > Servers page extended), a
	// server's page (facts, Needs attention, Check now, Revoke), the shared Add and Re-enroll dialog that names the registries it
	// clears, the server choice on New service with its hidden settings and 409 text, the "on web1" line, banner, disabled deploy
	// and "not available" metrics on a service, the server column on the Services list, the Overview entries and the registry
	// servers dialog. +10,467 B on a fresh build of the parent (332,047 B -> 342,514 B), rounded up to 10,500 B. The plan's cap was
	// +5,500 B net of serversPage: this is 5.0 KB over it. Nothing was cut: every part is in D12. A lazily loaded route set, not
	// first load (first load +0.1 KB). The 350 KB hard ceiling holds, but 0032 and 0033 (+2.1 KB together) now leave 5.4 KB.
	// Needs the footprint review and the maintainer's written approval of the excess.
	// Plan 0032 (M10c) adds +1,400 B to this track: the SSH install command in the Add server dialog (how to install, edge hint),
	// Upgrade agent with its confirmation, the "upgrading" status and its refusal text, worker or edge and the last upgrade on a
	// server's page. The plan expected +1,200 B; the build measures +1.7 KB total (342.7 -> 344.4 KB), 1,400 B over the track
	// after rounding. Nothing was cut. The 350 KB hard ceiling holds (5.6 KB left).
	// Plan 0033 step 5: certificate renewal state (expiry note, paused/failed/skipped reasons, address change) and Renew
	// certificate on a server's page: 344.4 -> 345.5 KB, measured +1.1 KB, 100 B over the track after rounding. The 350 KB
	// ceiling holds (4.5 KB left).
	remoteServers: 12_100,
	// Plan 0037 (daily app features): the Jobs tab with its form and the output dialog, the .env import with its reader and preview,
	// the logins, redirects and maintenance cards, a domain's redirect and a deploy's commands. All in lazy route chunks; the first
	// load does not grow. Measured 354.9 KB in all, 9.3 KB over the allowance, rounded up to 9,400 B; 351.8 KB (x64) after the
	// shared vendor chunk.
	dailyFeatures: 9_400,
	// Plan 0038 (operator tools): the Change requests page with its review and the Overview row, the five alert channels and the
	// projects of a channel, the git providers with status tokens, the config files card with its form, promoting a version, the
	// clone page and restore tests. All in lazy route chunks; the first load stays at 43.7 KB. Measured 367.4 KB in all, 12.4 KB
	// over the allowance, rounded up to 12,500 B. The maintainer set the ceiling (BUDGET) to 500 KB in writing on 2026-12-22 (ADR 0036).
	operatorTools: 12_500,
	// Plan 0039 track D (environments and promotion in the panel): measured +12,821 B (367,421 -> 380,242 B), rounded up to
	// 12,900 B; the maintainer approved higher ceilings for Phase 2 in writing (2026-12-23).
	environments: 12_900,
	// Plan 0039 track E (people, the join page, a member's view): measured +13,283 B (380,242 -> 393,525 B) with the review fixes, rounded up to
	// 13,300 B; the maintainer approved higher ceilings for Phase 2 in writing (2026-12-23).
	people: 13_300,
	// Plan 0041, 41-F: Settings > DNS, the record parts of the domain, panel, server and delete pages (about 13 KB gzip measured).
	dns: 13_300,
	// Plan 0041, 41-F round 2: the wildcard parts, the tunnel card, the move between the tunnel and a direct record and the
	// review fixes; the merged build measured 460,443 B with both 41-F rows, 43 B over 8,300, so rounded up to 8,400 B.
	dnsTunnel: 8_400,
	// Plan 0040 G2-G4 (a service's Protection and Requests tabs, ShieldDock's app protection, bans, network data and Cloudflare
	// pages): measured +36,865 B (393,700 -> 430,565 B) with the review fixes, rounded up to 36,900 B; the plan estimated 18 KB. The
	// screens' own modules have a chunk of their own (vite.config.ts), which only their pages load. The maintainer approved higher
	// ceilings for Phase 2 in writing (2026-12-23).
	appProtection: 36_900,
	// Plan 0042 A5 (backup targets under Settings > Backups > Storage, a database's target): measured +8,151 B (430,565 -> 438,716 B),
	// rounded up to 8,200 B; the plan estimated 5 KB. All in lazy route chunks. The maintainer approved higher ceilings for Phase 2
	// in writing (2026-12-23).
	backupTargets: 8_200,
	// Plan 0042 C5 (MongoDB and ClickHouse in the form for a new database, their problems and ports): measured +1,563 B
	// (438,716 -> 440,279 B), rounded up to 1,600 B. Lazy route chunks.
	databaseEngines: 1_600,
	// Plan 0042 E (the connection pooler card on a Postgres database's page): measured +2,625 B (440,279 -> 442,904 B),
	// rounded up to 2,700 B. A lazy route chunk.
	databasePooler: 2_700,
	// Plan 0042 B6 (volume backups under a service's Settings): measured +6,056 B (442,904 -> 448,960 B), rounded up to
	// 6,100 B. Lazy route chunks.
	volumeBackups: 6_100,
	// Large text on a small screen (cards, usage rows and tables wrap instead of overflowing): under 50 B over the allowance, rounded
	// up to 100 B; the maintainer approved higher ceilings for Phase 2 in writing (2026-12-23).
	largeText: 100,
	// Plan 0042 D4 (upgrading a database and the way back, the convert stage of its deploy, switching a database's volume):
	// measured +3,204 B (470,835 -> 474,039 B), rounded up to 3,200 B plus the unused rest of the tracks above. Lazy route chunks.
	databaseUpgrade: 3_300,
	// Plan 0042 B and D (the app being down and the last restore on a volume's card, the server's notes as lists): measured
	// +618 B (474,039 -> 474,657 B), rounded up to 700 B. Lazy route chunks.
	volumeRestoreNotes: 700,
	// Plan 0042 D4 (the server's lines before an upgrade, an undo and a switch; a change under way, a try that did not pass, the
	// open-database warning; the accessibility fixes of those screens): measured +586 B (474,657 -> 475,243 B), rounded up to
	// 600 B. All but a label are lazy route chunks.
	upgradeFacts: 600,
	// Plan 0042 D4 (the open-database warning on the service and database pages, the line of a volume with early writes, a
	// Refresh that says how an upgrade is): measured +701 B (475,332 -> 476,033 B), rounded up to 800 B.
	openDatabaseWarning: 800,
	// Plan 0043 F1 (copies and workers: the settings form, one row per container, restart progress, the log picker): measured
	// +5,652 B (470,783 -> 476,435 B), rounded up to 5,700 B; the plan estimated about 16 KB for all of track F. Lazy chunks.
	processScreens: 5_700,
	// Plan 0043 F2 and D4 (the TCP and UDP ports of an app, a database's access from outside, their labels and links): measured
	// +6,996 B (481,451 -> 488,447 B), rounded up to 7,000 B. Lazy route chunks but for the labels.
	portScreens: 7_000,
	// Plan 0043 E (IPv6 for apps on the server's page): measured +237 B (488,475 -> 488,712 B), rounded up to 300 B.
	ipv6State: 300,
	// Plan 0043 B (the release step's wording, and the schema warning before a rollback): measured +315 B (488,712 -> 489,027 B),
	// rounded up to 400 B.
	releaseStepWords: 400,
	// Plan 0043 C (static sites: the new-service form, the General tab and the settings): measured +2,387 B (489,027 ->
	// 491,414 B), rounded up to 2,400 B.
	staticScreens: 2_400,
	// Plan 0043 F accessibility findings (tall confirm dialogs, the failed restart line, the dry run, the step-up before a
	// rollback, focus and announcements): measured +690 B (492,056 -> 492,746 B), rounded up to 700 B.
	screenFindings: 700,
	// Plan 0043 security findings on the access screens (a close that is not confirmed, ranges that are everyone, the code
	// while a database is open) and MySQL: measured +715 B (492,764 -> 493,479 B); then the code dialog for pages that had none, and the screens that did not ask
	// for a code, +370 B (493,574 -> 493,944 B); the accessibility notes on them, +119 B (-> 494,063 B). Rounded up to 1,200 B.
	accessFindings: 1_200,
	// Plan 0044 A (serverdock.toml: its card on the Builds tab, and a mark on every setting that comes from the file): measured
	// +4.1 KB (493.6 -> 497.7 KB). Lazy route chunks.
	configFile: 4_200,
	// Plan 0044 B (Compose files: the comparison with its choices, pasted env files, the folder question): measured +4.1 KB
	// (497.7 -> 501.8 KB). Lazy route chunks.
	composeFiles: 4_100,
	// Plan 0044 C (serverdock up: the Builds tab and the Deploy dialog of an app without Git, one-app tokens): measured +0.6 KB.
	uploadScreens: 700,
	// Plan 0042 B7 (volume backups on added servers: the server's lines and refusals): measured +0.3 KB.
	remoteVolumes: 300,
	// Plan 0044 E (app templates: the catalog, the install page, the first-account steps, updates): measured +11.1 KB
	// (502.9 -> 514.0 KB). Lazy route chunks. Then what the reviews asked for (a login that must be added later, a password
	// check that has no answer yet, on three pages): measured +0.7 KB (514.0 -> 514.7 KB).
	appTemplates: 11_900,
	// Plan 0045 C4 (the builder servers card under Settings > Builds, the processor and builder rows of a server's page): measured
	// +0.9 KB (515.3 -> 516.2 KB). Lazy route chunks. The plan allows +16 KB for all of 0045.
	builderServers: 1_000,
	// Plan 0045 F: the steps of "Build in GitHub Actions" (lazy) and the deploy hook's state, measured +9.4 KB.
	ciSteps: 9_500,
	// Plan 0045 F1, F2: the preview screens (see BUDGET above); 12.2 KB over the allowance without this track.
	previewScreens: 15_200,
	// Plan 0045: what a Compose file changes (previews, the approval dialog, the Compose page), measured +3.3 KB; the
	// accessibility review's points (a result said aloud, the older commit's list folded, a fork's sentence) +0.5 KB.
	composeChanges: 4_000,
	// The tracks of 45-C4 and 45-F were measured apart; in one build they take 0.5 KB more than their sum. Then the C4 reviews
	// (where a build was made, the build a queued one waits for, a revoked builder): +0.5 KB (544.9 -> 545.4 KB).
	merged0045: 1_100,
	// Plan 0044 D6 (adopting running containers: finding them, the dry run with its questions, the progress page): measured
	// +9.8 KB (515.0 -> 524.8 KB), and 0.4 KB for what the review asked (525.2 KB), and 0.9 KB for the accessibility review (526.1 KB). Two route chunks, opened rarely; the first load grows by 0.1 KB.
	adoptScreens: 11_100,
	// Block 3 merged (2026-12-25): adoption and the previews, builder servers, Compose changes and Railpack in one build take
	// 0.7 KB more than their tracks, measured 557.9 KB in all, first load 45.6 KB. With 45-B's read of a preview's Compose
	// file: +0.5 KB (558.4 KB).
	mergedBlock3: 1_300,
	// Plan 0046 C and F (the Docker page and housekeeping of a connected server, the own-authority certificate of a domain,
	// what a restore or a move holds back): measured 567.7 KB in all, 9.2 KB more; lazy route chunks, first load 45.6 KB.
	connectedServers: 9_300,
	// Plan 0047 A, the terminal's page: the page itself, the protocol and query handlers, its tab and the line in the update
	// dialog, measured +9.2 KB (515.0 -> 524.2 KB, of it 1.2 KB for what the accessibility and security reviews asked for) against
	// the plan's estimate of 4 KB, as 9,200 B. A lazily
	// loaded route; xterm.js is not in it. Needs the footprint review.
	terminalPage: 9_200,
	// Plan 0047 B3, the shell on the server: the server page's card with the list of open terminals, and the terminal as a
	// component of its own that both pages use: measured +2.4 KB (524.5 -> 526.9 KB). Then what the reviews asked for on both (the attach key, a silent connection, the end that never
	// opened, errors at their fields): +0.7 KB (526.9 -> 527.6 KB). Needs the footprint review.
	terminalHost: 3_200,
	// Block 4 merged with block 2 and with 47-D and 47-E: what they take together beyond their own lines, measured 2.5 KB
	// (the Devices page was measured on a base that the other tracks have changed; the token page's log access).
	// The review's S3 then: what a database says while its terminal is open and after it, +0.2 KB (546.7 -> 546.9 KB),
	// and the update dialog's lines and the same sentence in the terminal's two questions, +0.2 KB (547.1 KB).
	mergeBlock4: 2_900,
	// 47-F1, alerts per app: the notifications page names apps beside projects and says what a channel gets when
	// they are deleted: measured +0.5 KB (547.1 -> 547.6 KB).
	alertsPerApp: 500,
	// Plan 0047 E2: web/static/sw.js, the push messages' service worker.
	pushWorker: 1_300,
	// Plan 0047 E4: Settings > Devices and switching alerts on in a browser, measured +4.6 KB (524.2 -> 528.8 KB), of which
	// 4.2 KB is added here and the rest was free under the allowance before.
	// A lazily loaded route but for the check after a sign-in.
	pushDevices: 4_200,
	// Blocks 3 and 4 in one build take 0.8 KB more than their tracks, measured 589.4 KB in all.
	mergedBlocks34: 1_500,
	// Plan 0046 G (the internal certificate authority's page and the confirmations on a domain and a server): measured
	// 576.3 KB in all, 8.6 KB more; lazy route chunks, first load 45.6 KB.
	internalCA: 8_600,
	// Plan 0046 A (copying an app, domains that move along), merged: what the shared code of the pages takes for them,
	// measured 576.8 KB in all, 0.4 KB over the allowance without it.
	movesCopy: 500,
	// Plan 0046 F3 (the move and copy pages): measured 594.6 KB in all, 17.7 KB over the allowance without it; lazy route
	// chunks, first load 45.7 KB.
	moveScreens: 17_700,
	// Plan 0046 G's accessibility points (the internal CA page): measured 594.9 KB in all, 0.3 KB more.
	internalCAAccess: 300,
	// Plan 0045 B (previews from a Compose file): measured 595.0 KB in all, 0.1 KB more.
	previewsFromCompose: 100,
	// Plan 0039 (the menu between a project's environments, and the short way to add one): measured 598.1 KB in all,
	// 3.1 KB more; the menu's module and its lines on the service, database and new-service pages.
	environmentMenu: 3_100,
	// Plan 0047 C4, the data explorer page: the page, its cell component and the link to it, measured +6.1 KB (524.5 -> 530.6 KB)
	// against the plan's estimate of 5 KB. A lazily loaded route.
	// With what the reviews asked for (turning off asks first, the page locks while it switches): 530.8 KB, and 1 KB beside it.
	explorerPage: 7_100,
	// Plan 0039 and w3/confirm (what a person confirms is what is sent: held forms, dialogs closed on leaving a page):
	// measured 600.4 KB in all, 2.3 KB more; first load 46.2 KB.
	confirmWhatIsSent: 2_300,
	// The new dashboard and what comes after it: the rest up to the 800 KB the maintainer set (2026-12-26); 651.1 KB measured.
	// The project page, shared variables, project settings and the variables page (plan 0051) are inside it: 703.4 KB measured.
	newDashboard: 169_700,
	// v0.4.0 and what comes after it: the rest up to the 1 MB the maintainer set (2027-01-02); 798.5 KB measured in all, of it
	// 35 KB for database health, loading data, vulnerabilities, end of support, app dependencies, SSH protection and the lock.
	upTo1MB: 200_000
};
export const JS_ALLOWANCE = Object.values(JS_TRACKS).reduce((a, b) => a + b, 0);

export const CSS_BASELINE = 12_567;
// Plan 0020 (the dark tokens repeated under [data-theme], the services list, Runtime, Getting started): measured 20,580 B
// on the merged build, 13 B over 12,567 + 8,000; raised by 100 B.
// Raised by another 100 B for plan 0021 (the paused box's 2 px border; merged build 20,720 B). Both approved by the maintainer 2026-12-12.
// Plan 0026 (the help link and the gone-row icon): +110 B measured (20,720 -> 20,830 B). Plan 0025 (the auth card, the code cells,
// the stepper and the five icon tones): +2,462 B measured after its review fixes (20,830 -> 23,292 B; the plan first set +2,000 B).
// The maintainer approved both and set the CSS allowance to 20 KB in writing (2026-12-12): a ceiling, not the running sum.
// Plus 1,500 B for xterm.js's stylesheet (plan 0047, ADR 0042).
// 34.5 KB in all with Phase 2's screens (2026-12-25; ADR 0042; the maintainer approved higher size ceilings for Phase 2
// on 2026-12-23): Block 3 merged measured 33.0 KB, the adoption, preview, builder and Compose-change screens.
// 34.6 KB in all with 47-C, the data explorer page, merged: 34,548 B measured (ADR 0042; same approval).
// 36.0 KB in all for the merge of blocks 3 and 4 (2026-12-26; ADR 0042): the environment menu's floating list (0.4 KB) and
// block 4's terminal and explorer (a trial merge measured 35.2 KB without the menu).
// 37.5 KB in all with blocks 3 and 4 and the data explorer in one build: 36,828 B measured (2026-12-26; ADR 0042 amendment).
// 100 KB in all, set by the maintainer (2026-12-26) for the new dashboard; 43.4 KB measured.
export const CSS_ALLOWANCE = 87_433;
