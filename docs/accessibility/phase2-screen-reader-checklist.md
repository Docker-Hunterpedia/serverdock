# Screen-reader checklist: the pages of Phase 2 (plans 0039 to 0047)

**Result: PENDING (maintainer). A row is done only with a tester's name and a date.** Write down what was really said when it differs.

Nobody has run this checklist. The automated checks do not replace a real screen reader. You do not need to know the code.

## Before you start

**The four combinations.** **A** NVDA with Firefox (Windows), **B** VoiceOver with Safari (macOS), **C** VoiceOver with Safari (iPhone), **D** TalkBack with Chrome (Android). Use the keyboard on A and B, the screen reader's swipes and double taps on C and D.

**What you need.** A test panel you may break, never a real one. Sign in as an administrator. Have: one app `shop/api` that is deployed and running, one PostgreSQL database `shop/db`, a second project, and one invited member. For the phone rows the panel needs a domain with a certificate that the phone trusts.

**How to read a row.** "You should hear" lists what matters. The exact order of the words differs between screen readers. A row fails when something is missing, when a change happens without any word, when you lose your place (the reader jumps to the top of the page), or when you cannot reach or leave something.

**Everywhere.** After you open a page you hear its main heading. Nothing is told by colour or a sign alone. A dialog says its name when it opens and starts on "Cancel" or on its heading; Escape closes it and you are back on the button that opened it.

The Servers page itself is in the [server checklist](servers-checklist.md). For parts 11 to 16 you also need a second server connected (`web-1`), an app built from git with previews switched on and one open pull request, and a domain ending in a zone such as `corp.internal`.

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

## Part 11: environments menu

| # | Do this | You should hear |
|---|---|---|
| 53 | Open the app `shop/api`, then the button "Environment" at the top | The button says the current environment and the app, and that it is collapsed; opened, a list of environments with the current one marked as current |
| 54 | Tab through the list, then Escape | Each environment by name; where the app does not exist there, that the link opens the list of services. Escape closes it and you are back on the button |

## Part 12: moving an app

| # | Do this | You should hear |
|---|---|---|
| 55 | App, Settings: "Move to another server…" | The page "Move shop/api"; the group "What to do" with move and copy, the variables choice, "Server" |
| 56 | "Show the plan" without a server | That a server is needed; you are on the field |
| 57 | Choose `web-1`, "Show the plan" | "Blocks the move" if anything does; what goes along, what stays behind and the outage, under headings you can jump between; the boxes to tick |
| 58 | "Move the app…", type the name | The dialog's name and what happens; a wrong name is said at the field |
| 59 | On the move's page, press "Refresh" | The state in a word and a sentence, the step, and the outage so far. While the move runs the page reads itself again: your place stays and the page is not read out each time |
| 60 | "Stop the move…" while it can still be stopped, then cancel | The question before anything is stopped; you are back on the button |
| 61 | After a finished move, "Show what going back would do" | What blocks it, what to know before, and the boxes to tick, before "Go back…" |
| 62 | Servers, then the list of moves | For each: move or copy, its number, from and to, the state in a word |

## Part 13: Docker on a connected server, removing a server

| # | Do this | You should hear |
|---|---|---|
| 63 | Docker page, choose `web-1` | Which server, which mode it is in and who can change it. Where clean-up is not offered, the sentence that says so |
| 64 | Settings, Housekeeping, choose `web-1` | The same server choice and mode, in words |
| 65 | Servers, open a revoked server, remove it, give a wrong name | What stays on the machine; the error at the field; while something still points to the server, what that is |

## Part 14: previews

| # | Do this | You should hear |
|---|---|---|
| 66 | Services, "Previews" under a project; fill the settings | The fields "Repository", "Git host", "Server"; the box for forks and bots with what it means |
| 67 | Save, when a webhook secret is shown | "Save it at your git host now.", the address and the secret's field; "Secret hidden. It cannot be shown again." after you hide it |
| 68 | The list: "Approve" on a fork's commit, then cancel | The dialog "Approve this commit", what its code can reach, then the code field. You are back on the button |
| 69 | "Rebuild", "Remove", "Refresh" | Each button says which pull request it is for; what happened after each |

## Part 15: certificates of the internal CA and your own authority

| # | Do this | You should hear |
|---|---|---|
| 70 | Settings, Certificates: "Make an internal CA…" | What it means before it is made; the fields for name and zones |
| 71 | Then read the card of the CA | Its name, the root's fingerprint, "Download the root certificate", "How to trust it on a device" as a section that opens |
| 72 | "Replace this CA…" or "Remove the old root…", a wrong name | The field "Type … to confirm", that it is invalid, and why. "Cancel" leaves everything as it was |
| 73 | App, Domains, a domain's "Certificate" page | The group "Where the certificate for … comes from", each choice with its explanation |

## Part 16: adopting and the data explorer

| # | Do this | You should hear |
|---|---|---|
| 74 | Docker, "Adopt running containers": check, answer the questions, but do not confirm | Each question with its choices; what blocks, named per container |
| 75 | Databases, `db`, "Data": read the page while it is off | "The data explorer is off", what turning it on adds, the button |
| 76 | "Turn on the data explorer", give the code | "The data explorer is on" once, and the list of tables and views; you are not thrown to the top |
| 77 | Open a table | "Rows of …", the table's caption with which rows are shown; column names with each cell as you move; "empty", "NULL" and cut values in words |
| 78 | "Next rows", "Previous rows" | Which rows are now shown; you are on the caption |
| 79 | "Turn off and remove the account", then cancel | What is removed, before the button; you are back on the button |
| 80 | Redis, if you have one: "Show keys", open a key | How many, or "No key matches."; the key's type and size; its elements as a table |

## Also

| # | Do this | You should hear |
|---|---|---|
| 81 | Zoom to 400%, or use 320 px width, on any page above | Nothing needs scrolling in two directions, except a table's or the terminal's own area |

## Results

| Combination | Part | Tester | Date | Result | Notes |
|---|---|---|---|---|---|
| A | 1 to 16 | | | PENDING | |
| B | 1 to 16 | | | PENDING | |
| C | 1 to 16 | | | PENDING | |
| D | 1 to 16 | | | PENDING | |
