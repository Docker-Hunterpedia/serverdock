# Screen-reader checklist: the pages of Phase 2 (plans 0039 to 0047)

**Result: PENDING (maintainer). A row is done only with a tester's name and a date.** Write down what was really said when it differs.

Nobody has run this checklist. The automated checks do not replace a real screen reader. You do not need to know the code.

## Before you start

**The four combinations.** **A** NVDA with Firefox (Windows), **B** VoiceOver with Safari (macOS), **C** VoiceOver with Safari (iPhone), **D** TalkBack with Chrome (Android). Use the keyboard on A and B, the screen reader's swipes and double taps on C and D.

**What you need.** A test panel you may break, never a real one. Sign in as an administrator. Have: one app `shop/api` that is deployed and running, one PostgreSQL database `shop/db`, a second project, and one invited member. For the phone rows the panel needs a domain with a certificate that the phone trusts.

- **No Windows PC:** skip combination A and write "not run" in its rows of "Results". B, C and D are the ones to do.
- **Mac:** in Safari, Settings, Advanced, switch on "Press Tab to highlight each item on a webpage". Without it Tab skips links and buttons. On a laptop keyboard, Shift+F6 is Fn+Shift+F6.
- **iPhone and Android** have no Escape and no Tab key. Where a row says Escape, use "Cancel" (for the environment menu, double-tap its button again). Where a row says Tab, swipe right.
- **Environments:** give `shop` a second environment `staging` that has the app `api`, and a third, `dev`, without it (button "Environment", "New environment"; then delete the app `api` in `dev`).
- **Data:** open Services, `shop`, `db`, "Terminal" and paste this one line. It makes a table with 60 rows:

  ```sh
  psql -U app -d app -c "CREATE TABLE notes (id serial PRIMARY KEY, note text); INSERT INTO notes (note) SELECT 'row ' || g FROM generate_series(1,60) g; UPDATE notes SET note = NULL WHERE id = 1; UPDATE notes SET note = '' WHERE id = 2; UPDATE notes SET note = repeat('long ', 300) WHERE id = 3;"
  ```

- **Redis** (only for the Redis row): in the terminal of a Redis database, paste

  ```sh
  redis-cli -a "$REDIS_PASSWORD" --no-auth-warning SET greeting hello; redis-cli -a "$REDIS_PASSWORD" --no-auth-warning HSET user name ada
  ```

- **Adopting:** on the test server start one container that ServerDock does not manage: `docker run -d --name old-web nginx`.
- **The last row removes the server `web-1`.** Do it last.

**If time is short,** do these 12 rows first: 27, 29, 30, 32, 34, 46, 47, 52, 54, 58, 72, 75.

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

## Part 5: settings for builds, registries and alerts

| # | Do this | You should hear |
|---|---|---|
| 23 | Settings, Registries: "Add registry" with a wrong host | The field, that it is invalid, and why |
| 24 | Settings, Builds | The parts "GitHub App", "Git tokens", "Build limits", each field with its name and unit |
| 25 | Settings, Notifications: add a channel, "Send test" | The fields; whether the test arrived, as one sentence |

## Part 6: the terminal of an app

Open the app `shop/api`, then "Terminal". On C and D there may be no keyboard: use the buttons above the terminal.

| # | Do this | You should hear |
|---|---|---|
| 26 | Read the page before opening | What the shell is, what is recorded, how long it stays |
| 27 | "Open terminal", give the code if asked | "Terminal open in shop/api. Shift+F6 moves between the terminal and its buttons." Then you are in the terminal |
| 28 | Press Shift+F6 (A, B) (C and D: swipe back to the buttons above the terminal) | The button "Easier for screen readers", not pressed |
| 29 | Press it, then Shift+F6 (C and D: swipe back to the buttons above the terminal) | "pressed", then "In the terminal. Shift+F6 leaves it." |
| 30 | Type `ls` and Enter | The names, readable line by line with the reader's own keys |
| 31 | Shift+F6, then move through the buttons (C and D: swipe back to the buttons above the terminal) | Esc, Tab, Ctrl-C, Left arrow, Up arrow, Down arrow, Right arrow, End terminal; then the link "Skip the terminal", which takes you past it |
| 32 | Copy two lines, paste them into the terminal (A and B only) | A dialog that asks to paste 2 lines into shop/api, with the lines. Escape: nothing was run, you are back in the terminal |
| 33 | Wait without typing until the warning (once, on one device: it takes most of 15 minutes without typing) | That the terminal ends soon, said once, without you moving there |
| 34 | "End terminal", confirm | The dialog's question; then "The terminal ended. You ended the terminal." You are on the heading "The terminal ended" |
| 35 | Open the terminal of the database `db` | Before it opens and while it is open: that PostgreSQL usually restarts if a program is still running. The same sentence in the "End terminal" question |

## Part 7: the shell on the server

Turn it on first, at the server itself (see the guide `docs/guides/server-shell.md`).

| # | Do this | You should hear |
|---|---|---|
| 36 | Servers, this server, the card "Shell on the server" | What it is, the two fields and the button "Open shell" |
| 37 | Type a wrong server name and Enter; then a wrong code and Enter | Each time the error, at once, also when you are already in the field |
| 38 | Open it, work, end it | As in rows 27 to 34, with the server's name |
| 39 | Read the list of open terminals; "End" on one | For each: who, where, since when. That it was ended, and you are not thrown to the top |

## Part 8: AI clients and their requests

| # | Do this | You should hear |
|---|---|---|
| 40 | Settings, Security, API tokens: "Create a token…" | The dialog "Create a token", the fields, the choices of access, and the boxes about logs and changes with what each means |
| 41 | Tick the log box and create without choosing a project | What is missing; you are taken to the message, and its link leads to the field |
| 42 | Create a good token, "Copy token", "I have copied it" | "Copy it now"; "Token copied."; you are back on the page |
| 43 | Change requests: open one, "Approve…", then cancel; then "Reject" | Who asks, what would run, and a mark in words when the client has read logs. What happened after each |

## Part 9: the phone app and notifications (C and D first)

| # | Do this | You should hear |
|---|---|---|
| 44 | Add the panel to the Home Screen (iPhone: Safari, Share, "Add to Home Screen"), open it from there and sign in. Android: Chrome menu, "Add to Home screen" or "Install app" | The same pages; the menu opens and closes and says so |
| 45 | Settings, Devices | "This device", then "Your devices" |
| 46 | Give the device a name, tick "Show app names in the messages", "Switch on", answer the system's question | "Switching on…", then "This device gets your alerts now." The box says whether it is ticked |
| 47 | "Send a test" | One sentence: accepted by the push service, or why not. The message arrives and is read by the system |
| 48 | Open the message | The panel opens on the Overview, where what needs attention is listed |
| 49 | "Remove", then confirm | The question with the device's name; then that it was removed; you are on "Your devices" |
| 50 | Turn the network off and open the app | The heading "The panel cannot be reached", that your apps may well be up, and the link "Try again" |

## Part 10: updates

| # | Do this | You should hear |
|---|---|---|
| 51 | Settings, Updates, when a newer version is offered: "Update to …", then cancel | What happens during the update, and how many terminals it ends, before the button |

## Part 11: environments menu

| # | Do this | You should hear |
|---|---|---|
| 52 | Open the app `shop/api`, then the button "Environment" under the heading | "Environment production, of api", collapsed; opened, a list, where production says that it is the default and the current one |
| 53 | Move through the list, close it (Escape, or the button again), open it and choose `staging` | For `dev`, "No app api here: opens its list of services". After closing you are on the button. After choosing `staging` you are on the same app there |
| 54 | Project, "Environments" page, "Delete an environment": start deleting `dev`, then "Cancel" | Which environment and what is lost, before anything is deleted. You are back on the button |

## Part 12: moving an app

| # | Do this | You should hear |
|---|---|---|
| 55 | App, Settings, "Move to another server…" (shown only with a second server) | The page "Move shop/api", the group "What to do", the field "Server" |
| 56 | "Show the plan" without a server | "Choose a server"; you are on the field |
| 57 | Choose `web-1`, "Show the plan" | "Blocks the move" if anything does; what goes along, what stays behind and the outage, under headings you can jump between; the boxes to tick |
| 58 | "Move the app…", type a wrong name, then type `shop/api` and confirm; give the code if asked. This really moves the test app | The dialog's name and what happens; a wrong name is said at the field; that the move started |
| 59 | On the move's page, press "Refresh". A small app moves in seconds: if it is already finished, write "finished too fast" and go on | The state in a word and a sentence, the step, and the outage so far. While the move runs the page reads itself again: your place stays and the page is not read out each time |
| 60 | "Stop the move…" while it can still be stopped, then cancel. A small app moves in seconds: if it is already finished, write "finished too fast" and go on | The question before anything is stopped; you are back on the button |
| 61 | After a finished move, "Show what going back would do" | What blocks it, what to know before, and the boxes to tick, before "Go back…" |
| 62 | Servers, then the link "Moves of apps" | For each: move or copy, its number, from and to, the state in a word |

## Part 13: Docker on a connected server, removing a server

| # | Do this | You should hear |
|---|---|---|
| 63 | Docker, choose `web-1` in "Server", read down the page, then open "Images" | The sentence about the mode; where it applies, "Clean up: not offered from the panel on web-1 in this mode" |

## Part 14: previews

| # | Do this | You should hear |
|---|---|---|
| 64 | Services, open the project, "Previews"; press "Set up previews" if it is shown | The fields "Repository", "Git host", "Server"; the box for forks and bots with what it means |
| 65 | Choose GitLab or Gitea (GitHub shows no secret). Save, then tick "I have saved the secret" and press "Hide the secret" | "Save it at your git host now.", the address and the secret's field; "Secret hidden. It cannot be shown again." after you hide it |
| 66 | The list: "Approve" on a fork's commit, then cancel. Only with a second server kept for previews and a pull request from a fork; otherwise write "not run" | The dialog "Approve this commit", what its code can reach, then the code field. You are back on the button |
| 67 | "Refresh", "Rebuild", then "Remove" and cancel | Each button says which pull request it is for; what happened after each |

## Part 15: certificates of the internal CA and your own authority

| # | Do this | You should hear |
|---|---|---|
| 68 | Settings, Certificates: "Make an internal CA…"; enter a name and the zone `corp.internal`, "Make the CA", give the code | What it means before it is made; the fields for name and zones; that the CA was made |
| 69 | Then read the card of the CA | Its name, the root's fingerprint, "Download the root certificate", "How to trust it on a device" as a section that opens |
| 70 | "Replace this CA…", type a wrong name, "Replace the CA", then "Cancel" | The field "Type … to confirm", that it is invalid, and why. "Cancel" leaves everything as it was |
| 71 | App, Domains, a domain's "Certificate" page. Use a domain that ends in `corp.internal` | The group "Where the certificate for … comes from", each choice with its explanation |

## Part 16: adopting and the data explorer

| # | Do this | You should hear |
|---|---|---|
| 72 | Docker, "Adopt running containers", tick `old-web`, "Check what would happen", answer the questions, press "Adopt …", then "Cancel" | What blocks it, per container; the dialog names the containers it stops and asks you to type the project's name |
| 73 | Databases, `db`, "Data": read the page while it is off | "The data explorer is off", what turning it on adds, the button |
| 74 | "Turn on the data explorer", give the code | "Turning it on…", then "The data explorer is on" (hearing it twice is fine: the message and the heading); you are not thrown to the top. The tables are listed below |
| 75 | Open `public.notes`. On A and B move in the table with the table keys (on the Mac, Control+Option+arrows) | "Rows 1 to 50"; column names with each cell; "no value (NULL)", "empty text", "cut"; the long value is a group called "Long value" |
| 76 | "Next rows", "Previous rows" | Which rows are now shown; you are on the caption. "Previous rows" on the first page and "Next rows" on the last are said as unavailable; that is correct |
| 77 | "Turn off and remove the account", then cancel | What is removed, before the button; you are back on the button |
| 78 | Redis, if you have one: "Show keys", open a key | How many, or "No key matches."; the key's type and size; its elements as a table (a plain text value is read as text) |

## Also

| # | Do this | You should hear |
|---|---|---|
| 79 | B only (A if you have it): zoom to 400% on Services, a move's plan, the data table and Certificates. Phones are covered by the automated checks at 320 px | Nothing needs scrolling in two directions, except a table's or the terminal's own area |
| 80 | Servers, `web-1`, "Revoke", confirm; then "Remove", type a wrong name, then "Cancel". Do this row last of all | What stays on the machine; "Type web-1 exactly as shown" |

## Results

| Combination | Part | Tester | Date | Result | Notes |
|---|---|---|---|---|---|
| A | 1 to 16 | | | PENDING | |
| B | 1 to 16 | | | PENDING | |
| C | 1 to 16 | | | PENDING | |
| D | 1 to 16 | | | PENDING | |
