# Load a dump or files

Bring data from somewhere else into an app on ServerDock: a database dump into a managed database, or an archive of files into a volume. A dump is loaded from the page of the database, under **Databases**.

**You need:** to be an administrator, a managed database on the server ServerDock runs on (PostgreSQL, MySQL, MongoDB or Redis), and a dump of one database. A database that holds data also needs a [backup storage](volume-backups.md), because a backup is taken first. Loading files is [below](#files-into-a-volume).

**It takes** as long as the upload and the load of your file: a few minutes for a small one.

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

## Load it, step by step

### 1. Open your database

In the menu, press **Databases** (1), then the name of your database (2).

![The Databases page. Highlighted: 1, Databases in the menu; 2, the database shop/db.](images/loading-data-open.webp)

### 2. Press Load a dump

It is on the card **Backups**.

![The card Backups with the button Load a dump highlighted.](images/loading-data-button.webp)

### 3. Choose the file

Press the field **Dump file** (1), choose your file, and press **Upload and check** (2). ServerDock may ask for the 6-digit code of your authenticator app. Keep the page open while the file is sent. Nothing is changed yet.

![The window that asks for the dump file, with the command that makes one. Highlighted: 1, Dump file; 2, Upload and check.](images/loading-data-dialog.webp)

### 4. Read what was found

Under **The file was checked** you read the version the file was made with, its tables, and warnings. If the file holds more than one database, choose one under **Which database of the file**.

### 5. Tick the apps that use the database (MySQL, Redis, MongoDB)

Under **Apps that use this database**, tick every app that uses it. If none does, tick **No other app of this project uses it**. The ticked apps are stopped before the backup and started after the load, so they are down during both. Apps of other projects are not listed: stop those yourself first.

PostgreSQL does not ask this. It keeps your apps running; what they write while it loads is not in the new data.

![The checked file of a MySQL database, with the list of apps that use the database highlighted.](images/loading-data-apps.webp)

### 6. Type the name and press Load the dump

Type the name of the database (1), as the field shows it, and press **Load the dump** (2). If the database is not empty, ServerDock asks for a new two-factor code and takes a backup first. If the backup fails, nothing is changed.

![The checked file: what it holds and what will be replaced. Highlighted: 1, the field for the name; 2, Load the dump.](images/loading-data-ready.webp)

### 7. Follow the load

The load is queued. Press **Refresh** (the button with two arrows) at the top of the page to see how far it is.

![The top of the page of the database with the button Refresh highlighted.](images/loading-data-refresh.webp)

### 8. Check that it worked

When it is done, the card **Backups** says that your file was loaded, and which backup holds the data of before.

![The card Backups after a load: the file was loaded, and how to go back.](images/loading-data-done.webp)

## What is replaced

Everything in the database is replaced by what is in the file.

- **Postgres:** the file is loaded beside the old data. Only when all of it is there do the two change places. If loading fails, nothing was changed. Rights set on the database itself (`GRANT` or `REVOKE` on the database) are not carried over; the check before loading says when there are some.
- **Redis** is started empty after a failed load, so that the backup can be put back.
- **MySQL, MongoDB and Redis:** if loading fails, the database is incomplete. The page offers **Put back the backup from** the time it was taken. Your apps stay stopped until you do, or until you press **Start them anyway**.

ServerDock only says a load is done when the database holds something from a file that had something in it. When it cannot tell, it says so.

For Redis: if you switched the append-only file on by hand, it is off after the load, as after every restart.

## Go back

The backup taken just before the load is in the list under **Backups**. To have the old data again after a load that worked, or after one that failed, choose **Restore** on it. After a failed load the page also offers it as **Put back the backup from** its time. Loading into an empty database takes no backup.

The backup taken before a load is kept for 7 days, and for as long as the database is left incomplete. While it is incomplete, no backup taken before the load is deleted; later ones are removed by the usual rules.

For files there is nothing to go back from: the old volume is kept until you delete it, and you can switch back to it.

## After loading

**Access from outside is off.** It was turned off before loading, and cannot be turned on while the load runs. Turn it on again under **Access** when you have looked at the data.

The page lists **new accounts, changed accounts and new databases**. They came with the file. Remove what you did not expect. A dump that ran with all rights can also hide what it did, so load only files you trust.

The app's own password still works, or the load is reported as failed.

A database called `<name>_sdload` or `<name>_sdold` on the same server stops a Postgres load: ServerDock uses these names and never touches one it did not make. Rename or remove it first.

If a Postgres load fails and ServerDock cannot clean up after it, the database it made, `<name>_sdload`, can stay and take as much room as the data. The message on the database page names it. The next load removes it before it starts.

## Files into a volume

Bring the files of an app, such as uploads and pictures, into its volume. This works for an app on the server ServerDock runs on. The data folder of a managed database is not loaded this way: load a dump instead.

Make a `.tar` or `.tar.gz` file of the folder first:

```sh
tar -czf files.tar.gz -C /path/to/folder .
```

### 1. Open Volumes and backups

In the menu, press **Projects**, then your project and your app. On the tab **General**, press **Volumes and backups** in the list on the right.

![The page of web with Volumes and backups highlighted.](images/volume-backups-6-open.webp)

### 2. Press Load files

On the card **Volume backups**, find your volume and press **Load files**.

![The volume uploads with the button Load files highlighted.](images/loading-data-files-button.webp)

### 3. Choose the archive

Press the field **Archive file** (1), choose your file, and press **Upload and check** (2). Keep the page open while the file is sent. Nothing is changed yet.

![The window Load files into uploads of shop/web. Highlighted: 1, Archive file; 2, Upload and check.](images/loading-data-files-dialog.webp)

### 4. Read and confirm

The window shows how many entries the archive has and the first names. If everything is in one folder, **Leave out the folder** puts its contents at the top of the volume. Under **Owner of the files** (1), choose **Like the volume now** or **As in the archive**. Then press **Load into a new volume** (2).

![The checked archive with its first names. Highlighted: 1, Owner of the files; 2, Load into a new volume.](images/loading-data-files-ready.webp)

### 5. Switch to the new volume

Your app keeps running on its own volume. Press **Refresh** at the top of the page until the new volume is listed under **Volumes beside** and your volume's name, here **Volumes beside uploads**. It says **Loaded and ready**. Press **Switch to it**.

![The new volume beside uploads, with the button Switch to it highlighted.](images/loading-data-files-switch.webp)

### 6. Confirm the switch

Type the name of your app, such as `shop/web` (1), and press **Switch** (2). The app is stopped and started again on the new volume, so it is down for a moment. Open your app and look at the files.

![The window Switch uploads of shop/web. Highlighted: 1, the field to type shop/web; 2, the button Switch.](images/volume-backups-13-switch-confirm.webp)

The old volume is kept until you delete it, and you can [switch back](volume-backups.md) the same way.

## If something goes wrong

| What you see | What to do |
|---|---|
| The load is refused for free space | Free the number of bytes it names: see [Free space](#free-space) |
| Loading failed on Postgres | Nothing was changed. Read the message and try again |
| The database is incomplete (MySQL, MongoDB, Redis) | Press **Put back the backup from** its time |
| A Postgres load is stopped by `<name>_sdload` or `<name>_sdold` | Rename or remove that database first |
| The upload ends early | A tunnel or proxy in front of the dashboard may limit its size or time |

## Free space

Before anything is written, ServerDock looks at the free space, and refuses with the number it needs and the number that is free.

- **For the upload:** the size of the file, on the disk ServerDock keeps its data on.
- **For loading:** on the disk Docker keeps its data on, three times the size of the unpacked dump. When that size is not known (a compressed Postgres custom file or MongoDB archive), five times the file. For files into a volume, the size of the unpacked files.
- **1 GB stays free** on top. When both are one disk, the numbers are added up.

The disk is also watched while it loads, and the load stops before it is full. Loading works only for apps on the server ServerDock runs on.

## Good to know

If ServerDock restarts during a load, it sorts it out when it starts and says on the page what became of it. Once a load was written down as complete, nothing is emptied again.

A file that was uploaded and not loaded is deleted after an hour. A file of a load that was cancelled is deleted at once.

If you reach the dashboard through a tunnel or another proxy, it may limit the size of an upload or end a long one.
