# Screen-reader checklist: the server pages (plans 0031, 0033 and 0046)

**Result: PENDING (maintainer). A row is done only with a tester's name and a date.** Write down what was really said when it differs.

Nobody has run this checklist. The automated checks do not replace a real screen reader. The format and the four combinations are the same as in the [M4a checklist](m4a-screen-reader-checklist.md). This file takes over from the M10b checklist.

## Before you start

A panel with `web-1` connected, `web-2` stopped and enrolled before, and one app on each. Keyboard only; on phones the reader's gestures. **A** NVDA with Firefox (Windows), **B** VoiceOver with Safari (macOS), **C** VoiceOver with Safari (iPhone), **D** TalkBack with Chrome (Android).

## Part 1: the pages that exist today

| # | Do this | You should hear |
|---|---|---|
| 1 | Open Servers | The heading "Servers", then the table (desktop) or the cards (phone). This server first. For each: its name, "Status" with a word, the counts |
| 2 | Move to `web-2` | "Offline" as a word. Nothing is told by colour or an icon alone |
| 3 | Add a server, type `bad name!`, choose "Make token…" | The field "Name", that it is invalid, and why. Focus is on the field |
| 4 | Add a server with a good name | The dialog "Enroll …", the group "How to install the agent" with its two choices, then the command. "Copy command" says that it copied |
| 5 | Tick "It serves domains (an edge server)" | The tick's state, and "The command now includes --proxy." once |
| 6 | "I have copied it" | Focus is on the button that opened the dialog |
| 7 | Open `web-1`, "Check now" | "Checking web-1…", then one result sentence. Focus stays on the button |
| 8 | "Check now" on `web-2` | One error: it was not checked, and why |
| 9 | Read the card "Status" of `web-1` | Pairs of name and value. "Certificate" with its end date, then the last renewal, then a note if there is one |
| 10 | "Renew certificate" within ten minutes of a reconnect | After the code dialog, one error that names the reason. Focus is on it |
| 11 | "Renew certificate" later | "Renewing the certificate of web-1…", then "A new certificate was installed on web-1 …" once |
| 12 | "Upgrade agent", when it is offered | The dialog's name and its three sentences; then "Upgrade accepted …". The reconnect is not announced again and again |
| 13 | "Re-enroll" | The dialog's name with the server; the box "Re-enroll" with the sentence that names the registries it clears |
| 14 | "Revoke", then cancel | How many projects and apps go on running unmanaged, before the button. Then "Cancelled. web-1 was not revoked." |
| 15 | New app: a new project, then the select "Server" | Its label, each server's state, and its hint. After choosing `web-1`: which settings are hidden and why |
| 16 | New app: type an existing project's name | "Server" as read-only, with the server's name |
| 17 | Open the app on `web-2` | The banner with the reason. Deploy and Restart as unavailable, with the reason |
| 18 | Settings › Registries › Servers of one host | The group's name; "This server" as ticked and unavailable |
| 19 | Overview, with `web-2` offline | One entry for the server, with a link "Open web-2" |
| 20 | Zoom to 400%, or 320 px wide | Nothing above needs scrolling in two directions, except a table's own area |

Docker on connected servers, moving an app and certificates are in the [Phase 2 checklist](phase2-screen-reader-checklist.md), parts 12 to 15.

## Results

| Combination | Part | Tester | Date | Result | Notes |
|---|---|---|---|---|---|
| A | 1 | | | PENDING | |
| B | 1 | | | PENDING | |
| C | 1 | | | PENDING | |
| D | 1 | | | PENDING | |
