# Upgrade a database to a new major version

A major version cannot read the files of the one before it. ServerDock copies the data into a new volume with the new version, checks that all tables and rows arrived, and keeps the old volume. Nothing happens until you ask for it.

| Database | From | To |
|---|---|---|
| Postgres | 17 | 18 |
| MySQL | 8.4 | 9.7 |
| Redis | 7.4 | 8.8 |

Only for databases that ServerDock made on this server. MongoDB and ClickHouse are not included.

**Do not change the version by deploying another image.** ServerDock refuses that, and a rollback across versions too.

## Before you start

You need a backup target, because the upgrade makes a backup and loads from it. Make a backup first if there is none: the try below needs one. The upgrade also needs disk space for a second copy of the data.

Open the database, and on the card **Version** choose **Check what an upgrade would do**. It lists:

- **what is not possible yet,** and what to do about it. On Postgres this includes tables or functions that belong to a role other than the database's user. Loading them would run that role's code with all rights ([why](../decisions/0040-database-upgrades.md));
- **what will not come along,** such as extra users, their rights and changed server settings. Tick each line to accept it, and make these again afterwards;
- **what your apps have to know** about the new version.

Then **try it**. ServerDock loads your newest backup into the new version, beside the running database and without any downtime. An upgrade needs a try that passed in the last 7 days, unless you skip it on purpose. The time it took tells you roughly how long the upgrade will take.

## What the upgrade does

**The database is down from the start to the end,** for longer than the try took: a fresh backup is made as well.

1. It stops the database and makes a backup from the old version.
2. It loads that backup into a new, empty volume with the new version, without a network.
3. It compares the two: for Postgres and MySQL the tables, the number of rows in each and the number of other objects, for Redis the data file. If they differ, it stops here. **The values inside the rows are not compared:** check your app before you delete the old volume.
4. It starts the new version. The old volume is kept.

If a step fails, ServerDock starts the old version again on its old volume, which the upgrade does not change. If ServerDock itself was stopped, that happens when it runs again. **Look at the deploy afterwards:** if the old version could not be started, the service page says so.

If the new version already ran for a moment, what was written then is only in its own volume, and the panel says so.

It needs a signed-in administrator, a fresh two-factor code and the typed name. An API token cannot do it.

## Go back

Choose the way back on the same page. The old version starts on the old volume again.

**What was written since the upgrade does not come along.** It stays in the volume of the new version, which is kept, and you can go forward again the same way. No backup is made first. Users and rights that you removed since the upgrade come back too, with the passwords they had; the app's own user gets the present password.

ServerDock never deletes a kept volume by itself. When you are sure, delete the old one in the service's **Settings > Volume backups**: after that there is no way back.

## Afterwards

- **With a [connection pooler](databases.md#connection-pooler-for-postgres), choose Update pooler right after the upgrade, and again after going back.** Until then apps that connect through the pooler may not reach the database.
- **"The database accepts a wrong password"** means that its own access rules let anybody in who reaches it on its network, often from an old `trust` setting. Correct the rules in the database. ServerDock tries this after an upgrade, after going back and after a switch of the volume, not at every start: no warning does not mean that your rules are safe.
