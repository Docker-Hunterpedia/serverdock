# Plan 0024 — Install page, first ten minutes, and release readiness for v0.1.0

**Status:** APPROVED (reviewer, 2026-12-11), Revision 1 with review rounds 1 and 2 resolved (see "Review round 1" at the end). The maintainer accepted the recommended defaults (Q1 to Q3).

**Maintainer decisions (2026-12-11):** the recommended defaults are accepted. Q1: the v0.1.0 Breaking changes sentence about development installs is accepted. Q2: after the flip the header word is **"v0.1.0 · early"** and `stage` becomes **"Early"**. Q3: the VPS (provider, region, image) is chosen at the rehearsal and recorded there.

**Author:** planner (AI) · **Date:** 2026-12-11

**Roadmap:** Phase 1, the M7a line "Install script with pre-flight checks" and "Signed releases" (`docs/roadmap.md`), and the release gates of plan 0009 step 16 (`CONTRIBUTING.md`, "Gates for a release"). It serves the vision's third promise, **simple setup**: one command on a fresh server, then a clear path to a first app.

**Binding inputs:**
- `CLAUDE.md` (honest state, footprint, no secrets), `README.md`, `docs/install.md`, `docs/guides/first-deploy.md`, `SECURITY.md`, `CHANGELOG.md`, `CONTRIBUTING.md` (release checklist), `RELEASING.md`.
- The installer: `build/install.sh`, `cmd/serverdock/installstart.go` (`printSuccess`, `firstRun`, `completeFirstRunPointer`), `cmd/serverdock/installstart_test.go` (`TestFirstRunPrintoutHasNoToken`), `cmd/serverdock/scripts_install_test.go`.
- The site: ADR 0013 (static, **no client JavaScript**), `site/public/_headers` (CSP `script-src 'none'`), `site/scripts/gates.mjs` (gate 1 refuses any `<script>`, `style=` or `on*=`; gate 2 pins the CSP; gate 6 checks the docs allowlist), `site/src/docs.config.ts`, `site/src/nav.ts`, `site/src/data/status.json`, `site/src/lib/status.ts`, `site/src/pages/index.astro`, `features/index.astro`, `roadmap/index.astro`, `site/scripts/screens.mjs`, `web/e2e/screens.capture.ts`, `site/src/data/screens.json`.
- `internal/release/relcheck.go` (`ChangelogSection`: a tag needs its own `## v<version>` section on the tagged commit).
- Plan 0020 D8 (the Overview's Getting started checklist), so the "first ten minutes" path uses the same order and words.
- Memory rules: UI work starts from a mockup and ends with a visual review with screenshots; the lighter review process (batches, one combined review each); one combined PR; every PR updates the site data and screenshots.

## Goal

1. Anyone can install ServerDock with **one command** that they find in one obvious place: a website page `/install/`, linked from the home page and the main nav, and a README quick start near the top.
2. After the command, a short **first ten minutes** path takes them to a signed-in panel with 2FA, a panel domain, a first app and a backup target, reusing the first-deploy guide instead of copying it.
3. **Nothing claims a release before it exists.** One release-time switch flips every "pre-release / not released / nothing to install" notice in the README, the docs, the site and the CHANGELOG, and a build gate fails if any is missed in either direction.
4. The installer's own output is friendlier for a first-time user: small text fixes, each with a test.
5. A **rehearsal** of the whole path on a fresh 1 GB VPS with `v0.1.0-rc.1`, plus the footprint bench, before `v0.1.0` is tagged.

## Out of scope

- Any change to what the installer does (checks, file layout, unit, signatures, Docker offer). Only its printed words, `--help`, and one size format change.
- A copy-to-clipboard button that needs JavaScript (see D2: the site's CSP and ADR 0013 forbid it; this plan does not change them).
- A second install method (Docker image, `.deb`, Homebrew, cloud-init template, one-click marketplace images).
- Changing the canonical command. It stays exactly:
  `curl -fsSL --proto '=https' https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh | sudo sh`
- Changes to the panel UI. The first-run screens, the Getting started card (plan 0020 D8) and Settings pages are reused as they are.
- Publishing `docs/plans/` or `docs/research/` on the site.
- Plans 0019 to 0023 are not edited. The round-2 mockups for 0019 and 0023 live in `docs/design/round2/` and are referenced from here only.
- Running the release. `RELEASING.md` stays the runbook; this plan adds one step to it and checks that the gates are read.

## Design

### D1. Where the install instructions live (recommendation: a new hand-written `/install/` page)

| Option | For | Against |
|---|---|---|
| A. Make `/docs/install/` prominent | No new page; one source | It is a 140-line reference (restore, downgrade, exit codes). A first-time visitor has to find the one command in it. Generated doc pages cannot have a hero, a requirements card or the screenshots layout. |
| **B. New `/install/` page (recommended)** | Task-first: the command, requirements, what it does, then the first ten minutes. `docs/install.md` stays the full reference at `/docs/install/`, linked as "Full install reference". | Two places mention the command, so they could drift. D3 makes the command single-sourced and tested. |

**Recommendation: B.** `/install/` is a hand-written Astro page (`site/src/pages/install/index.astro`), like `/features/` and `/benchmarks/`. It is short and links out for depth:
- "Full install reference" → `/docs/install/` (published already);
- "Your first deploy" → `/docs/guides/first-deploy/` (D6 adds the guide to the allowlist).

### D2. The command block, CSP-safe (no copy button)

The site serves `script-src 'none'` (ADR 0013, `_headers`), and gate 1 fails the build on any `<script>`. A real clipboard button needs script, so it would need a new ADR, a weaker CSP and changed gates 1 and 2. **That is not worth it for one button.** Instead:

- The command is a `<pre class="cmd" tabindex="0" aria-labelledby="cmd-label"><code>…</code></pre>` in a framed block.
- CSS `user-select: all` (with `-webkit-user-select: all` for Safari) on the `<code>`: **one click or tap selects the whole command**, so the user then presses Ctrl/Cmd+C or chooses Copy from the phone's menu. No script, no inline style (the rule lives in `components.css`).
- A visible label above: "Run this on your server as a user who can use sudo". A visible hint below: "One click selects the whole command. Then copy it (Ctrl+C or Cmd+C; on a phone, Copy)."
- `tabindex="0"` lets keyboard users focus it and scroll it sideways on narrow screens (axe `scrollable-region-focusable`). The line does not wrap; on a phone it scrolls inside the block, and the block has a visible "scrolls sideways" edge fade drawn by CSS only.
- Forced colours: the frame and the focus ring use `CanvasText`, as other frames do (`components.css:282`).

The Playwright test checks that a single click on the command selects exactly the canonical command string (`window.getSelection()` is read by the test runner, not by the page).

### D3. One source for the command

The command string appears in the README, `docs/install.md`, `docs/guides/first-deploy.md`, `build/install.sh`'s header comment, the site page and the installer's refusal text. A typo or a changed host in any copy is a security problem (it would send people to someone else's script).

- `site/src/config.ts` gains `INSTALL_CMD` (the canonical string) and `INSTALL_URL` (the `install.sh` URL alone). The site uses only these.
- A new node test `site/test/install-command.test.mjs` reads the README, `docs/install.md`, `docs/guides/first-deploy.md` and `build/install.sh` and asserts:
  - every line that contains `releases/latest/download/install.sh` **and** `curl` equals `INSTALL_CMD` exactly, or is the documented verify-first form (`curl -fsSLO --proto '=https' "$base/install.sh"`);
  - every `install.sh` URL in those files has the host `github.com` and the path prefix `/Docker-Hunterpedia/serverdock/releases/`;
  - the README has the command within its first 40 lines.
- `build/install.sh`'s comment (line 3) and `first-deploy.md` today use a `--tlsv1.2 … -o install.sh` form. Both change to the canonical form (the guide links to the verify-first form for the cautious; D6).

### D4. The `/install/` page content

Order and words (mockup `docs/design/round2/04-install-page.html`, desktop and phone):

1. **Hero.** H1 "Install ServerDock". Lead: "One command on a fresh server. It checks a signed release before it runs anything." Then the command block (D2). Under it, three facts as a `<dl>`: "Needs: root (sudo)", "Changes: only what is listed below", "Undo: `sudo serverdock uninstall`". While the release switch is off (D7), a callout comes **first**, above the H1's lead: "**Not published yet.** v0.1.0 is not released, so this command does not work yet. This page shows how it will work. Follow the release on GitHub." After the flip, the callout is gone and a line reads "Latest release: v0.1.0 (date) · release notes".
2. **Requirements**, a 2-column table with a caption:

   | What | Needed |
   |---|---|
   | Tested on | Debian 12 or 13, Ubuntu 22.04, 24.04 or 26.04, with systemd. The installer refuses any other distribution; `--skip-check os` installs anyway, untested, and the override is recorded (`internal/checks/host.go:81-83`). |
   | Architecture | amd64 (x86_64) or arm64 (aarch64) |
   | Memory | 1 GB is the target server size. ServerDock itself uses about {IDLE_RAM_MB} MB (54 today). It refuses below 512 MB. |
   | Disk | At least 1 GB free for ServerDock's data (it refuses below that), plus room for your apps' images |
   | Ports | 80 and 443 free on the server and open in any provider firewall |
   | Docker | Docker Engine 25 or later. **If Docker is missing, the installer asks before installing it** from Docker's own apt repository. |

   Under the table: "Tested installs" lists only OS and architecture pairs with a recorded install (from `status.json`, D7). Before the first recorded install it reads "No install is recorded yet."
   The memory figure is the rounded `IDLE_RAM_MB` already used on the home page, so the two never disagree.
3. **What the command does**, an ordered list of five steps:
   1. Checks the server: root, Linux with systemd, the architecture, and the tools it needs (`curl`, `openssl`, `sha256sum`).
   2. Downloads the release manifest and its signature, **verifies the signature with the release keys inside the script**, then downloads the program and checks its size and SHA-256. If anything does not match, it stops and changes nothing.
   3. Runs the pre-flight checks: OS, memory, disk, ports 80 and 443, Docker. If Docker is missing, it asks first.
   4. Installs: a `serverdock` system user with no login shell, the program and a root-owned wrapper that verifies it before each run, and a hardened systemd service.
   5. Starts ServerDock and says it is running **only after the server reports ready**, then prints the panel address, the certificate fingerprint, and where the one-time setup token is.

   A link under it: "Every file it writes: Full install reference".
4. **Verify first** (for the cautious), a `<details>` closed by default, summary "Verify the release yourself before running anything". Inside: the verify-first commands from `docs/install.md` (unchanged), and the two release key ids. Before the flip: "The key ids are published with the first release." After: both ids from `status.json` (which a test compares with `SECURITY.md`, D7).
5. **After install: your first ten minutes** (D5), six numbered steps, three with screenshots.
6. **If something goes wrong**, the top five, each as an `<h3>` and two or three lines:
   1. "Docker is installed but older than 25": remove the distribution's packages (`sudo apt-get remove docker.io containerd runc`) and run the command again with `-s -- --install-docker` (the exact line shown).
   2. "Port 80 or 443 is in use": find it with `sudo ss -ltnp 'sport = :443'`; stop that web server or container, then run the command again.
   3. "The browser cannot reach the panel": open 443 in the provider's firewall and in `ufw`, or use the SSH tunnel `ssh -L 8443:127.0.0.1:443 you@SERVER` and open `https://localhost:8443/setup`.
   4. "The setup token expired" (it lasts one hour): `sudo systemctl restart serverdock` writes a new one while no admin exists; read it with `sudo cat /var/lib/serverdock/setup-token`.
   5. "ServerDock is not running": `sudo serverdock status` says why in words; `sudo journalctl -u serverdock -n 50` shows the log; `sudo serverdock doctor --bundle report.tar.gz` makes a redacted bundle for an issue.

   Then one line: "The installer refused because a signature did not match? Stop, and report it privately (Security policy)."
7. **Update and uninstall**, two short paragraphs:
   - Update: "Settings › Backups and updates › Update now, or `sudo serverdock upgrade` on the server. Your apps keep running; the panel is away for a few seconds." (D9 fixes the stale "from 0.2" sentence in `docs/install.md`.)
   - Uninstall: "`sudo serverdock uninstall` removes the service and keeps your data in `/var/lib/serverdock`. `--dry-run` shows what it would do; `--purge` also removes the data after you type the server's host name."

Page facts:
- Title "Install", description from the release state (D7). Canonical `/install/`.
- It is in the sitemap, the axe suite (all eight projects, as a hand-written page), the page-weight gate (default 60 KB HTML; expected about 12 KB gzip), and the link checker.
- Screenshots are lazy WebP through the existing `Screen` component.

### D5. The first ten minutes (reuse, do not duplicate)

The order matches plan 0020's Getting started card (deploy, panel domain, S3 target, passphrase), with sign-in first and the domain before the app, because the first-deploy guide already uses that order.

| # | Step (one or two lines on `/install/`) | Screenshot (CI `site-screens` only) | Deep link |
|---|---|---|---|
| 1 | **Open the panel.** The installer prints `https://<your server>/setup`. The browser warns about a self-signed certificate: compare its SHA-256 fingerprint with the one the installer printed. | — | first-deploy §2 |
| 2 | **Create the admin with two-factor.** Paste the setup token (`sudo cat /var/lib/serverdock/setup-token`), choose a password, scan the code with an authenticator app, save the ten recovery codes. | `first-run` (new), `totp-enrol` (new) | first-deploy §2 |
| 3 | **Give the panel a domain** (recommended). Point an A record at the server; Settings › Panel address › Check DNS › Save. Then add a passkey. | `panel-address` (new) | first-deploy §3 |
| 4 | **Deploy your first app.** Services › New service, an image, its port, Deploy; the deploy page shows each stage. | `new-service`, `deploy-live` (existing) | first-deploy §4–5 |
| 5 | **Set a backup target and passphrase.** Settings › Backups: an S3 target for database backups; Settings › Backups and updates: the backup passphrase, so ServerDock backs up its own state every day. | — | first-deploy §6 (new) |
| 6 | **Add a notification channel** so failures reach you. | — | Settings › Notifications |

- `docs/guides/first-deploy.md` gains one short section **"6. Back up"** (the S3 target and the passphrase, five lines, linking to `docs/install.md#state-backups-and-restore`). It does not exist today; this is the only new prose.
- `first-deploy.md` §1 (Install) shrinks to the canonical command and one link to `/install/` and to the verify-first steps; the rest of §1's text is deleted, so the guide no longer repeats the installer's description.
- **New captures** in `web/e2e/screens.capture.ts` (mocked as the existing ones are), with `screens.json` entries (alt and "shows" text):
  - `first-run`: the setup page with the token field and the user name and password fields, empty.
  - `totp-enrol`: the authenticator step. **The QR code is blurred by a capture-only stylesheet** (`page.addStyleTag` in the capture script, never in the app), and the alt says so. A public picture of a scannable QR would invite people to scan a demo secret.
  - `panel-address`: Settings › Panel address with `panel.example.com` in the Secure state.
- They go through the existing freshness and growth rules (`screens.mjs`); three files fit well inside `MAX_REGEN_BYTES`.

### D6. Docs allowlist and docs nav

- `site/src/docs.config.ts` (code-owned) adds `'docs/guides/first-deploy.md'`. Gate 6 picks it up; the route is `/docs/guides/first-deploy/`. Its relative links (`../api/openapi.json`, `mcp.md`) resolve through the existing rewrite rules (an unpublished target becomes a GitHub link).
- `DOCS_NAV` adds, after "Docs overview": "Install (full reference)" → `/docs/install/` and "Your first deploy" → `/docs/guides/first-deploy/`. The label "Install" alone is used only by the main nav (one link name, one destination, as `nav.ts` already requires).
- The docs index gains a "Get started" card with the same two entries plus "Install in one command" → `/install/`.

### D7. The release switch

**One data flag, markers in Markdown, and a gate that checks both directions.**

1. **The flag.** `site/src/data/status.json`:
   - `install_script` is removed. `stage` stays (it is the header's and the roadmap's word): `"Pre-release"` before the flip, **`"Early"`** after it (maintainer, Q2). The header pill reads "v0.1.0 · early" from `RELEASE.version` and `stage`.
   - New `release`: `null` before v0.1.0. At the flip it becomes:
     ```json
     "release": { "version": "0.1.0", "date": "2026-12-NN", "key_ids": ["<16 hex>", "<16 hex>"],
                  "tested": [{ "os": "Ubuntu 24.04", "arch": "amd64" }], "minutes_to_panel": 3 }
     ```
     `tested` and `minutes_to_panel` come only from the rehearsal record (D10); either may be empty or absent, and the page then says nothing about them.
   - `site/src/lib/status.ts` exports `RELEASED` (boolean) and `RELEASE`. Every site text below reads them.
2. **Markers in Markdown.** Each pre-release notice in a Markdown file is wrapped:
   ```
   <!-- release-switch:pre -->
   > **Not released yet.** …
   <!-- /release-switch:pre -->
   ```
   Markdown and GitHub hide the comments; the site's Markdown pipeline drops HTML comments already. At the flip, each block is replaced by its post-release text (listed in the table below) and the markers are deleted.
3. **Gate 14 (new, `site/scripts/gates.mjs`, runs in `site.yml` and in the full-scope Go CI through the existing node test job):**
   - If `release` is `null`: every file in the table below that is marked "marker" has at least one `release-switch:pre` block, and **no file** (README, `docs/**/*.md` outside `plans/` and `research/`, `SECURITY.md`, `CONTRIBUTING.md`) contains a `## v0.1.0` heading claim outside `CHANGELOG.md` (the CHANGELOG rule is below).
   - If `release` is `null`: `stage` must be `"Pre-release"`.
   - If `release` is set: `stage` must not be `"Pre-release"` (it is `"Early"` for v0.1.0); **no file** contains `release-switch:pre`; the README contains `RELEASE.version`; `SECURITY.md` contains both `key_ids`; `CHANGELOG.md` has exactly one `## v<version>` section (the same check `ChangelogSection` makes); and the built site contains no element with `data-release="pre"`.
   - Site templates mark their pre-release-only nodes with `data-release="pre"`, so the built-output half of the gate needs no word list.
   - A unit test in `site/test/gates.test.mjs` covers both states with fixtures.
4. **The list of notices** (the implementer re-runs the search `pre-release|not released|nothing to install|no release|contributors only|no releases yet|install_script` before step 3 and adds any new hit):

   | File and place | Today | After the flip | How |
   |---|---|---|---|
   | `README.md:7` badge | "status: phase 1 · pre-release" | "release: v0.1.0" badge, linking to the release | marker |
   | `README.md:20` status note | "Nothing is released yet, so there is nothing to install…" | "**Status: early (v0.1.0).** Use it for apps whose data is backed up…" | marker |
   | `README.md:69` | "…and nothing is released" | the clause is deleted | marker |
   | `README.md:73` "What's next" | "…and the first signed release." | "…and v0.2." (the remaining closure items) | marker |
   | `README.md:79-81` Build from source | "for contributors only until the install script lands" | "To work on ServerDock" | marker |
   | `README.md` new Quick start (D8) | the command with "Works once v0.1.0 is published" | the same block without that line | marker |
   | `docs/install.md:3` | "**Not released yet.** No signed release exists…" | deleted | marker |
   | `docs/guides/first-deploy.md:5-6` | "[!note] Pre-release … Phase 1" | "[!note] Early software (v0.1)…" (same advice, no release claim) | marker |
   | `SECURITY.md:18` | "pre-release (Phase 1) and has no releases yet" | "The latest minor release (0.1.x) gets security fixes." | marker |
   | `SECURITY.md:28` | "No release has been signed yet, so no key id is published here." | both key ids | marker |
   | `CONTRIBUTING.md:3` | "pre-release … there is no install script yet" | "early (v0.1.0)…" | marker |
   | `docs/roadmap.md:31` | "M7a (no release is published, so nothing can be installed yet)" | "M7a (v0.1.0 published on <date>)" | marker |
   | `docs/roadmap.md:34-35` | unticked M7a items | ticked with links, only when their gates are met | by hand in the flip PR (the roadmap's own rule) |
   | `docs/security.md:220` | "**Built, not released**" | "Released in v0.1.0" | marker |
   | `docs/security-evidence.md:116` | "Not released: the release gates… are open" | "Released in v0.1.0" | marker |
   | `CHANGELOG.md` | `## Unreleased` holds everything | see "The CHANGELOG" below | the release PR |
   | `site/src/data/status.json` | `install_script: "not yet"`, `stage: "Pre-release"` | `install_script` removed in step 3; at the flip `release: {…}` and `stage: "Early"` | the flag |
   | `site/test/docs.test.mjs:159-161` | asserts `stage === 'Pre-release'` and `install_script === 'not yet'` | step 3: asserts `stage === 'Pre-release'` when `release` is null and `stage === 'Early'` when it is set; the `install_script` assertion is replaced by "`release` is null, or has a version, a date and two key ids". The README stage check follows the same flag. | follows the flag |
   | `site/e2e/redesign.spec.ts:9` | the `status` type includes `install_script` | step 3: the type drops `install_script` and gains `release` | follows the flag |
   | `site/e2e/redesign.spec.ts:71-73` | expects the Stage fact to equal `status.stage` (kept) and the Install script fact to be the "not yet … nothing to install" sentence | step 3: the third fact is "Release"; with `release` null the test expects "Not published yet. The installer and signed releases are built (milestone M7a), but no release is published, so there is nothing to install."; with `release` set it expects "v0.1.0, published <date>" and a link to `/install/` | follows the flag |
   | `site/src/pages/roadmap/index.astro:12` | the description says "no release is published yet, so there is no install script to run" | from `RELEASE`: unchanged words while null; "v0.1.0 is published (date); install it in one command" when set | flag |
   | `site/src/pages/roadmap/index.astro:23` | Stage fact `{STATUS.stage}` | unchanged code; shows "Early" after the flip | flag (via `stage`) |
   | `site/src/pages/roadmap/index.astro:25` | "Install script" fact built from `install_script` | renamed "Release"; text from `RELEASE` as in the test row above; the pre-release text node carries `data-release="pre"` | flag |
   | `site/src/components/Header.astro:15` | "Pre-release" pill | "v0.1.0 · early" pill | flag |
   | `site/src/pages/index.astro:19,23,95-104` | description, pill, the "Not ready… nothing to install" band | description and pill from `RELEASE`; the band becomes "Install in one command" with the Install button | flag, `data-release` |
   | `site/src/pages/index.astro:27-28` hero buttons | GitHub, Docs | **"Install"** (primary) → `/install/`, then GitHub; before the flip the primary reads "How to install" | flag |
   | `site/src/pages/features/index.astro:56,115,118` | M7a "No release is published…"; description and lead | release-aware text | flag |
   | `site/src/pages/install/index.astro` | the "Not published yet" callout | the "Latest release" line | flag |
   | `site/src/pages/styleguide/[...slug].astro:39,60` | sample pre-release callouts | **unchanged** (they are examples; the page is `noindex`); gate 14 skips `/styleguide/` | exempt |
   | Installer `firstRun` | (no release claim) | — | — |

5. **The CHANGELOG.** `ChangelogSection` requires a `## v<version>` section on the tagged commit, so the heading must be written **before** the tag:
   - **For `v0.1.0-rc.1`:** the rc release PR adds `## v0.1.0-rc.1 — <date>` with three lines ("Release candidate for v0.1.0, for the rehearsal; not for production. Everything under Unreleased below is in it.") above `## Unreleased`. This claims only an rc tag that is about to be made.
   - **For `v0.1.0`:** the release PR (from `RELEASING.md`'s "Before every release") turns `## Unreleased` into `## v0.1.0 — <date>` with a new short top part:
     - "**First release.**" and a five-line "What you get" summary (the README's three lines plus "signed releases, self-update with automatic rollback");
     - "**Breaking changes:** none for a release: this is the first one. Installs made from development builds before v0.1.0 are not upgradeable to it; install fresh." (The maintainer confirms this sentence; see Open questions.)
     - "**Known limits:**" the open items the README lists (no app-data backups beyond databases, the arm64 bench, …);
     - the two release key ids;
     - the existing milestone notes kept below under `### Development notes before v0.1.0`, unchanged.
   - A new empty `## Unreleased` goes above it after the tag.
   - The rc section stays in the history (honest record of the rehearsal).
6. **Order at release time** (added to `RELEASING.md` as step 7, "Flip the release switch"):
   1. The flip PR is prepared as a draft during the rc rehearsal (D10), with `release.date` and `key_ids` left as placeholders that gate 14 refuses.
   2. After step 6 (Publish) of `RELEASING.md` and a green `release-check.yml` on the **published** release: fill in the date and key ids, run `npm --prefix site test` and the gates, merge.
   3. The site deploys from `main` as usual. Until that merge, every surface still says "not published", which is honest for the few minutes in between.
   - **Never merge the flip before the release is published.** The `RELEASING.md` step says so in bold, and the flip PR's description has a checkbox "release-check.yml was green on the published v0.1.0 (link)".

### D8. README quick start

Right after the tagline paragraph (line 18) and before "The details we care about":

```markdown
## Quick start

<!-- release-switch:pre -->
> Works once v0.1.0 is published (not yet). Until then, see [Build from source](#build-from-source).
<!-- /release-switch:pre -->

On a fresh Debian or Ubuntu server with 1 GB of RAM:

    curl -fsSL --proto '=https' https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh | sudo sh

What you get:
- A panel at `https://<your server>` with two-factor sign-in, in about 54 MB of RAM.
- Deploys from an image, a git repository or a Compose file, with blue-green switches and automatic rollback.
- HTTPS for your domains, database backups to S3, and alerts when something breaks.

Requirements, what the command does, and verifying it first: **[the install page](https://serverdock.oday-bakkour.com/install/)**.
```

- The existing status note (line 20) moves below the quick start and is shortened to one sentence before the flip (still marked).
- The "54 MB" figure is the same rounded idle figure as the home page; the install-command test (D3) also asserts the README's figure equals `IDLE_RAM_MB` from `benchmarks.json`, so a new bench result cannot leave the README stale.

### D9. Installer UX check (findings and small fixes)

I read `build/install.sh` and `cmd/serverdock/installstart.go` end to end for a fresh install. The flow is sound (no question at all on a fresh host with Docker present; one yes/no question when Docker is missing; nothing changed before verification). These are the frictions, each with a small fix and a test:

| # | Finding | Fix | Test |
|---|---|---|---|
| F1 | **The first-run printout says something false:** "ServerDock has no backups of its own state yet" (`installstart.go:456`). M7b added encrypted daily state backups. `TestFirstRunPrintoutHasNoToken` even asserts the false text (`installstart_test.go:537`). | Replace with: "Back up: set a backup passphrase in Settings > Backups and updates, and ServerDock backs up its own state every day. Database backups need an S3 target (Settings > Backups)." | The test asserts the new text and that "no backups of its own state" is absent. |
| F2 | **The most important next step is buried.** After "installed and running" come about 20 lines; the token and URL are in the middle and the last lines are early-use rules. A first-time user scrolls up to find what to do. | Keep the block, and end it with a three-line **"Next:"** block, the last thing on screen: `1. Open https://<first public address>/setup (or the tunnel address above)`; `2. Paste the setup token: sudo cat /var/lib/serverdock/setup-token (valid for one hour)`; `3. Check that the browser's certificate fingerprint matches the one above`. With no public address, line 1 reads `https://<your server's public address>/setup`. | A test asserts that the last three non-empty lines are the Next block, that line 1 holds the first URL `panelURLs` returned, and that the token is still never printed. |
| F3 | **"More: docs/install.md"** is a repository path, not something a person can open from a server terminal. | Print `More: https://serverdock.oday-bakkour.com/install/` (a constant). The same in `completeFirstRunPointer` ("are in docs/install.md, under First run" → the URL). | Both printouts contain the URL; no output contains the bare `docs/install.md`. |
| F4 | **The download size is a raw byte count:** "Downloading serverdock-linux-amd64 (23087104 bytes) ...". | Print "(22.0 MB)" computed with `awk` from `$SIZE` (1 MB = 1,000,000 bytes, one decimal). | `scripts_install_test.go` runs the script against the loopback fixture and matches `\([0-9]+\.[0-9] MB\)`. |
| F5 | **No `--help`.** `--help` hits "unknown option" (exit 1) and the user must already be root. | `--help` and `-h` set a flag (`HELP=1`) in `main`'s option loop. After the loop and the end-marker check (`[ "$SEEN_END" -eq 1 ]`, `install.sh:322`), and **before** `check_host`, a set flag prints the usage (the options with one line each, the canonical command, the install page URL) and exits 0. It therefore needs no root and no stamped keys, and a cut-off download still refuses first. | Script test: `sh install.sh --help` (the script itself appends `END-OF-INSTALL-SH` through its last line, `main "$@" END-OF-INSTALL-SH`) as a non-root user with an empty environment and an unstamped copy: exit 0, output contains `--install-docker` and the install page URL, nothing else run. A second case: `--help` together with an unknown option still dies on the unknown option. |
| F6 | **The Docker question does not say what it adds or how long it takes:** "Docker is not installed. Install Docker Engine from Docker's apt repository now?" | "Docker is not installed. Install Docker Engine now from Docker's own apt repository (docker-ce, containerd.io and the buildx and compose plugins; usually 1 to 2 minutes)?" The timing words are confirmed or corrected by the rehearsal (D10). | Script test matches the new prompt through the tty fake. |
| F7 | **No elapsed time at the end**, so nobody learns (or can report) the time to the first panel. | `printSuccess` for a fresh install adds "Done in 1 min 40 s." measured from the installer's own start (`installEnv.Now`, already injected), rounded down to 10 s. It is the Go installer's time only; `install.sh` does not pass its start time (keeps the hand-over unchanged). | A fake clock test: 100 s gives "Done in 1 min 40 s."; under 10 s gives "Done in under 10 s." |
| F8 | **The docs disagree with the installer.** `first-deploy.md:31` says the token is at `/var/lib/serverdock/data/setup-token` (wrong: it is `/var/lib/serverdock/setup-token`) and that the installer prints `https://<server IP>` (it prints `…/setup`). `docs/install.md:57` says "Open `https://SERVER-IP/`". | Fix both docs (step 2). | A node test asserts both docs contain `/var/lib/serverdock/setup-token` and neither contains `/data/setup-token`. |
| F9 | **`docs/install.md` §Update is stale for v0.1.0:** "Once ServerDock 0.2 or later is installed it updates itself" and "From 0.1 (M7a) to the first self-updating release, update once the old way". v0.1.0 contains M7b, so 0.1.0 already updates itself. | Rewrite: "ServerDock updates itself from v0.1.0 on…"; delete the "From 0.1 (M7a)" paragraph. | Covered by review; the install-command test also asserts the string "0.2 or later" is gone. |

Not changed (considered): asking for confirmation on a fresh install (the one command must stay one command; a fresh host has nothing to lose); printing the setup token (never, by design D13 of plan 0009); asking an outside service for the public IP (never; the "Behind NAT" line covers it).

### D10. The rehearsal (maintainer, before `v0.1.0`)

`releases/latest` **skips pre-releases**, and `install.sh` without `--version` reads `releases/latest/download/`. So the rc rehearsal cannot use the canonical command; it uses the versioned form, which the page does **not** show:

```sh
curl -fsSL --proto '=https' https://github.com/Docker-Hunterpedia/serverdock/releases/download/v0.1.0-rc.1/install.sh | sudo sh -s -- --version 0.1.0-rc.1
```

Preconditions (from `RELEASING.md` and `CONTRIBUTING.md`): the real public keys committed in `internal/release/keys/` (the worktree still has placeholders), `build/FLOOR` at `0.0.0` for the rc, the `## v0.1.0-rc.1` CHANGELOG section, the `release` environment and immutable releases set.

The rehearsal, recorded in a new research note (see the numbering issue below):
1. **A fresh 1 GB VPS** (Ubuntu 24.04 amd64, Docker **not** installed, so the offer is exercised), the command above, timed with `time` from Enter to the shell prompt. Record: the wall time, the "Done in" figure (F7), the Docker install time, and any line that confused you.
2. **The first ten minutes, verbatim from the `/install/` page** (built from the rc branch and opened locally with `npm --prefix site run preview`): open the panel, compare the fingerprint, create the admin with 2FA, set a panel domain, deploy `nginx` from an image, add an S3 target and the passphrase, add a channel. Record each step's time and any text that was wrong.
3. **The footprint bench on that fresh 1 GB VPS** (already a release gate): `serverdock bench` on the systemd install with 0 services, then with the one app; S2 and S4 medians of 3; `free -m` before and after. These are the first real 1 GB VPS numbers; they go to `benchmarks.json` only through the existing gate 12 source rules (`site/scripts/gates.mjs:554`).
4. **Uninstall and reinstall:** `sudo serverdock uninstall --dry-run`, then `sudo serverdock uninstall`, then the command again over the kept data ("install over existing DATA" path).
5. The result fills `release.tested`, `release.minutes_to_panel` (rounded up to a whole minute) and F6's timing words.

A failed rehearsal step is fixed in its own reviewed change and a new `rc.N`, as the release gates already say.

**Numbering issue found:** `CONTRIBUTING.md:63` names `docs/research/07-phase1-vps-bench.md`, but `docs/research/07-host-update-facts.md` now holds number 07, and `CONTRIBUTING.md:68` reserves `08-dogfood.md`. This plan uses **`docs/research/09-phase1-vps-bench.md`** and fixes the reference in `CONTRIBUTING.md` (step 6).

### API, RPC, data model

- **No API, RPC, agent message or database change.**
- Site data: `status.json` `release` (D7). Site config: `INSTALL_CMD`, `INSTALL_URL` (D3).
- Installer: printed text, `--help`, the size format, the elapsed-time line (D9).

### UI screens

| Screen | Change | Mockup |
|---|---|---|
| Site `/install/` (new) | D4, desktop and phone | `docs/design/round2/04-install-page.html` |
| Site home hero | "Install" (or "How to install") primary button; the bottom band | in 04 (note) |
| Site header nav | "Install" first in `MAIN_NAV` (Install, Features, Benchmarks, Roadmap, Docs); the narrow menu too | in 04 |
| Site docs index and sidebar | "Get started" card; two `DOCS_NAV` entries | none (existing patterns) |
| Panel | none | — |

The round-2 mockups for plans 0019 and 0023 (`01`–`03` in `docs/design/round2/`) are delivered with this plan for the maintainer's sign-off of those plans' step 0 and step 5; they change nothing in this plan.

## Footprint budget

| Item | Expected | Gate |
|---|---|---|
| Idle RAM / CPU of ServerDock | **No change.** Only printed text in the installer. | none needed; the rehearsal bench (D10) is the release gate anyway |
| Go binary | under +1 KB gzip (strings) | the PR states it |
| `install.sh` | about +40 lines (`--help`, size format); still POSIX sh, still under the manifest's size cap | `scripts_install_test.go`, shellcheck |
| Site `/install/` HTML | about 12 KB gzip, no JS, one CSS rule set added to `components.css` (about 0.4 KB) | page-weight gate (60 KB default), gate 1 |
| Site images | three new WebP captures (about 60–120 KB each, lazy) | `screens.mjs` growth rules |
| Panel SPA | no change | — |

Nothing raises idle RAM.

## Security notes

- **`curl | sudo sh` trust** is unchanged and stated plainly on the page: the one-line form trusts `install.sh` as GitHub serves it over HTTPS; the verify-first form trusts only the release keys. The page shows both, and the key ids appear only once they are published (D7).
- **The command is single-sourced and tested** (D3), so no copy can point at another host or path. The test pins the host and the path prefix.
- **No new site attack surface:** no script, no form, no new header; the CSP and gates 1 and 2 are untouched. The select-all behaviour is CSS.
- **No secrets anywhere:** the installer still never prints the setup token (F2's test keeps the existing assertion); the `totp-enrol` screenshot blurs the QR code (D5); screenshots come only from the mocked CI capture (no real host data).
- **Key ids** on the site come from `status.json` and are compared with `SECURITY.md` by gate 14, so the two cannot disagree.
- **Release honesty** is enforced by gate 14 in both directions (D7), and the flip is ordered after the published release's `release-check.yml` (D7.6).
- **`--help` runs before root and key checks**; it prints only fixed text and must not read any file or the environment. The test runs it with an empty environment.
- `docs/security.md` needs no change (no new action, input or boundary). The `security` reviewer checks the verify-first text and the installer wording.

## Steps

Three batches, one combined PR (memory rule), one combined review per batch. Each step is one implementer session.

### Batch A — installer text and docs (Go, sh, Markdown)

**Step 1. Installer UX fixes F1–F7.**
- `installstart.go`: F1 text, F2 Next block, F3 URL constant (`installPageURL`), F7 elapsed time.
- `build/install.sh`: F4 size format, F5 `--help`, F6 prompt, and the header comment's command (D3).
- Tests: `TestFirstRunPrintoutHasNoToken` updated (F1, F3), new `TestFirstRunEndsWithNextSteps` (F2), `TestFreshInstallSaysElapsedTime` (F7), script tests for F4, F5, F6.
- Done when: `go test ./cmd/serverdock/...` and the script tests pass; shellcheck clean.

**Step 2. Docs consistency and the first ten minutes.**
- `docs/guides/first-deploy.md`: §1 shrinks to the command plus links; F8 token path and `/setup`; new §6 "Back up".
- `docs/install.md`: F8 (`/setup`), F9 (self-update from 0.1.0), a top line "The short version is on the install page" with the URL.
- `README.md`: the Quick start (D8), with its marker; the status note shortened.
- `site/test/install-command.test.mjs` (D3, D8 figure, F8, F9 strings).
- Done when: `npm --prefix site test` passes and the README renders on GitHub with the command in the first 40 lines.

### Batch B — the site

**Step 0. Mockup sign-off.** The maintainer reviews `docs/design/round2/04-install-page.html` (and, separately, 01–03 for plans 0019 and 0023). No code before sign-off.

**Step 3. The release switch.**
- `status.json` `release: null`, `install_script` removed (`stage` stays "Pre-release"); `status.ts` `RELEASED`, `RELEASE`; every site page in the D7 table reads them and marks its pre-only nodes `data-release="pre"`; the roadmap's "Install script" fact becomes "Release".
- The tests that read `install_script` follow the flag: `site/test/docs.test.mjs:159-161` and `site/e2e/redesign.spec.ts:9, 71-73` (D7 table rows).
- The `release-switch:pre` markers in every Markdown file in the D7 table.
- Gate 14 and its unit tests (both states, fixtures).
- `site/e2e/structure.spec.ts` or `home.spec.ts`: the hero button reads "How to install" while `release` is null.
- Done when: gates and tests pass with `release: null`, and a local fixture run with a filled `release` shows gate 14 failing on the remaining markers (as designed).

**Step 4. The `/install/` page, nav and links.**
- `site/src/pages/install/index.astro` (D4), `INSTALL_CMD`/`INSTALL_URL` in `config.ts`, the `.cmd` CSS (D2), `MAIN_NAV` "Install", the home hero button, the docs index "Get started" card, `DOCS_NAV` entries, `docs.config.ts` adds the guide (D6).
- Playwright: axe in all eight projects; the single click selects exactly `INSTALL_CMD` (desktop Chromium and WebKit); the command block is focusable and scrolls at 320 px with no page-level sideways scroll; `<details>` opens with the keyboard; the nav "Install" has `aria-current` on `/install/`.
- Done when: all site gates (1–14), page weight, link check and the e2e suite pass.

**Step 5. Screens.**
- `screens.capture.ts`: `first-run`, `totp-enrol` (blurred QR via capture-only style), `panel-address`; `screens.json` entries; `/install/` uses them.
- Done when: the `screens` CI job produces the artifact, the committed files match it, and the growth check passes. Visual review screenshots (desktop 1440 and 1280, phone 390 and 320, forced colours) attached to the PR beside mockup 04.

### Batch C — release readiness

**Step 6. Runbook and checklist.**
- `RELEASING.md`: new step 7 "Flip the release switch" (D7.6), and under "Before every release" the CHANGELOG rules for rc and final (D7.5).
- `CONTRIBUTING.md` release gates: add "Rehearsal on a fresh 1 GB VPS from the install page" and "Flip PR merged only after release-check on the published release"; fix the research note number to `09-phase1-vps-bench.md`.
- Draft the `## v0.1.0-rc.1` CHANGELOG section (in the rc release PR, not on `main` early).
- Done when: the reviewer reads the runbook end to end against D7 and D10.

**Step 7. Rehearsal (maintainer, manual).** D10 on a fresh 1 GB VPS with `v0.1.0-rc.1`; results in `docs/research/09-phase1-vps-bench.md`; F6's timing words corrected if needed; the flip PR drafted with placeholders.

**Step 8. The flip (at v0.1.0).** After publish and a green `release-check.yml`: fill `release`, set `stage` to "Early", replace every marked block with its post-release text (D7 table), tick the roadmap items whose gates are met, CHANGELOG heading as D7.5; gate 14 green; merge.

## Test plan

**Unit / node (CI):**
1. Installer: F1, F2 (last three lines, first URL, token never printed), F3 (URL in both printouts, no bare `docs/install.md`), F7 (fake clock, two cases).
2. `install.sh`: F4 size format; F5 `sh install.sh --help` as non-root, with an empty environment and an unstamped copy (exit 0, nothing read or run: a fake `PATH` with no `curl` or `openssl`), and `--help` plus an unknown option still refused; F6 prompt; the existing script tests unchanged.
3. `install-command.test.mjs`: every command copy equals `INSTALL_CMD`; hosts and paths pinned; the README has it within 40 lines; the README's MB figure equals `IDLE_RAM_MB`; F8 and F9 strings.
4. Gate 14: with `release: null` a `stage` other than "Pre-release" fails; with `release` set a `stage` of "Pre-release" fails; with `release: null` a missing marker fails and a stray `## v0.1.0` claim outside the CHANGELOG fails; with `release` set any marker fails, a missing key id in `SECURITY.md` fails, a missing CHANGELOG section fails, a built `data-release="pre"` node fails; `/styleguide/` is exempt.
5. Gate 6 accepts `docs/guides/first-deploy.md`; its links resolve.

**Playwright (site, eight projects):** axe zero violations and zero CSP violations on `/install/`, `/`, `/docs/`, `/docs/guides/first-deploy/`; select-all (Chromium and WebKit); 320 px and 400 % zoom have no page-level sideways scroll; keyboard path: skip link → nav "Install" → command block (focus visible) → `<details>` → troubleshooting headings; forced colours keep the command frame and focus ring.

**Manual:**
- Screen reader pass of `/install/` (VoiceOver on Safari): the command's label is read, the five steps are a list, the `<details>` summary is a button, the requirements table has its caption.
- **On a fresh 1 GB VPS (step 7):** D10 items 1–5, timed and recorded.

## Required reviews

| Batch | Steps | Reviews |
|---|---|---|
| A | 1, 2 | `reviewer`; **`security`** (installer wording, `--help` before root, the command single-source test, the verify-first text). |
| B | 0, 3, 4, 5 | `reviewer`; **`accessibility`** (the page, the select-all command block, the nav, `<details>`, screenshots' alt text); **`security`** (gate 14, key ids from data, the blurred QR, no script); a **visual design review with screenshots** against mockup 04, signed off by the maintainer. |
| C | 6, 7, 8 | `reviewer`; **`footprint`** (the fresh 1 GB VPS bench in step 7, as the release gate already requires); **`systems`** not required (no distributed state). |

## Recommended defaults

| Question | Recommendation |
|---|---|
| `/install/` page or a prominent `/docs/install/` | **A new hand-written `/install/` page**; `/docs/install/` stays the full reference (D1). |
| Copy button | **No JavaScript.** One click selects the whole command (CSS `user-select: all`), with a visible hint (D2). |
| Nav placement | "Install" **first** in the main nav; home hero primary button "Install" ("How to install" before the flip). |
| Before the release, is `/install/` live? | **Yes, with the "Not published yet" callout first**, so the page can be reviewed and linked; the callout is the honest state. |
| Release switch | **`status.json` `release` + `release-switch:pre` markers + gate 14 in both directions**; the flip PR merges only after the published release passes `release-check.yml` (D7). |
| CHANGELOG | `## v0.1.0-rc.1` for the rehearsal; `## Unreleased` becomes `## v0.1.0 — date` with a short "First release" summary on top and the old notes kept below (D7.5). |
| Time to first panel | **Not claimed** until the rehearsal measures it; then shown as "about N minutes" from `release.minutes_to_panel`. |
| Tested OS/arch pairs | Shown only from recorded installs (`release.tested`), as `docs/install.md` already promises. |
| Installer fixes | F1–F7 now (text only, each tested); F8–F9 in the docs. |
| Research note number | `docs/research/09-phase1-vps-bench.md` (07 and 08 are taken). |
| Header word and `stage` after the flip | "v0.1.0 · early" and "Early" (maintainer, 2026-12-11). |

## Maintainer decisions (were open questions)

1. **Development installs (accepted, 2026-12-11):** the v0.1.0 Breaking changes line says "Installs made from development builds before v0.1.0 are not upgradeable to it; install fresh."
2. **Header word after the flip (decided, 2026-12-11):** "v0.1.0 · early"; `stage` becomes "Early".
3. **Rehearsal VPS (decided, 2026-12-11):** chosen at the rehearsal; the provider, region and image are recorded in `docs/research/09-phase1-vps-bench.md` and name `release.tested` honestly.

## Review round 1

The review came back CHANGES NEEDED with four items. Each is resolved as follows.

| # | Item | Resolution | Where |
|---|---|---|---|
| 1 | Removing `install_script` breaks tests and the roadmap page: `site/test/docs.test.mjs:160-161`, `site/e2e/redesign.spec.ts:9` and `71-73`, `site/src/pages/roadmap/index.astro:12, 23, 25` | Each place has its own D7 table row: the tests follow the `release` flag (Pre-release text while null, the release while set); the roadmap's "Install script" fact becomes "Release". The flip sets `stage` to "Early". Gate 14 requires `stage` "Pre-release" while `release` is null and refuses "Pre-release" once it is set; test item 4 covers both | D7.1, D7.3, D7.4 table, Test plan 4 |
| 2 | F5's test must run `sh install.sh --help`, and say where `--help` is handled | `--help`/`-h` set a flag in the option loop; usage is printed after the end-marker check (`install.sh:322`) and before `check_host`, so it needs no root and no stamped keys. The test runs `sh install.sh --help` (the script appends `END-OF-INSTALL-SH` itself), plus a case where an unknown option is still refused | D9 F5, Test plan 2 |
| 3 | The bench source rules are gate 12, not 11 | Corrected to gate 12 (`site/scripts/gates.mjs:554`) | D10 item 3 |
| 4 | The OS row overstates what is refused | The row is labelled "Tested on" (Debian 12/13, Ubuntu 22.04/24.04/26.04), and says the installer refuses any other distribution unless `--skip-check os` is passed (untested, recorded; `host.go:81-83`). Round 2 corrected the round-1 wording | D4 item 2 |

The maintainer's answers to the three open questions are recorded at the top and under "Maintainer decisions".
