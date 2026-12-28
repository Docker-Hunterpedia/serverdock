# Database migrations during a deploy

Open the service's **Settings > Jobs and commands** and put your migration command under **Before the new version starts (migrations)**, for example `npm run migrate`. It runs in the new image with the new variables, once for each deploy. A rollback does not run it.

![The Before and after a deploy card, with npm run migrate as the command before the new version goes live.](images/migrations-commands.webp)

- **If it fails, the deploy stops** and the old version keeps running. The command may already have changed the database.
- **After it has started, a failed deploy is not tried again by itself.**
- **A rollback does not undo the database.** When a later version ran such a command, the panel says so before you confirm the rollback. `serverdock app rollback` prints the warning and does not ask first.

## Write migrations that are safe

1. **Safe to run twice.** If ServerDock stops in the middle, the next deploy runs the command again. Most migration tools remember what they did.
2. **With a lock.** Most tools take one in the database. After a stop, a time limit or a restart, the database can go on with a statement although its command is gone, and the next deploy could run beside it.
3. **Good for both versions.** With blue-green, the old version serves during the command, and for a moment both run. Add columns first, and remove old ones in a later release. With stop-first, the old version serves until it is stopped.

ServerDock makes sure that two of these commands of **one app** never run at the same time. Two apps that migrate the same database can: let only one of them do it. After one was stopped or cut off, look at the database before you deploy again.

## Copies of a project

A copy of a project or environment keeps the command. Check `DATABASE_URL` and similar variables before the copy's first deploy, so that it does not migrate the original's database.

Commands you run by hand and scheduled jobs are not counted in the rollback warning.
