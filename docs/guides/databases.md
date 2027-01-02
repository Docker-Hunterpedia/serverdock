# Managed databases

Create a database with a few clicks, back it up, restore it, and look at its data. This page also says what ServerDock holds fixed on a database it created.

**You need:** to be an administrator. Members can read the backups but not change anything. For backups you also need a place to put them: see [where the copies go](volume-backups.md#where-the-copies-go).

**It takes** about 5 minutes to create a database and set up its backups.

## Create a database

### 1. Open Databases

In the menu, press **Databases** (1), then **New database** (2).

![The Databases page. Highlighted: 1, Databases in the menu; 2, the New database button.](images/databases-1-open.webp)

### 2. Fill in the form

1. Choose the **Engine**: PostgreSQL, MySQL or Redis, and MongoDB or ClickHouse if this server can run them. The page says why when it cannot.
2. **Project** is the project of the services that use the database.
3. **Name** is the host name your other services connect to, for example `db`. For PostgreSQL, MySQL and MongoDB there is also **Database name (optional)**; the default is `app`. ClickHouse's database is always named `app`.
4. Leave **Start it now** ticked, and press **Create database**.

A password is generated and stored as a secret variable.

![The form New database. Highlighted: 1, the engine; 2, the project; 3, the name; 4, Create database.](images/databases-2-new.webp)

## Connect your app

### 3. Read the Connect card

Open the database. The card **Connect** shows the **Host**, **Port**, **User** and the **Connection string**. The host works for services of the same project.

The password is not shown here. Press **reveal it on the service's Environment page**.

![The card Connect with host, port, database and user. Highlighted: the link reveal it on the service’s Environment page.](images/databases-3-connect.webp)

### 4. Show the password

Under **Saved secrets**, choose the password variable (here `POSTGRES_PASSWORD`) and press **Show**.

![The card Environment variables of the database. Highlighted: the Show button next to POSTGRES_PASSWORD under Saved secrets.](images/databases-4-password.webp)

To connect from another machine, see **Access from outside** on the database's page and [public ports](public-ports.md).

## Back up the database

### 5. Choose a schedule

On the database's page, in the card **Backup schedule**:

1. Choose **When to back up** (1): **Daily at 03:00**, **Every 6 hours**, **Weekly on Sunday at 03:00**, **Off**, or **Custom (cron)**. The times are in the **Timezone** below.
2. **Backups to keep** (2) is 1 to 90. Older scheduled and manual backups are deleted from the target after each backup.
3. **Days between restore tests** is 0 to 90; 0 is off. When the last test is that old, the next scheduled backup is restored into a temporary database, read back and removed. This needs free memory and disk space.
4. Press **Save schedule** (3). To make one backup at once, press **Back up now** (4).

![The card Backup schedule. Highlighted: 1, when to back up; 2, backups to keep; 3, Save schedule; 4, Back up now.](images/databases-5-schedule.webp)

The card says where new backups go. If no target is saved, backups cannot run: set one in **Settings › Backups › Storage**.

### 6. Check the backups

The card **Backups** lists them. **Verified** means the backup was made and checked, and only such a backup has a **Restore** button. Press **Test a restore now** (1) to try a restore without touching your database.

![The card Backups with three verified backups. Highlighted: 1, Test a restore now; 2, the Restore button of the newest backup.](images/databases-6-backups.webp)

## Restoring a backup

### 7. Restore

Press **Restore** on the backup you want. A window says what happens. Type `<project>/<name>` (1), then press the **Restore** button (2).

![The window Restore shop/db from backup 12. Highlighted: 1, the field to type shop/db; 2, the button Restore shop/db.](images/databases-7-restore.webp)

The database's current data is replaced. A new backup of the current data is taken and verified first; if that fails, nothing is restored. Connections may fail while the restore runs. Press **Refresh** (the button with two arrows) to follow it in the card **Restores**.

Before the database is touched, ServerDock downloads the whole backup, decrypts it and compares it with what it uploaded. A damaged, incomplete or unreadable backup is refused: the restore says **nothing was restored** and why. So a restore downloads the backup twice.

If the download or the database fails after that, while the data is loading, the restore fails and the database can be partly restored. ServerDock says so and names the backup it took just before. That backup is kept while the database is marked this way. A Redis can be left stopped by this: restore the named backup, and it starts again.

**MySQL: keep room on the disk.** A restore of a MySQL database is written to its binary log, as other changes are. It can need about the size of the data once more on the disk until MySQL removes the old log, which takes up to 30 days by default. The one exception is a backup of MySQL 9 made by an earlier ServerDock version: it is not written to the log.

## Restoring a Postgres backup

A backup is loaded as the database's superuser. Loading it runs code that is in it, such as the functions behind `CHECK` constraints, domains, indexes and materialized views. If your database has **other users who may create tables or functions**, their code then runs with all rights inside the database's container.

With the one user that ServerDock creates, nothing changes: it is a superuser already. With more users, restore only backups you trust. Restore tests run in a separate container without a network, which is removed afterwards.

## When a backup waits for a locked table

A backup of Postgres or MySQL waits **30 minutes** for a locked table. Then it gives up, and the reason in the database's **Backups** card names a locked table, for example: *Table "orders" (schema "public") is locked, and 2 more.* The alert says the same. ServerDock's own notification on a phone does not carry the name; other channels that also arrive on a phone (ntfy, Gotify, Pushover, Telegram) carry the whole reason. The earlier backups are kept, the next scheduled backup runs as usual, and an update that makes a backup first does not start.

MySQL can also end a backup at once with *Deadlock found when trying to get lock (1213)*, when an `ALTER TABLE` waits for a table the backup has already looked at. It means the same: let the change finish, then run the backup again.

The usual causes are a migration that is still running or a session that opened a transaction and never closed it. A long read is enough when an `ALTER TABLE` waits behind it: the backup then waits behind both. ServerDock asks which tables are locked right after giving up, so the table it names may not be the one the backup waited for.

The failed backup shows the reason in the **State** column, with a **Guide** button that opens this page.

![The card Backups with a failed backup. Highlighted: its row, which says that the dump waited 30 minutes for a locked table and names the table orders.](images/databases-8-locked.webp)

### Find the session that holds the lock

Open the database's service (**service page** under the database's name) and press **Terminal**.

![The page of the database service. Highlighted: the Terminal button.](images/databases-9-terminal.webp)

In the terminal, start the client: `psql -U <user> <database>` for Postgres (both are on the **Connect** card), or `mysql -u root -p` for MySQL (the password is in `MYSQL_ROOT_PASSWORD`). Then ask it.

In Postgres, the transactions that have been open longest:

```sql
SELECT pid, usename, state, now() - xact_start AS open_for, left(query, 80) AS last_query
FROM pg_stat_activity
WHERE datname = current_database() AND xact_start IS NOT NULL AND pid <> pg_backend_pid()
ORDER BY xact_start;
```

In MySQL, who holds or waits for a lock on a table:

```sql
SELECT t.processlist_id, t.processlist_user, t.processlist_time AS seconds, l.object_name, l.lock_type, l.lock_status
FROM performance_schema.metadata_locks l
JOIN performance_schema.threads t ON t.thread_id = l.owner_thread_id
WHERE l.object_type = 'TABLE' AND l.object_schema = DATABASE() AND t.processlist_id <> CONNECTION_ID();
```

End the session from your application, or with `SELECT pg_terminate_backend(<pid>);` (Postgres) or `KILL <id>;` (MySQL), when you know what it does: ending it undoes its unfinished work. ServerDock never ends a session by itself, because it cannot know whether that work is a migration you want to finish. Then run the backup again.

## Backups from CI (API tokens)

A job can make a backup before every deploy.

### Create the token

Open **Settings › API tokens** and press **Create a token…**. Give it a **Name** (1), choose **Admin** under **Access** (2), because a backup needs it, and press **Create token** (3). Copy the token: it is shown only once. Keep it in your CI's secret store. An Admin token can do everything an API token may, so keep it safe.

![The window Create a token. Highlighted: 1, the name; 2, Admin under Access; 3, the button that creates the token.](images/databases-10-token.webp)

### Call it from the job

Use your panel's address and your database, with the token in `SERVERDOCK_TOKEN`:

```sh
curl -fsS -X POST https://panel.example.com/api/v1/actions/backups.run \
  -H "Authorization: Bearer $SERVERDOCK_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"service":"shop/db"}'
```

`backups.run` with an API token queues a backup, so a job can back up before every deploy. A token is refused while a backup that a token asked for is already waiting or running for that database, and for 10 minutes after the last one it asked for, a failed one counted. These backups show the kind `token` and are kept apart from the scheduled and manual ones: the database's "keep" number applies to them on their own, so a job can never push out the others.

Copies of a volume work the same way, 10 minutes apart, with two more limits. A token may only copy a volume that has a schedule, in the schedule's mode. A copy that stops the app is one attempt per volume in 6 hours, a failed one included, because each stops the app.

## Connection pooler for Postgres

For apps that open many connections. A pooler (PgBouncer) lets many client connections share a few to Postgres. It is off until you switch it on, and only for databases on this server. It runs as a second small service in the same project, with a memory limit of 64 MB; it used 10 to 20 MB in our measurements.

### Add the pooler

Open the database and find the card **Connection pooler**. Choose the **Pool mode** (1), **Client connections** and **Connections to Postgres**, then press **Add pooler** (2). ServerDock signs in to the database with the current password first, then deploys the pooler.

![The card Connection pooler, switched off. Highlighted: 1, Pool mode; 2, Add pooler.](images/databases-11-pooler-off.webp)

### Use the pooled address

The card now shows a **direct** and a **pooled** address. Only the host differs. ServerDock never changes your apps' variables, so put the **Pooled address** (1) into an app yourself, and **use the direct one for migrations**. After a change of settings or of the password, press **Update pooler** (2).

![The card Connection pooler, switched on and running. Highlighted: 1, the pooled address; 2, Update pooler.](images/databases-12-pooler-on.webp)

| Setting | Default | Range |
|---|---|---|
| Client connections | 200 | 10 to 2,000 |
| Connections to Postgres | 10 | 1 to 50, at most a third of what the database allows |

- **In transaction mode** (the default), `LISTEN`, session `SET`, session advisory locks and temporary tables do not work through the pooler; prepared statements do. Use session mode or the direct address for them.
- **After a change of the database's password,** choose **Update pooler**. Until then the old password still signs in through the pooler. The update first checks the new password against the database.
- The pooler has no public port, and only its card changes what it runs.
- Deleting the database deletes its pooler too.

**Remove pooler** asks you to type the database's name. Apps that use the pooled address stop working.

## Looking at the data

An admin can turn on **Data** for PostgreSQL, MySQL and Redis 7 or later, on the panel's own server. ServerDock then adds an account named `serverdock_reader` to the database. Turning it off removes the account, or only locks it when it owns something.

It cannot change your app's tables. ServerDock writes every query itself and runs it in a read-only transaction; the account alone could still make temporary tables, large objects and notifications.

### Open Data

On the database's page, press **Data** under its name.

![The database page. Highlighted: the link Data under the name shop/db.](images/databases-13-data-link.webp)

### Turn it on

Press **Turn on the data explorer**.

![The card The data explorer is off. Highlighted: the button Turn on the data explorer.](images/databases-14-data-on.webp)

### Read the tables

Press the name of a table to see its rows, 50 at a time, with **Previous rows** and **Next rows**. At most 10,000 rows can be looked through. For Redis there is a card **Keys** instead: type a **Pattern**, press **Show keys**, and press a key.

![The page Data of shop/db with the tables and the rows of public.products. Highlighted: the table public.products.](images/databases-15-rows.webp)

**Turn off and remove the account** on the same page switches it off again.

### What the account can and cannot do

Tried by hand as the account on PostgreSQL 17 and 18, outside a read-only transaction: writing, creating, dropping, altering, granting, locking, sequences, `COPY`, server files and configuration are refused. PostgreSQL allows these to every role that can sign in, and ServerDock does not change the `PUBLIC` grants of your database: create a temporary table, create a large object, change the account's own password and settings, `pg_notify`, advisory locks and `pg_logical_emit_message`. Not tried: a `SECURITY DEFINER` function of your app that `PUBLIC` may execute could write when somebody calls it by hand with the account. In the explorer's read-only transaction such a write is refused.

- Opening a view runs its query.
- Some PostgreSQL tables and views are listed but not opened: one that reads from another server, and one that belongs (itself, its schema, a partition below it, what a view reads, or a column type) to a role that is not a superuser; for the `public` schema the database's owner counts. Reading it could run that role's code with the account's right to read everything. With the one user that ServerDock creates, everything opens.
- A value over 1 MiB as stored is not read, and the page says `too large to show`. The same holds for text stored compressed over 64 KiB, for `jsonb` and arrays stored compressed over 8 KiB, for `jsonb` and `numeric[]` that hold a number of 1e100 or more or with over 100 decimals, for an array of more than 10,000 elements, and for composite, range and other such types over 256 bytes: showing their start would unpack all of it in the database's memory. The account may use at most 256 MB of temporary files.
- If you open a PostgreSQL database to the network, the account can sign in from there too, with its password, which ServerDock never shows.
- Redis: only database 0 is read. A read of keys that takes longer than 15 seconds ends; a narrower pattern helps.
- MySQL's own databases (`mysql`, `sys`, `information_schema`, `performance_schema`) are not opened.
- The database's own rules (row level security) can hide rows. The page says so instead of showing an empty table.
- If the PostgreSQL account came to own something (a table somebody gave it), it is not removed: it loses its login, its password and its memberships, and keeps what it owns. Turning off says which database holds what, and the explorer can be turned on again after you gave those things to another role or removed them. The same holds for rights in a database that takes no connections.
- After a restore, an upgrade or a switch to an older volume the account may be missing; the page offers to turn it on again.
- If the database does not answer, turning off says so and changes nothing. If it stops partway (for example on a lock), the account can no longer sign in, and the answer says to try again. To remove the account by hand: in PostgreSQL, in every database, give what it owns to a role of your choice that is not a superuser (or remove it), then `DROP OWNED BY serverdock_reader;`, and once `DROP ROLE serverdock_reader;`. `DROP OWNED` alone deletes what the account owns. In MySQL `DROP USER 'serverdock_reader'@'localhost';`, in Redis `ACL DELUSER serverdock_reader`.

## Variables of the image

A database keeps its password. Of the variables each image reads, only these may be set:

| Engine | Allowed |
|---|---|
| Postgres | `POSTGRES_PASSWORD`, `POSTGRES_USER`, `POSTGRES_DB`, `POSTGRES_HOST_AUTH_METHOD` (`scram-sha-256` or `md5`) |
| MySQL | `MYSQL_ROOT_PASSWORD`, `MYSQL_PASSWORD`, `MYSQL_USER`, `MYSQL_DATABASE` |
| MongoDB | `MONGO_INITDB_ROOT_USERNAME`, `MONGO_INITDB_ROOT_PASSWORD`, `MONGO_INITDB_DATABASE` |
| ClickHouse | `CLICKHOUSE_USER` (`app`), `CLICKHOUSE_PASSWORD` |

Every other variable that starts with `POSTGRES_`, `MYSQL_`, `MONGO_` or `CLICKHOUSE_` is refused: it can open the database, replace the password (`*_FILE`), or put it on a command line. The Redis image reads none. The command and the config files of a database cannot be changed either (a Redis command that lost its password can be set back to the original one).

**A database that already has such a variable keeps running.** Its next deploy, redeploy, rollback or clone is refused and names the variable: remove it, then deploy. Removing `POSTGRES_HOST_AUTH_METHOD=trust` does not close a Postgres that was first started with it, because the rule was written into its data then: change `trust` to `scram-sha-256` in `pg_hba.conf` in the data directory and restart it.

## Changing a MongoDB password

MongoDB keeps the password of its first start. Change it in the database first (`db.changeUserPassword`), then in the variable, then deploy. Backups fail between the two steps. A deploy whose password the database does not accept fails at once, and the version that ran is started again. ClickHouse reads the variable at every start.

If the first start of a MongoDB was cut short, its user was never made and it cannot become healthy: delete the database and create it again.

## Who can see a password

Passwords are secret variables of the service. Someone with root on the server can read them from the container. The MongoDB image also passes the password to `jq` as an argument during the first start, so it is in the server's process list for that moment.

## What a new ClickHouse and MongoDB are set to

- ClickHouse sends no crash reports and no logical errors to its maker.
- Its server log is kept at warnings, 3 files of 10 MB.
- Its query log is kept for 3 days. The part, query metric, metric, text, trace, error, processors profile, query thread, query views, background pool and asynchronous metric logs are off.
- MongoDB's shell does not ask its maker for updates.

These files cannot be changed. After a lost master key, save the service's config files with an empty list (`services.files_set`) and ServerDock writes them again. The variables were lost too: Postgres, MySQL and MongoDB keep their password in the data, so set the password variable to the one the database was made with. A restore of a ClickHouse needs free disk space of twice the backup's size.
