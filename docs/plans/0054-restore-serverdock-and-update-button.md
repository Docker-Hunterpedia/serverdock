# Plan 0054 — Restore ServerDock, and the update button (Phase 3A: A7 and A8)

**Status:** APPROVED with required changes (security and systems reviews), folded into part A below. The maintainer answered questions 1 to 3 with the recommendations. Part A is being built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md). **Builds on:** [ADR 0023](../decisions/0023-state-archives-off-site.md), [ADR 0052](../decisions/0052-two-factor-at-sign-in-counts-for-the-session.md), `docs/architecture.md` (state backups, self-update). **Screens:** `settings/backups/restore`, `UpdateDialog` and the top bar of the approved preview.

The two parts share no code that is written here. Part B is smaller and can ship first.

## Goal

- **A7:** an administrator restores ServerDock's own state from S3, from this server or from an uploaded file, in the browser. They try it first, see what would change, restore with a code and a typed name, and can go back for 7 days.
- **A8:** when a new version is out, administrators see "Update" in the top bar. The dialog says what is new, shows the real steps and says honestly what failed.

Roadmap: Phase 3A, A7 and A8.

## Out of scope

- Restoring app data, volumes or databases. They have their own backups.
- Restoring one project or one app out of a state archive.
- Restoring during first-run setup. On a new server: create the administrator, then upload the backup.
- Finding backups in a bucket that this ServerDock did not record (D3).
- Carrying the version that runs today into the restored state (D6, question 1).
- Updating the agents of connected servers from the update dialog. Updating by itself. Choosing a version. Downgrade by button.
- API tokens, MCP and webhooks for any change in this plan.

## What exists

| What | Where | What matters here |
|---|---|---|
| Archive format | `internal/statebackup/{archive,format,key}.go` | Encrypted for a passphrase. The server keeps only the public key, so **every restore needs the passphrase**. Version and schema are inside the encrypted part |
| Try | `statebackup.Rehearse` | Works in `DATA/tmp`, never touches live data, runs beside the server |
| Restore | `statebackup.Restore`, `cmd/serverdock/statecmd.go` (`stateRestore`) | Console only, service stopped. No journal: a kill in the middle is repaired by running it again |
| What a restore changes in the copy | `prepareRestored` | Ends sessions, API tokens, queued jobs; raises id counters; holds Cloudflare changes and public ports; deletes database access from outside; removes previews; puts some template apps into maintenance |
| After the next start | `deploy.HoldRestored`, `services.confirm_restored` | A stopped app is not started until it is confirmed |
| Orphan rule | `internal/deploy/resync.go` (`orphans`, `removeOrphanNetworks`), `static.go` (`sweepSites`), `deploylog.go` (`Sweep`) | **Removes every container whose deploy the database does not call live** (D6) |
| Copies in storage | `cmd/serverdock/offsite.go`, `meta.state_backup_remote`, `backup.OpenOffsite` | At most 32 recorded copies with size and SHA-256. The storage interface has no "list" |
| Self-update | `cmd/serverdock/selfupdate.go` (`updater.run`), `internal/update` | Signed manifest, snapshot, trial of 3 starts, rollback |
| Update actions | `internal/housekeeping/actions.go`: `system.maintenance`, `system.update_check`, `system.update` | The Updates page uses them |
| Root helper | `internal/hostjob` | **Not needed.** The service owns every file of a restore, and systemd starts it again |

## Part A — Restore ServerDock

### D1. All slow and doubtful work is done before the restart

The running server prepares a complete new state in `DATA/restore/new/`. The restart only moves files. So nearly every failure happens while nothing has changed.

| # | Step on the screen | What happens |
|---|---|---|
| 1 | Checking the backup | The file's SHA-256 is still the one that was tried |
| 2 | Waiting for running jobs | Scheduler paused, `quiesce` as the self-update does (10 minutes, else stop with the job's name). Then the write gate closes |
| 3 | Preparing the restored state | `Extract`, `quick_check`, key files (D4), `currentCerts` against the live database, `prepareRestored`, then **migrate the copy**, `RaiseNewIDs`, the replaced keys into `keys/retired`, the audit row, the list of apps that would open (D4) computed again, every folder of `new/` synced |
| 4 | Restarting ServerDock | Journal written and synced, clean exit 0. systemd starts it again |

Before step 2: the code and the typed name are checked, an **alert** goes out through the channels of the state being replaced (who, source, time of the backup; at most 10 seconds; a failed delivery is recorded and does not stop the restore), and the free space step 3 needs is checked (before the scheduler is paused).

**Refused before anything is prepared** when `cfg.supervised` is false (nothing would start ServerDock again); the page shows the console command. The try stays allowed.

`currentCerts` tells "cannot be compared" (other authority or install id, unchecked mark, none there) from "**read failed**". In the server the second fails `Stage` with "Nothing was changed"; the console keeps today's behaviour. Both copies that are migrated (`new/` and the scratch copy of the try) set `SkipPreMigrateBackup`; no `-wal` may be left in `new/` after closing. The id counters are raised to at least the live database's `sqlite_sequence` too (the console does the same when it can read it).
| 5 | Checking | The start places the files (D2) and runs the trial |

A failure in 1 to 3 deletes `new/`, opens the gate, resumes the scheduler: "Nothing was changed", with the reason. `DATA/tmp` is not used, because every start empties it.

`Restore` is split into `Stage` and `Place`. The console command calls both, so there is one code path. *To be proven (S1): `currentCerts` reads correctly while the server has the database open.*

### D2. Journal, placing and trial

`DATA/restore/journal.json` (0600, atomic write and folder sync): format, id, kind (`restore`, `back`), phase, attempts, source label, the backup's time and version, who asked, the kept folder's name, **the previous kept folder and its date** (until this one is `done`), **the list of items per side** (`keys`, `pki`, database, `-wal`: what the old side has and what the new side has), start and end time, error code. No secret. An unreadable journal or one of a newer format stops the start with exit 78; it is never treated as "none".

`restore.Boot` runs after `update.Boot` and **before** `store.OpenWith`, under `store.Lock`.

| Phase | Next start does |
|---|---|
| none, `done`, `returned` | Delete everything in `DATA/restore/` except the journal (also after a kill while preparing a second restore). Never a kept folder |
| `staged` | Merges a `-wal` of the old database into it (open and close once). If that fails: delete `new/`, `returned`, nothing was moved. Then sets `placing` and places |
| `placing` | Goes on where it stopped, **by the journal's list, not by what is found**: an item the old side has must be in the kept folder; one the new side has must be in DATA; any other must be absent from DATA. The database is last, by hard link and `store.RestoreSnapshot`. An item that is in neither place is an error: `returning` |
| `trial` | Adds one attempt. **The second failed start** goes to `returning` (two tries, three starts) |
| `returning` | Puts the kept items back byte for byte, database last (and a kept `-wal` after it), removes items the old side did not have, then `returned`. The normal start goes on with the old state |

- **During the trial** ServerDock does nothing in Docker, on connected servers or at Cloudflare, and accepts no writes: it waits on `trialDone`, as in the update trial.
- **The end of the trial** is: the READY checks pass, the journal says `done` and is synced, then the gate opens, then `trialDone` closes. If `done` cannot be written, nothing opens and the start counts as a failed try. (The update trial has the same flaw; it is fixed separately, not copied.)
- A start that would **refuse** (exit 78, which systemd does not repeat) sets `returning` and exits 75 instead while in a trial.
- A start that hangs before READY is ended by the unit's `TimeoutStartSec=120s` and counts as failed. *To be proven (S2) with real systemd.*
- Placing that cannot go on (disk error) sets `returning`. If that fails too, ServerDock stops, exit 78, and prints the kept folder and the console command. Nothing is deleted.
- **The console and the journal.** `state restore` and `state back` write the same journal. They take over an unfinished one under `store.Lock`, keep the **original** kept folder and end at `done`, without a trial (as today). They keep the guards of `state restore` (`refusedInHostShell`, `refuseRootOnForeignData`, the lock, a confirming word). Every other console command that opens or replaces the database or the program (`admin`, `serverdock upgrade`, and the rest) refuses while the journal is unfinished and names the two that help.
- A kept folder's name read from the journal must be exactly `pre-restore-<time>`, a real directory in `DATA/backups` and not a link, before anything is moved or deleted.
- **The job's result.** The generic pass for interrupted jobs skips `state_restore`; it is settled from the journal, as the update job is from `update.json`. A queued job whose try is no longer in memory ends as "try again", with nothing changed.
- **One at a time.** The restore is a system job of a new kind, `state_restore`, and joins `hostOpTx` with update, host job and host update. It is refused during an adoption, a master re-key, an unfinished `update.json`, or a waiting firewall change (`checks.HostChangeArmed`). An update is refused while the journal is unfinished. The job's payload holds only the try's id.

### D3. Where the backup comes from

| Source | How | Limits |
|---|---|---|
| **Storage** (S3, SFTP or a folder) | The copies recorded in `meta.state_backup_remote`, read with `OpenOffsite` and `GetObject`, checked against the recorded size and SHA-256 | Copies in a storage that is no longer the chosen one are listed but cannot be picked |
| **This server** | `statebackup.List`: the newest 7 | The browser sends a name from the list, never a path |
| **Upload** | `state.upload_begin` (size) gives an id; `PUT /api/v1/state-archive/{id}` streams to `DATA/restore/in/` | 512 MiB, one at a time, 30 minutes, 60 s without data ends it, bound to the session |

- On a new server nothing is recorded. The guide says: download the file from your storage, then upload it.
- The upload route is separate from `uploads.go`, which rewrites source archives. It copies its pacing and owner checks. `capBodies` gets this exact pattern only.
- Fetched and uploaded files are deleted after one hour, after a finished restore and at every start.
- Free space is checked before a fetch, an upload and the try: the file, plus `spaceFor`, plus 64 MiB.

### D4. Try it first

`state.restore_try` starts one run in memory. It is not a job: the passphrase must not reach the database. A restart forgets it and the page says "try again".

1. **Fetching the backup** (only from storage).
2. **Checking it can be read:** `Rehearse`: passphrase, integrity, audit chain, a migration on a scratch copy.
3. **Comparing it with today:** a new callback in `RehearseConfig` gets the migrated scratch copy. The same queries run on it and on the live database, matched by id **and** creation time.

| Result | Shown as |
|---|---|
| Counts: projects, apps, domains, people | "What would change" |
| Apps, projects and servers added since | "Not in this backup" (D6) |
| Apps **deployed since** | "Not reachable until you deploy them again" (D6) |
| Apps deleted since | "Come back, stopped". Their data is not in this backup |
| Who can sign in; people removed since who come back; roles that differ | Named, with a warning |
| People whose **password, authenticator, passkeys or recovery codes differ** | Named (names only). The console's sentence about webhook secrets, site logins, git and registry credentials is always shown |
| Servers that would be **revoked**, and those that **cannot be checked** | Named |
| Apps whose protection becomes weaker and would be **open to everyone** or to more: limited to only these, only through Cloudflare, a site login, or an allowed list that becomes wider | Named; restoring needs its own tick. Computed again in step 3 of D1 with the gate closed: an app that was not shown stops the restore with "Nothing was changed, try again" |
| Panel address or panel IP list differ | Named: "You sign in at …" |
| Always | Everyone signs in again, API tokens end, public ports wait for a confirm, database access from outside closes, previews are removed, some template apps go into maintenance |
| The backup is from another installation | Said first. This ServerDock's apps keep running, but it no longer sees them |

**Refused, with the reason:** wrong passphrase, damaged file, made by a newer ServerDock ("update first"), a key setting above 64 MiB (`kdf` of the header; up to 256 MiB is allowed by the format, which the service's memory limit does not carry), key files that `secretbox.Recover` does not call row 1 (console only: `rekey-master --resume`), too little space.

The result is kept 30 minutes for the session that asked. Names only, no values. Five wrong passphrases in 15 minutes, **counted for the whole server and also from `state.restore`**, stop further tries for that time.

The passphrase stays in the page and is sent twice: for the try and for the restore. It goes into `sd:"secret"` fields, is never logged, audited or stored, and is not kept after use (it is a Go string, so its bytes cannot be cleared). It waits in memory for up to 10 minutes while running jobs end.

### D5. Restore and go back

**Restore** needs a successful try of the same file by the same session, **a new one-time code** (`ownCode`, not the 5-minute recent code: a restore outlives the session), the typed name and, when the list is not empty, the tick for open apps. The name is the panel's domain, or the server's name when there is none.

**What it was before** is kept in `DATA/backups/pre-restore-<utc>/`, as the console command does today.

- **No restore or go-back deletes a kept folder younger than 7 days.** Each folder made from the browser gets its own 7 days in the existing daily housekeeping. No new timer. If space is short, the restore is refused instead. After a finished "go back" both folders keep their 7 days.
- Before housekeeping deletes a kept folder, the rows of its `audit_log` are written to one 0600 file in `DATA/backups/` that is not deleted by itself. If that fails, the folder stays.
- The page offers the newest only. `serverdock state back` lists them all and takes a name.
- The replaced keys are also copied to `keys/retired` (step 3 of D1), where they stay and go into later archives. The 7 days are not about removing old keys.
- Only folders made from the browser are deleted. Those of the console command stay, as today.
- `state.restore_recorded` holds the audit head and row count of the **replaced** database too, not only those of the archive.

**Go back** first runs step 3 of D4 on the kept database (no passphrase) and shows the result: the servers it will revoke, the apps that will not run until deployed again (deployed again, removed or deleted since the restore), the template apps that go into maintenance, the Cloudflare hold, the closed database access and the cancelled jobs, and the tick for open apps. Then it copies the kept folder into `DATA/restore/new/` and takes the same path from step 2 of D1 on, `prepareRestored` included. A new code and the typed name, as for the restore. After it the page offers no second "go back".

**So going back is not "exactly as before"**, and the dialog says it with the list above: everyone signs in again, API tokens stay ended, public ports wait for a confirm, previews are gone, and what was changed since the restore is lost. Only the automatic return after a failed trial is exact.

**Locked out after a restore** (old password, old panel address): `sudo serverdock state back` does the same with the service stopped. It is printed in the guide and on the last screen before the restart.

### D6. Apps after a restore: nothing is removed until a person decides

Today the first pass after a restore would **remove the containers** of every app that was added or deployed since the backup. The screen promises the opposite, and going back would find them gone. New rule:

- `prepareRestored` writes `meta.restore_outside`: the raised counters of `deploys`, `services` and `projects`. Only containers, folders, logs and networks with ids up to these marks are spared. The counters are also raised to at least the replaced database's, so nothing made before the restore is above a mark.
- A container (deploy id up to the mark, not of the service's active deploy) is **outside** when its deploy has no row, **or has a row that never committed and the active deploy has no running container**. The second case is an app whose deploy was under way when the backup was made. A committed deploy that is not active stays a normal orphan. Once the service has an active deploy above the mark (it was deployed again), everything older is a normal orphan.
- An outside container is not an orphan. `orphans` skips it and reports "another version is there", so no second version is started, and `services.restart` is refused. `removeOrphanNetworks`, the removal in `sweepSites`, and `DeployLogs.Sweep` leave what is up to the marks and has no row.
- The rule is the same on connected servers, and for the console command.
- The mark stays. It matches only old ids, costs one read per pass, and normal orphans of new deploys go as today.

| App | What is true after a restore |
|---|---|
| Same version as in the backup | Runs and stays reachable |
| Deployed since (or while the backup was made) | The newer container runs on. **Its domain does not reach it**, because the restored state names another version. "Deploy again" replaces it |
| Added since | Runs on, without domain, page or updates. Listed as "Runs outside ServerDock" with "Remove" |
| Static site deployed since | Published again from the backup's version, if its image is still there |
| Deleted since | Listed, stopped |

**Two versions never write to one volume.** "Deploy again" is a normal deploy by hand, which already ends the restore hold. It is allowed although the interrupted-jobs pass may have set `versions_kept`. When the app has a volume or is stop-first, the runner **stops** (does not remove) the outside containers after the pull or build and before the first start (a command before the deploy counts). They are removed only after the commit. When the deploy fails, they are started again, after the candidate is confirmed gone. What was stopped is written down first, so a kill in the middle is repaired by the next resync. An app with an outside container cannot be moved until it is deployed again.

"Remove" takes away the containers of one unknown app (a service id without a row) through `reconciler.remove_container`; the server checks for each that it is of this installation, up to the mark and without a row. Volumes stay.

### D7. The page

1. **Where is the backup:** Storage / This server / Upload a file.
2. **Which backup:** time and size. The passphrase field for **every** source.
3. **Try it first**, then the result, then "Restore…".

While it runs the page asks once a second. When the server goes away it asks `/healthz`. Then:

| Answer after the restart | The page says |
|---|---|
| The session still works, phase `returned` | "The restore did not finish. ServerDock is as it was before." with the reason |
| The session is gone | "ServerDock is back. Sign in to see the result." It does **not** say "restored": it cannot know |
| No answer for 5 minutes | "ServerDock does not answer yet", with the console command to look |

After sign-in, administrators see a notice on every page until they close it: the result, and "Check your apps", which leads to the restore page. That page shows the list of D6, ports and Cloudflare changes that wait, and "Go back".

### D8. Data model and actions

**No migration.** One journal file, `meta` keys (`restore_outside`, `restore_stopped:<service>`).

| Action | Who | Notes |
|---|---|---|
| `state.restore_sources`, `state.restore_status` | administrator, session | Lists, the try's result, the journal, outside apps |
| `state.upload_begin` | administrator, session, `Sensitive` | |
| `state.restore_try` | administrator, session, `Sensitive` | No code, as on the approved screen: it changes nothing |
| `state.restore`, `state.restore_back` | administrator, session, **own one-time code**, typed name | Pinned as `destroy` in `pinned.go` |
| `state.outside_remove` | administrator, session, typed name | Takes a service id. Destructive, no code |

No API token, MCP, webhook or member. The upload route is session only and checks the administrator role again (`putUpload`, which it copies, also takes tokens). The audit entry is written before each change, with source, backup time and who. The restored database gets `state.restore_recorded`; after an automatic return the old one gets `state.restore_returned`. All are added to `held.go` and the pin tests; the route to `routematrix_test.go`.

## Part B — The update button

### D9. When the button shows

The shell reads `system.maintenance` once when it loads, for administrators only. No timer. "Update" shows when `update.newer` is true. The daily check stays the only one that asks the internet; if it is switched off, the button shows only what a check by hand found. When this install cannot update itself (`self_update` false), the dialog shows the reason and the command instead of "Update now".

The top bar and Settings › Updates use **one dialog**, loaded only when it is opened. It keeps every warning the Updates page has today: open terminals, waiting for jobs, and that a rollback discards what was changed during the trial.

### D10. What is new

The signed manifest cannot carry text: older installs refuse an unknown line. So a release gets one more signed file, as the agent manifest is one:

- `serverdock-news.txt` and `.sig`: a header line of its own, the version, then at most 6 lines of at most 200 plain characters. `reltool` makes it from the "What you get" part of the changelog.
- Fetched by the check when a newer version was found. At most 4 KB, signature checked with the same keys, version must match. Stored in `meta`, shown as text, never as HTML.
- Missing, wrong or old: no list, only "Release notes". The update does not depend on it.

*To be proven (U1): v0.2.0 finds and installs a release that has the two extra files.*

### D11. The real steps

`updater` keeps its current step in memory and `system.maintenance` answers it as `job.step`. Nothing is added to `update.json`: an older version must be able to read it after a rollback.

| On the screen | What it is |
|---|---|
| Checking the signature | Manifest, keys, version |
| Downloading | Download, SHA-256, self-check of the program |
| Waiting for running jobs | Only when there are some; at most 10 minutes |
| Backing up | Snapshot of the database |
| Restarting | Exit and start |
| Checking | The trial, until READY |

The dialog asks every 2 seconds while it is open. The session survives an update, so it can compare versions and read `last` afterwards. It says "done" only when the running version is the new one **and** the trial has ended.

### D12. Honest failure

| What happened | Text |
|---|---|
| Stopped before the program was changed | "The update did not start. Nothing was changed." and the reason |
| Put off, because jobs were running | "Not updated: <job> was still running. Try again later." |
| The new version failed its trial | "0.3.0 did not start properly. 0.2.0 is back. Changes made in ServerDock during the try were discarded. Your apps were not touched." |
| No answer for 5 minutes | "ServerDock does not answer yet." and the command to look |

`system.update` is unchanged: administrator, session only, no code (ADR 0052), no token or MCP.

### D13. As built (U1, U2; after the security and systems reviews)

- The news file holds its header line, the version and 1 to 6 lines of printable ASCII. `reltool news` takes the list under **What you get.** in the changelog, or else the sentences of that paragraph, and fails when they do not fit. A section without the part has no news file, so a release candidate still builds. No release fails to update without it.
- The update trial had the flaw of the systems review's change 1: when `done` could not be written, the gate opened anyway. Fixed for the update: nothing opens and the start counts as a failed try. The full disk (systems review of the code, change 1): the update sets 4 MB aside in `DATA/update.reserve`, given up in parts when a write of `update.json` finds no space; `MarkDone` removes the snapshot when `done` does not fit, and a trial without its snapshot counts as passed; a start on a full disk waits and exits 1, never 78. Second systems review: the wait also covers the database open and what comes after it, and is 10 minutes 10 seconds, longer than the start-limit window. It cannot cover an older version that has no such wait, nor free space used up to the last block of the part ext4 keeps for root (the reserve does not help there; waiting does). Measured with systemd on a full ext4 image (internal/e2e/scenarios_update_test.go): nothing serves while the disk is full; a full disk of 12 minutes uses two tries, so the next start goes back, also from a good version.

  Decision (third systems review): every try counts. **Kept on purpose:** going back frees the trial's database, so the old version can run on a disk that stays full (tried on a full ext4 image); not counting would wait without end, and a limit for it needs a new field in `update.json` that v0.2.0 refuses. The cost is one update to repeat.
- The step `jobs` is also where a put-off for a running adoption stops.
- The shell's read of `system.maintenance` shares the request of a page that is already asking, so a load still asks once.
- "v0.2.0 updates to a release with the two extra files" was proven with the code of the v0.2.0 commit and a throwaway key.

## The approved screens: what cannot be true

| On the screen | Fact | Smallest change |
|---|---|---|
| "ServerDock 0.2.0, 4.2 MB" in the list | The version is inside the encrypted part | Time and size; version after the try |
| Passphrase only for uploads | Every backup needs it | The field for every source |
| "S3 storage" | It may be SFTP or a folder | The storage's own name |
| "26 December, before the update" | Update snapshots are deleted and are not archives | Remove the entry |
| "Your apps keep running, and their files and databases are not changed" | Apps deployed since lose their domain; see D4's last lines | "Containers keep running and their data is not changed. Apps deployed after this backup are not reachable until you deploy them again: …" |
| "Saving how it is now" as a first step | It happens during the start | Steps of D1 |
| Go back without a typed name | It replaces the whole state | Typed name, like the restore |
| "Go back to before the restore" | Not exact (D5) | The dialog lists what does not return |
| "Away for about a minute", "about 10 seconds" | Not measured | "Usually under a minute", replaced by what S7 and U2 measure |
| "ServerDock is restored" at the end of the steps | The session ends with the restore | D7 |
| "The agent on web1 is being updated" | The update does not start it | "Connected servers keep working. Update their agents on the Servers page." Only when there are some |
| One failure text for updates | Three different cases | D12 |
| Close is off while it runs | It traps keyboard users, and closing stops nothing | Close works: "This goes on when you close the window" |

## Security notes and threats

New: one upload route, a file format read in the running server, a passphrase in a request, a way to replace the whole state from the browser.

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | Stolen session restores an old or a prepared backup and gets its own administrators | A new one-time code, typed name, passphrase, an alert through the channels of the replaced state, audit in both states, the replaced audit log kept | A prepared upload has the attacker's own passphrase. An administrator with a code is already root through Docker |
| T2 | Passphrase leaks | Memory only; `secret` fields; not in job, log, audit, error or journal; a test searches the data folder and the logs for it | It is in the server's memory for the try |
| T3 | Guessing the passphrase | argon2id, 5 tries in 15 minutes, administrators only | |
| T4 | A file that eats memory or disk | Key setting capped at 64 MiB, size and space checks, entry limit of `Extract`, one run at a time | |
| T5 | A prepared database file in the archive | The whole file is authenticated before it is written, integrity check, opened read only first, migration on a copy | Whoever knows the passphrase can put anything in. Guide: "Restore only a backup you made" |
| T6 | Removed people, old passwords and old limits come back | Named in the try; a tick for apps that become open; everyone signs in again | A person removed since can sign in again until removed again |
| T7 | Old keys stay on the disk | Folder 0700, deleted after 7 days; the copies in `keys/retired` stay | They were on this disk before |
| T8 | Path tricks | Names from the server's list, ids for uploads, no path in any input | |
| T9 | False "what is new" text | Signature, version match, printable ASCII only, caps | |

## Failure modes

| What happens | Result |
|---|---|
| Storage does not answer, file changed or cut | The try fails and names it. Nothing changed |
| Disk full while preparing | `new/` is deleted. Nothing changed |
| Killed or power lost while preparing | Next start deletes `new/`. Nothing changed |
| Killed at any point while placing | Next start finishes placing |
| The restored state does not start | Two tries, then the old state returns by itself |
| `done` cannot be written at the end of the trial | Nothing opens; the start counts as a failed try |
| Killed while returning | Next start finishes returning |
| systemd gives up (5 starts in 10 minutes) | A failed restore needs 3: two tries and the return. Another restart just before could use up the fifth. Then the console says so, and `systemctl reset-failed` and a start finish the return. *To be proven (S2) with real systemd* |
| Docker is down after the restore | The restore is done; apps show "unknown", as today |
| A connected server was renewed or added since | Revoked or unknown, as with the console command; the page names it: enrol it again |

## Footprint budget

- **Idle RAM and CPU: 0.** No timer, goroutine or cache. The shell makes one request more per load, for administrators.
- **Peak:** 64 MiB for the key plus small buffers, during a try and a restore only. Memory is given back afterwards. The service's limits are 256 MB (soft) and 384 MB. *Measured in S4 on 1 GB; if it touches the soft limit, the key step moves to a child process.*
- **Disk:** during a restore about 3.5 times the archive plus the old database; then the kept folder for 7 days.
- **Size:** program under +40 KB gzip, page JavaScript under +12 KB gzip and loaded only on its page. First load under +0.5 KB: it is close to its 50 KB ceiling, so only the button is in the shell. No new dependency.

## Steps

Each is one implementer session.

| Step | Content | Done when |
|---|---|---|
| **U1** (M) | Step reporting in `updater`; news file in `reltool`, `release.yml`, `RELEASING.md`; fetch and check | Unit tests for every refusal; a v0.2.0 program updates to a release with the extra files |
| **U2** (M) | One dialog, top bar button, phone menu, Settings › Updates uses it; D12; guide "Update ServerDock" with pictures and Guide link | Browser tests of each row of D11 and D12; sizes; time away measured |
| **S3** (M, **first**) | The outside rule in the reconciler, sweeps, "deploy again" order, `state.outside_remove`, counters raised past the live ones | Each row of D6 with real Docker, also the deploy under way at backup time; a failing "Deploy again" leaves the outside container running; go back finds every container that nobody replaced or removed since |
| **S1** (M) | `Stage` and `Place`, journal, return; `state restore` uses them | Kill test at every step of placing and returning ends in the old or the new state, never a mix; also an archive without `pki`, a live state without `pki`, a live `-wal`; a second restore keeps the first state. Old console tests pass |
| **S2** (M) | `restore.Boot`, trial, `done` before the gate, refusals of D2, refusal in a trial, 7-day deletion with the audit file, `state back`, console commands against an unfinished journal | A state that cannot start returns by itself, with real systemd; a failing write of `done` opens nothing |
| **S4** (M) | Try: storage and local sources, comparison, limits, memory | Each row of D4 and each refusal; peak memory measured |
| **S5** (S) | Upload route | Size, pace, owner, cut upload; only this path is free of the 64 KiB limit |
| **S6** (M) | `state_restore` job, restore, go back, status, audit, pins | Full round: backup, change, restore, go back |
| **S7** (M) | Restore page, dialogs, notice after sign-in; guide "Restore ServerDock" (renews `docs/guides/restore-from-s3.md`), website data, pictures, Guide link, `docs/security.md`, `architecture.md`, `install.md`, ADR (next free number; changes ADR 0023 point 13) | Screens with the changes above; keyboard, 390 px, 200% text, dark mode |
| **S8** (S) | Real systems | The manual list passes |

Order: U1, U2 at any time. S3 → S1 → S2 → S4 → S5 → S6 → S7 → S8. **S6 must not ship without S3.** Review together: U1 and U2; S1 to S3 (the risky ones); S4 to S6; S7 and S8.

## Review changes (part A)

| Review change | Where solved |
|---|---|
| Sec 1: a second restore must not destroy the original state | D5: no kept folder younger than 7 days is deleted; `state back` lists them; S1 test |
| Sec 2: the try names every protection that comes back weaker | D4 table (credentials, servers, "limited"), D1 step 3 computes again |
| Sec 3: go back needs the comparison and the tick | D5 "Go back" |
| Sec 4: a restore is seen and keeps the audit trail | D1 (alert), D5 (`state.restore_recorded`, audit file) |
| Sec 5: a failed read of the live database stops the restore | D1 (`currentCerts`) |
| Sec should 1 to 5 | D5 (own code), D4 (passphrase), D2 (console guards, folder name), D5 and T7 (old keys), D6, D8, D10 (bounds) |
| Sys 1: `done` before anything opens | D2 end of the trial, failure modes, S2 |
| Sys 2: a deploy under way at backup time | D6 "outside", S3 |
| Sys 3: stop, not remove, before "Deploy again" | D6, S3 |
| Sys 4: never a mix (items per side, `-wal`, folder sync) | D1 step 3, D2 journal and phases, S1 |
| Sys 5: second restore and leftovers | D2 phases and journal, D5 |
| Sys 6: console commands and an unfinished journal | D2 "The console and the journal", S2 |
| Sys 7: go back says all it changes | D5 "Go back", S3 done-when |
| Sys 8: refuse when nothing starts it again | D1 |
| Sys should 1 to 4 | D6 and D1 (counters), D2 (two tries), D1 (disk), D2 (job result) |
| Sys should 5 (news file) | Part B; not changed here |

### Built differently in S3, S1 and S2

| Point | As built | Why |
|---|---|---|
| Outside rule, second case | "the active deploy has no **running** container" | The safer reading: a stopped one does not serve |
| After a new deploy of the service | Older containers are ordinary orphans | The person decided |
| Marks | Deploys, services and projects | Networks and folders are keyed by the last two |
| Stopped for a deploy | The ids are in `meta restore_stopped:<service>`; a resync starts them with `reconciler.start_outside` (system action, console and server only) | A kill between stop and commit |
| `state.outside_remove` | Takes `{id, name}` | The typed name of D8 |
| Code | `internal/restore` (boot, expiry) on top of `internal/statebackup` (journal, staging, placing, kept states) | Boot is small and runs before the store |
| `state back` with an unfinished journal | Returns the replaced state at once; a journal that cannot be read is renamed to `journal.json.unreadable` and a kept state is chosen | The console takes over |
| `state.restore_recorded` | Written by `Stage` into the prepared database, with the head and row count of the replaced log. No longer a console action |
| Full disk | A 1 MiB reserve in `DATA/restore/`, given up when the journal cannot be written |
| 7 days | A file `made-by-dashboard` in the kept folder holds the date; a folder without it is never deleted. Deleted by the daily housekeeping run, whatever tasks are on. The audit rows go to `DATA/backups/audit-<folder>.jsonl` | No new task |

### Built differently in S4 to S7

| Point | As built | Why |
|---|---|---|
| `sudo serverdock state back` | `sudo -u serverdock serverdock state back`, everywhere it is printed | The console commands refuse root on the service's data |
| Fetched and uploaded files | Deleted by a one-time timer after an hour, and at every start | No periodic task |
| Audit before the change | The job writes `state.restore_started` (source, backup time, who) into the database that is replaced | The input of `state.restore` does not carry them |
| `state.restore` target | The typed name, which is also the confirmation header | The registry's confirm compares with the target |
| "Sign in to see the result" | The signed-out page says it, because the shell leaves the restore page at the first 401 | |
| Guide | `docs/guides/restore-from-s3.md` keeps its address | Links to it stay |
| Notice after sign-in | Closed per browser, by the journal's id | |

## Test plan

- **Unit:** journal cut, foreign, of a newer format; placing with and without `keys`, `pki`, `-wal`; no hard links; comparison (added, deleted, deployed, restricted, people, servers, other installation); key setting above the cap; wrong passphrase count; try of another session or another file refused; roles, tokens and MCP refused; restore against update, host job, adoption, firewall change; news file too long, wrong version, wrong signature, HTML in it; the passphrase is nowhere on disk or in the logs.
- **Integration, real Docker:** apps of each row of D6, on this server and a connected one; a database on a volume deployed since, then "Deploy again": never two at once; restore, go back, restore again; an archive of v0.1 and v0.2; storage as S3, SFTP and folder.
- **Real systemd:** broken state returns; power cut (kill of the machine) in each phase; start limit not reached.
- **Browser:** each source; result; refused; session gone; returned; notice; update from the top bar, on a phone, rolled back, without an answer.
- **Accessibility:** axe on page and dialogs; focus stays in the dialog; steps are announced once each, not at every question to the server.
- **Manual, 1 GB VPS:** try and restore beside running apps; peak memory; time away; idle memory as before.

**Only a person can test:** a restore on a new server with real DNS and certificates; passkeys after the panel's address changed; a real update between two published releases, signed with the real keys; reading the texts under stress: does somebody understand what they lose?

## Reviews required

`reviewer` (plan and each group), `security` (D3 to D5, D8, D10, threats), `systems` (D1, D2, D6, failure modes), `accessibility` (U2, S7), `footprint` (U2, S4, S7).

## Questions for the maintainer

1. **Apps deployed after the backup are not reachable until they are deployed again (D6).** Recommended: accept it for the first version, name them before the restore, and give each a "Deploy again" button. The other way, carrying today's versions into the restored state, mixes two databases and their keys, and is a plan of its own.
2. **One more signed file per release for "what is new" (D10).** Recommended: yes. It is signed in the same session as the others. Without it the dialog shows only a link to the release notes.
3. **Going back asks for the typed name too (D5).** The approved screen does not. Recommended: yes, because it discards everything done since the restore.

### Restore tests

A damaged or incomplete archive never touches the live data, and a download or an upload that failed or was cut off is never told as a success. The live database, its log, the keys and the certificates are compared by checksum before and after.

| Case | Test |
|---|---|
| A byte changed at the start, in the middle, at the end; cut short; cut in half; empty; another file (a web page); bytes added: the practice run fails, nothing can be confirmed, the console's preparing fails | `TestADamagedArchiveNeverTouchesTheLiveData` (`internal/restore`) |
| The same damage between the practice run and the job: the job fails with "Nothing was changed" and does not restart | the same test |
| Wrong passphrase | the same test; at the confirmation `TestThePassphraseLimitAtTheConfirmation` |
| Changed chunk, cut chunk, changed header, appended bytes, at the archive format | `TestTamperedArchivesAreRefused` (`internal/statebackup`) |
| A copy from storage ends early, fails in the middle or after the last byte, is longer, is an error page with status 200 (also one of the right length), is empty; no file is left | `TestADownloadThatFailsIsNotASuccess` |
| An upload ends early, fails in the middle, is longer, is empty; the right length with the wrong bytes | `TestAnUploadThatFailsIsNotASuccess` |
| The page: a 200 answer that is not ServerDock's, a cut connection, a failed practice run | `web/e2e/restore.spec.ts` |
