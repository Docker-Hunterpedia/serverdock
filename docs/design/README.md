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
- The step-up dialog keeps the typed code on an error, sets `aria-invalid` on the field with a linked error, and returns focus to it. States drawn: wrong code, code already used, too many attempts (with the countdown).

Settings
- CPU limit uses `inputmode="decimal"`; the memory minimum is 32 MB (plan default). The No new privileges switch's accessible name does not include "On/Off"; the switch exposes its own state.
- The forced Blue-green radio is `aria-disabled` and described by its own hint and the reason. The build must revert at once any click or arrow key that checks it (Stop-first stays checked).
- Storage rows say what is saved, as word plus symbol: "Added, not saved", "Removed, not saved", "Saved, applies at next deploy", "Attached", "Detached, data kept". With unsaved rows, leaving the page shows the browser's leave-page warning. Each Add group (volume, bind mount) is its own form, so Enter in an Add field never submits Save storage. The kernel read-only note appears once, in the notices.

Registries, dialogs, Overview
- Registry edit has one password control: leave it empty to keep the saved password, or tick "Replace the saved password" to show the field (focus moves into it). Password inputs use `autocomplete="new-password"`, the user name `off`. The private-address text is always in the page and is the checkbox's `aria-describedby`; it gets stronger when ticked.
- Destructive confirm buttons (delete service, delete with volumes, delete registry, reload and discard) use a danger style, never the primary style; Cancel has default focus. The "also delete volumes" warning is a `role="status"` paragraph and the checkbox's description. Deleting needs an admin sign-in. After a successful delete, focus moves to the page status.
- Acknowledge moves focus to the "Needs attention" heading (`tabindex="-1"`), because the button is gone.
- The memory column on the Services list also shows "ran out of memory HH:MM", derived from `last_oom_at`.
- Wording of the env_lost banner, the write-token rollback refusal, the pre-28 warning, the delete and kept-volume results and the OOM reason is a proposal.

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

Build spec and interpretations (the plan left room; the maintainer confirms):
- The Domains table uses the Services-list pattern (a real table from 768 px inside a focusable scroll box with a "Scroll sideways" cue, cards below), as the task asks for 768 px, not M3b's 1024 px. Every cell in a card has a visible label.
- Try again now is in the plan only on Domain details; the list also shows it on a paused row (named with the domain) as a shortcut. Remove it from the list if the plan's literal reading is preferred.
- After a failed upload the private key box is emptied and the message says so (the plan's test list says no key text after a failed submit). The chain stays.
- Polling-stopped and the Check again rate limit wording, the add/remove/clear dialogs, upload refusals, the Settings and panel notes, the checklist and dismiss wording are proposals, not in `copy.go`.
- "What this server serves" is drawn as one sentence (which certificate, which service); the plan names the section but not its content.
- Overview's failed proxy configuration shows a "Try again" button, but the plan's action table has no action for it: open question for the plan.
- The paused-identifier portal address in the samples is invented text; the plan says the real host is unconfirmed.
- The refused IP sign-in page is drawn as a plain notice with a link (not an error), and mentions localhost / an SSH tunnel because D14 exempts a loopback Host with a loopback peer.
- Passkeys are M4b: the notes about them are tagged "not built yet". The docs link and the not-specified Overview Try again are also tagged.
- Dialogs: Cancel has default focus; step-up uses the existing dialog; adding a domain needs no step-up, removing or switching away from an upload does.
- Static mockups repeat `role="status"` per state; the build has one region per page.
