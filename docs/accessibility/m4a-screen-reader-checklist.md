# M4a manual screen-reader checklist (plan 0006, steps 12 and 13)

**Result: PENDING (maintainer).** Nobody has run this checklist. The automated checks (axe in 8 Playwright projects, keyboard, focus, 44 px targets, announcement recording, request counting) do not replace a real screen reader, and plan 0006 requires this pass for the screens of steps 12 and 13. **Never mark a row done without a tester name and a date** (see Results).

The format follows the [M3a checklist](m3a-screen-reader-checklist.md); the combinations and settings below are the same.

## As built (what is already checked, and where the build departs from the plan)

**Covered by automated tests** (`web/e2e/domains.spec.ts`, `domain-details.spec.ts`, `domains-settings.spec.ts`, `domains-recovery.spec.ts`, `domains.pebble.spec.ts`):
- zero axe violations on every listed state, and no CSP violations;
- keyboard-only paths, 44 px targets, default focus on Cancel in every confirmation dialog, Escape, focus returning;
- the page has one `role="status"` region; a state change is announced once; the Check DNS result is one block next to its button, linked by `aria-describedby`, and said once in the status region without moving focus;
- polling runs only while a domain or the panel domain is "Setting up" and the page is visible, 5 s for 2 minutes, then 15 s, and stops at 10 minutes with a Refresh button; the lists and Overview make no request of their own while idle;
- a failed poll never moves focus; only a failed first load focuses the alert;
- the private key is in no DOM, history state or storage after success, a failed submit or leaving the page.

**What the tests cannot say:** how a real screen reader speaks any of this. That is this checklist.

**Departures from the plan** (plan 0006 Revision 11): the shared step-up dialog keeps its status region; "last error" while paused is "From the certificate authority: ..." under the paused message; the panel domain section shows no issuer or expiry.

## Set-up

- Build and start ServerDock (`make web build`), sign in, and create a service `shop/api` with a published container port. A real domain is not needed for most rows (see "How to produce each state").
- Use a separate browser profile with no extensions. Browse the panel at its own address.
- Combinations to run:

| Id | Screen reader | Browser | System |
|---|---|---|---|
| A | NVDA (current release) | Firefox (current release) | Windows |
| B | VoiceOver | Safari | macOS |
| C | VoiceOver | Safari | iOS |
| D | TalkBack | Chrome | Android |

- Run every item on every combination. Keyboard steps do not apply to C and D; use swipe navigation, the rotor (C) or the reading controls (D).
- **Expected** means the **content** is heard (state word, name, consequence). A screen reader may add its own words ("alert", "status") or drop the symbols. Silent, said twice, said in the wrong place, or focus moving unexpectedly is a failure: write the item, the combination and what was heard.
- **NVDA only** (Preferences, Settings, Document formatting and Object presentation): Report dynamic content changes **on**; Report progress bar updates **off**.

## Announcements (exact strings, from the code)

Spoken through the page's one `role="status"` region (polite):

| When | Text | Pages |
|---|---|---|
| A poll shows the status is current again after a failed one | `Status is up to date.` | Domains list, Domain details, Panel address |
| Polling stopped at 10 minutes (list) | `Not checking any more. A domain is still setting up. Use Refresh to check again.` | Domains list |
| Polling stopped (details) | `Not checking any more. This domain is still setting up. Use Refresh to check again.` | Domain details |
| Polling stopped (panel) | `Not checking any more. The domain is still setting up. Use Refresh to check again.` | Panel address |
| Check DNS finished | the result's heading and sentence, once (for example `● DNS points here`, `▲ Name doesn't exist`, `▲ Points to another server`, `▲ IPv6 address is wrong`) | Add domain, Panel address, HTTPS |
| A domain changes state | the new state word and the domain, once | Domains list, Domain details |

**Visible only, not live** (read when the reader reaches them; nothing is spoken when they appear):
- `Status unknown: could not check again. What is shown may be out of date.` (a visible note with a Refresh button);
- `Not checking any more. ...` as a visible note (the same sentence as above, shown after the stop);
- first-load failures: `Status unknown: could not load the domains.` (with Try again), `Status unknown: could not load this domain.` (with Reload the page), and the Panel address page's own failed first load, which also focuses its alert;
- the refused sign-in page: the heading `The panel's secure address`, then `We did not sign you in. Sign in at the panel's secure address.` The heading takes focus; there is no alert.

## How to produce each state

| State | How | Source |
|---|---|---|
| No domain, a domain with each state, a paused name with Try again now | Fake `domains.list` answers | `web/e2e/domains-helpers.ts` (`mockDomains`, `dom`), as `web/e2e/domains.spec.ts` does; run with `--headed` and a pause |
| A domain that is really Secure, the panel domain trusted, the IP redirect, the re-secure checklist | A local Pebble CA | `web/e2e/domains.pebble.spec.ts` (needs `PEBBLE_BIN`, `CHALLTESTSRV_BIN`, `PEBBLE_CERTS`, see `spike/m4a/README.md`) |
| An expiring upload (30, 14, 3 days) or an expired one | Upload a certificate made by `makeCert(name, days)` | `web/e2e/domains-helpers.ts` |
| A refused upload (no file, not a certificate, a wrong key) | Paste junk, paste a key that does not match | the Upload page itself |
| A failed proxy configuration on Overview | Fake `domains.list` or `proxy` attention | `web/e2e/domains-settings.spec.ts` |
| Keep-IP set by the flag | Start the server with `--panel-keep-ip` | CLI flag |
| A failed poll, offline, a failed first load | Block the action route in the browser's network panel, or the fixture in `web/e2e/domains-recovery.spec.ts` | fixture |
| The refused IP sign-in page | Open the panel by its IP once the panel domain is trusted | Pebble suite, or a faked 403 as in `domains-settings.spec.ts` |

## Items

Run each item on A to D. Steps 12 and 13 are the screens of plan 0006 steps 12 (Service > Domains, Domain details, Upload certificate, New service domain) and 13 (Settings > HTTPS, Settings > Panel address, the Security checklist, Overview, the Services list, the refused sign-in page).

### Step 12: Service > Domains, Domain details, Upload

1. **Domains list, no domain.** Open Service > Domains. Expected: the heading, the empty-state text and the Add domain link are reachable; nothing else is announced.
2. **Domains list with several domains.** Move through the table (cards below 768 px). Expected: each row reads domain, HTTPS state as a word, certificate, DNS; the "Scroll sideways" cue is heard once on narrow screens.
3. **A paused row.** Move to its button. Expected: the name is exactly `Try again now for <domain>`. Press it. Expected: the outcome is said once through the status region; focus must not be lost: write down where it is afterwards (the button, or the page heading if the row went away).
4. **Check DNS, pass.** On Add domain, type a name that points here, press Check DNS. Expected: one announcement of the result heading and sentence; focus stays on the button; the result block is reachable and linked to the button.
5. **Check DNS, fail.** Type a name with no record. Expected: the result says it is a problem (`▲` word as read), once; the next step is reachable; focus stays.
6. **Confirmation.** Submit Add domain. Expected: the dialog title names the domain, the consequence is read, focus starts on Cancel, Escape closes it and focus returns to the button.
7. **Add domain refusals.** Submit an invalid name, a taken name, an eleventh domain on one service, and a name that is paused. Expected: the summary takes focus and links to the field; the field's error is read with the field; each refusal says its reason in words.
8. **Domain details while Setting up.** Leave it open 2 minutes, then until 10 minutes. Expected: a state change is announced once; no announcement per poll; at 10 minutes the stop sentence (details variant) is spoken once and a Refresh button is reachable.
9. **Test-certificates switch.** Toggle while a change applies. Expected: the switch is read as unavailable ("Applying..."), not removed; on a refusal it returns to its saved value and the alert links to it.
10. **Upload, paste and file.** Use `Choose file for <box>` for each box, and paste. Expected: the chosen file name and size are said once; the key box is never read back after submit.
11. **Upload refusals.** (a) Submit with no file; (b) a chain that is not a certificate; (c) a key that does not match. Expected: the summary takes focus; for (c) `Add the private key again.` is heard, the chain box keeps its text, the key box is empty; each message names the problem without repeating any key text.
12. **Upload success.** Submit a valid pair (step-up), once with a certificate that has under 30 days left. Expected: the step-up dialog names the action; after success focus is on the heading, the facts are read, and the expiry warning is read as a warning.
13. **Remove a domain with an upload.** Confirm, then step-up. Expected: two dialogs, each naming the target (step-up verb: `Remove <domain>`) and the consequence, Cancel first.

### Step 13: Settings, Security, Overview, sign-in

14. **Settings > HTTPS.** Save a contact email; clear it; press Check with the name field empty. Expected: errors in the field and the summary; clearing says it does not remove the email from the existing account.
15. **Panel address, set a domain.** Check DNS, confirm, step-up named `Use <domain>`. Expected: focus goes to the field on open, to `Change panel domain` on Cancel, to the heading after Save.
16. **Keep-IP, the switch.** Turn it on with step-up. Expected: the switch state and the consequence are read.
17. **Keep-IP, set by the flag.** Start with `--panel-keep-ip`. Expected: the switch is read as unavailable with the flag's text; pressing it does nothing.
18. **Clear the panel domain.** Expected: confirmation then step-up; focus goes to the heading after Clear.
19. **Security, re-secure checklist.** Expected: the items are a list; links on the domain are in place, and on an IP host they are absolute with "at <domain>".
20. **Security, Dismiss.** Expected: a confirmation, then a step-up button named `Dismiss the checklist`.
21. **Overview.** Open with a paused name, an expiring upload and a failed proxy configuration. Expected: Needs attention lists each kind with its word and action; the Proxy entry has no button; "Domains setting up" is a list, not an entry; no request is sent while idle.
22. **Refused sign-in page** (open the panel by IP once the domain is trusted). Expected: the heading `The panel's secure address` is focused and read; the link goes to the panel domain; no form and no alert. **Negative steps:** (a) press Tab once: the first stop is the link, not a hidden form; (b) Shift+Tab does not reach a sign-in field; (c) the browser's back button does not show a sign-in form.

### Recovery (list, details and Panel address)

Run each on the Domains list, Domain details and Panel address.

23. **Offline while polling.** Go offline while a domain is Setting up. Expected: one alert in place (not moved focus), the last state kept, polling halts, a Refresh button is reachable.
24. **Back online.** Go online, press Refresh. Expected: the alert clears, `Status is up to date.` is spoken once, focus is not lost: write down where it is afterwards.
25. **Refresh after a stop.** After 10 minutes, press Refresh. Expected: polling restarts from 5 s and the visible stop note goes away; nothing is spoken twice.
26. **First-load failure, then Try again.** Block the first load. Expected: the alert is focused and read; Try again loads the page and clears it.
27. **A tab hidden and then shown.** Hide the tab for over a minute while a domain is Setting up, then show it. Expected: one load, no announcement unless the state changed, polling continues only within the same 10 minutes.

### Tab order

For each of the five main screens, press Tab from the page heading and **write down the order in which stops are read**; any stop that is silent, unnamed or out of visual order is a failure.

28. Domains list. 29. Domain details. 30. Upload certificate. 31. Settings > Panel address. 32. Overview.

## Results

Fill one row per item per combination. Allowed values: PENDING (maintainer), PASS, FAIL (note), N/A. Everything below is **PENDING (maintainer)**: nobody has run it. **Never mark a row done without a tester name and a date.**

| Item | A NVDA + Firefox | B VoiceOver + Safari (macOS) | C VoiceOver + Safari (iOS) | D TalkBack + Chrome | Notes |
|---|---|---|---|---|---|
| 1 Domains list, no domain | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 2 Domains list with several domains | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 3 A paused row: Try again now | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 4 Add domain: Check DNS, pass | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 5 Add domain: Check DNS, fail | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 6 Add domain: confirmation dialog | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 7 Add domain: refusals (invalid, taken, 10-domain limit, paused) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 8 Domain details while Setting up | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 9 Domain details: test-certificates switch | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 10 Upload certificate: paste and file | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 11 Upload certificate: refusals (no file, not a certificate, wrong key) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 12 Upload certificate: success and the expiry warning | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 13 Remove a domain that has an upload (two dialogs) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 14 Settings > HTTPS | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 15 Settings > Panel address: set a domain | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 16 Panel address: keep-IP switch by the switch | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 17 Panel address: keep-IP set by the flag | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 18 Panel address: clear the domain | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 19 Security: the re-secure checklist | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 20 Security: Dismiss the checklist | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 21 Overview with each attention kind | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 22 Refused sign-in page | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 23 Recovery: offline while polling | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 24 Recovery: back online | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 25 Recovery: Refresh after polling stopped | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 26 Recovery: a first-load failure, then Try again | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 27 Recovery: a tab hidden and then shown | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 28 Tab order: Domains list | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 29 Tab order: Domain details | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 30 Tab order: Upload certificate | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 31 Tab order: Settings > Panel address | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |
| 32 Tab order: Overview | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | PENDING (maintainer) | |

| Field | Value |
|---|---|
| Date run | PENDING (maintainer) |
| Commit tested | PENDING (maintainer) |
| Tester | PENDING (maintainer) |
| Screen reader and browser versions | PENDING (maintainer) |

Findings go in the pull request and, when they need work, in `docs/plans/` as a follow-up. The step is not closed on this checklist until the maintainer replaces PENDING with dated results; then close the item in [plan 0006](../plans/0006-m4a-domains-https.md) and [security evidence](../security-evidence.md#m4a-close-out-status).
