# Find out why a database is slow or full

The **Health** page of a database reads its numbers once, when you open it and when you choose **Read again**. Nothing is read at other times and nothing is stored, so there is no history. You find it under **Databases**, on the page of a database, at **Health**.

**You need:** to be a signed-in administrator, and a database on the server that ServerDock runs on. An API token or an AI client cannot read this page. Health is not available for ClickHouse.

**It takes** a minute. Turning on slow queries restarts the database, which can take a few minutes.

## Read a database, step by step

### 1. Open your database

In the menu, press **Databases** (1), then the name of your database (2).

![The Databases page. Highlighted: 1, Databases in the menu; 2, the database shop/db.](images/database-health-1-open.webp)

### 2. Open Health

Press **Health** under the name of the database.

![The page of a database with the link Health highlighted.](images/database-health-2-health.webp)

### 3. Read the numbers

The numbers are at the top of the page. Press **Read again** (the button with two arrows) for new ones.

![The health of a database: its numbers and what stands out, with Read again highlighted.](images/database-health-page.webp)

### 4. Read What we found

The card **What we found** says what stands out in this reading. **Worth a look** names it, and **Try** says what you can do about it.

![The card What we found: 84 of 100 connections are used, and what to try.](images/database-health-found.webp)

## Turn on slow queries (Postgres)

Postgres records query times only with the module `pg_stat_statements`, which is loaded when it starts.

### 5. Press Turn on slow queries

On the card **Slow queries**, press **Turn on slow queries**.

![The card Slow queries, off, with the button Turn on slow queries highlighted.](images/database-health-turn-on.webp)

### 6. Read and confirm

Read what the window says and press **Turn on**. ServerDock may ask for the 6-digit code of your authenticator app.

![The window before slow queries are turned on, with Turn on highlighted.](images/database-health-turn-on-confirm.webp)

ServerDock adds the module to the libraries the database already loads and deploys it again. Its apps lose their connection for some seconds. If the database does not start with it, the setting is taken back and it is started as before. Its deploy has the log lines. The module uses about 2 MB of the database's memory (measured on PostgreSQL 17). If your database loads it already, nothing restarts.

### 7. Check that it is on

The card lists the queries with how often each ran and how long it took. Their texts are hidden. **Show query texts** (1) shows them, and **Turn off slow queries** (2) goes back.

![The slow queries of a database, with their texts hidden. Highlighted: 1, Show query texts; 2, Turn off slow queries.](images/database-health-slow.webp)

## Look at the text of a query

1. On the card **Slow queries**, press **Show query texts**. The column **Text** appears.

   ![The slow queries with their texts shown in the column Text. The button Show query texts is highlighted.](images/database-health-texts.webp)

2. Press **Show query texts** again to hide them. They are also hidden after **Read again**.

Read [Query texts can hold personal data](#query-texts-can-hold-personal-data) before you share one.

## Start the numbers again from zero

Do this after a change, to see only what is slow since then.

1. On the card **Slow queries**, press **Start again from zero**.
2. Press **Start again from zero** in the window. Your data is not changed.

   ![The window before the recorded numbers are cleared, with Start again from zero highlighted.](images/database-health-reset.webp)

## Turn slow queries off

1. On the card **Slow queries**, press **Turn off slow queries**.
2. Read the window and press **Turn off**. ServerDock may ask for the 6-digit code. If the database runs with the module, it is deployed again and its apps lose their connection for some seconds.

   ![The window before slow queries are turned off, with Turn off highlighted.](images/database-health-turn-off.webp)

## What it shows

| Database | Numbers | Slow queries |
|---|---|---|
| Postgres | Connections, size, cache hits, longest query, waiting for a lock | After you turn them on |
| MySQL | The same | If `performance_schema` is on |
| Redis | Clients, memory, keys removed for space | The slow log, command names only |
| MongoDB | Connections, size, cache | Not yet |

A number that the database did not give says "Not available". It is never shown as zero. The size is asked for last and by itself: on a very large database it can be missing while the rest is there.

**What we found** lists at most five things that stand out, each with what to try: more than 80 % of the connections used, a query that has run for more than 5 minutes, a transaction that is open and idle for more than 15 minutes (a piece of work an app started and never finished), cache hits (reads answered from memory) under 90 %, keys that Redis removed for space, and a disk with less free room than the database is large (the disk where Docker keeps its data; when ServerDock cannot see that folder, it says nothing about the disk). "Nothing stands out in this reading" means these rules found nothing. It does not mean that the database is healthy.

## If something goes wrong

| What you see | What to do |
|---|---|
| Turning on or off is refused | Deploy the saved changes on the service page first, or wait until the backup, restore, upgrade or deploy of the database has ended |
| A stopped database is not read | Start it first. Nothing is turned on or off for it |
| The database's own start command sets `shared_preload_libraries` | ServerDock does not change it: add `pg_stat_statements` there |
| A number says **Not available** | The database did not give it. It is not zero |

## Query texts can hold personal data

The page shows only numbers at first. **Show query texts** is recorded in the audit log. Comments are removed, and every quoted value and every number is replaced by `?`, as far as ServerDock can tell. Names of tables and columns stay, also those in double quotes. Where it cannot tell, no text is shown. A MySQL statement that never succeeded has its numbers but no text. Only statements that read or change rows are shown. Look at a text before you share it.

A running query is never shown as text, only its kind and how long it has run. The arguments of Redis commands are never read.

**Start again from zero** clears the recorded numbers of Postgres and MySQL, where the card offers it. Your data is not changed.

## Good to know

- Slow queries are on only when the database has started with the module. **Turn off** is offered whenever the running database was started with it by ServerDock, also when the database does not answer.
- A major version upgrade keeps the setting. Choose **Turn on slow queries** again afterwards; nothing restarts for it.
