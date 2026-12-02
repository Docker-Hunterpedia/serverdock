# M4a manual screen-reader checklist (plan 0006, steps 12 and 13)

**Result: PENDING (maintainer).** No one has run this checklist. The automated checks (axe in all 8 Playwright projects, keyboard, focus, 44 px targets, announcement recording and request counting) do not replace a real screen reader, and plan 0006 requires this pass for the screens of steps 12 and 13. The format follows the [M3a checklist](m3a-screen-reader-checklist.md), which holds the set-up combinations (NVDA with Firefox, VoiceOver with Safari on macOS and iOS, TalkBack with Chrome) and the NVDA settings; use them as written.

## As built (what is already checked, and where the build departs from the plan)

**Covered by automated tests** (`web/e2e/domains.spec.ts`, `domain-details.spec.ts`, `domains-settings.spec.ts`, `domains.pebble.spec.ts`):
- zero axe violations on every listed state, and no CSP violations;
- keyboard-only paths, 44 px targets, default focus on Cancel in every confirmation dialog, Escape, focus returning;
- the page has exactly one `role="status"` region; a state change in a domain is announced once; the Check DNS result is one block next to its button (linked by `aria-describedby`) and is said once in the status region without moving focus;
- polling runs only while a domain or the panel domain is "Setting up" and the page is visible, 5 seconds for 2 minutes and then 15 seconds, stops at 10 minutes and says so with a Refresh button; Overview and the lists send no request while idle;
- a failed poll never moves focus (an alert in place, the last state kept, a Refresh button); only a failed first load focuses the alert;
- the private key is in no DOM, history state or storage after success, a failed submit or leaving the page.

**What the tests cannot say:** how a real screen reader speaks any of this. That is this checklist.

**Departures from the plan, with reasons** (plan 0006 Revision 11): the shared step-up dialog keeps its status region (the M2 security tests assert it); "last error" while paused is "From the certificate authority: ..." under the paused message; the panel domain section shows no issuer or expiry (`panel.status` has neither).

## Items (run each on every combination; swipe navigation and the rotor stand in for keyboard steps on iOS and Android)

Expected means the content is heard (state word, name, consequence). A screen reader may add its own words or drop the symbols. Anything silent, said twice, said in the wrong place, or that moves focus unexpectedly is a failure: write the item, the combination and what was heard.

| # | Where | Do | Expected |
|---|---|---|---|
| 1 | Service > Domains, no domain | Open the page | The heading, the empty-state text and the Add domain link are reachable; nothing else is announced |
| 2 | Service > Domains with several domains | Move through the table (or the cards below 768 px) | Each row reads domain, HTTPS state as a word (not only a symbol), certificate, DNS; the "Scroll sideways" cue is heard once on narrow screens |
| 3 | A paused row | Move to its button | The name is "Try again now for <domain>"; pressing it announces the outcome once, focus stays or goes to the heading as the page says |
| 4 | Add domain | Fill the name, press Check DNS | One announcement of the result; focus stays on the button; the result block is reachable and linked to the button |
| 5 | Add domain | Submit, read the confirmation dialog | Title names the domain; the consequence is read; focus starts on Cancel; Escape closes and focus returns to the button |
| 6 | Add domain | Submit an invalid or taken name | The summary takes focus and links to the field; the field's error is read with the field |
| 7 | Domain details, a "Setting up" domain | Leave it open for 2 minutes | A state change is announced once; there is no announcement per poll; after 10 minutes "Not checking any more" is said once with a Refresh button |
| 8 | Domain details | Toggle test certificates while a change applies | The switch is read as unavailable ("Applying..."), not removed; on a refusal it returns to its saved value and the alert links to it |
| 9 | Upload certificate | Use "Choose file for <box>" and paste | The chosen file name and size are said once; the key box is never read back after submit |
| 10 | Upload certificate | Submit with a wrong key | The summary takes focus; "Add the private key again." is heard; the chain box keeps its text; the key box is empty |
| 11 | Upload certificate | Submit with a valid pair (step-up) | The step-up dialog names the action; after success focus is on the heading and the facts and warnings are read |
| 12 | Remove domain with an upload | Confirm, then step-up | Two dialogs, each naming the target and the consequence, Cancel first |
| 13 | Settings > HTTPS | Save a contact email; clear it; try "Domain name to check" empty | Errors are in the field and the summary; clearing says it does not remove the email from the existing account |
| 14 | Settings > Panel address | Set a domain (Check DNS, confirmation, step-up named "Use <domain>") | Focus goes to the field on open, to "Change panel domain" on Cancel, to the heading after Save and Clear |
| 15 | Settings > Panel address | Keep-IP switch with the flag set | The switch is read as unavailable with the flag's text; pressing it does nothing |
| 16 | Settings > Security | Re-secure checklist; Dismiss | Items are a list; links on the domain are in place, absolute with "at <domain>" on an IP host; Dismiss asks for confirmation and step-up named "Dismiss the checklist" |
| 17 | Overview | Open with a paused name, an expiring upload, a failed proxy configuration | Needs attention lists each kind with its word and action; the Proxy entry has no button; "Domains setting up" is a list, not an entry; no request is sent while idle |
| 18 | Refused sign-in (open the panel by IP once the domain is trusted) | Open the login page | The heading "The panel's secure address" is focused and read; the link goes to the panel domain; no form and no alert |

## Record

Write the date, the combination and PASS or the finding per row. When the maintainer approves the pass, close the item in [plan 0006](../plans/0006-m4a-domains-https.md) and [security.md](../security.md#m4a-close-out-status) as M2 and M3a were closed.
