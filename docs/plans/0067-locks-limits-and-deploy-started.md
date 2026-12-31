# Plan 0067 — Locked tables, a limit below use, and "Deploy started" (Phase 3A: A17, A18, A19)

**Status:** Approved with changes worked in (table at the end). **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), A17 to A19. **Builds on:** [0055](0055-why-it-failed-and-lost-login.md) (why it failed), 0011 (metrics, alerts), 0042 (databases).

Three parts that share no function. Three people can build them at the same time, with these rules, because they do share files:

- **N1 is merged first.** It changes `raise`, `due` and the slots in `internal/alerts/alerts.go`; the others start from it.
- The new alert code of part 3 is in its own files, `internal/alerts/progress.go` and `progress_test.go`. Part 1 changes only `BackupFinished` in `alerts.go`.
- `cmd/serverdock/server.go` (hooks): parts 1 and 3. `internal/deploy/rundeploy.go`: parts 2 and 3, in different functions.
- `web/src/lib/api-types.ts` is generated again at each merge, never merged by hand.
- Parts 2 and 3 each bring one migration. The number is given at the merge.

## Goal

- **Part 1:** a backup gives up after about 30 minutes on a locked table and names the table when it is known.
- **Part 2:** a memory limit below what the app recently used gives a warning with both numbers, at saving and before the deploy.
- **Part 3:** a channel can ask to hear when a deploy starts and how it ends. No result is dropped as a repeat.

## Out of scope

- Restores that wait for a lock. `pg_restore --clean` can wait for the app's open transactions. That is a different command with a different answer; it stays under the 6-hour limit.
- Ending the session that holds a lock. ServerDock never does this.
- Warnings about CPU, about extra processes, and a proposed limit.
- "Deploy started" on phones, for builds, restarts and scheduled jobs.

# Part 1 — Locked tables

## What exists

- `dumpSpec` in `internal/backup/dump.go` is the only place that makes dump commands. Manual, scheduled and token backups, the copy before a restore and before an automatic update (`PreUpdate`) all go through it. So does an upgrade (`convert.go`).
- A preview gets its data from the newest verified copy (`NewestReadBack`, `CopyInto`), so it takes no dump. The load of plan 0057 is not on this branch; its safety copy must use `dumpSpec` too.
- The bound today is `agent.BackupOpTimeout`, 6 hours. The service's lock is held all that time, so a deploy of the database waits too.
- `stderrTail` keeps the first 4 KiB of an error. `execText` cleans it to 200 characters. `Engine.BackupFinished` sends fixed words without a reason.

## Facts

| Engine | Fact | Source |
|---|---|---|
| Postgres | `--lock-wait-timeout` fails "if unable to lock a table within the specified timeout"; whole milliseconds work with every version | [pg_dump](https://www.postgresql.org/docs/17/app-pgdump.html) |
| Postgres | It is a `statement_timeout` around `LOCK TABLE a, b, c … IN ACCESS SHARE MODE`. **One statement names many tables** (up to about 100 KB of text), so the error does not say which one was locked | [`getTables`](https://github.com/postgres/postgres/blob/REL_17_STABLE/src/bin/pg_dump/pg_dump.c) |
| Postgres | On failure it prints `query failed: <server's message>` and `Query was: LOCK TABLE …`, then exits with 1 | [`die_on_query_failure`](https://github.com/postgres/postgres/blob/REL_17_STABLE/src/bin/pg_dump/pg_backup_db.c) |
| Postgres | pg_dump itself sets `lock_timeout = 0`, so `PGOPTIONS` cannot bound its other waits (sequences, the system catalog). These keep the 6 hours | `setup_connection`, same file |
| MySQL | `--single-transaction` takes no table locks, but `ALTER`, `DROP`, `RENAME` and `TRUNCATE` are not isolated from it. It still needs metadata locks | [mysqldump](https://dev.mysql.com/doc/refman/8.4/en/mysqldump.html) |
| MySQL | `lock_wait_timeout` bounds metadata locks, also for `FLUSH TABLES WITH READ LOCK`. **The default is one year.** It counts for each lock, not for the whole dump | [variables](https://dev.mysql.com/doc/refman/8.4/en/server-system-variables.html#sysvar_lock_wait_timeout) |
| MySQL | mysqldump 8.4 has `--init-command`. We did not find it in the manual of 8.0 | same page; [8.0](https://dev.mysql.com/doc/refman/8.0/en/mysqldump.html) |
| MySQL | An option with the prefix `--loose-` that a program does not know gives a warning, not an error | [modifiers](https://dev.mysql.com/doc/refman/8.4/en/option-modifiers.html) |
| MongoDB | Reads such as `find` are lock-free since 5.0 and do not wait for a collection's exclusive lock | [concurrency](https://www.mongodb.com/docs/manual/faq/concurrency/) |
| Redis | `--rdb` asks for a snapshot; there are no table locks | — |
| ClickHouse | Waiting for a table lock ends by itself (`lock_acquire_timeout`, 120 seconds). Only a secondary source says so: to be proven in L2 | — |

**Versions.** ServerDock manages Postgres 17 and 18 and MySQL 8.4 and 9.7 (`internal/databases/versions.go`). **MySQL 8.0 and MariaDB are not managed databases here**, so ServerDock never dumps them. If MariaDB is ever added, its `mariadb-dump` needs its own check: we found no `--init-command` in the parts of its [source](https://github.com/MariaDB/server/blob/11.4/client/mysqldump.cc) that we read, and Performance Schema is off there by default (research 09).

## Design

**D1. Two arguments, one constant of 30 minutes.**

- Postgres: `--lock-wait-timeout=1800000`.
- MySQL: `--loose-init-command=SET SESSION lock_wait_timeout=1800`. It changes the dump's own session only. With `--loose-`, an image without the option keeps making backups as today; without it, every backup there would fail.
- MongoDB, Redis and ClickHouse: no change.

MySQL may meet several locked tables one after another. Each gets 30 minutes, and the first that is not free ends the dump. The 6 hours stay as the outer bound.

**D2. The agent recognises the case by time and text together.** `DumpSpec` gets `LockWaitS` and `LockCmd`. A dump that failed counts as "locked" only when it ran at least `LockWaitS` **and** stderr has `statement timeout` with `LOCK TABLE` (Postgres) or error `1205` (MySQL). A table name can hold any text, so text alone is not enough. Everything else keeps today's error.

**D3. The name comes from the database, not from the error text.** Right after such a failure the agent runs `LockCmd` once in the same container, for at most 30 seconds, like `SizeCmd`:

- Postgres: relations of this database in `pg_locks` with mode `AccessExclusiveLock`, **held or waited for**. A waiting `ALTER TABLE` blocks the dump just as well: the dump queues behind it. Joined with `pg_class`, only `relkind` `r` and `p`: these are what pg_dump locks, and `ALTER TABLE` locks indexes too, which must not be named as tables. System schemas are left out.
- MySQL: `performance_schema.metadata_locks`, object type `TABLE`, lock type `EXCLUSIVE` or `SHARED_NO_READ_WRITE`, in this database. Run with `--raw`: without it `mysql` escapes backslashes and damages the JSON.

Each table counts once, also when one session holds it and another waits. The query prints **one** JSON array: schema, name, and the real number of such tables. So "and 2 more" is a true number, and a line break in a name cannot make a second row. No answer, no row or Performance Schema off: the name is not known, and the message says only that a table was locked. The lock may be gone by then, or another table may have been locked since. So the message says "is locked", not "was the cause".

**D4. A name is data of the app.** One function, `quoteTable`: letters, digits, `_`, `$`, `-` and spaces stay, everything else becomes `?`, at most 64 **bytes** each for schema and table, cut between characters, in quotes. The stored error is cut at 480 bytes, so the whole sentence with two longest names must stay below that (unit test). A dot becomes `?` too, and schema and table are written apart, so that no chat program turns `public.app` into a link.

> the dump waited 30 minutes for a locked table and gave up. Table "orders" (schema "public") is locked, and 2 more. Look for a migration or a transaction that was left open, then run the backup again.

**D5. The alert says it too.** The sentence starts with a constant `store.LockWaitNote`. `OnFinished` and `BackupFinished` get the id of the backup's row: `Runner.finished` finds it by `backups.job_id` of this very job, and `SettleInterrupted` (`targetuse.go`) passes its own row's id. A backup that failed before it wrote a row has id 0, and nothing is added. Never "the newest failed row of the service": that could be Monday's lock in Tuesday's alert, or a row of `PreUpdate`. The sentence is added only when that row failed and its stored error is exactly `the backup failed: ` + that constant and what follows. This is the way `DeployFinished` handles `NewDataNote`. Text of a database cannot take that place, because its errors are stored as `the backup failed: the dump command failed (…)`. A push on a phone keeps its fixed words.

**What the user sees:** the reason on the database's Backups page, in `backups.list` and in the alert. Earlier copies are kept and the next scheduled run is queued as always. An automatic update whose first copy fails does not start, as today.

**Actions and roles:** none new, none changed.

## Threats and failure modes

| Case | Answer |
|---|---|
| A table is named to look like a command, a mention or a link | D4; `notify` escapes for each service as well |
| The name is private to the project | It goes to channels that already get this project's alerts, never to a push. The guide says so |
| The app holds a lock on purpose to stop backups | Possible today too, for 6 hours. Now it is told after 30 minutes |
| The target closes the connection while the dump waits | The dump fails as it would today. To be proven with SFTP in L2 |
| `LockCmd` hangs on a locked catalog | 30 seconds, then "not known" |

## Steps, tests, footprint

| # | Step | Proof |
|---|---|---|
| L1 (S) | Arguments, `LockWaitS`, `LockCmd`, recognising, `quoteTable`. `LockCmd` is emptied where `SizeCmd` is (verify, `convert.go`) | Unit: exact arguments with 1800000 and 1800; the text without the time and the time without the text are not "locked"; names with quotes, line breaks, `@everyone`, an address, bidi marks and 200 characters; an Arabic name stays readable; two longest non-Latin names leave the advice whole |
| L2 (M) | `TestIntegrationDumpWaitsForALock`, real images: Postgres 17 and 18, MySQL 8.4 and 9.7, with the limit lowered to 3 seconds by a package variable | A second session holds `LOCK TABLE … ACCESS EXCLUSIVE` (MySQL: `LOCK TABLES … WRITE`): fails after about 3 seconds and names the table among 200 others. A long `SELECT` and a waiting `ALTER TABLE`: the same. Lock let go after 1 second: the dump is whole. Ten locked tables: "and 9 more". An `ALTER TABLE` on a table with indexes names the table only. A name with a quote, a backslash and a line break, on Postgres and MySQL. Performance Schema off: no name, right sentence. An unknown `--loose-` option still makes a dump. In CI beside `TestIntegrationDumpScripts` and in its pass check, so that a skip fails. **L2 is a condition of the merge:** the MySQL facts and `--loose-` are read, not yet tried |
| L3 (S) | Backup id in the hook, alert sentence, guide | Unit: named, not named, a database error that contains the constant's words; Monday locked, Tuesday fails before its row: Tuesday's alert names nothing; a failed `PreUpdate` row is not used; an interrupted backup. Check whether a backup job can be tried twice; if so, a second try without a row must not use the first one's |

**Guide:** `docs/guides/databases.md`, new section "When a backup waits for a locked table": what it means, how to find the open session in Postgres and MySQL, why ServerDock does not end it. A Guide link beside the failed backup.

**Footprint:** nothing while idle. One short query after a failed dump. No dependency. A failing backup now holds the service's lock for 30 minutes and not for 6 hours.

**Found while building part 1 (L2).** MySQL 8.4 can end a dump at once with a deadlock (error 1213) when an `ALTER TABLE` waits for a table the dump has already looked at: no 30 minutes, and today's error, so D2 is unchanged. MySQL 9.7 waited and named the table. A temporary table of an `ALTER TABLE` (`#sql...`) was named first there, so the query leaves those out (D3).

# Part 2 — A limit below what the app used

## What exists

- `internal/metrics` reads each container's cgroup every 15 seconds. 24 hours of samples stay in memory; `metrics_10m` keeps **averages of 10 minutes** for 30 days.
- The number is `memory.current` minus `inactive_file`. **`active_file` is still in it:** file cache that the kernel can take back. The value is the **sum** of all containers of a service: copies, extra processes, and the old and new version during a deploy.
- Only this server is measured, at most 64 services.
- `services.set_resources` saves; `checkHostLimits` in `rundeploy.go` already puts a warning (`memoryWarning`) into the check stage. `ServiceOut` has `warnings` with code and message, and `ConfirmDialog` can show warnings.

**So today's number would warn falsely,** in three ways: cache counted as use, several copies against the limit of one container, and two versions during a deploy. An average would also hide the short peaks that hit a limit.

## Design

**D6. One new number: the highest sample of one container, without file cache.** Migration: `ALTER TABLE metrics_10m ADD COLUMN mem_peak_bytes INTEGER`. In each tick, for each container of the app itself (extra processes left out), `memory.current - inactive_file - active_file - slab_reclaimable`; the highest in 10 minutes is written with the row that is written anyway. `slab_reclaimable` is the kernel's memory for file names and the like, which it can take back too; an app that touches many files would be warned falsely with it. cgroup v1 does not list it in `memory.stat`, so there it is not subtracted. A result below 0 is no value.

After a restart two writes can meet in one 10-minute row, and today's `ON CONFLICT` overwrites. For the peak the larger one stays: `COALESCE(max(old, new), old, new)`, because SQLite's `max` gives NULL when one side is NULL.

The values come from the `memory.stat` that is read already. Taking one container and not the sum removes the copies and the deploy overlap. `metrics.Target` gets a flag for this, from the label `io.serverdock.process`. The graph and the "high memory" alert keep today's number.

Shared memory, such as Postgres' own buffers, still counts: it is not file cache that can be dropped ([cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html), `shmem`).

**D7. "Recently" is 7 days.** One function, `recentMemory(ctx, service)`: the highest `mem_peak_bytes` of the last 7 days and its day. It gives **nothing** when fewer than six rows have a value (one hour of running), so also right after the update to v0.3.0, for apps on other servers, for static sites and above 64 services. An error in the query gives nothing as well.

**D8. When it warns.** Limit in MB lower than the peak in whole MB, rounded down. No limit, an equal or a higher one: nothing.

> The limit is 256 MB, and this app used up to 412 MB on 28 December. With this limit it may be stopped for using too much memory.

"May" is right: some programs use less when they get less. An app that is already at its limit is measured below it, so this warning cannot say how much it would like to have.

**D9. At saving.** `services.set_resources` saves as always and returns the warning in `service.warnings`, code `memory_below_use`. The Resources form shows it above "Deploy now", with a status icon and text, and it is read out with "Saved". The field stays as typed. Nothing is asked again.

**D10. Before the deploy.** `services.get` returns the same warning, with one query on the primary key; `services.list` does not. The dialogs for Deploy, Build and deploy, and Redeploy show it as a warning line; the button keeps its name. There is no second question. "Deploy now" stands directly under the warning.

**The dialog knows the panel's limit only.** A lower limit in `serverdock.toml` is known for sure only when the commit is built. Then the dialog is silent and the deploy itself warns (D11). The guide says this. The other way round cannot mislead: the smaller of the two counts, so a panel limit that is too low is too low with any file.

**D11. Everything without a dialog gets a line, never a stop.** API tokens, MCP, the CLI, webhooks, automatic updates and `serverdock.toml` all end in the same run. `checkHostLimits` compares the limit **frozen in this deploy** (with a file that is the smaller of the file's and the panel's) and adds a line to the check stage. It has its own field beside `memoryNote`, so `memoryWarning` stays. The stage's detail is cut at 256 bytes, so the line is short and comes **first**, before the addresses: "limit 256 MB, used up to 412 MB on 28 December". The full sentence goes to the deploy's warnings (`rn.warn`). It shows on the deploy's page and in `deploys.get`. A failed query adds nothing and fails nothing. A rollback to a version with a lower limit gets the line too.

**D12. Why it failed.** The card for `oom` with a limit (plan 0055, D2) adds: "The most measured in the last 7 days was 412 MB." (Changed at review: the stopped container may never have been measured, so "it used up to" could stand beside "ran out of memory" and contradict it.) The button stays "Raise the limit to 2N MB". The copied question does not change.

**Actions and roles:** none new. Whoever may read the app sees the warning, members and read tokens too; CPU and memory are not secret today either. Saving stays with administrators.

**Screens:** no approved mock exists for this. It uses the parts that are there. What the page must not say: "will fail", "enough", or a number for an app that is not measured.

## Failure modes

| Case | What the user sees |
|---|---|
| The app was fixed and needs less now | The warning with its day, for at most 7 days. It stops nothing |
| One unusual job a week ago | The same: the day helps to judge |
| cgroup v1 | The fields are `total_inactive_file` and `total_active_file`; a missing field gives no value, never 0 |
| Metrics are off, or ServerDock was down | Nothing |

## Steps, tests, footprint

| # | Step | Proof |
|---|---|---|
| M1 (S) | Migration, the peak in `Tick`, the flag for extra processes | Unit with written cgroup files, v1 and v2: 900 MB of which 700 MB active cache gives 200; three copies give the largest one; old and new version together give no sum; a missing field gives NULL; `slab_reclaimable` is subtracted on v2. Two writes into one row, higher first, lower first and with NULL on either side: the higher stays. The size of the file read (8 KiB) holds all fields on a real kernel |
| M2 (S) | `recentMemory`, `set_resources`, `services.get`, the check stage | Unit: five rows are silent, six speak; equal limit silent; day 8 silent; static, remote and unlimited silent; a broken query does not fail the deploy; a lower limit from `serverdock.toml` (dialog silent, deploy warns); a token's deploy runs and has the line; both numbers survive in the detail beside ten addresses, `memoryWarning` and the processor note, and `memoryWarning` is still among the warnings. Check who reads the detail's beginning ("address …") |
| M3 (S) | Form, three dialogs, the `oom` card | Playwright: both numbers shown and read out, saving worked, one click still deploys, no warning without data |
| M4 (S) | Real Docker: an app takes 200 MB and reads a 300 MB file again and again | Limit 250: no warning. Limit 128: warning, and the deploy runs. An app that opens 200,000 small files: no warning from that. Whether the kernel really holds the cache as `active_file` is to be proven here. Proven: cgroup v1 (6.18) lists the re-read file as active; cgroup v2 (6.12, Debian 13) as inactive with the multi-generation LRU on and as active with it off. The peak is 200 MB in all three. 200,000 small files on v2: graph 439 MB, peak 0 |

**Guide:** `docs/guides/why-a-deploy-failed.md`, new section "A limit below what the app used": where the number comes from, why it differs from the graph, when nothing is said, and that a limit in `serverdock.toml` is judged by the deploy, not by the dialog. A Guide link in the Resources form.

**Footprint:** 8 bytes for each service in memory; no extra read, no timer. In the database about 5 bytes for each row, at most about 1.5 MB with 64 services over 30 days. One small query when a service page loads.

# Part 3 — "Deploy started"

## What exists

- Channels are rows in `notify_channels`. A channel can be narrowed to projects and apps (`Channel.Gets`), **not to kinds of alerts**. `notify.set` needs a signed-in administrator; tokens and MCP cannot call it.
- `Runner.runDeploy` calls `OnFinished`, which calls `Engine.DeployFinished`. A failure raises `deploy_failed:<service>`. **A success sends nothing;** it only closes the alert. A replaced or cancelled deploy sends nothing either.
- Previews are left out in `Engine.raise`. Phones get loud alerts only, with one fixed sentence for each kind.

**The second result is dropped today: confirmed in the code.** `due` returns "no" for everything within `DedupeWindow` (one hour) of the last send, before it looks at whether the alert is a new event. Two failed deploys of one app within an hour send one message. A test even demands it: `TestEventAlertsSendEveryNewDetail`, last call for deploy 4, "inside the flap guard".

**A second gap:** when a run panics, `finish` is called but `OnFinished` is not, so that failure raises no alert.

**A third gap: some deploys end without a run.** A deploy that waits to be tried again has a queued job and a row that says `running`. A newer deploy, or a cancel, ends it inside the store's transaction (`supersede`, `internal/jobs/store.go`). A second try that is refused early (server not reachable, lock, `jobs.Held`) returns `rn.finish` without the hook. A normal stop of ServerDock ends a deploy with the code `shutdown`; `Engine.Close` may drop that alert, and `AlertInterrupted` looks only for `interrupted`.

## Design

**D13. A failed deploy is never a repeat of another deploy.** `Alert` gets a field `Fresh`: with a new detail, the one-hour guard does not hold it back. Only `deploy_failed` sets it; its detail has the deploy's number. The same deploy told twice (after a restart) stays one message. The guard stays for all other alerts, where flapping is real. It reaches **every** channel and the phones, not only those that ask for "started".

Two limits keep a loop of failing deploys small:

- **Five messages for each app and hour.** The hour begins with the app's first message. The fifth adds: "Until 14:20 UTC, further failures of this app are shown only in the panel." This is decided once, before both `mail` and `phone`. What is over the limit is recorded as `capped` with `outcome`, not only counted with `suppress`: otherwise the row would still say "sent" from the message before. The added sentence is in the message only, not in the stored detail, because the detail tells one deploy from another.
- **Kept places.** The app's first message of the hour is loud, as today. The second to fifth count as not loud, in `takeSlot` **and** in `takePhoneSlot`, which gets the same reserve: the last five of its 30 pushes are for loud alerts, such as a login reset. This is the bound when many apps fail.

`queuePhone` keeps only the newest waiting push of an alert, so two quick failures may give one push on the phone. The channels get both.

The counts are in memory, for apps that failed within the hour, and begin anew after a restart.

**D14. One switch for each channel, off.** Migration: `ALTER TABLE notify_channels ADD COLUMN deploys INTEGER NOT NULL DEFAULT 0 CHECK (deploys IN (0, 1))`. `notify.set` and `notify.list` get `deploys`. Like the other fields it is part of the complete set: left out means off. In the form, a checkbox: **"Also tell this channel when a deploy starts and how it ends"**. The channel's projects and apps apply. Changing it is not a weakening of alerts, so it is not announced to the other channels.

**D15. Progress is not an alert.** It has its own small path in `progress.go`, `Engine.DeployStarted` and `settleDeploys`: no row in `alerts`, no guard against repeats, no digest, no push, sent silently. With no channel asking, it ends after one query.

| Moment | Message | To |
|---|---|---|
| The run begins, first try only | Deploy started: shop/api. "Deploy #18 started." (or "Rollback started") | channels that ask |
| Success | Deploy finished: shop/api. "Deploy #18 is live." | the channels that got the start |
| Replaced by a newer one, or cancelled | "Deploy #18 was replaced by a newer one" / "was cancelled" | the same |
| Failed for good | the loud `deploy_failed` alert | all channels of the app, once |
| Failed, and that alert did not reach a channel that got the start (a limit, a failed send, no alert was raised) | "Deploy #18 failed." | that channel, once |

Webhooks see the kinds `deploy_started` and `deploy_finished`. Start and end share one thread for each deploy. The text holds names and numbers only: no person, commit, image or log.

**D16. A start always keeps room for its end.** Progress has its own limit of 30 messages an hour, apart from the alerts' limit, so it can never push out an alert. A start takes **two** places at once, its own and its end's. When there is no room, neither is sent and the log says so. An end is then never refused. Places are freed by time, one hour after the start, so an end that comes late or never cannot leak one.

**D17. The deploy's row decides, not the hook.** The migration also adds `deploys.start_told TEXT` (the ids of the channels that are told, as JSON) with a partial index on rows where it is set. It is written before the start is sent. `settleDeploys` reads the rows where it is set and the status is final, sends the end that the **row** states, and then empties it. It runs:

1. at every start of a deploy (before the new "started", so that "replaced" comes first) and at every end;
2. in the 10-minute rollup hook, only while a told deploy is open, and before the check that returns when no app runs. No new timer;
3. once after ServerDock starts, after the boot pass has ended the interrupted deploys.

So an end reaches the channel also when a deploy was replaced or cancelled while it waited to be tried again, when its second try was refused early, when a hook reported the wrong thing after a race, and when ServerDock stopped before the end was sent. The latest it comes is about 10 minutes late, or with the next start of ServerDock.

- **A failure:** settling runs after the alert in the same queue. It compares the alert's row: same detail, `send_state = 'sent'`, and the channel's name in `sent_to`. If not, it sends "Deploy #18 failed" there.
- **Sent, but not yet emptied when ServerDock dies:** the end can come twice. That is better than never.
- **A row whose deploy ended more than 24 hours ago** is emptied without a message, so that a restored database does not tell old news.
- A deploy that was replaced before it first ran never started. Nothing is said about it.

**D17a. The hooks.** `OnStarted(service, deploy, number, kind)` is called after `begin` succeeded, on the first try only. `OnFinished` is also called when a run panics.

**D17b. A normal stop is told at the next start,** to all channels. `AlertInterrupted` also reads deploys that failed with `shutdown`. Their end lies before the new process, so for them the time bound is "ended within the last 24 hours", and only the app's newest deploy counts. A deploy is skipped when the app's `deploy_failed` row already has the same detail and a send result other than `failed`. One function builds the detail for both, so the comparison is exact.

**D18. What is left out, and how much noise the rest makes.**

| Event | Messages to a channel that asks |
|---|---|
| Push or button, one app | 2 |
| Compose project with 8 apps | 16. With D16, 15 deploys an hour are told |
| Two quick pushes | up to 4: started, started, replaced, finished |
| Git app | the start of the **deploy**, after the build. A failed build sends what it sends today |
| Preview | 0, by the same check as in `raise` |
| Automatic image update | No start and no end (`OnStarted` sees the kind). Its failure alerts stay as today: `deploy_failed` and its own `auto_update` |
| Restart, scheduled job, one-off command | 0: they are not deploys |
| Deploy from CI by image webhook | 2, beside the `ci_deploy` alert that exists |

## Threats and failure modes

| Case | Answer |
|---|---|
| A token deploys in a loop to flood a channel | D13 and D16: at most 5 failures for each app and hour, 30 progress messages in all; other loud alerts keep their places on channels and phones |
| ServerDock is killed during a deploy | The next start ends it as "interrupted"; alert and end go out |
| ServerDock is stopped or updated during a deploy | Code `shutdown`: alert and end go out now or after the next start, not twice (D17, D17b) |
| ServerDock stops right after a success | The end is sent after the next start |
| The end cannot be delivered (the channel's server is down) | One try, like other messages. The channel's page shows the error. The guide says "a missing end is not a failure; look in the panel" |
| The channel is switched off or narrowed between start and end | No end is sent |
| A slow channel | It delays the messages behind it, as with alerts today |

## Steps, tests, footprint

| # | Step | Proof |
|---|---|---|
| N1 (M), **merged first** | `Fresh`, the limit for each app, the phones' reserve, the panic path, `shutdown` at the next start | Written first and seen to fail: deploy 3 and 4 fail 10 minutes apart, **both are sent**; also with a success between them; deploy 4 told twice is sent once; an unhealthy app still flaps silently. 40 failures of one app: 5 messages, the fifth says until when, the digest still goes out, another app's first failure is loud, and a login reset still reaches the phone. Many apps failing leave five places on both. The last part of `TestEventAlertsSendEveryNewDetail` is turned round. A run that panics alerts once. A stop during a deploy, then two starts: one alert; the alert already sent before the stop: none; the first start after the upgrade tells nothing older than a day |
| N2 (M) | Migration, `notify.set` and `list`, `progress.go`, `OnStarted` | Each seen to fail without settling: replaced while waiting for a second try; cancelled while waiting; second try refused early; the hook says "failed, not final" and the row says "superseded". Alert limit full, one start told, the deploy fails: the channel hears it once. A stop after the success and before the end. An old told row is emptied silently. An end comes with the progress limit full. Unit: off by default after the migration; a second deploy replaces the first and **both report how they ended**; success, rollback and retry (one start); preview and automatic update silent; a limited channel; the full limit sends neither; a failure reaches an asking channel once, not twice. With a real deploy: start before end, for two deploys in a row |
| N3 (S) | Checkbox, list, words | Playwright: off for a new channel, kept on edit, keyboard; the API types |

**Guide:** new `docs/guides/notifications.md` (there is none for channels today): adding a channel, projects and apps, what is sent, deploys starting and ending, limits, what is never sent. With pictures, in `site/src/data/guides.ts` under "Logs and alerts", and a Guide link on Settings › Notifications.

**Footprint:** idle 0. No timer and no goroutine of its own (the alert worker starts when there is work). One query at the start of a deploy. With an asking channel, two small writes for each deploy, and one query on a nearly empty index every 10 minutes while a told deploy is open. That the rollup hook runs on every install is to be proven in N2. The guide also names the limit of five failures for each app and hour.

# For all three

**Reviews required:** `security` for part 1 (names from the app reach channels) and part 3 (new field in `notify.set`); `systems` for D13 and D16 to D17b; `accessibility` for M3 and N3; `footprint` with the release; `reviewer` for this plan and each diff. The site is built and its gates run before each push.

**What only a person can test:** a "Deploy started" and its end on a real Telegram, Discord and mail account. A locked table on a real 1 GB server with the true 30 minutes. A week of an own app, then a limit below its peak: is the number believable?

**Would this delay v0.3.0?** No part needs new machinery. Part 1 is small; its integration test is most of the work. In part 3, N1 repairs a fault that exists now and should ship in any case. Part 2 is the one to move if time is short: it needs a migration and a week of data before it is fully useful, so a release later costs little. If only one thing may move, move part 2. The new guide with its pictures is the largest single piece of part 3.

## Decided

1. A second failed deploy within the hour reaches every channel, at most five for each app and hour; the last one says that the rest is only in the panel. Loud alerts keep reserved places, on phones too (D13).
2. An automatic image update reports no start and no end. Its failure alerts stay (D18).

No question is open.

## Review changes

| # | Review change | Where solved |
|---|---|---|
| 1 | Limit for each app, the last message says so | D13; N1 |
| 2 | Reserve on the phones; one push for two quick failures | D13; N1 |
| 3 | Ends without a run: the row decides | "A third gap", D17; N2 |
| 4 | A failure whose alert was not sent still reaches the asking channel | D15 table, D16, D17; N2 |
| 5 | A normal stop (`shutdown`) is told at the next start | D17, D17b, failure modes; N1, N2 |
| 6 | The lock sentence comes from this very backup's row | D5; L3 |
| 7 | `--raw`, tables only, the true count, names cut in bytes | D3, D4; L1, L2 |
| 8 | The larger peak stays; a field of its own and the 256 bytes; the panel's limit in the dialog; `slab_reclaimable` | D6, D11, D10, D6; M1, M2, M4 |
| 9 | Shared files, own file for new alert code, N1 first, generated types, migration number | the rules at the top |
| 10 | Automatic updates: no start, no end, failure alerts stay | D17a, D18; N2 |

Found while building N2:

- The start hook of D17a is named `OnDeployStarted(service, deploy, number, kind)`: `OnStarted` already tells that a stopped service was started again (plan 0052).
- A row says `failed` a moment before the app's hook raises the alert. So another app's start, or the 10-minute hook, leaves a failure younger than one minute alone, or the channel would hear it twice.
- A restore also empties `start_told`: it ends queued deploys at the time of the restore, which the 24-hour rule of D17 does not catch.
- From the code review: the start is reported by every try that begins and said once (so D17a's "first try only" is the first try that begins); the minute is measured from when a hook was called, and until the start of ServerDock was settled a hook leaves other apps' failures alone; after a time-out an end is not tried again.
