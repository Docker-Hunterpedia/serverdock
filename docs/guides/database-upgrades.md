# Upgrade a database to a new major version

A major version cannot read the files of the one before it. ServerDock copies the data into a new volume with the new version, compares it, and keeps the old volume. Nothing happens until you ask for it.

| Database | From | To |
|---|---|---|
| Postgres | 17 | 18 |
| MySQL | 8.4 | 9.7 |
| Redis | 7.4 | 8.8 |

Only for databases that ServerDock made on this server. MongoDB and ClickHouse are not included.

**Do not change the version by deploying another image.** ServerDock refuses that, and a rollback across versions too.

## Before you start

You need a backup target, because the upgrade makes a backup and loads from it. It also needs disk space for a second copy of the data.

Open the database and look at the upgrade card. It says:

- **what is not possible yet,** and what to do about it. On Postgres this includes tables or functions that belong to a role other than the database's user;
- **what will not come along,** such as extra users, their rights and changed server settings. Tick each line to accept it, and make these again afterwards;
- **what your apps have to know** about the new version.

Then **try it**. ServerDock loads your newest backup into the new version, beside the running database and without any downtime. An upgrade needs a try that passed in the last 7 days, unless you skip it on purpose. The time it took tells you roughly how long the upgrade will take.

## What the upgrade does

**The database is down from the start to the end,** for longer than the try took: a fresh backup is made as well.

1. It stops the database and makes a backup from the old version.
2. It loads that backup into a new, empty volume with the new version, without a network.
3. It compares the two. If anything differs, it stops here.
4. It starts the new version. The old volume is kept.

If a step fails, or ServerDock is stopped in the middle, the old version comes back on its old volume, which was not changed. If the new version already ran for a moment, what was written then is only in its own volume, and the panel says so.

It needs a signed-in administrator, a fresh two-factor code and the typed name. An API token cannot do it.

## Go back

Choose the way back on the same page. The old version starts on the old volume again.

**What was written since the upgrade does not come along.** It stays in the volume of the new version, which is kept, and you can go forward again the same way. No backup is made first.

ServerDock never deletes a kept volume by itself. When you are sure, remove the old one under the database's volumes: after that there is no way back.

## Afterwards

- With a [connection pooler](databases.md#connection-pooler-for-postgres), choose **Update pooler**.
- **"The database accepts a wrong password"** means that its own access rules let anybody in who reaches it on its network, often from an old `trust` setting. ServerDock tries this after a start and warns you. Correct the rules in the database.
