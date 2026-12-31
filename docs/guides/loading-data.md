# Load a dump or files

Bring data from somewhere else into an app on ServerDock: a database dump into a managed database, or an archive of files into a volume.

**Load only files you trust.** A dump is a program that runs with all rights of the database: it can make accounts and run commands inside the database's container. ServerDock reads a file before loading it to catch mistakes, not attacks.

## Make the dump

A dump of **one** database. It may be gzipped. Run these on the old server, or anywhere that can reach the old database.

| Database | Command |
|---|---|
| Postgres | `pg_dump -Fc -d <database> -f dump.pgc` |
| MySQL, MariaDB | `mysqldump --single-transaction --routines --triggers --no-tablespaces <database> > dump.sql` |
| Redis | `redis-cli --rdb dump.rdb` |
| MongoDB | `mongodump --db=<database> --archive=dump.archive --gzip` |

- **Docker:** put `docker exec <container>` in front, with `-i` where you redirect, and take the file from the container or from your shell's `>`.
- **A hosted database:** use the same commands with the host, user and password it gives you.
- **Postgres as SQL text** also works, when it was made by a current `pg_dump`. A dump with `--create`, or of the whole server, is refused.
- **MariaDB** dumps may use things MySQL does not know. ServerDock says so before anything is changed. To move MariaDB as it is, copy its volume.

A file can be up to 20 GB.

## Free space

Before anything is written, ServerDock looks at the free space, and refuses with the number it needs and the number that is free.

- **For the upload:** the size of the file, on the disk ServerDock keeps its data on.
- **For loading:** on the disk Docker keeps its data on, three times the size of the unpacked dump. When that size is not known (a compressed Postgres custom file or MongoDB archive), five times the file. For files into a volume, the size of the unpacked files.
- **1 GB stays free** on top. When both are one disk, the numbers are added up.

The disk is also watched while it loads, and the load stops before it is full. For an app on another server, the upload is checked here and the load is watched there.

## Load it

Open the database's page and choose **Load a dump**.

![The dialog that asks for the dump file, with the command that makes one.](images/loading-data-dialog.webp)

1. Choose the file and press **Upload and check**. Nothing is changed yet.
2. Read what ServerDock found: the version the file was made with, its tables, and warnings.
3. For MySQL, Redis and MongoDB, tick the apps that use the database. They are stopped before the backup and started after the load, so they are down during both. Apps of other projects are not listed: stop those yourself first. Postgres keeps your apps running; what they write while it loads is not in the new data.
4. Type the name and press **Load the dump**. Unless the database is empty, ServerDock asks for a new two-factor code and takes a backup first. If the backup fails, nothing is changed.

The page then says what happens. Press **Refresh** to follow it.

![The checked file: what will be replaced, the apps to stop and the name to type.](images/loading-data-ready.webp)

## What is replaced

Everything in the database is replaced by what is in the file.

- **Postgres:** the file is loaded beside the old data. Only when all of it is there do the two change places. If loading fails, nothing was changed. Rights set on the database itself (`GRANT` or `REVOKE` on the database) are not carried over; the check before loading says when there are some.
- **Redis** is started empty after a failed load, so that the backup can be put back.
- **MySQL, MongoDB and Redis:** if loading fails, the database is incomplete. The page offers **Put back the backup from** the time it was taken. Your apps stay stopped until you do, or until you press **Start them anyway**.

ServerDock only says a load is done when the database holds something from a file that had something in it. When it cannot tell, it says so.

For Redis: if you switched the append-only file on by hand, it is off after the load, as after every restart.

## Go back

The backup taken just before the load is in the list under **Backups**. To have the old data again after a load that worked, or after one that failed, choose **Restore** on it. After a failed load the page also offers it as **Put back the backup from** its time. Loading into an empty database takes no backup.

The backup taken before a load is kept for 7 days, and for as long as the database is left incomplete. While it is incomplete, no older backup is deleted either.

For files there is nothing to go back from: the old volume is kept until you delete it, and you can switch back to it.

## After loading

**Access from outside is off.** It was turned off before loading, and cannot be turned on while the load runs. Turn it on again under **Access** when you have looked at the data.

The page lists **new accounts, changed accounts and new databases**. They came with the file. Remove what you did not expect. A dump that ran with all rights can also hide what it did, so load only files you trust.

The app's own password still works, or the load is reported as failed.

A database called `<name>_sdload` or `<name>_sdold` on the same server stops a Postgres load: ServerDock uses these names and never touches one it did not make. Rename or remove it first.

## Files into a volume

On the app's **Settings**, under storage, choose **Load files** at the volume.

```
tar -czf files.tar.gz -C /path/to/folder .
```

ServerDock shows the first names in the archive. If everything is in one folder, it can leave that folder out. Choose who owns the files: **like the volume now** or **as in the archive**.

The files go into a **new** volume. Your app keeps running on its own volume. Look at the result, then press **Switch to it**. The old volume is kept until you delete it.

The data folder of a managed database is not loaded this way: load a dump instead.

## If it is interrupted

If ServerDock restarts during a load, it sorts it out when it starts and says on the page what became of it. Once a load was written down as complete, nothing is emptied again.

A file that was uploaded and not loaded is deleted after an hour. A file of a load that was cancelled is deleted at once.

If you reach the dashboard through a tunnel or another proxy, it may limit the size of an upload or end a long one.
