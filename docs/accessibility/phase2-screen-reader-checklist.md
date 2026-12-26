# Screen-reader checklist: the pages of Phase 2 (plans 0039 to 0047)

**Result: PENDING (maintainer). A row is done only with a tester's name and a date.** Write down what was really said when it differs.

Nobody has run this checklist. The automated checks do not replace a real screen reader. You do not need to know the code.

## Before you start

**The four combinations.** **A** NVDA with Firefox (Windows), **B** VoiceOver with Safari (macOS), **C** VoiceOver with Safari (iPhone), **D** TalkBack with Chrome (Android). Use the keyboard on A and B, the screen reader's swipes and double taps on C and D.

**What you need.** A test panel you may break, never a real one. Sign in as an administrator. Have: one app `shop/api` that is deployed and running, one PostgreSQL database `shop/db`, a second project, and one invited member. For the phone rows the panel needs a domain with a certificate that the phone trusts.

**How to read a row.** "You should hear" lists what matters. The exact order of the words differs between screen readers. A row fails when something is missing, when a change happens without any word, when you lose your place (the reader jumps to the top of the page), or when you cannot reach or leave something.

**Everywhere.** After you open a page you hear its main heading. Nothing is told by colour or a sign alone. A dialog says its name when it opens and starts on "Cancel" or on its heading; Escape closes it and you are back on the button that opened it.

The pages about servers, moving an app, Docker on another server, previews and the internal certificate authority are in the [server checklist](servers-checklist.md) or are added with those screens.

## Part 1: people (who may do what)

| # | Do this | You should hear |
|---|---|---|
| 1 | Open Settings, then People | The tables "People" and "Open invitations"; for each person a name and a role in words |
| 2 | "Invite someone…", leave the name empty, "Create link…" | The field "Username", that it is invalid, and why. You are on the field |
| 3 | Invite with a good name | "Copy the link now", then the button "Copy link". After copying, that it was copied |
| 4 | "I have copied it" | You are back on "Invite someone…" |
| 5 | Open the link in a private window; join by keyboard or touch | The step you are on ("Joining progress"), the fields "Username" and "Password" with what a password needs, then the code from the authenticator |
| 6 | Sign in as the member and go through the menu | Only pages a member may use. Where an action is not allowed, the reason is said, not only a greyed button |

## Part 2: apps, projects and environments

| # | Do this | You should hear |
|---|---|---|
| 7 | Services, then the environments page of a project | The table "Services by environment": for each service and environment a state in words |
| 8 | "Compare" two environments | The result as text, or that nothing differs |
| 9 | Clone a project | The fields "Copy from" and "Name of the new project", the choice about secrets with its two answers, then what was made |
| 10 | App, "Requests": "Search requests" | How many lines there are; the table "Requests, newest first" |
| 11 | "Details" of one request, then "Close" | The dialog's name, the parts of the request; you are back on "Details" |
| 12 | App, "Protection": change a rule, "Save protection" | That it was saved. A refused value names its field |
| 13 | App, "Builds": "Build from a git repository", then "Build now" | The fields of the source; that the build was queued; its state in words. The growing log is not read line by line unless you move into it |
| 14 | App, "Environment": add a config file, save with an empty path | The field, that it is invalid, and why |

## Part 3: domains and DNS

| # | Do this | You should hear |
|---|---|---|
| 15 | Settings, DNS: "Add zone" | The dialog, the fields "Zone" and "API token" (the token is not read aloud) |
| 16 | Give a wrong token | One error that says what was refused. The dialog stays open |
| 17 | App, Domains: add a domain | The steps and what you must set at your DNS provider, as text; the state of the domain in words |

## Part 4: databases, backups, templates, Compose, adopting

| # | Do this | You should hear |
|---|---|---|
| 18 | Databases, then open `db` | The table "Databases", then the parts "Connect", "Backups", "Restores", "Backup schedule" |
| 19 | "Back up now", later "Restore" on one backup, then cancel | That the backup was queued. The restore dialog names the app and the backup and says what is lost, before the button |
| 20 | Settings, Backups, Storage: "Add a target" and save it empty | The fields, the errors, and you are on the first wrong field |
| 21 | Templates: open one, "Generate a password", "Install" | What is installed; that the password was generated (it is not read aloud on its own); the progress and the end |
| 22 | Compose: paste a file with a mistake, "Check the file" | What is wrong, with the line or key. For a good file, the lists of ports not opened and keys without effect |
| 23 | Adopt: check what runs, without starting | "What runs here", then for each container what blocks it or what stays behind, under headings you can jump between |

## Part 5: settings for builds, registries and alerts

| # | Do this | You should hear |
|---|---|---|
| 24 | Settings, Registries: "Add registry" with a wrong host | The field, that it is invalid, and why |
| 25 | Settings, Builds | The parts "GitHub App", "Git tokens", "Build limits", each field with its name and unit |
| 26 | Settings, Notifications: add a channel, "Send test" | The fields; whether the test arrived, as one sentence |

## Part 6: the terminal of an app

Open the app `shop/api`, then "Terminal". On C and D there may be no keyboard: use the buttons above the terminal.

| # | Do this | You should hear |
|---|---|---|
| 27 | Read the page before opening | What the shell is, what is recorded, how long it stays |
| 28 | "Open terminal", give the code if asked | "Terminal open in shop/api. Shift+F6 moves between the terminal and its buttons." Then you are in the terminal |
| 29 | Press Shift+F6 (A, B) | The button "Easier for screen readers", not pressed |
| 30 | Press it, then Shift+F6 | "pressed", then "In the terminal. Shift+F6 leaves it." |
| 31 | Type `ls` and Enter | The names, readable line by line with the reader's own keys |
| 32 | Shift+F6, then move through the buttons | Esc, Tab, Ctrl-C, Left arrow, Up arrow, Down arrow, Right arrow, End terminal; then the link "Skip the terminal", which takes you past it |
| 33 | Copy two lines, paste them into the terminal | A dialog that asks to paste 2 lines into shop/api, with the lines. Escape: nothing was run, you are back in the terminal |
| 34 | Wait without typing until the warning | That the terminal ends soon, said once, without you moving there |
| 35 | "End terminal", confirm | The dialog's question; then "The terminal ended. You ended the terminal." You are on the heading "The terminal ended" |
| 36 | Open the terminal of the database `db` | Before it opens and while it is open: that PostgreSQL usually restarts if a program is still running. The same sentence in the "End terminal" question |

## Part 7: the shell on the server

Turn it on first, at the server itself (see the guide `docs/guides/server-shell.md`).

| # | Do this | You should hear |
|---|---|---|
| 37 | Servers, this server, the card "Shell on the server" | What it is, the two fields and the button "Open shell" |
| 38 | Type a wrong server name and Enter; then a wrong code and Enter | Each time the error, at once, also when you are already in the field |
| 39 | Open it, work, end it | As in rows 28 to 35, with the server's name |
| 40 | Read the list of open terminals; "End" on one | For each: who, where, since when. That it was ended, and you are not thrown to the top |

## Part 8: AI clients and their requests

| # | Do this | You should hear |
|---|---|---|
| 41 | Settings, Security, API tokens: "Create a token…" | The dialog "Create a token", the fields, the choices of access, and the boxes about logs and changes with what each means |
| 42 | Tick the log box and create without choosing a project | What is missing; you are taken to the message, and its link leads to the field |
| 43 | Create a good token, "Copy token", "I have copied it" | "Copy it now"; "Token copied."; you are back on the page |
| 44 | Change requests: open one, "Approve…", then cancel; then "Reject" | Who asks, what would run, and a mark in words when the client has read logs. What happened after each |

## Part 9: the phone app and notifications (C and D first)

| # | Do this | You should hear |
|---|---|---|
| 45 | Add the panel to the Home Screen (iPhone: Safari, Share, "Add to Home Screen"), open it from there and sign in | The same pages; the menu opens and closes and says so |
| 46 | Settings, Devices | "This device", then "Your devices" |
| 47 | Give the device a name, tick "Show app names in the messages", "Switch on", answer the system's question | "Switching on…", then "This device gets your alerts now." The box says whether it is ticked |
| 48 | "Send a test" | One sentence: accepted by the push service, or why not. The message arrives and is read by the system |
| 49 | Open the message | The panel opens on the Overview, where what needs attention is listed |
| 50 | "Remove", then confirm | The question with the device's name; then that it was removed; you are on "Your devices" |
| 51 | Turn the network off and open the app | The heading "The panel cannot be reached", that your apps may well be up, and the link "Try again" |

## Part 10: updates

| # | Do this | You should hear |
|---|---|---|
| 52 | Settings, Updates, when a newer version is offered: "Update to …", then cancel | What happens during the update, and how many terminals it ends, before the button |

## Also

| # | Do this | You should hear |
|---|---|---|
| 53 | Zoom to 400%, or use 320 px width, on any page above | Nothing needs scrolling in two directions, except a table's or the terminal's own area |

## Results

| Combination | Part | Tester | Date | Result | Notes |
|---|---|---|---|---|---|
| A | 1 to 10 | | | PENDING | |
| B | 1 to 10 | | | PENDING | |
| C | 1 to 10 | | | PENDING | |
| D | 1 to 10 | | | PENDING | |
