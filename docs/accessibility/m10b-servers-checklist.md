# M10b manual screen-reader checklist: Servers and where a service runs (plan 0031, D12 and step 12)

**Result: PENDING (maintainer).** Nobody has run this checklist. The automated checks below do not replace a real screen reader. **Never mark a row done without a tester name and a date.** The format and the four combinations (NVDA with Firefox on Windows, VoiceOver with Safari on macOS and iOS, TalkBack with Chrome on Android) are the same as in the [M4a checklist](m4a-screen-reader-checklist.md).

## As built (what the tests already check)

`web/e2e/servers.spec.ts`, `remote-services.spec.ts` and `registries.spec.ts`, in the desktop, phone-320 and forced-colors projects (the other five projects are run by CI):

- zero axe violations on the Servers page (off, every status), a server's page, the re-enroll dialog, New service with a server chosen, a service on an offline server, the Services list and the registry servers dialog;
- every status is an icon and a word; the icon is hidden from the accessibility tree;
- Check now is reachable and runs with the keyboard; its result is said once in the page's status region and is the honest one (synced, needs attention, refused);
- the re-enroll dialog names the registries it will clear, and the checkbox is described by that text; focus returns to the trigger after each dialog;
- the server select and the registry checkboxes are native controls with visible labels; "This server" is checked and disabled;
- a deploy button on a service whose server is not connected is `aria-disabled` and described by a short span holding only the refusal text (the banner around it has no live role: it is read where it sits, not announced);
- no request is sent while a page is idle;
- `/settings/servers` replaces itself with `/servers` and focus is on the new heading.

## To check with a real screen reader

| # | Item | Expected |
|---|---|---|
| 1 | Open Servers. Read the table (desktop) or the cards (phone) | Each server's name, then "Status" and its word ("Connected", "Offline", "Agent too old", ...), then the counts. This server is first |
| 2 | Open a server's page, choose Check now | "Checking web-2…" then the result sentence once. Focus stays on the button |
| 3 | Check now on an offline server | An error is announced: the server was not checked, and why |
| 4 | Choose Re-enroll | The dialog's name is "Re-enroll web-2". The Re-enroll box is read with the sentence naming the registries |
| 5 | Close the one-time command dialog with "I have copied it" | Focus returns to the button that opened it |
| 6 | New service: type a new project, move to Server | The select is read with its label and each option's state, then its hint |
| 7 | Choose a remote server | The hint says the settings that are hidden and why. Public port and Domain are gone from the form |
| 8 | Type an existing project's name | The Server field is read as read-only with the server's name |
| 9 | Open a service on an offline server | The banner is read with its reason. Deploy, Restart and Redeploy are read as unavailable, with the reason |
| 10 | Settings > Registries > Servers for a host | A group "Servers allowed to use these credentials"; "This server" is read as checked and unavailable |
| 11 | Overview with a server offline | One entry for the server, with a link "Open web-2" |

## Results

| Combination | Tester | Date | Result | Notes |
|---|---|---|---|---|
| A | | | PENDING | |
| B | | | PENDING | |
| C | | | PENDING | |
| D | | | PENDING | |
