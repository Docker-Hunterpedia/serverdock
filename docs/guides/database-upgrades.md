# Upgrade a database to a new major version

A major version cannot read the files of the one before it. ServerDock copies the data into a new volume with the new version, checks that all tables and rows arrived, and keeps the old volume. Nothing happens until you ask for it.

| Database | From | To |
|---|---|---|
| Postgres | 17 | 18 |
| MySQL | 8.4 | 9.7 |
| Redis | 7.4 | 8.8 |

Only for databases that ServerDock made on this server. MongoDB and ClickHouse are not included.

**Do not change the version by deploying another image.** ServerDock refuses that, and a rollback across versions too.

**You need:** to be a signed-in administrator (an API token cannot do it), a backup target, a backup of the database, and disk space for a second copy of the data.

**It takes** a few minutes for the check and the try, and longer for a large database. The database is down only during the upgrade itself.

## Before you start

You need a backup target, because the upgrade makes a backup and loads from it. Make a backup first if there is none: the try below needs one. [Managed databases](databases.md#back-up-the-database) shows how.

## Upgrade, step by step

### 1. Open the database

In the menu, press **Databases** (1), then the database (2).

![The Databases page. Highlighted: 1, Databases in the menu; 2, the database shop/db.](images/database-upgrades-1-open.webp)

### 2. Check what an upgrade would do

On the card **Version**, press **Check what an upgrade would do**. The check can take a minute. It changes nothing.

![The card Version: PostgreSQL, version 17 now, version 18 is offered. Highlighted: the button Check what an upgrade would do.](images/database-upgrades-2-check.webp)

### 3. If it says that an upgrade is not possible yet

The card lists each reason. Fix them, then press **Check again**. On Postgres this includes tables or functions that belong to a role other than the database's user. Loading them would run that role's code with all rights ([why](../decisions/0040-database-upgrades.md)).

![The card Version saying An upgrade is not possible yet. Highlighted: the list of reasons, here that there is no backup target.](images/database-upgrades-3-blocked.webp)

### 4. Accept what will not come along, and try it

When the card says **An upgrade is possible**, it lists:

- **what will not come along,** such as extra users, their rights and changed server settings. Tick each line (2) to accept it, and make these again afterwards;
- **what your apps have to know** about the new version.

Then press **Try it (no downtime)** (1). ServerDock loads your newest backup into the new version, beside the running database. Press **Check again** to see how it ended.

![The card Version saying An upgrade is possible. Highlighted: 1, Try it (no downtime); 2, the lines that will not come along, ticked.](images/database-upgrades-4-try.webp)

### 5. Upgrade

An upgrade needs a try that passed in the last 7 days (1), unless you tick **Upgrade without a try** on purpose. The time the try took tells you roughly how long the upgrade will take. Tick the lines again if needed, then press **Upgrade to version 18** (2).

![The card Version after a passed try. Highlighted: 1, the line saying that a try passed; 2, the button Upgrade to version 18.](images/database-upgrades-5-upgrade.webp)

### 6. Confirm

Read the window, type `<project>/<name>` (1) and press **Upgrade to version 18** (2).

![The window Upgrade shop/db to version 18. Highlighted: 1, the field to type shop/db; 2, the button Upgrade to version 18.](images/database-upgrades-6-confirm.webp)

### 7. Follow the deploy

The upgrade is a deploy. Press **Follow deploy** and wait until it ends. **The database is down from the start to the end.**

![The card Version saying that an upgrade to version 18 is running. Highlighted: the link Follow deploy #2.](images/database-upgrades-7-running.webp)

## What the upgrade does

**The database is down from the start to the end,** for longer than the try took: a fresh backup is made as well.

1. It stops the database and makes a backup from the old version.
2. It loads that backup into a new, empty volume with the new version, without a network.
3. It compares the two: for Postgres and MySQL the tables, the number of rows in each and the number of other objects, for Redis the data file. If they differ, it stops here. **The values inside the rows are not compared:** check your app before you delete the old volume.
4. It starts the new version. The old volume is kept.

If a step fails, ServerDock starts the old version again on its old volume, which the upgrade does not change. If ServerDock itself was stopped, that happens when it runs again. **Look at the deploy afterwards:** if the old version could not be started, the service page says so.

If the new version already ran for a moment, what was written then is only in its own volume, and the panel says so.

It needs a signed-in administrator and the typed name. An API token cannot do it.

## Go back

On the same card **Version**, under **The way back**, press **Go to version 17**. The old version starts on the old volume again.

![The card Version after the upgrade, with The way back. Highlighted: the button Go to version 17.](images/database-upgrades-8-back.webp)

Read the window, type `<project>/<name>` (1) and press **Go to version 17** (2).

![The window Go to version 17 of shop/db. Highlighted: 1, the field to type shop/db; 2, the button Go to version 17.](images/database-upgrades-9-back-confirm.webp)

**What was written since the upgrade does not come along.** It stays in the volume of the new version, which is kept, and you can go forward again the same way. No backup is made first. Users and rights that you removed since the upgrade come back too, with the passwords they had; the app's own user gets the present password.

## Delete the old volume

ServerDock never deletes a kept volume by itself. When you are sure, open the database's service page (**service page** under its name) and go to **Volumes and backups**. Press **Delete** on the kept volume, then type `<project>/<name>`. **After that there is no way back.**

![The volume data under Volumes and backups, with a kept volume from an upgrade. Highlighted: its Delete button.](images/database-upgrades-10-delete.webp)

## Afterwards

- **With a [connection pooler](databases.md#connection-pooler-for-postgres), choose Update pooler right after the upgrade, and again after going back.** Until then apps that connect through the pooler may not reach the database.
- **"The database accepts a wrong password"** means that its own access rules let anybody in who reaches it on its network, often from an old `trust` setting. Correct the rules in the database. ServerDock tries this after an upgrade, after going back and after a switch of the volume, not at every start: no warning does not mean that your rules are safe.
