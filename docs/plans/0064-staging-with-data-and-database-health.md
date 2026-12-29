# Plan 0064 — Database health, and a staging copy with real data (Phase 3D: D4, D5)

**Status:** Part A: reviewed, approved with required changes (folded in below). Part B: draft, being revised. **Author:** AI · **Date:** 2026-12-29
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
- Health of ClickHouse. The page says "Health is not available for ClickHouse." and no op is called.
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

### A2 — Fixed questions, and the agent leaves things out

`db_health` (local-only, as databases are). It takes the engine, the container, the administrator's name or password, and `texts: yes|no`. The questions are constants in `internal/localops`; no text from a person reaches the database. Time limit 10 s, one per database and two in all, answer at most 256 KiB.

| Engine | Read from | Shown |
|---|---|---|
| Postgres | `pg_stat_activity`, `pg_stat_database`, `pg_database_size`, `pg_settings`, and `pg_stat_statements` if it is on | Connections of the most possible, size, cache hits, longest running query, waiting for locks, slow queries |
| MySQL | `performance_schema`, `information_schema` | The same, slow queries from `events_statements_summary_by_digest` |
| Redis | `INFO`, `SLOWLOG GET 50`, `CONFIG GET maxmemory*`, `maxclients` | Clients, memory of the limit, keys removed for space, slow commands (the command's name only) |
| MongoDB | `serverStatus`, `listDatabases` | Connections, size, cache. No slow queries at first |

ClickHouse: "Health is not available for ClickHouse." A question that a version does not know gives "Not available in this version", never a zero.

What is left out is left out **by the agent**, before anything is sent:

- The answer has no field for the text of a running query or for a Redis argument. With `texts: no` it has no text field at all.
- A running query gives only a kind from a fixed list (SELECT, INSERT, UPDATE, DELETE, MERGE, WITH, "other") and its age. The kind is worked out inside the database, so the text does not leave it. No table name.
- Errors are fixed sentences, never the database's words.

### A3 — Which account, and why nothing of the app runs

`db_health` signs in inside the container with the database's own administrator, as the backup does. That is a superuser, so read-only is not enough: a read-only transaction does not stop `COPY TO PROGRAM`, and names found through `search_path` can be the app's. So, for the reading, the turning on and the reset:

- Postgres: `search_path` is empty (`PGOPTIONS`), every table, view, function and type is written with its schema, `psql -X`, and statement, lock and idle limits. The connection is to the database `postgres`, not the app's. Every statement is read-only except the two that turn on and reset.
- `pg_stat_statements` is created by ServerDock, in `postgres`, in the schema `serverdock_stats` that only the superuser can write to. Before each read and reset, `pg_catalog` is asked whether the view and the function belong to the extension and whether extension, schema and object are a superuser's, and whether nobody else may create in the schema. Otherwise: "Not available". An extension that is installed anywhere else is not read.
- MySQL: every name is written with its schema, in `START TRANSACTION READ ONLY` with a time limit.
- Redis and MongoDB have no read-only transaction: only the constant commands run.

The password stays on the server and is in no argument list, log or answer. A test pins the text of the questions.

### A4 — Query texts

Real values can be in a query, and `pg_stat_statements` does not replace every one: a password of `ALTER ROLE` and SQL comments stay.

- The first answer has **no text**: only times, numbers and an id.
- "Show query texts" is an action of its own, administrators only, `Sensitive` (written to the audit log before it runs), and its answer is `no-store`.
- In the agent: only statements that begin with SELECT, INSERT, UPDATE, DELETE, MERGE or WITH are given. Comments are removed by a small scanner that knows quotes and dollar quotes, every string literal is replaced by `?`, and where the scanner is not certain there is no text. MySQL's digests go through the same filter.
- ServerDock turns the module on with `pg_stat_statements.track_utility = off`. The filter does not rely on it.
- Texts are cut at 2,000 characters, cleaned, and never in a log, an alert, MCP or an export. The page says "Values are removed as far as ServerDock can tell".

### A5 — Findings

At most five sentences from fixed rules, each with its number and what to do:

- more than 80 % of the possible connections are used, and at least 10 (or all of them), so that a very small limit does not warn;
- a query has run for more than 5 minutes, or a transaction has been open and idle for more than 15;
- cache hits under 90 %, only after 100,000 reads, so that a new database does not warn;
- Redis has removed keys for space;
- the disk of the server has less room than the database is large.

No finding: "Nothing stands out in this reading." Not "Healthy".

### A6 — Turning on slow queries

- **Postgres:** `pg_stat_statements` must be loaded at the start, so the database restarts and its apps lose their connection for some seconds. Always a fresh code, and a dialog that says this.
  1. The current `shared_preload_libraries` is read from the database. ServerDock **appends** to it, never replaces. A service whose own command sets it is refused with a sentence, and so is a value of an unexpected shape.
  2. The new list is stored (`databases.slow_queries`) and becomes `-c` flags of the start command; the live version is redeployed. A library that is already loaded needs no restart.
  3. Success means: it answers within 60 s, `SHOW shared_preload_libraries` holds every old name and the new one, and the extension could be made. Otherwise the setting is taken back and the database is started as before. A start that fails is taken back by the deploy itself.
- **MySQL:** `performance_schema` costs memory. If it is on, it is used. If it is off, the page says that slow queries are not available. ServerDock does not turn it on.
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

- A: `databases.slow_queries`: the library list the start needs, empty when off.
- B: `projects.data_from` (id and name of the source, time): the mark. `project_copies`: job, source, copy, state, choices without values, what was left out.

No secret and no query text is stored by this plan. New values go to where secrets are kept today.

## Actions

| Action | Who |
|---|---|
| `databases.health` | Administrator, session only |
| `databases.health_texts` | Administrator, session only, `Sensitive` (audited before it runs) |
| `databases.slow_queries_set` | Administrator, session only, always a fresh code. Postgres only |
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
| T2 | `db_health` runs something else, or the app's code as superuser | Constants, pinned by a test; empty `search_path`, qualified names, database `postgres`, own schema checked in the catalogue (A3); read-only; time limit | An app whose account is itself a superuser, as in ServerDock's own template, can do this without ServerDock |
| T3 | Staging with real data becomes public | Sign-in before the data, the mark, a dialog on every change | An app's public port that somebody adds later; the dialog there names the mark too |
| T4 | The copy sends mail, takes money, or writes to a live system | B4, schedules off, stopped at first | Keys and addresses inside volumes or in the database itself. The dialog says that ServerDock cannot see those |
| T5 | More people see real data | Environments follow the project's members. The dialog names how many people can open the copy | — |
| T6 | A secret goes into a log or the record | Choices are stored without values | — |

## Failure modes

| What happens | What the user sees |
|---|---|
| The database is stopped or busy | "It could not be read", with the reason. No old numbers |
| A reading takes more than 10 s | Stopped. "The database is too busy to answer. That is a finding by itself." |
| Postgres does not start with slow queries on | Taken back, started as before. The deploy's page has the log lines, with the redaction deploy logs use |
| ServerDock restarts while turning on | The stored list stays; the page reads from the database whether it records. A later deploy that fails with it is taken back by the deploy |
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
| **S1** (M) | A: ops `db_health` and `db_slow_queries` for Postgres and MySQL, questions pinned. Attack tests first | Real databases: the shadowed view runs nothing; the `ALTER ROLE` password and the SQL comment are in no answer, with `track_utility = on` |
| **S2** (S) | A: Redis and MongoDB, findings | Rules as table tests; a new database has no finding; no Redis argument in an answer |
| **S3** (M) | A: actions, slow queries on and off, texts, reset | Appended to a second library; a database that does not start comes back |
| **S4** (M) | A: the page, guide, links | Accessibility review. **Part A can be released** |
| **S5** (M) | B: `copy_plan`: parts, sizes, secrets, addresses, what is left out | Reads only. No value in its answer |
| **S6** (M) | B: extend `cloneProject`: a choice per secret, all stopped, the mark, sign-in first | A test that no byte is copied before the mark |
| **S7** (M) | B: databases by `CopyInto` (its texts say "preview" today), then volumes | Counted at both ends; source unchanged |
| **S8** (M) | B: failure and restart in every state | Nothing is left; the live project runs |
| **S9** (M) | B: the dialog, guide, links | Accessibility review; footprint run on 1 GB |

## Tests

- **Unit:** findings, the text filter, the fixed sentences, hint list, room, choices without values.
- **Part A, attacks, on real PostgreSQL:** a view and functions shadowing `pg_stat_statements` in the app's database and in `postgres`; `ALTER ROLE ... PASSWORD` and a comment with an address; a second preload library.
- **Integration (Docker in CI):** a database with a stuck transaction, a full one, a wrong password; a copy with two databases and a volume, a cut in every step; a known secret looked for in all logs, records and answers.
- **By hand on a 1 GB test server:** a reading while the database is busy; a copy of a 2 GB project beside the live one.

## Part A: what building it settled

- **A1:** the Health page is a page of its own, linked from the database. It reads once when it is opened and again on "Read again". Nothing else reads.
- **A2:** Redis needs `INFO` and the slow log only (the limits are in `INFO`). The slow log is read through a constant script that returns the command's name, so no argument leaves Redis.
- **A3:** the statements that the reading leaves out of the slow queries are the administrator's own in the database `postgres`, which are ServerDock's.
- **A6:** the deploy is a redeploy of the live version, so saved changes of the service that are not deployed yet are applied with it. The dialog says so. After a major version upgrade the extension is missing (dumps do not carry `postgres`); "Turn on slow queries" makes it again without a restart.
- **Memory (S3):** `pg_stat_statements` takes about 2.1 MB of shared memory (PostgreSQL 17.6, default settings). A measurement on a 1 GB server is still to do by hand.

## Part A: review changes and where they are solved

| Review change | Where solved |
|---|---|
| Security R1: the read runs an app's code as superuser | A3; T2; step S1 and its attack test |
| Security R2: `pg_stat_statements` keeps passwords and comments | A4; A6 (`track_utility = off`); step S1 |
| Security R3: the agent must do the leaving out | A2; step S2 |
| Systems 1: never replace `shared_preload_libraries`; extension in `postgres` | A6 steps 1 to 3; A3; step S3 |
| Systems 2: ClickHouse | Out of scope; A2. Whether it can be copied (B3) is left to part B |
| Security Should 4 and 5, Systems Should 3, R7 (code always for slow queries) | A6, A4, A5, Actions |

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
