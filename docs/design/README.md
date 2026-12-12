# Design references

- `home-a-mockup.dc.html`: the Home mockup the maintainer approved on 2026-11-29 ("A · Quiet dark"), as authored on the design canvas. Image sources are canvas uploads (`/_blob/…`) and do not resolve here; the images are the committed screenshots in `site/public/screens/` and the wireframes in `docs/wireframes/`.
- `home-a-mockup-1440.png`: that mockup rendered at 1440 px wide.

The binding spec is plan 0014 Revision 4. Where the plan and the mockup differ, the plan wins; the plan lists its deliberate deviations. The mockup has no phone render: at 390 px it overflows, so the phone layout is written in the plan instead.

## M3b mockups (plan 0005, steps 13 and 14)

Static HTML previews of the M3b screens, made before the real UI is built. They are previews for plan 0005 steps 13 and 14, **pending the maintainer's visual review**; nothing here is built yet. Each file is self-contained (inline CSS from the tokens in `web/src/app.css`, no external requests), shows every state as a labelled "State: ..." block with sample data, and has a theme toggle (`?theme=light` opens the light theme).

Step 13 (Environment):
- `m3b-environment.html`: empty, plain and secret rows, not deployed yet, read-only "Set by ServerDock" variables, "Saved as version 7" with Deploy now.
- `m3b-environment-errors.html`: field errors with the error summary, too large, changed elsewhere (409), `env_lost`, save failed with typed input kept.
- `m3b-environment-reveal.html`: the reveal step-up dialog, value shown with Hide and Copy.
- `m3b-environment-new.html`: New service with the optional Environment variables disclosure.

Step 14:
- `m3b-settings.html`: Resources, Network, Strategy forced to stop-first.
- `m3b-settings-storage.html`: Storage (empty, filled, bind mounts off, saved not yet deployed, notices, errors).
- `m3b-registries.html`: Settings > Registries (empty, filled, add, edit, errors, private-address warning, delete).
- `m3b-dialogs-overview.html`: Delete service (with and without volumes, "kept: in use"), Rollback warnings, Overview (Server card, pre-28 warning, version change with Acknowledge, out of memory).
- `m3b-deploys-services.html`: Deploy detail (env version, limits, mounts, failed with oom) and the Services list with the Memory column.

Renders are in `renders/` (`m3b-<screen>-<1440|768|375>.png` in the dark theme, plus `-1440-light.png`). Regenerate them with `node docs/design/tools/render-mockups.mjs [prefix ...]` (Playwright must already be installed; ImageMagick, if present, reduces the PNGs to a 64-colour palette).

Where the mockups differ from the plan text, and the behaviours they fix as the build spec (after the accessibility review; the maintainer confirms):

Layout
- Editable variable rows and the new Storage mounts and Registries tables are a table from 1024 px and stacked cards below. With the side navigation only about 480 px of content is left at 768 px, which broke the editable rows. The existing Services list keeps the app's current behaviour (a table from 768 px inside a focusable scroll box with a "Scroll sideways" cue, cards below). Read-only tables keep 768 px.
- Stacked cards show a visible label for every cell, including "Name" for a new row's input. Links and buttons in cells are 44 px; standalone "Read about ..." links are at least 44 px high.

Environment
- Existing variable names are read-only (Remove and add to rename). A new row's name input is in a plain cell, and its error, like the value's, sits in the same cell with `aria-invalid` and `aria-describedby`; the error summary links to the field.
- A new secret is `type=password` while Secret is ticked and text when unticked, with `autocomplete="new-password"` (plain values `off`). A "Show typed values" checkbox, with no step-up, shows only what was typed in new rows.
- A saved secret has Replace. Replace shows an empty password input and moves focus into it; "Keep the saved value" undoes it and returns focus to Replace.
- The page has one persistent, empty `role="status"` region. Reveal inserts "Value shown", Copy inserts "Copied", Hide clears it. Hide has no `aria-expanded`. Reveal never moves focus; after Hide, focus lands on the new Reveal button (the old node is gone).
- The 409 "Reload variables" asks first (default focus Cancel) and says typed secrets cannot be recovered; "Copy my changes" copies names and plain values only. After reloading, focus goes to the page status.
- The New service Environment variables disclosure opens by itself when a field inside it has an error.
- The step-up dialog keeps the typed code on an error, sets `aria-invalid` on the field with a linked error, and returns focus to it. States drawn: wrong code, code already used (both with the field invalid and the error linked), and too many attempts: as built, the wait is not a code error, so the field is not marked invalid and nothing is red; the countdown and the status region carry it (rule A2), and the typed code is kept.

Settings
- CPU limit uses `inputmode="decimal"`; the memory minimum is 32 MB (plan default). The No new privileges switch's accessible name does not include "On/Off"; the switch exposes its own state.
- The forced Blue-green radio is `aria-disabled` and described by its own hint and the reason. The build must revert at once any click or arrow key that checks it (Stop-first stays checked).
- Storage rows say what is saved, as word plus symbol: "Added, not saved", "Removed, not saved", "Saved, applies at next deploy", "Attached", "Detached, data kept". With unsaved rows, leaving the page shows the browser's leave-page warning. Each Add group (volume, bind mount) is its own form, so Enter in an Add field never submits Save storage. The kernel read-only note appears once, in the notices.

Registries, dialogs, Overview
- Registry edit has one password control: leave it empty to keep the saved password, or tick "Replace the saved password" to show the field (focus moves into it). Password inputs use `autocomplete="new-password"`, the user name `off`. The private-address text is always in the page and is the checkbox's `aria-describedby`; it gets stronger when ticked.
- Destructive confirm buttons (delete service, delete with volumes, delete registry, reload and discard) use a danger style, never the primary style; Cancel has default focus. The "also delete volumes" warning is a `role="status"` paragraph and the checkbox's description. Deleting needs an admin sign-in. After a successful delete, focus moves to the page status.
- Acknowledge moves focus to the "Needs attention" heading (`tabindex="-1"`), because the button is gone.
- The memory column on the Services list also shows "ran out of memory HH:MM", derived from `last_oom_at`.
- Delete results show the server's own per-volume sentences (a kept volume is not reattached by a new service: its Docker name includes the service's id). Wording of the env_lost banner, the write-token rollback refusal, the pre-28 warning, the delete and kept-volume results and the OOM reason is a proposal.

## M4a mockups (plan 0006, steps 12 and 13)

Static HTML previews of the M4a screens (domains and HTTPS), made before the real UI is built, **pending the accessibility review and the maintainer's visual review**; nothing here is built yet. Same format as M3b: self-contained files (inline CSS from `web/src/app.css` tokens, no external requests), every state under a "State: ..." caption, a theme toggle (`?theme=light`). All domain messages use the exact words of `internal/domains/copy.go` (generated from `CopyFor`; the grey "code: ..." tags are mockup furniture). Pages are split so that every render stays under about 1 MB.

Step 12:
- `m4a-domains.html`: Service > Domains: empty, table (cards below 768 px) with setting up, secure, test certificate, not publicly trusted, paused (Try again now), waiting for upload; polling announcement; polling stopped with Refresh.
- `m4a-domains-problems.html`: each ▲ code as it shows in the list.
- `m4a-domains-add.html`, `m4a-domains-add-more.html`: Add domain (Certificate radio group, test-certificate checkbox, Check DNS result in a status region for several verdicts, upload choice, errors) and the three confirmation dialogs.
- `m4a-domain-details.html`: whole page for a secure domain; setting up, test (switch on, refusal while trusted), not publicly trusted, paused (streak, rate limit, Let's Encrypt paused), trusted rate limit.
- `m4a-domain-details-dns.html`: the last error for each automatic code and every DNS verdict (incl. dns_private and the three reach_unknown variants).
- `m4a-domain-details-upload.html`: uploaded certificate at 45 days, expiring at 30/14/3, expired, Origin not proxied, wrong certificate, key lost, not loaded, waiting.
- `m4a-domain-details-dialogs.html`: remove and switch-to-automatic dialogs with step-up.
- `m4a-upload.html`, `m4a-upload-errors.html`, `m4a-upload-done.html`: Upload certificate (form, step-up, errors in the summary, success, warnings, replace).
- `m4a-new-service-domain.html`: New service with the optional Domain field.

Step 13:
- `m4a-settings-https.html`: Settings > HTTPS (no email, email, error, custom CA by flag, no IPv6, no roots, contact-default problem).
- `m4a-settings-panel.html`, `m4a-settings-panel-states.html`: Settings > Panel address (unset, Check DNS, Cloudflare warning, errors, confirmation and step-up, setting up, trusted, failed, keep-IP by switch and by flag, clear).
- `m4a-security-overview.html`: the re-secure checklist (on the domain and on the IP), Overview with every attention kind.
- `m4a-services-signin.html`: Services list Domain column; the refused IP sign-in page.

Renders are `renders/m4a-<screen>-<1440|768|375>.png` (dark) plus `-1440-light.png`; `node docs/design/tools/render-mockups.mjs m4a` regenerates them (the script now takes `m3b` and `m4a` files).

Build spec after the accessibility review (the plan left room; the maintainer confirms):

Page-level rules
- One persistent, empty `role="status"` per page receives one string per state change (Check DNS result, polling change, "Applying…", chosen file). `role="alert"` is used once per failure, in the error summary or the page alert. The static mockups repeat these regions only because each state is a separate block.
- Radios and checkboxes are clickable by their label, which is at least 44 px high. Row controls name their domain.
- The Domains table uses the Services-list pattern (a table from 768 px in a focusable scroll box with a "Scroll sideways" cue, cards below), because the brief asks for 768 px; M3b used 1024 px for its new tables. Every card cell has a visible label.
- The UI labels the last paragraph of a domain message "Next step:" and shows "Nothing to do." where `copy.go` has a bare "Nothing." (`dns_reaches`, `dns_ok`). `copy.go` is unchanged.

Step-up dialogs (shared dialog)
- The dialog has no status region; the page keeps its one. The code field, not Cancel, has default focus. A wrong or already-used code shows only in the field error (`role="alert"` once, `aria-invalid`, `aria-describedby`), and focus returns to the field. The typed code is kept.
- The confirm button names the action ("Upload certificate", "Remove cdn.example.com", "Use panel.example.com", "Turn off IP address access"). **Accepted departure if the shared step-up dialog cannot take a verb:** it keeps "Confirm" and the dialog's text names the action. The build should try the verb first.
- All other confirmation dialogs name the target and the consequence, and Cancel has default focus.

Domains and Domain details
- Try again now is in the plan only on Domain details. The list also shows it on a paused row (named with the domain). **Accepted departure** from the plan's literal text.
- The test-certificate switch: while a change applies it is disabled with visible "Applying…" (announced once in the page status). A refused toggle snaps back to its saved value and the refusal goes through the page's one alert, which links to the switch. A test must assert the switch is never left wrong after a refusal.
- "What this server serves" is one sentence (which certificate, which service); the plan names the section but not its content.

Upload
- On a failed submit focus moves to the error summary (the one wanted focus move). The summary holds each specific refusal. The chain field shows only a short pointer to it. The private key box is emptied and shows "Add the private key again." (linked from the summary). The chain stays. The key text is never in a store, address, history state or browser storage.
- A chosen file is announced through the file button's `aria-describedby` ("Chosen: origin-cert.pem, 1.8 KiB").

Settings and panel
- The Cloudflare warning for the panel domain is part of the single Check DNS result message in the status region (no separate note). Checking DNS is optional ("Checking is optional; you can save without it.").
- Keep-IP set by the server flag: the switch is `aria-disabled` with `aria-describedby`; the visible hint says "On, set by the server flag `--panel-keep-ip`", so the state is not only in an `aria-hidden` span.
- Passkeys are M4b: the mockups make no promise about them; the M4b change dialog adds its warning.

Overview, checklist, sign-in
- The checklist on the IP host has one link per item ("Set up your authenticator again at panel.example.com") and says it opens the panel domain in this tab.
- The Overview "Proxy configuration not applied" entry shows the copy and an "Open Domains" link. The control "Try again: apply proxy configuration" is marked **not built yet**: the retry path that exists (the deploy route apply with `RetryFailed` while the config is troubled) is internal, and `domains.retry` works only on a paused name, so a name-less entry has no action to call. A later step must add one, or drop the button and keep the link.
- The refused IP sign-in page is a plain notice with a link (not an error, no status region): "We did not sign you in. Sign in at the panel's secure address.", then "Sign in at https://panel.example.com". It mentions signing in on this server itself, for example through an SSH tunnel to https://localhost, because D14 exempts a loopback Host with a loopback peer.

Proposals (not in `copy.go`): the add, remove, clear and dismiss dialogs; upload refusals; New service errors; Settings and panel notes; checklist words; the stopped-polling and rate-limit texts. The paused-identifier portal address in the samples is invented (the plan says the real host is unconfirmed). The docs link is tagged "not built yet".

## M7a mockups (plan 0009, step 12)

Static HTML previews of the two screens step 12 changes, made before any UI code, **pending the accessibility review and the maintainer's visual review**; nothing here is built yet. Same format as M3b and M4a: self-contained files (inline CSS from the `web/src/app.css` tokens, no external requests), every state under a "State: ..." caption, a theme toggle (`?theme=light`). Renders are `renders/m7a-<screen>-<1440|768|375>.png` (dark) plus `-1440-light.png`; `node docs/design/tools/render-mockups.mjs m7a` regenerates them (the script now also takes `m7a` files; nothing else about it changed).

- `m7a-overview-checks.html`: the Overview in every state the plan names (none failing; not supervised; low disk on `DATA`; clock unknown, card line only), plus: low disk as a problem (below 1 GiB), a combined state (low disk problem, clock unknown, with a service entry, the Docker entry and a domain entry), not supervised with low disk, the checks request failing (with and without services), Docker not answering while the clock line stays, the Refresh announcement, no services yet with not supervised, and the existing page-level loading state.
- `m7a-registries-hint.html`: Settings > Registries. The hint is shown in the Add form, the Edit form with "Replace the saved password" ticked, an Edit of an entry with no saved password, and the Add form with a password error. It is not shown (no password field) in the empty state, the list, and the Edit form with the saved password kept.

Words and symbols come from `internal/checks` where it has them: the title "Free disk space for ServerDock's data", the thresholds (warning below 3 GiB, problem below 1 GiB; `doctor` calls a refusal a "problem"), the free-disk fix sentence, and the clock texts including "A wrong clock breaks HTTPS certificates and sign-in codes. Check with: timedatectl". Each item has a word (Warning, Problem), a symbol (▲, ✕, aria-hidden) and a docs link. No Docker data root, no host path, no IP address anywhere.

Choices the plan does not spell out (all pending the visual review; the maintainer confirms)

Overview
- **Group.** The checks are a "Server checks" `h3` group inside Needs attention, after the service and Docker entries and before Domains, Proxy and Panel address, because a full disk or wrong clock affects everything. It is not called "Server", to avoid two headings of that name next to the Server card.
- **Item shape.** `Word: Title.` in bold, then the detail (the fix is joined into it by the server), then the docs link ("Read about <topic> (opens GitHub)", `target="_blank" rel="noopener noreferrer"`), one list item each. Every link goes to `https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/install.md#server-checks`, a constant in the server; the UI draws the link only if it starts with `https://`. Commands are in `<code>`.
- **Wording that is mine.** Not supervised, hedged ("ServerDock does not look supervised. It does not look like ServerDock runs under systemd, so nothing may restart it after a crash or a reboot. Check with: `sudo serverdock status`"); the environment variable names are not shown; the low-disk detail ("2.4 GiB free. ServerDock warns below 3.0 GiB." and "0.7 GiB free. ServerDock reports a problem below 1.0 GiB."), with no claim about deploys or image pulls. The disk title and fix come from `internal/checks` (`titleOf`, `diskFix`); the clock text is the CLI's own (detail and fix joined).
- **Severity.** Not supervised and low disk (warning) are Warning with ▲; low disk below 1 GiB is Problem with ✕ (the API state word is "problem"). The clock is never in Needs attention.
- **Disk detail shows free space only**, not the `DATA` path, to keep host paths off the screen (the CLI prints the path). `security` to confirm.
- **Clock line** is the last row of the Server card's fact list ("Clock"), shown once the checks loaded or failed, and left out while they load. It has two states only: "Synchronised (systemd-timesyncd)" and "Unknown." with the CLI text (detail and fix joined). Unknown is a card line, and Needs attention then says "The clock status is unknown (see Server)." instead of "Nothing needs attention." when nothing else needs attention, also with zero services. The clock row does not depend on Docker answering.
- **Checks request failed.** Needs attention shows (even with no services) "Status unknown: could not read the server checks. Use Refresh to try again." and never "Nothing needs attention." The Refresh announcement counts the server checks with the services and adds "Could not read the server checks." on failure.
- **Checks request failing.** The plan names no such state. Inferred from the existing exposure and Docker checks, which are courtesies: the page still shows, Needs attention gets "Status unknown: could not read the server checks (supervision, free disk space, clock). Use Refresh to try again.", and the clock row says "Unknown. The server checks could not be read." There is no separate loading state: `system.checks` is read in the same request group as the rest, so "Loading the overview..." covers it (no new idle request).
- **No services yet.** Needs attention shows when a server check is failing, as it does today for other entries.
- **Layout.** The group is a plain list like the existing entries; at 375 px and 768 px nothing is a table, so it reflows without a new rule (links are 44 px high, text wraps anywhere). Focus order follows the DOM: Refresh, the Needs attention items' links and buttons in order, then the Server card (no controls).
- **Screen reader.** The symbol is `aria-hidden`; the word is text. No new live region: the existing Refresh announcement may add ", N server checks need attention" (not drawn; the build decides).

Registries
- **Where the hint goes.** It starts the password field's existing hint (the field's description): "Use a pull-only, least-privilege token, not an account password. Stored encrypted. It is never shown again." The wording is from plan 0005's `security` follow-up; the page note above the list is unchanged. The hint stays when the field has an error.

Plan points that are unclear
- **"Clock not synchronised" and "clock unknown" (ruling, plan 0009 Revision 11).** The file source cannot tell "not synchronised" from "another time service is used", so "not synchronised" is dropped: the clock has two states, Synchronised and Unknown, and Unknown is a card line only. Asking `NTPSynchronized` over D-Bus or `timedatectl` is deferred and needs its own plan and security, systems and footprint review (`NoExecPaths=/` forbids exec).
- The docs URL and the item wording are settled in Revision 11 (the URL is a constant in the server; step 15 writes the "Server checks" section of `docs/install.md`).
- `panel-v2/`: the panel redesign mockups the maintainer approved on 2026-12-09. They follow the wireframes' layout and style (light grey page, white cards, black buttons, outlined status badges) for the Phase 1 screens: Overview, Services, Service detail, failed deploy, New service, Environment, Domains, Settings, sign-in and the phone incident view. Open `panel-v2/index.html`; screenshots are in `panel-v2/shots/`.

## Docker page mockups (plan 0022, step 0)

Static HTML previews in `docker-page/`, **pending the accessibility review and the maintainer's visual sign-off**; nothing is built yet. Panel v2 style, self-contained, both themes (a toggle button, or `?theme=dark` / `?theme=light`; the default follows the system).

- `docker-page/containers.html`: the Containers tab (five columns with two-line cells, no sideways scroll at 1456 px, cards below 900 px), the large-host and Docker-unreachable states.
- `docker-page/images.html`: the Images tab with the shared-size note and the optional "Disk use by Docker" disclosure (drawn open).
- `docker-page/prune-preview.html`: the five clean-up previews (stopped containers ticked, only untagged images ticked, volumes never ticked with the stronger confirmation), the step-up dialog and the result states.

## Auto-update policy mockup (plan 0021, step 0)

`auto-update/service-settings.html`: the Auto-update card of Service › Settings (off, on, paused with the Resume dialog) and the Settings › Housekeeping "Automatic updates" list, light and dark. **Approved by the maintainer; built in plan 0021 batch 3** with these differences, all to stay inside the +2,500 B JS cap: the Resume dialog is a "Don't try X again" checkbox beside a Resume button (the fresh-code dialog is the step-up dialog); the window's time zone is the browser's (shown in the hint, not chosen from a list); and Housekeeping shows the summary line, not the per-service table (+430 B more). New UI draws no triangle glyph: a failed update is "✕", a quiet state "◌".
