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

No new concept. `environments.create` gets a choice "With data". The result is an environment of the project, with its name, its list and its comparison (plan 0039). The old way without data stays.

### B2 — Which server

- A project **with** a managed database: the panel's server only, because databases exist only there.
- A project **without** one: any connected server that the agent supports for volumes (`volume_in`).

The dialog shows the others as not choosable, with this reason.

### B3 — What is copied

| Part | In the copy |
|---|---|
| Services, versions, variables | Yes. The same images, not built again |
| Databases | Yes, by a backup (B5), with new passwords |
| Volumes | Yes, one tick each with its size |
| Secrets | A choice for each (B4) |
| Domains | No. One new name, with a sign-in in front |
| Schedules, backup plans | Copied and **off** |
| Public ports, webhooks, folders of the server, shared networks | No. The page lists them |

### B4 — Secrets: the part that can do harm

A copy with a live mail or payment key sends real mail and takes real money. So each secret gets one of three: **empty**, **a new value**, or **keep the real one**. Nothing is chosen beforehand, and the copy cannot start before every secret has an answer. "Keep all" does not exist.

If a name looks like mail, payment or storage (a fixed list: `SMTP`, `MAIL`, `STRIPE`, `S3` and so on), the page adds a hint: "With this key the copy may send real mail." It is a hint from the name only, and the page says so. A name without a hint is not called safe.

Passwords of managed databases are always new and are put into the other values, as `cloneProject` does today.

**Plain variables** can point to the live system too, for example an address of an outside database. The page lists plain values that hold a host name outside of the project, and asks for one tick: "I have looked at these."

### B5 — The order

1. Check: rights, room (1.2 times the size, and 1 GB that stays free), a backup target, the name's DNS.
2. Make the environment, everything stopped, with the sign-in in front.
3. **Write the mark** "real data from project X" on it, before the first byte. It is never taken away. With it, the sign-in cannot be turned off without a dialog that says that real data is behind it.
4. Databases: a new backup of each, checked, then `CopyInto`.
5. Volumes: `volume_out` to `volume_in`, counted at both ends.
6. Start the databases, then the apps.
7. Say what ran, what did not, and what was left out.

**The live project keeps running.** Its files can change while they are copied, and database and files are from slightly different moments. The dialog says so and offers "Stop the live project while copying", with the expected time. Default: keep it running.

**The first start:** many apps run their work (mail queues, migrations) at the start. The dialog's last choice is "Start the copy now" or "Leave it stopped, so I can look first". Default: leave it stopped.

### B6 — If it fails

The copy is removed: containers, volumes, environment. The source was only read, and a stopped live project is started again **first**. If something cannot be removed, the page names it and an alert is sent. A restart of ServerDock in the middle does the same clean-up; it does not go on.

### B7 — Room on 1 GB

A second copy of everything may not fit into memory. The check compares the memory that the project uses now with what is free, and warns. It does not refuse, because the live project may be stopped or the copy used only for a short time.

## Data model

Migration: next free number.

- A: `databases.slow_queries` (0 or 1): what the start needs.
- B: `projects.data_from` (id and name of the source, time): the mark. `project_copies`: job, source, copy, state, choices without values, what was left out.

No secret and no query text is stored by this plan. New values go to where secrets are kept today.

## Actions

| Action | Who |
|---|---|
| `databases.health` | Administrator, session only |
| `databases.health_texts` | Administrator, session only, in the audit log |
| `databases.slow_queries_set` | Administrator, session only. Postgres: a fresh code |
| `databases.health_reset` | Administrator, session only |
| `environments.copy_plan` (reads only) | Administrator, session only |
| `environments.create` with data | Administrator, session only, a fresh code |

No API token or MCP client gets any of them. `environments.create` without data keeps its rules.

## The approved screens: what cannot be true

Mock: `routes/(shell)/preview/fleet`.

| The mock says | True is |
|---|---|
| Staging of a project with Postgres on `web1` or `db1` | Databases are on the panel's server only (B2) |
| A text for each secret that says exactly what it does | A hint from the name only (B4) |
| One staging copy, always started | A choice, and stopped by default (B5) |
| "Usual time" and "Slowest" for each query of each engine | Postgres: average and slowest. MySQL: the same. Redis: single commands, no average |
| "Longest query" with its text | Time and kind, no text (A4) |
| Turning on slow queries is a switch | On Postgres it is a restart |
| Free space per server, always known | "Not known" if the server is offline |

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | Query texts show personal data | A4 | An administrator who asks sees them |
| T2 | `db_health` is used to run something else | Constants, pinned by a test, read-only transaction, time limit | — |
| T3 | Staging with real data becomes public | Sign-in before the data, the mark, a dialog on every change | An app's public port that somebody adds later; the dialog there names the mark too |
| T4 | The copy sends mail, takes money, or writes to a live system | B4, schedules off, stopped at first | Keys and addresses inside volumes or in the database itself. The dialog says that ServerDock cannot see those |
| T5 | More people see real data | Environments follow the project's members. The dialog names how many people can open the copy | — |
| T6 | A secret goes into a log or the record | Choices are stored without values | — |

## Failure modes

| What happens | What the user sees |
|---|---|
| The database is stopped or busy | "It could not be read", with the reason. No old numbers |
| A reading takes more than 10 s | Stopped. "The database is too busy to answer. That is a finding by itself." |
| Postgres does not start with slow queries on | Taken back, started as before, with its last log lines for administrators |
| No backup target | The copy is not offered, with a link to set one |
| The disk fills while copying | Stopped at 1 GB free, copy removed |
| ServerDock restarts while copying | Live project started if it was stopped, copy removed, an alert |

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
| **S5** (M) | B: `copy_plan`: parts, sizes, secrets, addresses, what is left out | Reads only. No value in its answer |
| **S6** (M) | B: extend `cloneProject`: a choice per secret, all stopped, the mark, sign-in first | A test that no byte is copied before the mark |
| **S7** (M) | B: databases by `CopyInto` (its texts say "preview" today), then volumes | Counted at both ends; source unchanged |
| **S8** (M) | B: failure and restart in every state | Nothing is left; the live project runs |
| **S9** (M) | B: the dialog, guide, links | Accessibility review; footprint run on 1 GB |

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

## Questions for the maintainer

1. **May the copy start by itself after copying?** Recommended, and planned: no, a person starts it, because an app may send mail at its first start. The mock starts it.
2. **Is one "Keep the real value" per secret enough, or a code each time?** Recommended, and planned: one code for the whole copy.
