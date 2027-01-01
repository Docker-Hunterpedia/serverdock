# Find out why a database is slow or full

The **Health** page of a database reads its numbers once, when you open it and when you choose **Read again**. Nothing is read at other times and nothing is stored, so there is no history. It needs a signed-in administrator. An API token or an AI client cannot read it.

Open the database, then choose **Health** under its name. It works for databases on the server that ServerDock runs on. Health is not available for ClickHouse.

![The health of a database: its numbers and what stands out](images/database-health-page.webp)

## What it shows

| Database | Numbers | Slow queries |
|---|---|---|
| Postgres | Connections, size, cache hits, longest query, waiting for a lock | After you turn them on |
| MySQL | The same | If `performance_schema` is on |
| Redis | Clients, memory, keys removed for space | The slow log, command names only |
| MongoDB | Connections, size, cache | Not yet |

A number that the database did not give says "Not available". It is never shown as zero. The size is asked for last and by itself: on a very large database it can be missing while the rest is there.

**What we found** lists at most five things that stand out, each with what to try: more than 80 % of the connections used, a query that has run for more than 5 minutes, a transaction that is open and idle for more than 15 minutes (a piece of work an app started and never finished), cache hits (reads answered from memory) under 90 %, keys that Redis removed for space, and a disk with less free room than the database is large (the disk where Docker keeps its data; when ServerDock cannot see that folder, it says nothing about the disk). "Nothing stands out in this reading" means these rules found nothing. It does not mean that the database is healthy.

## Turn on slow queries (Postgres)

Postgres records query times only with the module `pg_stat_statements`, which is loaded when it starts.

1. On the card **Slow queries**, choose **Turn on slow queries**, read what it says and confirm. You are asked for a two-factor code.
2. ServerDock adds the module to the libraries the database already loads and deploys it again. Its apps lose their connection for some seconds.
3. If the database does not start with it, the setting is taken back and it is started as before. Its deploy has the log lines.

The module uses about 2 MB of the database's memory (measured on PostgreSQL 17). If your database loads it already, nothing restarts.

Turning it on or off is refused while the service has saved changes that are not deployed (deploy them on its service page first), or while a backup, restore, upgrade or deploy of the database is queued or running. It is on only when the database has started with it. A stopped database is not read and nothing is turned on or off for it: start it first. **Turn off** is offered whenever the running database was started with it by ServerDock, also when the database does not answer.

If the database's own start command sets `shared_preload_libraries`, ServerDock does not change it: add `pg_stat_statements` there.

A major version upgrade keeps the setting. Choose **Turn on slow queries** again afterwards; nothing restarts for it.

![The slow queries of a database, with their texts hidden](images/database-health-slow.webp)

## Query texts can hold personal data

The page shows only numbers at first. **Show query texts** is recorded in the audit log. Comments are removed, and every quoted value and every number is replaced by `?`, as far as ServerDock can tell. Names of tables and columns stay, also those in double quotes. Where it cannot tell, no text is shown. A MySQL statement that never succeeded has its numbers but no text. Only statements that read or change rows are shown. Look at a text before you share it.

A running query is never shown as text, only its kind and how long it has run. The arguments of Redis commands are never read.

**Start again from zero** clears the recorded numbers of Postgres and MySQL. Your data is not changed.
