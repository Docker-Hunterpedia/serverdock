# Plan 0057 — Load data: a dump into a database, files into a volume (Phase 3B: B3)

**Status:** revision 4, approved. All changes asked for by `systems` and `security` are in (see [Review changes](#review-changes)). Revision 3 added what the lab showed ([research 11](../research/11-move-proof.md), E2): see [What the lab changed](#what-the-lab-changed). Being built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), B3. **Used by:** [plan 0056](0056-guest-install-and-check-step.md), D11. **Does not need B0.** It is useful without a move.
**Needs:** Stop and Start ([plan 0052](0052-stop-and-start.md), S1 and S2) for steps L3 and L3b only.
**Decisions:** [ADR 0055](../decisions/0055-moving-in-beside-the-old-panel.md) point 7. **Screens:** none in the approved preview; see [Screens](#screens).

"To be proven (L…)" marks what was not tried yet, and the step that tries it. "Tried" means the security review ran it in containers of postgres 17.6, mysql 8.4.6 and mongo 8.0.40.

## Goal

An administrator takes a dump file from anywhere and loads it into a managed database. Or takes an archive of files and puts it into an app's volume. Both from the browser, both with a way back, and a failure never leaves a guess about what is in there now.

Roadmap: Phase 3B, item B3.

## Out of scope

- MariaDB and libSQL: they are not managed databases here. Their data comes as files into a volume (part 2), with the same version.
- ClickHouse dumps from elsewhere. ServerDock's own backups of it restore as today.
- `pg_dumpall`, dumps of several databases, users and roles, physical backups (`pg_basebackup`, Percona).
- Loading straight from another server's database, from a URL, from S3 or from a folder of the server.
- Adding files to what a volume holds. A load always gives a **new** volume.
- `zip` and `rar`. Every current system has `tar`.
- Going on with an upload that broke off. Files over 20 GB. Apps on another server.
- Loading by API token, by the command line tool or by an AI client.
- Any change to how ServerDock restores its own backups.

## What exists

| Part | Where | What it gives |
|---|---|---|
| Restore into a live database | `internal/backup/restore.go` `runRestore` | the frame: lock, version, backup first, `HoldDatabase`, `Replacing`, `needs_attention` |
| The programs for each engine | `internal/backup/dump.go` `dumpSpec` | Postgres, MySQL, Redis, MongoDB, ClickHouse |
| Sending data into a program | `internal/agentops/backupops.go` `restoreInto`, `checkedReader` | runs as the image's default user (root), and quotes the program's error text |
| Stopping when the disk gets full | `internal/agentops/restoretest.go` `watchDisk` | used by restore tests, not by `restoreInto` |
| Turning outside access off | the row in `port_forwards` with `mode <> 'plain'` is deleted | lasts over a restart. `HoldDatabase` is only a counter in memory |
| Which apps use a database | `projects.links` (`internal/deploy/links.go`) | from the variables; some can be "unread" |
| New volume from an archive, checked entry by entry | `internal/agentops/volumein.go` `volumeIn`, `putTar`, `NewVolumeTar`; `internal/volumes/restore.go` | needs the size and number of entries before |
| Using the new volume, and going back | `volumes.switch`, `spare_volumes`, `volumes.remove_kept` | the old volume is kept |
| Being told that a session was revoked | `auth.Store.OnRevoked` | one function, set in `server.go` |
| Receiving a large body | `internal/uploads/uploads.go`, `internal/api/uploads.go` (`paced`) | the pattern. Its limits (100 MB) and its use (builds) do not fit |

What is missing: a way in for a large file, reading foreign formats, and the two buttons.

## Design

### D1. The way in: one upload at a time, onto the disk first

`loads.begin` gives an id for one app and one person. `PUT /api/v1/loads/{id}` takes the body.

- The file goes to `DATA/loads/<id>`, 0600, in a 0700 folder. It is written as it arrives, 256 KiB in memory. It is a secret path: never in a state backup or a support bundle.
- **Why the disk first?** The file is read once completely before anything is changed: format, version, other databases, the end of the file. A broken upload then costs nothing.
- Limits: 20 GB; 60 s without a byte; 6 hours; **one upload or load in the whole install**. Each write keeps 1 GiB free on the disk.
- The id belongs to the session and ends when the session ends. It is checked before the body is read, and again when it is complete.
- **Room for the upload, asked before anything is written** (`loads.begin` and again at the `PUT`): the file's size on the disk of the upload folder, and at least what loading it takes on Docker's disk (the file's size, three times that for a database, as the unpacked size is not known yet), and 1 GiB that stays free. The two are added up only when both are one disk. The refusal gives the needed and the free space for each disk. An app on another server: only the upload folder is asked here.
- **When the file is deleted:**
  - when its load ended, well or not;
  - at once when the first reading refuses it, at `loads.cancel`, and when its session is revoked (`OnRevoked`);
  - after 1 hour without use. One `time.AfterFunc` does this. It is armed only while an unused file exists, so the idle cost stays 0;
  - at every start of ServerDock the whole folder is emptied, files without a row too. Only a file whose load is tried again stays (D6).
- The browser sends the file with progress and "Cancel". Closing the page ends the upload, and the page says so before.
- After the upload, SHA-256 and size are shown, so that a person can compare.

Unpacked data goes only through a stream, never onto the disk a second time. The first reading counts what comes out of gzip, with a limit of 100 GB, and refuses a ratio of over 200 to 1.

### D2. Which dumps are taken

The first bytes decide, not the name. gzip around it is taken for all.

| Engine | Taken | How it is loaded | Refused, with what to do instead |
|---|---|---|---|
| Postgres | custom format (`pg_dump -Fc`), and SQL text | `pg_restore --no-owner --no-privileges --exit-on-error --single-transaction`; `psql -X -v ON_ERROR_STOP=1 --single-transaction`. Both as the image's user `postgres`, not root | `pg_dumpall`; tar and folder format; a newer major version than the database |
| MySQL | SQL text of **one** database | `mysql -uroot --binary-mode <db>` | dumps of several databases |
| Redis | an RDB file | stop, put the file, start | AOF, a newer RDB version, a wrong checksum at its end |
| MongoDB | `mongodump --archive` | `mongorestore --archive --nsInclude=<source>.* --nsFrom=<source>.* --nsTo=<db>.*` | a folder of BSON files |

**No program runs as root because of a dump.** Text for `psql` can run commands (`\!`). Tried: as the user `postgres` it gets no more than `COPY … FROM PROGRAM` gives anyway. `mysql --binary-mode` refuses `\!` and `system`. Tried too. The exec gets a `User` field for this; the program sets it, no input does.

**The first reading of Postgres text** follows `COPY … FROM stdin` blocks up to `\.`, and looks at the start of each other line:

- `CREATE DATABASE`, `DROP DATABASE`, `ALTER DATABASE`, `\connect` or `\c `: refused, "make the dump without `-C`".
- Any other line that starts with `\`, except `\.`, `\restrict` and `\unrestrict`: refused, "make the dump with `-Fc`". A text value can look like this in a dump made with `--inserts`. It is then refused too, which is the safe side.
- `\restrict`: newer `pg_dump` versions write it, and older `psql` versions do not know it. If the database's `psql` is older: "make the dump with `-Fc`". Which patch versions is to be proven (L2b).

**The first reading of MySQL text:**

- The two lines that `mysqldump --databases` writes, `CREATE DATABASE … ;` and ``USE `x`;``, are left out while loading if there is one name only. Two names: refused.
- Any **other** line that starts with `USE`, `CREATE DATABASE`, `DROP DATABASE` or `ALTER DATABASE`, in any case, with or without a semicolon, or inside `/*! … */`: refused, with the line number.
- **MariaDB:** the header `-- MariaDB dump` gives a warning before the button. The first line of current versions, `/*!999999\- enable the sandbox mode */`, is left out while loading: the `mysql` program stops at it. If the dump does not load, the answer names MariaDB and the way through a volume.
- This filter helps honest dumps. It is **no** promise that nothing is written beside: a name like `` `other`.t `` needs no `USE`. What was written beside is looked for after the load (D4).

**MongoDB source name.** It is read from the head of the archive and comes from a stranger's file. Only `[A-Za-z0-9_-]{1,63}` is accepted, because `*`, `$` and `\` mean something in these options. `admin`, `config` and `local` are never offered. If the archive holds several, the person chooses one. `--nsInclude` is always there. Tried: without it other databases are written and the archive's users are created; with it neither happened.

**Is the file whole?** `pg_dump` text ends with `-- PostgreSQL database dump complete`, `mysqldump` text with `-- Dump completed`. A text with that tool's header and without its end is refused: "The end of this dump is missing". A text without such a header gets the warning "ServerDock cannot tell whether this file is complete". RDB files have a checksum at the end. Custom format and MongoDB archives are checked by their own programs while loading.

`DEFINER` users and roles that do not exist here are named in a warning after the first reading.

### D3. The order for a database

The job `database_load`, under the app's lock, with a time of its own: 13 hours (`BackupJobTimeoutS`). That is meant for the backup and the load together.

**What is shared with a restore is the frame only:** lock, backup first, hold, `Replacing`, `needs_attention`, release. How the database is emptied and which command runs belong to the source. `runRestore` keeps its commands byte for byte, and a test pins them. Today a cut Postgres restore rolls back and the old data stays; that must not get worse. The load has its own op, `database_load_in`; `restoreInto` is not changed.

1. Read the file once more and compare its SHA-256.
2. **Is the database empty?** Nothing outside the system schemas, in **any** schema: Postgres no table, view, sequence, function, type or large object; MySQL no table, view, routine or event; MongoDB no collection; Redis 0 keys in every numbered database. A question that fails or takes too long means **not empty**.
3. **Not empty:** a backup first, as before a restore. No backup target, or the backup fails: refused, nothing changed. **Empty:** no backup is needed. So a first load works before S3 is set up.
4. **Room.** Known unpacked size (text, RDB): three times that. Custom format and MongoDB archives are often compressed inside, so the page says "size not known" and five times the file must be free. Plus 1 GiB, asked of the disk that holds Docker's data, before anything is written; the refusal gives the needed and the free space. The dialog says when the size is not known. For a volume the unpacked size is counted from the archive (and 4 KiB for each entry) and asked the same way before a volume is made. Then, as the second guard, **every** load runs under `watchDisk`, which stops it when less than 1 GiB or too few inodes are free.
5. Write down the accounts and databases of the server (D4).
6. **Last look.** The person who pressed is still an administrator. The database is still as empty as at the press: the action stores "was empty, no code asked", and a job that now finds something in it stops, "nothing was changed, please press again".
7. **Outside access goes off, and stays off.** The row in `port_forwards` is deleted and the closed port confirmed. No job turns it on again (D4).
8. Load, by engine:
   - **Postgres, beside the old data.** Connected to `template1` (a registered database can be called `postgres`):
     - `CREATE DATABASE <db>_sdload TEMPLATE template0` with the owner, encoding and locale of the old one. A database of that name that is not from a load of ours: refused.
     - Load into it, with progress by bytes read. Check it (step 9). The apps go on with the old data meanwhile. The dialog says: "What your apps write while this runs is not in the new data."
     - Then the exchange: the old one takes no new connections, the open ones are ended, and **both renames are one transaction** (`<db>` to `<db>_sdold`, `<db>_sdload` to `<db>`). If the lock is not there within 10 s: open the old one again, three tries. That a rename works inside a transaction is to be proven (L2). If not, D6 also settles a stop between the two.
     - Drop `<db>_sdold` last.
     - Refused before all this: a replication slot, a subscription or a prepared transaction in the old database, because they stop the rename. Settings made with `ALTER DATABASE … SET` are named before the button; they are not carried over.
   - **MySQL and MongoDB, in place.** First the job stops the apps that use the database (below). Then `DROP DATABASE` and `CREATE DATABASE` with the same character set; MongoDB `dropDatabase`. Then load.
     - **MySQL loads as `root` of the database**, never as the app's user: a view, routine or trigger that belongs to `root` is refused for the app's user (`ERROR 1227`, seen in the lab). This is the account inside MySQL. The program in the container still runs as the user `mysql` (D2).
   - **Redis.** The apps are stopped too. Then:
     1. Note whether `appendonly` is on now (`CONFIG GET appendonly`).
     2. Stop, put the file, start **with `appendonly no`**. A managed Redis always starts like that (`deploy.RedisCommand`). Started with `appendonly yes`, Redis ignores `dump.rdb`, has 0 keys and **gives no error** (seen in the lab).
     3. Wait until it has read the file. Ask again that `appendonly` is `no`. If not: the load failed.
     4. Count the keys (step 9).

     **It is not switched on again.** On a managed Redis somebody set it by hand, and any restart ends it anyway. Switching it on would write the whole data once more on a small server. If it was on, the page says: "The append-only file was switched on by hand. It is off now, as after every restart."
9. **Look again.** Tables, collections or keys are counted, **and the count decides**: nothing there although the file holds something is a failed load, never "done".
   - **Redis counts for us.** After the start: `INFO persistence`, `rdb_last_load_keys_loaded` and `rdb_last_load_keys_expired`, over all numbered databases (Redis 7.0 and newer). For 6.2: `INFO keyspace`, and "cannot tell" about expired keys. Never `DBSIZE`, which sees only one database.
   - From the RDB file only the header is read, up to the first database mark or the end mark. That says whether it holds anything. An unknown mark: "cannot tell". There is no parser for its keys.
   - The file holds something, loaded and expired are both 0: **failed**. Loaded 0, expired above 0: done, "All keys had expired".
   - The others: 0 tables or collections, and the first reading found some: failed. Where the first reading cannot look inside (a MongoDB archive with `--gzip`): done, with "ServerDock cannot tell whether everything arrived".
   - The app's own password still opens it and a wrong one does not (`databases.Deps.Open`). Accounts and databases are compared (D4).
   - **Then the stage `loaded` is written durably,** for Postgres after the exchange. No app is started before that write has succeeded. If it fails, the apps stay stopped and the row is settled again (D6).
10. Start the stopped apps, delete the file, write the activity entry.

**The apps that are stopped** (MySQL, MongoDB, Redis). An app that runs its migrations at start would make its tables between emptying and loading. So this is not an offer:

- Before "Load" is active, the dialog lists the apps of the project, and those of other projects on a shared network with this database. The ones from `projects.links`, and a pooler, are ticked. The person adds what is missing, or confirms "No other app uses it". Apps whose variables cannot be read are marked "not known".
- The job stops them with plan 0052's Stop, with the reason "a load of data", and writes each into the load's row **before** it stops it.
- Afterwards it starts exactly those again, also after a restart of ServerDock. An app that a person stopped in between stays stopped.
- **Exception:** when the load failed and the database is incomplete, they stay stopped. Started, they would write into half a database. The page has "Put back the backup from 14:02", which starts them afterwards, and "Start them anyway".

**A failed stream is never "whole".** `psql --single-transaction` commits when its input just ends. `mysql` has no transaction. So:

- With a dump program as the source, the reader gives `io.EOF` only after that program ended with exit code 0. Else it gives an error, as `checkedReader` does.
- After any error of the reader, the target counts as incomplete, whatever the exit code of the loading program was. Postgres then drops `<db>_sdload`.
- After an error or a cancel the job waits up to 60 s until the program in the container has ended. Postgres: its connections are ended (they carry the name `serverdock-load-<id>`). MySQL and MongoDB: the container is started anew.

**What the page says after a failure:**

| | |
|---|---|
| Postgres, before the exchange | "Nothing was changed. The data in shop/db is as it was." |
| It was empty before (Redis too: the new file is removed and it starts empty) | it is made empty again: "Nothing was loaded. The database is empty, as before" |
| MySQL, MongoDB, Redis, not empty before | "The database is incomplete", first button "Put back the backup from 14:02", and the known mark "restore interrupted" |

The first two sentences are used only if accounts and databases are the same as before. Else: "… but these were left behind: account `evil`". Tried: a `commit;` in the text ends the transaction, and what follows it stays.

**Error texts.** What the database says can quote rows. The new op never gives it on (`restoreInto` does so today for a live database; the load must not inherit it). The page gets a fixed sentence and the line number of SQL text. A table's name is shown only if it has a strict form **and** is one of the names of the first reading.

### D4. Accounts, and access from outside

A dump can bring its own account. Tried: `create role … superuser login password …` loads like everything else, and all of today's checks pass afterwards.

- Before and after the load ServerDock lists the accounts that can sign in, with their rights, and the databases: Postgres `pg_roles`, `pg_database`; MySQL `mysql.user`, the schemas; MongoDB `admin.system.users`, the databases; Redis `ACL LIST`. Password hashes are compared inside the container as a digest; they never leave it.
- New, changed and missing ones are named in the result, and so are databases beside this one that are new.
- If the dump changed the password of the app's own account, ServerDock sets the saved one again, over stdin, and names it. The load counts as failed.
- **Only an administrator opens access from outside again**, with today's button and its checks. The page beside it lists the accounts, says which came with the load, and fills in the earlier port and addresses.
- The page says this honestly: a dump that ran as the database's superuser can hide from this list. That is why the port stays closed until a person opens it.

### D5. The order for a volume

1. First reading of the archive: `tar` or `tar.gz`, through `NewVolumeTar`. It counts entries and bytes and refuses what a volume copy refuses today: devices, names that leave the folder, hard links out of it. Limits as for volume copies: 100 GB, 5 million entries.
2. The page then shows what was found: the first 20 names, size, number, and two choices.
   - **"All files are inside `uploads/`. Leave that folder out."** Offered only when there is exactly one top folder. On by default.
   - **Owner of the files.** "Like the volume now (1000:1000)", or "As in the archive". The first is the default when the volume has one owner for everything it holds: an archive made on a laptop has that laptop's user numbers, and the app could not write.
   - Both are applied **before** the stream reaches `volume_in`. So the agent's own check judges the final names. Targets of hard links lose the folder as well.
3. A row in `spare_volumes` with the reason `load`, a new volume beside the one in use, filled by `volume_in`, read back and compared. The app keeps running.
4. **"Switch to it"** is today's button and job. The old volume is kept, and the way back is the known one.

So a load of files can never damage what the app has now.

- **One waiting load or restore for each volume**, not one of each. The unique index `spare_volumes_one_restore`, `settleDeadRestores` and the count in `restorable` name `restore` only; all three take both reasons. The switch's own check (`volumes/switch.go`) as well. `reason` has no check constraint, so the table is not rebuilt, only the index.
- **The volume of a managed database is refused:** "Load a dump instead".
- For a database that is an ordinary app (MariaDB) this is the way in: an archive of the stopped data folder, the same version, owner "as in the archive". The page says so when the volume belongs to such an image.

### D6. A stop in the middle

At the start, before any deploy job, each row in `running` is settled. **First, unless `loaded` is written, what is left of the load is ended:** Postgres the connections of the load; MySQL and MongoDB restart the container; Redis is stopped or not, as found. Then:

| What the row says | What is done | What the page says |
|---|---|---|
| **`loaded` is written** (this row is looked at first, for every engine) | forward only: for Postgres `<db>_sdold` is dropped if it is still there; the apps in `stopped_json` that do not run yet are started; done. **Nothing is ever emptied**: the apps may have written already | the result of the load |
| Nothing was emptied yet | nothing | "Nothing was changed" |
| Postgres, `<db>` and `<db>_sdload` exist | open the old one again if it was closed, drop `<db>_sdload` | "Nothing was changed" |
| Postgres, `<db>` and `<db>_sdold` exist | the exchange was done: check, then drop `<db>_sdold` | the result of the check |
| Postgres, `<db>_sdold` exists, `<db>` does not | rename it back | "Nothing was changed" |
| Others, was empty before | a job empties it, and is tried again until it works | "Nothing was loaded. The database is empty, as before" |
| Others, was not empty | mark "restore interrupted", apps stay stopped | "The database is incomplete", and the backup's button |

The sentences follow the rule on accounts of D3. The stopped apps follow the rule above.

### D6b. How the exchange and settling are built (after the security and systems reviews of the code)

Where this and D3 or D6 differ, this counts.

- **One mark for each load.** A Postgres database is a load's only with the comment `serverdock load <id>`. Nothing is dropped, renamed or counted by its name alone. `<db>_sdload` is made as `sdload_<id>`, marked, then renamed, so a kill leaves no unmarked one. The old database gets the mark inside the exchange's transaction. A database of those names without a mark of this load, or of an earlier load of this database that is over, refuses the upload and the load, and is named.
- **One durable stage before each step that cannot be repeated:** `stopping`, `closing`, `preparing`, `loading`, `exchanging`, then `loaded` or `cleared`. Also `stopped_json`, the backup's id and MySQL's character set.
- **Order for MySQL, MongoDB and Redis:** stop the apps, then back up, then change. The apps are down during the backup.
- **One place settles every end**, for a job that failed and for a start of ServerDock: by the stage and, for Postgres, by which marked names exist. The exchange was done only at `exchanging` with a marked `<db>_sdold` and no `<db>_sdload`. Postgres before the exchange is never `incomplete`. After a failed load Redis is always given an empty file and started, so the backup can be put back. MySQL's database is made again if it is missing.
- **The lock** is kept until the end is written. Only a stop of ServerDock ends the wait, not the job's cancel or time. A step has 5 minutes; a clean-up that fails is tried again for 15 minutes, then the load ends with the plain reason and the lock is free. Such a row is never emptied later.
- **The file** is deleted when the job ends in any way (`OnDone`), and by the start and the housekeeping. The file of a deleted app (its row goes with it) is deleted when the upload or load that has it ends, and at the latest by the housekeeping.
- **Search paths.** ServerDock's own questions to a Postgres database run with `search_path=pg_catalog`, so nothing a dump made runs in them. Only the session that reads the dump has `public`: hand-written SQL with names without a schema must load. This is safe because its target is always new and empty.
- **The dump session logs nothing** (`log_min_messages=fatal`, `log_statement=none` and the two related settings): errors quote rows, and the database's log is shown to members and AI clients. A hostile dump can set them back.
- **`<db>_sdload` has `CONNECTION LIMIT 0`** while it is filled, so only a superuser connects. The exchange gives the new database the old one's limit inside its transaction. Rights on the database itself (`GRANT`/`REVOKE … ON DATABASE`) are not carried over, and the result says so.
- **A state restore ends every load of the archive** as failed, without asking any database about it: the archive's loads are not this server's state.
- **While a load runs** its database is not opened to the outside, and ServerDock is not restored.
- The copy taken before a load that left the database incomplete is kept while the mark "restore interrupted" is there.

### D7. A source inside ServerDock

`backup.LoadInto(ctx, service, source, format, opts)` takes a reader. The upload is one source; a dump program in the old container is the other (plan 0056). With that source there is no file and no first reading, so step 1 is left out, and the load is good only when the dump program's exit code was 0, read before the result is written. All other steps stay, the look whether it is empty too. What such a program gives out is as untrusted as an upload.

## Data model

Migration, next free number:

- `loads(id, service_id, kind ('database','volume'), volume, name, bytes, sha256, format, findings_json, was_empty, code_asked, stage, stopped_json, outside_json, state ('waiting','arriving','ready','running','done','incomplete','failed'), error, job_id, pre_backup_id, created_by, session_id, created_at, finished_at)`. `stage` is written durably before each step from 7 on. `stopped_json` holds the apps the job stopped, `outside_json` the earlier port and addresses. `findings_json` holds names and numbers, no content. The newest 20 of an app are kept.
- The index `spare_volumes_one_restore` is made anew for `restore` and `load`.
- **Two fixed lists of jobs that write data** get `database_load` (and the first also `volume_load`): the busy check in `internal/jobs/datadeploy.go`, and `dataOnItsWay` in `internal/templates/password.go`. Without this a data deploy could run beside a load.

## Actions

| Action | Risk | Who |
|---|---|---|
| `loads.begin`, `loads.cancel` | sensitive | administrator, session |
| `loads.get` | read | administrator, session |
| `databases.load` | destructive, `Confirm` = `<project>/<service>` | administrator, session, **fresh code** unless the database is empty by D3 step 2 |
| `volumes.load` | mutate | administrator, session; nothing of the app changes |
| `volumes.switch` | as today | as today |
| `jobs.run_database_load`, `jobs.run_volume_load` | job only | as the person who queued it |

No API token, no member, no AI client. The route `PUT /api/v1/loads/{id}` takes a session with the CSRF header only. The route matrix pins it. `heldRules` and `previewRules` refuse both loads for held apps and previews.

## Screens

There is no approved mock for this. It is small and uses known parts, so the plan proposes two dialogs and no new page:

- **Database page, card Backups:** "Load a dump", beside "Restore". Steps in the dialog: choose the file; upload with progress; what was found ("Postgres, custom format, made by version 15, 312 tables, size not known") with the warnings of D2; which apps are stopped (not for Postgres); what happens ("Everything in shop/db is replaced. A backup is made first. Access from outside is turned off and stays off until you open it"); type the name.
- **Volume card:** "Load files". Choose; upload; what was found with the two choices; "Fill a new volume". Then the known row "New volume, ready" with "Switch to it".
- Progress and results stay on the page after the dialog is closed. Failures use the texts of D3. The result lists accounts and databases that are new.
- The file field has a label and works by keyboard; progress is announced at 25% steps, not at each change.

## Security notes

**A dump is a program.** SQL text can run commands in the database's container (`COPY … FROM PROGRAM`), and functions in it run later. The dialog says: "Load only a dump you trust. It can run commands inside this database's container." What limits it is that container. The dialog reads its real settings: databases that ServerDock made have no host folder and no-new-privileges; one taken over with `databases.register` may have neither, and then the dialog says that.

| # | Threat | Answer | What stays |
|---|---|---|---|
| 1 | A harmful dump | the words above; not root (D2); the container's limits | it can read and change this database, and reach what the container reaches |
| 2 | It brings an account or opens the database | outside access off in the database before the load and never on by itself; accounts and databases compared and named (D4) | **a superuser's dump can hide from the list.** Apps on the project's networks can still reach it |
| 3 | A stolen session replaces a database | typed name, fresh code, backup first, alert; "empty" is strict and looked at again right before (D3) | |
| 4 | The disk or memory is filled | limits before and while writing; `watchDisk` for every load; streaming; one at a time | 20 GB of disk for up to an hour |
| 5 | A hostile archive | the checked `tar` rewriting of `putTar` on the **final** names, never the bytes that came, never a running container | the app that reads the files later |
| 6 | Rows leak through an error, log or activity entry | fixed sentences; the entry has name, size and SHA-256 | the file's name, cleaned |
| 7 | Another person's upload is used | the id is bound to the session and to one app | |
| 8 | Slow uploads hold the panel | one at a time, stall and total limits, paced deadlines | |
| 9 | A customer's database lies on the disk in plain text | deleted by the rules of D1, an hour at most without use | during the upload and the load itself |
| 10 | The person lost the role while it waited | looked at again right before the change | |

## Failure modes

| What happens | What the person sees |
|---|---|
| Connection breaks during the upload | "The upload stopped at 40%. Nothing was changed." Start again |
| Wrong format, or the end is missing | what it is, if known, and the command that makes a right one |
| A newer version | "This dump is from Postgres 18, the database is 16. Upgrade first" with the link |
| No backup target, database not empty | "Set up a backup place first, or make a new database and load into that" |
| The disk gets full | "Stopped: only 1 GB is free on the server", and the sentence of D3 for this engine |
| ServerDock restarts during the upload | the upload is gone, nothing was changed |
| ServerDock restarts during the load | the table of D6 |
| The database runs out of memory | "The database was stopped by its memory limit (512 MB)", with the link to the limit |
| An app cannot be started again | its own card says "Failed to start" (plan 0052); the load is still "done" |
| Switch fails after a volume load | today's behaviour: back to the old volume by itself |

## Footprint budget

- Idle RAM and CPU: **0**. No goroutine, nothing in memory between requests. One single-shot timer, only while an unused file waits.
- While loading: under 8 MB in ServerDock. The database's own use is limited by its container. The page cache of a large upload counts in the unit's limit (`MemoryHigh=256M`, `MemoryMax=384M`), so L1 measures inside it.
- Program: ≤ 55 KB gzip, no new module (45 KB before the review; the account lists and the settling are new). The local op is not in the agent program for other servers.
- Panel JavaScript: ≤ 9 KB, loaded with the dialog.
- Disk: the file, for as long as its load takes. Postgres: old and new data side by side during a load.

## Steps

| Step | Content | Proof |
|---|---|---|
| L1 (M) | `loads` table, `internal/loads` (begin, receive, limits, all deletes of D1), the route | stall, too large, full disk, other session, revoked session, refused file, restart with a file without a row. The 1-hour delete without any further call. 5 GB file **under the unit's limits**: memory flat, the panel answers |
| L2 (M) | The shared frame; op `database_load_in` with `User` and `watchDisk`; "empty"; accounts (D4); outside access off; Postgres custom format beside the old data; the Postgres rows of D6 | real containers 14 to 18: over a full database with a client that reconnects in a loop; a database called `postgres`; data only in another schema, only large objects; full disk: stopped, `<db>_sdload` gone, other apps answer; kill at each point of the exchange; `runRestore`'s commands pinned; all restore tests unchanged |
| L2b (S) | Postgres text: first reading, `\restrict`, end of the file | `-C` dump, `pg_dumpall`, cut between two statements; hostile: `\!`, `commit;` with `create database`, a new superuser. Nothing runs as root, everything left behind is named, the port stays closed |
| L3 (M) | MySQL; stopping and starting apps (needs plan 0052 S1, S2) | an app that makes its tables at start; `--databases`; two databases; a **current** and an old MariaDB dump; all forms of `USE`; a view and a procedure of `root`; `` `other`.t ``; `\!`, `system`, `source`; a new account; the dump program killed at half; kill of ServerDock |
| L3b (M) | Redis and MongoDB | **`appendonly` switched on before the load: all keys are there afterwards, it is off, and the page says so**; a Redis that is forced to start with `appendonly yes` gives "failed", not "done"; keys only in database 3; a file whose keys all expired; an empty file; 6.2 and 7 or newer; empty before and failed: "Nothing was loaded"; a `--gzip` archive gives "cannot tell"; an archive with several databases and users; a source name with `*`; wrong RDB checksum; the dump program killed at half; kill of ServerDock |
| L4 (M) | `volumes.load`: first reading, top folder, owner, new volume, the index | odd owners, devices refused, 1 top folder and 2; `uploads//etc/x`, `uploads/../x`, a hard link to `uploads/a`; a load while a restore waits, and the other way round; a managed database refused; switch and back |
| L5 (S) | Actions, roles, code, the two job lists, activity entries | roles and tokens pinned; database filled between press and job; role lost while waiting; **a kill test for each row of D6; a kill between `loaded` and the first app start, and between two app starts, after an app has written: nothing is emptied; the write of `loaded` fails: no app starts** |
| L6 (M) | The two dialogs | browser tests with real files; axe; keyboard |
| L7 (S) | Guide, pictures, `features.md` (corrects "MySQL/MariaDB"), `security.md`, API docs | the site builds |

L1, L2, L2b and L4 can start now. L3 and L3b wait for plan 0052 S1 and S2, then L5, L6, L7. The stage `loaded` belongs to L3; L5 tests it. Plan 0056 needs L1 to L3; Redis there needs L3b.

## Test plan

- **Unit and fuzz:** format detection, gzip limits, both line readers, source names, archive reading on final names, top folder, owner choice, each row of D6.
- **Real Docker:** as in the steps. For each engine: dump with the official image, load, compare rows and count; load over a full database; fail in the middle and put the backup back.
- **Cut streams, each engine:** the source program is killed at half; the target never counts as loaded.
- **Hostile dumps stay as tests:** new account, `commit;`, `\!`, `system`, `source`, writing beside, an archive with users.
- **Sentinel:** a planted row appears in no log, answer, activity entry or database byte of ServerDock after a load that fails on that row.
- **Browser:** upload, cancel, wrong file, both flows to the end, 320 px, screen reader words for progress.
- **Manual, 1 GB server:** a 2 GB dump into Postgres while two apps run. Free memory, time, and the apps answer. Then a 1 GB archive into a volume.

## Guide

`docs/guides/loading-data.md`: the commands that make a good dump for each engine, from a server, from Docker and from a hosted database; loading it; which apps are stopped; opening access from outside again and what the list of accounts means; files into a volume; MariaDB through its volume; what is replaced and how to go back; only trusted dumps. With pictures, in `site/src/data/guides.ts`, and a Guide link in both dialogs.

## Reviews required

`reviewer` (each step); `security` (L1, L2, L2b, L3, L3b, L4); `systems` (L2, L3, L5: the frame, the exchange, D6); `accessibility` (L6); `footprint` (L1, L2).

## Only a person can test

- A real dump of their own, of many GB, over a home connection.
- Dumps of hosted databases, with extensions and roles of that provider.

## What the lab changed

[Research 11](../research/11-move-proof.md), E2, tried the loads by hand with dumps of a real Dokploy.

| Seen | In this plan | In the code of the branch `wip/loaddata` (read on 2026-12-29, not run) |
|---|---|---|
| Postgres with `pg_restore`, MongoDB with `mongorestore`: everything arrives | as planned | there |
| MySQL: objects of `root` need `root` | D3 step 8 | **there**: it loads with `-uroot`, and names other owners in a warning |
| Redis with `appendonly yes`: 0 keys, no error | D3 steps 8 and 9 | **half there.** It asks before the load and refuses when `appendonly` is on, so this case cannot pass silently. **To change:** remove the refusal (`info.Blocked` in `internal/agentops/loadin.go`) and keep the check for `no` after the start; judge the count, because today 0 keys is "done" too; ask Redis as in step 9 in place of `DBSIZE` |
| Found by reading, no lab: a crash after a good load could empty the database | D3 step 9, D6 first row | **to change:** `internal/backup/load.go` only logs a warning when `loaded` cannot be written, and starts the apps all the same |

**Found while building:** `mongodump --archive --gzip` compresses the whole archive, so the first reading can look inside it. A gzipped MongoDB archive is therefore judged like any other (collections in the list and none afterwards: failed), not "cannot tell". "Cannot tell" stays for a file whose start has a mark that is not known.

**Not tested anywhere yet:** arm64; cgroup v2, which the lab did not have, so "stopped by its memory limit" is to be tried there (L2); a reboot of a whole machine during a load; MariaDB text into MySQL; the two counters of `INFO persistence` (read in the source of Redis, tried in L3b).

## Review changes

| Review change | Where solved |
|---|---|
| systems 1: apps stay connected to an emptied database | D3 step 8 (Postgres beside, exchange), "The apps that are stopped"; L2, L3 |
| systems 2: a restore must not get weaker | D3, "What is shared"; own op; pinned in L2 |
| systems 3: a cut stream counts as whole | D3, "A failed stream is never whole"; D7; cut tests for each engine |
| systems 4: Postgres text that names a database | D2, first reading of Postgres text; L2b |
| systems 5: current MariaDB dumps | D2, MariaDB; L3 |
| systems 6: unpacked size not known, disk full | D3 step 4, `watchDisk`; L2 |
| systems 7: settling for each case | D6; kill tests in L2, L3, L3b, L5 |
| systems should 1: index and two functions name `restore` only | D5 |
| systems should 2: volume of a managed database | D5 |
| systems should 3: memory under the unit's limits | Footprint; L1 |
| systems should 4: 13 hours | D3, first sentence |
| systems should 5: Postgres and MySQL first | L2 and L3, then L3b |
| security R1: a dump brings an account, the port opens again | D3 steps 5, 7, 9; D4; threat 2; L2b |
| security R2: commands as root | D2, "No program runs as root"; the dialog reads the real settings; L2b, L3 |
| security R3: MongoDB without `--nsInclude` | D2, MongoDB source name; L3b |
| security R4: MySQL writes beside | D2, first reading of MySQL text, no promise; D4 names it; L3 |
| security R5: "empty" is not defined | D3 steps 2 and 6; L2, L5 |
| security R6: the file stays for months | D1, "When the file is deleted"; L1 |
| security should 1 to 4 | D5 step 2; D7; D3 "Error texts"; D3 step 6 |
| Found while revising: two fixed lists of data jobs | Data model; L5 |
| systems on revision 3, 1: `appendonly` is not switched on again | D3 step 8; L3b |
| systems on revision 3, 2: Redis counts, no RDB parser | D3 step 9; L3b |
| systems on revision 3, 3: a crash after a good load | D3 step 9, D6 first row; L3, L5 |
| systems on revision 3, optional 1; "cannot tell" | D3, "What the page says after a failure"; step 9 |

**Where two changes met,** the simpler safe form was taken:

- Systems wants "nothing was changed" after a failed Postgres load. Security showed that accounts and databases can stay behind. The sentence is used only when the lists are equal.
- Systems wants the stopped apps started again in every case. After an incomplete load they stay stopped, because they would write into half a database.
- "No timer" and "delete after one hour": one single-shot timer, armed only while a file waits.

## Questions for the maintainer

1. **The two dialogs have no approved mock.** Recommendation: build them as described, and show pictures before L6 is merged. Both reviews call this safe; no step before L6 waits for it.
