# Plan 0064 — Database health, and a staging copy with real data (Phase 3D: D4, D5)

**Status:** DRAFT, for review. Nothing built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), part 3D, D4 and D5. **Does not need** [plan 0062](0062-rollout-to-servers.md) or 0063.

Two parts that do not need each other. **Part A (D5, health) is built first**: it is smaller and changes no data. **Part B (D4, staging)** follows.

"To be proven (Sn)" marks a fact nobody has checked yet, with the step that checks it. No test, build or measurement was run for this plan.

## Goal

- **A:** On a database's page an administrator sees, on request, what makes it slow or full: connections, size, memory use, long and slow queries, with a plain sentence for what to do.
- **B:** A project is copied to a staging environment with its real data, so that a change can be tried before it goes live. The copy cannot be reached by strangers and does not act on the real world unless a person decides it.

## Out of scope

- History, graphs or alerts for database health. That would be work while idle.
- Changing indexes, ending queries, or an adviser for settings.
- Databases that ServerDock does not manage, and MariaDB, which it does not offer.
- Hiding or changing personal data in the copy. ServerDock cannot know which columns hold it.
- Bringing changes from staging back to live, and a regular refresh of the copy.

## What exists

| Part | Where | Used for |
|---|---|---|
| Reading a database with limits | `internal/explorer/explorer.go` (`find`, `running`, `take`), `internal/localops`, ops `explorer_read`, `explorer_account` | A: same targets, same "one at a time" |
| Managed databases | `internal/databases` (Postgres, MySQL, Redis, MongoDB). On the panel's server only (`register.go`) | Both |
| Copying a project | `internal/deploy/clone.go` (`cloneProject`, `CloneIn`: secrets copied, or names only) | B |
| Environments | `internal/deploy/environments.go` (`createEnvironment`; one level; on the source's server) | B: staging **is** an environment |
| Loading a checked backup into another database | `internal/backup/restore.go` (`NewestReadBack`, `CopyInto`) | B |
| Copying volumes | Ops `volume_out`, `volume_in`; `copyVolume` in `internal/deploy/moverun.go` | B |
| Previews with data | `internal/previews/seed.go`: sign-in first, and a mark before the first byte | B: the same rule |
| Sign-in in front of a site | Site logins (plan 0037) | B |

# Part A — Database health (D5)

### A1 — Only when somebody asks

The page reads when it is opened by "Read now" or "Read again". It shows the time of the reading. Nothing is stored and nothing runs in the background. Idle cost: 0.

### A2 — One op, fixed questions

`db_health` (local-only, as databases are). It takes the engine, the container and `texts: yes|no`. The questions are constants in `internal/localops`; no text from a person reaches the database. Time limit 10 s, one per database and two in all (`take`), answer at most 256 KiB.

| Engine | Read from | Shown |
|---|---|---|
| Postgres | `pg_stat_activity`, `pg_stat_database`, `pg_database_size`, `pg_settings`, and `pg_stat_statements` if it is on | Connections of the most possible, size, cache hits, longest running query, waiting for locks, slow queries |
| MySQL | `SHOW GLOBAL STATUS`, `information_schema`, `performance_schema` | The same, slow queries from `events_statements_summary_by_digest` |
| Redis | `INFO`, `SLOWLOG GET 50`, `CONFIG GET maxmemory*` | Clients, memory of the limit, keys removed for space, slow commands (the command's name only) |
| MongoDB | `serverStatus`, `dbStats` | Connections, size, cache. No slow queries at first |

Which columns each supported version has: to be proven (S1). A question that a version does not know gives "Not available in this version", never a zero.

### A3 — Which account

The explorer's read-only account may not see other people's queries. Giving it `pg_monitor` would give the explorer more than it needs. So `db_health` signs in inside the container with the database's own administrator, as the backup does, in a read-only transaction with a time limit where the engine has one. The password stays on the server and is in no argument list, log or answer.

This is stronger than the explorer. It is acceptable because the questions are constants; a test pins their text.

### A4 — Query texts

Real values can be in a query, for example an e-mail address.

- The first answer has **no text**: only times, numbers and an id.
- "Show query texts" is an action of its own, administrators only, in the audit log.
- `pg_stat_statements` and MySQL's digests replace values by `?`. `pg_stat_activity` does not. So for **running** queries only the first word (`SELECT`) and the table's name, if it is safely known, are shown, never the text.
- Texts are cut at 2,000 characters, cleaned, and never in a log, an alert, MCP or an export.

### A5 — Findings

At most five sentences from fixed rules, each with its number and what to do:

- more than 80 % of the possible connections are used;
- a query has run for more than 5 minutes, or a transaction has been open and idle for more than 15;
- cache hits under 90 %, only after 100,000 reads, so that a new database does not warn;
- Redis has removed keys for space;
- the disk of the server has less room than the database is large.

No finding: "Nothing stands out in this reading." Not "Healthy".

### A6 — Turning on slow queries

- **Postgres:** `pg_stat_statements` must be loaded at the start, so the database restarts and its apps lose their connection for some seconds. A fresh code, and a dialog that says this. If the database does not answer in 60 s, the setting is taken back and it is started again. Memory: to be proven on 1 GB (S3); the page names the measured number.
- **MySQL:** `performance_schema` costs memory. If it is on, it is used. If it is off, the page says that slow queries are not available. ServerDock does not turn it on: to be proven what our image has (S1).
- **Redis:** the slow log is on by itself.
- "Start again from zero" clears the numbers (Postgres, MySQL).

# Part B — A staging copy with real data (D4)

### B1 — Staging is an environment

No new concept. The result is an environment of the project, with its name, its list and its comparison (plan 0039). It is made by an action of its own, `environments.create_with_data`, because session and code rules are fixed for each action (`internal/actions/pinned.go`). `environments.create` stays as it is and refuses the new fields.

### B2 — Which server

- A project **with** a managed database: the panel's server only, because databases exist only there.
- A project **without** one: any connected server that the agent supports for volumes (`volume_in`).
- A project with a ClickHouse database: refused with that reason until step S7 has a test that copies one.

The dialog shows the others as not choosable, with this reason.

### B3 — What is copied

| Part | In the copy |
|---|---|
| Services from a registry, variables | Yes, with the same image |
| Services from git | Their settings. `cloneService` gives them no image, because "the images of the original belong to the original". They are **built again** at the first deploy, from the commit that is live now. If that commit cannot be pinned: from the newest commit of the branch, and the dialog says so. To be proven (S5) |
| Databases | Yes, by a backup (B5), with new passwords |
| Volumes of the other services | Yes, one tick each with its size |
| Volumes of managed databases | Never. They would bring the live passwords back over the checked data |
| Secret variables and secret files | A choice for each (B4) |
| The stored Compose state (`compose_stacks.applied`) | Never: it holds the values of secrets. The code path without secrets exists (`cloneStack`) |
| Domains | No. One new name, with a sign-in in front |
| Schedules, backup plans | Copied and **off** |
| Public ports, webhooks, folders of the server, shared networks | No. The page lists them |

For a project from a template, `cloneProject` sets sign-up variables back and marks the account "unclaimed", since a clone is empty. A copy with data skips both. Otherwise strangers could register beside real users.

### B4 — Secrets: the part that can do harm

A copy with a live mail or payment key sends real mail and takes real money. So **each secret variable and each secret file** gets one of three: **empty**, **a new value**, or **keep the real one**. Nothing is chosen beforehand. "Keep all" does not exist.

- **Hints.** If a name looks like mail, payment or storage (a fixed list: `SMTP`, `MAIL`, `STRIPE`, `S3` and so on), the page adds: "With this key the copy may send real mail." It is a hint from the name only, and the page says so. A name without a hint is not called safe.
- **Where a value points.** ServerDock looks for addresses in plain values, plain files, commands **and secret values**: host names, IP addresses, and the live project's own names, domains and published ports. The page gets the name, the service and **host and port only**, never the value: "`DATABASE_URL` of `web` points to db.example.com:5432". A plain `DATABASE_URL` often holds a password, and a secret one is the most dangerous to keep.
- One tick: "I have looked at these." It belongs to this list. If the list has changed at the start, the copy is refused and shows the new one.
- **Asked again in the transaction** that makes the copy: a secret added or changed since the page was read, or one without an answer, refuses with its name.
- **New values are sealed in that same transaction.** Neither the job nor `project_copies` ever holds one.
- **Passwords of managed databases** are always new and are put into the other values (`swapPasswords`). A value that held one and could not be changed is left out and named, also with "keep the real one".

### B5 — The order

1. **Check:** rights, room (B7), a backup target, the name's DNS.
2. **Make the environment.** Nothing is deployed. The name has its sign-in from the first moment.
3. **Write the mark** "real data from project X", with `WriteTxDurable`. The same transaction checks again that no service of the copy has a name without a login, as `beginCopy` in `internal/previews/seed.go` does.
4. **Deploy the databases only** and wait until they answer. `CopyInto` needs a running target.
5. **Databases:** the job asks once more if its person is still an administrator. Then a new backup of each, read back, then `CopyInto`. Its texts speak of a "preview" today; they become neutral.
6. **Volumes:** a new empty volume for each tick, then `volume_out` with `Live: true` into `volume_in`. As in a move, the number of files that changed meanwhile is shown, and `enoughArrived` decides.
7. **Write `done`** (B6).
8. Only if the person chose it: deploy the apps. Else they stay undeployed. This needs nothing of plan 0052.
9. Say what was copied, what changed meanwhile and what was left out.

**The live project keeps running.** The copy only reads it. Database and files are from slightly different moments, and the dialog says so. Stopping the live project for this is not offered: a stopped database cannot be backed up, and a crash of ServerDock would leave the live project down.

**The first start:** many apps send mail or run their work at the start. The dialog's last choice is "Leave it stopped, so I can look first" (default) or "Start the copy now".

### B6 — If it fails: what may be deleted

`project_copies` holds the **id** of the copy's project and a state: `making → loading → done`, or `removing`, or `attention`.

- The clean-up works only on that id, only before `done`, and only while the row was written by the same job. It never looks for a project by name.
- `done` is one transaction, before any start of the apps. An app that fails to start afterwards never deletes the copy.
- Until `done`, other actions on that project are refused: "This copy is still being made."
- A stop of ServerDock in the middle: after its start the copy is removed. It does not go on. A clean-up that was cut goes on.
- What cannot be removed is named, the state is `attention`, and an alert is sent.
- The job counts as running work for an update of ServerDock, as a restore does. The source is never changed.

### B7 — Room

**Disk:** one function for `copy_plan` and `CopyInto`, so that a copy is not refused after the backup: 3 times the largest database (`copyRoom`), plus all databases and ticked volumes, plus the new backups if their target is on this disk, plus 1 GB that stays free. The dialog shows this sum.

**Memory:** a second copy of everything may not fit into 1 GB. The check compares what the project uses now with what is free, and warns. It does not refuse. While copying, the databases of both projects run; the dialog says that.

### B8 — The mark is kept by the server, not by a dialog

Logins belong to a **service** (`site_logins.service_id`). So a second name on another service of the copy would have none, and today an API token could add it. The mark `data_from` is therefore judged where previews are judged: `internal/deploy/previewguard.go` gets a second table with a decision for **every** registered action, and a test over the registry fails for one without a decision.

| For a project with real data | Rule |
|---|---|
| `domains.add`, `domains.move`, `domains.set_via`, `tunnel.*`, `services.create`, `compose.deploy`, `templates.install` | A service gets or keeps a name only while it has a login. Checked in the same transaction |
| `services.remove_login` (the last one), `ports.set`, `ports.confirm`, `services.set_public_port`, `databases.open_access` | A signed-in session only, with the field `real_data_public: true`. Without it the refusal names the mark. Never by token or MCP |
| `environments.set` | Keeps the mark |
| `moves.*`, `projects.clone`, `environments.create`, `environments.create_with_data` and previews **from** it | Refused: "This project holds real data from X." Carrying the mark along is more to get wrong, and nobody needs it for staging |
| `backups.run`, `backups.schedule_set`, `volumes.backup`, `volumes.schedule_set` | Refused, as for previews: a backup would outlive the copy |
| `environments.delete` | Deletes the volumes too, unless unticked. What stays is named "real data from X" |

The mark is never taken away.

## Data model

Migration: next free number.

- A: `databases.slow_queries` (0 or 1): what the start needs.
- B: `projects.data_from` (id and name of the source, time): the mark. `project_copies`: job, source, the copy's project id, state (B6), choices without values, what was left out. Its own migration, with S6.

No secret and no query text is stored by this plan. New values go to where secrets are kept today.

## Actions

| Action | Who |
|---|---|
| `databases.health` | Administrator, session only |
| `databases.health_texts` | Administrator, session only, in the audit log |
| `databases.slow_queries_set` | Administrator, session only. Postgres: a fresh code |
| `databases.health_reset` | Administrator, session only |
| `environments.copy_plan` (reads only) | Administrator, session only |
| `environments.create_with_data` | Administrator, `SessionOnly`, `Sensitive`, `RecentCode`, pinned. One code for the whole copy |

No API token or MCP client gets any of them. `environments.create` keeps its rules and refuses the new fields.

## The approved screens: what cannot be true

Mock: `routes/(shell)/preview/fleet`.

| The mock says | True is |
|---|---|
| Staging of a project with Postgres on `web1` or `db1` | Databases are on the panel's server only (B2) |
| A text for each secret that says exactly what it does | A hint from the name only (B4) |
| One staging copy, always started | A choice, and stopped by default (B5) |
| Needs 1.2 times the size | The sum of B7 |
| "Usual time" and "Slowest" for each query of each engine | Postgres: average and slowest. MySQL: the same. Redis: single commands, no average |
| "Longest query" with its text | Time and kind, no text (A4) |
| Turning on slow queries is a switch | On Postgres it is a restart |
| Free space per server, always known | "Not known" if the server is offline |

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | Query texts show personal data | A4 | An administrator who asks sees them |
| T2 | `db_health` is used to run something else | Constants, pinned by a test, read-only transaction, time limit | — |
| T3 | Staging with real data becomes public | Sign-in before the data, and B8 on every way out | An administrator who says `real_data_public: true` |
| T4 | The copy sends mail, takes money, or writes to a live system | B4 (also files and addresses inside secrets), schedules off, stopped at first | Keys and addresses inside volumes or in the database itself. The dialog says that ServerDock cannot see those |
| T5 | More people see real data | Environments follow the project's members. The dialog names how many people can open the copy | — |
| T6 | A secret goes into a log, the record or the answer of `copy_plan` | Choices without values, new values sealed in the first transaction, host and port only, `applied` not copied | — |
| T7 | The clean-up deletes the wrong project | Only the recorded id, only before `done`, only by the same job (B6) | — |

## Failure modes

| What happens | What the user sees |
|---|---|
| The database is stopped or busy | "It could not be read", with the reason. No old numbers |
| A reading takes more than 10 s | Stopped. "The database is too busy to answer. That is a finding by itself." |
| Postgres does not start with slow queries on | Taken back, started as before, with its last log lines for administrators |
| No backup target | The copy is not offered, with a link to set one |
| The disk fills while copying | Stopped at 1 GB free, copy removed |
| ServerDock restarts while copying | Copy removed, an alert. The live project was never touched |
| A secret was added since the page was read | Refused with its name; the page shows it |
| The copy cannot be removed fully | "Needs attention", with what is left. Nothing else is deleted |
| An app of the copy does not start afterwards | The copy stays, and the app shows its error |

## Footprint

- Both: 0 while idle. No timer, no new dependency. Program: at most 0.4 MB more in the panel, nothing in the slim agent for part A. Part B uses ops that exist.
- `pg_stat_statements`: memory inside the database, only after a person turned it on. To be proven (S3).
- A copy uses disk for the backup, the new database and the volumes. The dialog shows the sum.

## Steps

| Step | Content | Done when |
|---|---|---|
| **S1** (M) | A: op `db_health` for Postgres and MySQL, questions pinned | Real databases in CI, every supported version |
| **S2** (S) | A: Redis and MongoDB, findings | Rules as table tests; a new database has no finding |
| **S3** (M) | A: slow queries on and off, texts action | A database that does not start comes back; memory written down |
| **S4** (M) | A: the page, guide, links | Accessibility review. **Part A can be released** |
| **S5** (M) | B: `copy_plan`: parts, room (B7), secrets and files, addresses, the commit of git services, what is left out | Reads only. Known passwords in plain and secret values, files and commands are in no answer |
| **S6** (L) | B: the mark and B8 for every action; `cloneProject` with a choice per secret, checked in its transaction; `environments.create_with_data` without the data part, not yet offered | The test over the registry. A name without a login is refused on every way, by token too. No `applied` in the copy |
| **S7** (M) | B: deploy the databases, `CopyInto`, then volumes | No byte before the mark; source unchanged; a volume of a database is never copied; ClickHouse copied or refused |
| **S8** (M) | B: states of `project_copies`, clean-up, restart in every state | Nothing is left; a project with the same name is not touched; after `done` nothing is deleted |
| **S9** (M) | B: the dialog, guide, links | Accessibility review; footprint run on 1 GB with the databases of both projects running |

S5 can be merged alone. S6 is useful alone too: from then on the mark protects. Nothing of part B is shown to users before S9.

## Tests

- **Unit:** findings, hint list, room, choices without values.
- **Integration (Docker in CI):** a database with a stuck transaction, a full one, a wrong password; a copy with two databases and a volume, a cut in every step; a known secret looked for in all logs, records and answers.
- **By hand on a 1 GB test server:** a reading while the database is busy; a copy of a 2 GB project beside the live one.

## Guide

"Database health" and "Copy to staging" in `docs/guides/` and `site/src/data/guides.ts`, with pictures and a Guide link on each page. The second starts with personal data and real mail, not with the button.

## Reviews required

Security (S1, S3, S5, S6), systems (S7, S8), footprint (S3, S9), accessibility (S4, S9).

## Only a person can test

- A real app with mail and payment keys: does the dialog stop a tired person?
- A real busy database: are the findings right and useful?

## Review changes, part B

| Change | Solved in |
|---|---|
| Security R4: the mark on every way out | B5.3, B8, S6 |
| Security R5: secret files, `applied`, changed secrets | B3, B4, S6 |
| Security R6: plain values and addresses | B4, S5 |
| Security R7: an action of its own; asked again before the first byte | B1, Actions, B5.5 |
| Systems 3: the order | B5, S7 |
| Systems 4: do not stop the live project | B5, B6 |
| Systems 5: services from git are built again | B3, S5 |
| Systems 6: one room check | B7, S5 |
| Systems 7: what the clean-up may delete | B6, T7, S8 |
| "Should" points: sign-up, database volumes, deleting, sealed values, 1 GB run | B3, B4, B8, S9 |

Where a review left a choice, the simpler one is taken: moves, clones, previews and backups of a project with real data are refused, not marked.

## Questions for the maintainer

1. **May the copy start by itself after copying?** Recommended, and planned: no, a person starts it, because an app may send mail at its first start. The mock starts it.
2. **Is one "Keep the real value" per secret enough, or a code each time?** Recommended, and planned: one code for the whole copy.
