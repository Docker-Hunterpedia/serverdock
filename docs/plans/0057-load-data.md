# Plan 0057 — Load data: a dump into a database, files into a volume (Phase 3B: B3)

**Status:** DRAFT, for review. Nothing built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), B3. **Used by:** [plan 0056](0056-guest-install-and-check-step.md), D11. **Does not need B0.** It is useful without a move.
**Decisions:** [ADR 0055](../decisions/0055-moving-in-beside-the-old-panel.md) point 7. **Screens:** none in the approved preview; see [Screens](#screens).

"To be proven (L…)" marks what was not tried yet, and the step that tries it.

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

## What exists

| Part | Where | What it gives |
|---|---|---|
| Restore into a live database | `internal/backup/restore.go` `runRestore` | the order: lock, version, backup first, `HoldDatabase`, `Replacing`, load, `needs_attention` |
| Load into another database | `CopyInto`, `agentops.PostgresEmptyLoadCmd` | without owners and rights of the source |
| The programs for each engine | `internal/backup/dump.go` `dumpSpec` | Postgres, MySQL, Redis, MongoDB, ClickHouse |
| Sending data into the container's program | `internal/agentops/backupops.go` `restoreInto`, `checkedReader`, `pacedReader` | stdin of a program, limits, stall |
| New volume from an archive, checked entry by entry | `internal/agentops/volumein.go` `volumeIn`, `putTar`, `NewVolumeTar`; `internal/volumes/restore.go` | needs the size and number of entries before |
| Using the new volume, and going back | `volumes.switch`, `spare_volumes`, `volumes.remove_kept` | the old volume is kept |
| Receiving a large body | `internal/uploads/uploads.go`, `internal/api/uploads.go` (`paced`) | the pattern. Its limits (100 MB) and its use (builds) do not fit |

What is missing: a way in for a large file, reading foreign formats, and the two buttons.

## Design

### D1. The way in: one upload at a time, onto the disk first

`loads.begin` gives an id for one app and one person. `PUT /api/v1/loads/{id}` takes the body.

- The file goes to `DATA/loads/<id>`, 0600, in a 0700 folder. It is written as it arrives, 256 KiB in memory. It is a secret path: never in a state backup or a support bundle.
- **Why the disk first?** The file is read once completely before anything is changed: format, size when unpacked, version, other databases. A broken upload then costs nothing. Streaming into the database would empty it before knowing whether the file is good.
- Limits: 20 GB; 60 s without a byte; 6 hours; **one upload or load in the whole install**. Each write keeps 1 GiB free on the disk.
- The id belongs to the session and ends when the session ends. It is checked before the body is read, and again when it is complete.
- The file is deleted when its load ended, well or not. An upload that is not used is deleted after 1 hour by the next call, or at the start. There is no timer.
- The browser sends the file with progress and "Cancel". Closing the page ends the upload, and the page says so before.
- After the upload, SHA-256 and size are shown, so that a person can compare.

Unpacked data goes only through a stream, never onto the disk a second time. The unpacked size is counted in the first reading, with a limit of 100 GB, and a ratio of over 200 to 1 is refused.

### D2. Which dumps are taken

The first bytes decide, not the name. gzip around it is taken for all.

| Engine | Taken | How it is loaded | Refused, with what to do instead |
|---|---|---|---|
| Postgres | custom format (`pg_dump -Fc`), and SQL text | `pg_restore --no-owner --no-privileges --exit-on-error --single-transaction`; `psql -X -v ON_ERROR_STOP=1 --single-transaction` | `pg_dumpall`; tar and folder format; a newer major version than the database |
| MySQL | SQL text of **one** database | `mysql -uroot <db>` | dumps of several databases |
| Redis | an RDB file | as a restore: stop, put the file, start | AOF, a newer RDB version |
| MongoDB | `mongodump --archive` | `mongorestore --archive`, the source database renamed to this one with `--nsFrom`, `--nsTo` | a folder of BSON files |

- **`\restrict` in Postgres text:** newer `pg_dump` versions write this line, and older `psql` versions do not know it. The page says "make the dump with `-Fc`" when the database's `psql` is older. To be proven which patch versions (L2).
- **MySQL text that names a database** (`mysqldump --databases`): the first reading finds lines that are exactly `CREATE DATABASE …;` or ``USE `x`;``. With one name these lines are left out while loading, so the data goes into this database and never beside it. Two names: refused. mysqldump writes line breaks inside values as `\n`, so a value cannot look like such a line (to be proven, L3).
- **MySQL text from MariaDB:** most of it loads. If not, the answer is "This dump was made by MariaDB" and the way through a volume.
- **MongoDB source name:** read from the head of the archive. If it holds several, the person chooses one.
- `DEFINER` users and roles that do not exist here are named in a warning after the first reading.

### D3. The order for a database

The job `database_load`, under the app's lock. It is `runRestore` with another source; the shared part becomes one function, so there is one order and not two.

1. Read the file once more and compare its SHA-256.
2. Look into the database: is there anything of the user's in it? Counted, with a time limit.
3. **Not empty:** a backup first, as before a restore. No backup target, or the backup fails: refused, nothing changed. **Empty:** no backup is needed. So a first load works before S3 is set up.
4. Room: the unpacked size three times, as `copyRoom` does today, plus 1 GiB.
5. Hold access from outside (`HoldDatabase`). Apps in the project stay connected and fail for the time of the load. The dialog offers to stop the apps that use it, and names them.
6. Empty it completely: Postgres `DROP DATABASE … WITH (FORCE)` and `CREATE DATABASE`; MySQL the same; MongoDB `dropDatabase`; Redis replaces its file. `--clean` alone would leave tables that the dump does not have.
7. Load, with progress by bytes read. Errors stop it.
8. Look again: number of tables or keys, and **that the old password still opens it and a wrong one does not** (`databases.Deps.Open`). A dump can change users.
9. Release, delete the file, write the activity entry.

**When it fails after step 6:** the state is known, and it is not hidden. With a backup, the page offers "Put back the backup from 14:02" as the first button, and the database has the known mark "restore interrupted". If it was empty before, it is made empty again, and the page says "Nothing was loaded. The database is empty, as before".

Error texts of the database can quote rows. The page gets a fixed sentence, the table's name where the program gives it in a fixed form, and the line number of SQL text. The words themselves go nowhere.

### D4. The order for a volume

1. First reading of the archive: `tar` or `tar.gz`, through `NewVolumeTar`. It counts entries and bytes and refuses what a volume copy refuses today: devices, names that leave the folder, hard links out of it. Limits as for volume copies: 100 GB, 5 million entries.
2. The page then shows what was found: the first 20 names, size, number, and two choices.
   - **"All files are inside `uploads/`. Leave that folder out."** Offered only when there is exactly one top folder. On by default.
   - **Owner of the files.** "Like the volume now (1000:1000)", or "As in the archive". The first is the default when the volume has one owner for everything it holds: an archive made on a laptop has that laptop's user numbers, and the app could not write.
3. A row in `spare_volumes` with the reason `load`, a new volume beside the one in use, filled by `volume_in`, read back and compared. The app keeps running.
4. **"Switch to it"** is today's button and job. The old volume is kept, and the way back is the known one.

So a load of files can never damage what the app has now.

For a database that is an ordinary app (MariaDB) this is the way in: an archive of the stopped data folder, the same version, owner "as in the archive". The page says so when the volume belongs to such an image.

### D5. A source inside ServerDock

`backup.LoadInto(ctx, service, source, format, opts)` takes a reader. The upload is one source; a dump program in the old container is the other (plan 0056). With that source steps 1 and 2 are left out: ServerDock made the database a moment ago, and it is empty.

## Data model

Migration, next free number:

- `loads(id, service_id, kind ('database','volume'), volume, name, bytes, sha256, format, findings_json, state ('waiting','arriving','ready','running','done','failed'), error, job_id, pre_backup_id, created_by, created_at, finished_at)`. `findings_json` holds names and numbers, no content. The newest 20 of an app are kept.
- `spare_volumes.reason` also takes `load`. Whether its check constraint allows this without rebuilding the table is looked at in L4.

An interrupted `running` row is settled at the start: failed, with the honest state of D3.

## Actions

| Action | Risk | Who |
|---|---|---|
| `loads.begin`, `loads.cancel` | sensitive | administrator, session |
| `loads.get` | read | administrator, session |
| `databases.load` | destructive, `Confirm` = `<project>/<service>` | administrator, session, **fresh code** when the database is not empty |
| `volumes.load` | mutate | administrator, session; nothing of the app changes |
| `volumes.switch` | as today | as today |
| `jobs.run_database_load`, `jobs.run_volume_load` | job only | as the person who queued it |

No API token, no member, no AI client. The route `PUT /api/v1/loads/{id}` takes a session with the CSRF header only. The route matrix pins it. `heldRules` and `previewRules` refuse both loads for held apps and previews.

## Screens

There is no approved mock for this. It is small and uses known parts, so the plan proposes two dialogs and no new page:

- **Database page, card Backups:** "Load a dump", beside "Restore". Steps in the dialog: choose the file; upload with progress; what was found ("Postgres, custom format, made by version 15, 312 tables, 1.4 GB"); what happens ("Everything in shop/db is replaced. A backup is made first"); type the name.
- **Volume card:** "Load files". Choose; upload; what was found with the two choices; "Fill a new volume". Then the known row "New volume, ready" with "Switch to it".
- Progress and results stay on the page after the dialog is closed. Failures use the texts of D3.
- The file field has a label and works by keyboard; progress is announced at 25% steps, not at each change.

## Security notes

**A dump is a program.** SQL text for `psql` can run commands in the database's container (`\!`, `COPY … FROM PROGRAM`), and functions in it run later. MySQL text runs as root of that database. The dialog says: "Load only a dump you trust. It can run commands inside this database's container." What limits it is that container: no host folder, no Docker socket, no-new-privileges, its own project's networks. `NET_RAW` is dropped since plan 0043.

| # | Threat | Answer | What stays |
|---|---|---|---|
| 1 | A harmful dump | the words above; the container's limits | it can read and change this database, and reach what the container reaches |
| 2 | It changes passwords or opens the database | the check of D3 step 8; access from outside is held until then | functions that act later |
| 3 | A stolen session replaces a database | typed name, fresh code, backup first, alert | |
| 4 | The disk or memory is filled | limits before and while writing; unpacked size known before the change; streaming; one at a time | 20 GB of disk for up to an hour |
| 5 | A hostile archive | the checked `tar` rewriting of `putTar`, never the bytes that came, never a running container | the app that reads the files later |
| 6 | Rows leak through an error, log or activity entry | fixed sentences; the entry has name, size and SHA-256 | the file's name, cleaned |
| 7 | Another person's upload is used | the id is bound to the session and to one app | |
| 8 | Slow uploads hold the panel | one at a time, stall and total limits, paced deadlines | |

The file itself lies unencrypted on the server's disk for minutes, as the database's own files do.

## Failure modes

| What happens | What the person sees |
|---|---|
| Connection breaks during the upload | "The upload stopped at 40%. Nothing was changed." Start again |
| Wrong format | what it is, if known, and the command that makes a right one |
| A newer version | "This dump is from Postgres 18, the database is 16. Upgrade first" with the link |
| No backup target, database not empty | "Set up a backup place first, or make a new database and load into that" |
| ServerDock restarts during the upload | the upload is gone, nothing was changed |
| ServerDock restarts during the load | "The load was cut. The database is incomplete", and the button for the backup |
| The database runs out of memory | "The database was stopped by its memory limit (512 MB)", with the link to the limit |
| Switch fails after a volume load | today's behaviour: back to the old volume by itself |

## Footprint budget

- Idle RAM and CPU: **0**. No timer, no goroutine, nothing in memory between requests.
- While loading: under 8 MB in ServerDock. The database's own use is limited by its container.
- Program: ≤ 45 KB gzip, no new module. The local op is not in the agent program for other servers.
- Panel JavaScript: ≤ 8 KB, loaded with the dialog.
- Disk: the file, for as long as its load takes.

## Steps

| Step | Content | Proof |
|---|---|---|
| L1 (M) | `loads` table, `internal/loads` (begin, receive, limits, sweep), the route | stall, too large, full disk, other session, restart; memory stays flat with a 5 GB file |
| L2 (M) | Formats and first reading; Postgres load; the order of D3 shared with `runRestore` | real containers, 14 to 18: custom, text, gzip, `pg_dumpall` refused, newer refused, cut file, full disk; `\restrict` settled; all restore tests unchanged |
| L3 (M) | MySQL, MongoDB, Redis | real containers; `--databases`; two databases; a MariaDB dump; a value that looks like `USE`; another MongoDB source name |
| L4 (M) | `volumes.load`: first reading, top folder, owner, new volume | odd owners, links, devices refused, 1 top folder and 2; switch and back |
| L5 (S) | Actions, roles, code, settle after a restart, activity entries | roles and tokens pinned; kill at each step gives the text of the table above |
| L6 (M) | The two dialogs | browser tests with real files; axe; keyboard |
| L7 (S) | Guide, pictures, `features.md` (corrects "MySQL/MariaDB"), `security.md`, API docs | the site builds |

L1 to L3 are what plan 0056 needs. L4 stands alone after L1.

## Test plan

- **Unit and fuzz:** format detection, gzip limits, the line filter for MySQL, archive reading, top folder, owner choice, state settling.
- **Real Docker:** as in the steps. For each engine: dump with the official image, load, compare rows and count; load over a full database; fail in the middle and put the backup back.
- **Sentinel:** a planted row appears in no log, answer, activity entry or database byte of ServerDock after a load that fails on that row.
- **Browser:** upload, cancel, wrong file, both flows to the end, 320 px, screen reader words for progress.
- **Manual, 1 GB server:** a 2 GB dump into Postgres while two apps run. Free memory, time, and the apps answer. Then a 1 GB archive into a volume.

## Guide

`docs/guides/loading-data.md`: the commands that make a good dump for each engine, from a server, from Docker and from a hosted database; loading it; files into a volume; MariaDB through its volume; what is replaced and how to go back; only trusted dumps. With pictures, in `site/src/data/guides.ts`, and a Guide link in both dialogs.

## Reviews required

`reviewer` (plan, each step); `security` (L1, L2, L3, L4: new way in, code in dumps); `systems` (L2: shared order with restore, states after a crash); `accessibility` (L6); `footprint` (L1, L2).

## Only a person can test

- A real dump of their own, of many GB, over a home connection.
- Dumps of hosted databases, with extensions and roles of that provider.

## Questions for the maintainer

1. **The two dialogs have no approved mock.** Recommendation: build them as described, and show pictures before L6 is merged.
