# Database migrations during a deploy

A **migration** is a command that changes the structure of your database, such as adding a table. ServerDock can run it for you, once for each deploy, before the new version of your app starts. You set it on the app's page, under **Jobs**.

The command runs in the new image with the new variables. A rollback does not run it.

**You need:** an administrator, and an app with a database and a migration command of its own, such as `npm run migrate`.

**It takes** about 5 minutes, plus the deploy.

## Write migrations that are safe

Do this before you add the command.

1. **Safe to run twice.** If ServerDock stops in the middle, the next deploy runs the command again. Most migration tools remember what they did.
2. **With a lock.** Most tools take one in the database. After a stop, a time limit or a restart, the database can go on with a statement although its command is gone, and the next deploy could run beside it.
3. **Good for both versions.** With blue-green, the old version serves during the command, and for a moment both run. Add columns first, and remove old ones in a later release. With stop-first, the old version serves until it is stopped.

## Add the command, step by step

### 1. Open your app

In the menu, press **Projects**, then your project, then the card of the app. The picture shows the **Grid** tab of the project **shop**: press **web** (highlighted).

![The project shop with its apps. Highlighted: the card of the app web.](images/migrations-1-open.webp)

### 2. Open Jobs

On the app's page, on the **General** tab, press **Jobs**.

![The page of the app web. Highlighted: the button Jobs.](images/migrations-2-jobs.webp)

### 3. Write the command

Scroll to **Before and after a deploy**.

1. In **Before the new version starts (migrations)** (1), write the command, for example `npm run migrate`.
2. **Stop it after (seconds)** (2) appears once there is a command. It is the time limit: 10 to 3600 seconds, 600 unless you change it.
3. Press **Save commands** (3).

Keep **Run with a shell** ticked if the command uses `&&`, `|` or `$NAME`.

![The card Before and after a deploy. Highlighted: 1, the command before the new version; 2, Stop it after; 3, Save commands.](images/migrations-3-command.webp)

The second field, **After the new version is live**, is for work such as warming a cache. If that one fails, the new version stays and you get an alert.

If the repository has a [serverdock.toml](config-file.md) file that names a command around a deploy, that one is used instead of the one saved here.

### 4. Check that it was saved

The page says **Saved. The next deploy uses these commands.** Nothing has run yet.

![The top of the Jobs page with the message that the commands were saved highlighted.](images/migrations-4-saved.webp)

### 5. Deploy

Press **Deploy** at the top of the app's page, and confirm. The command runs before the new version takes visitors.

![The buttons at the top of the app. Highlighted: Deploy.](images/migrations-5-deploy.webp)

### 6. Open the deploy

Open the **Deploys** tab and press **Details** on the newest deploy.

![The list of deploys. Highlighted: Details of the newest one.](images/migrations-6-details.webp)

### 7. See that the command ran

The list of steps has **Command before going live** (1). Press **Show output** (2) to read what the command printed.

![The page of a deploy. Highlighted: 1, Command before going live; 2, Show output.](images/migrations-7-stage.webp)

## If the command fails

- **The deploy stops** and the old version keeps running. The command may already have changed the database.
- **After the command has started, a failed deploy is not tried again by itself.**
- The reason of the deploy says that the command may have changed the database. If it was stopped (for example at the time limit), the database may still be working: check it before you deploy again.

## Run a command by hand

On the same **Jobs** page, under **Run a command once**, write the command in **Command to run** (1) and press **Run command** (2). It runs in its own short-lived copy of the live version, with the same variables, volumes and limits. Nothing can be typed into it, and it is stopped after one hour.

![The card Run a command once. Highlighted: 1, Command to run; 2, Run command.](images/migrations-8-once.webp)

Commands you run by hand and scheduled jobs are not counted in the rollback warning below.

## Rolling back

**A rollback does not undo the database.** When a later version ran such a command, the panel says so (1) before you confirm the rollback (2). Check that the old version works with the database as it is now.

`serverdock app rollback` prints the warning and does not ask first.

![The question Roll back, with the warning about a command that may have changed the database. Highlighted: 1, the warning; 2, Roll back to #17.](images/migrations-9-rollback.webp)

## If something goes wrong

| What you see | What to do |
|---|---|
| **the command before the deploy failed** | Open the deploy, press **Show output**, fix the cause, and deploy again. Look at the database first. |
| **the command before the deploy was stopped** | It ran longer than the time limit. Check the database, then raise **Stop it after (seconds)**. |
| **an earlier command of this app is still running and could not be stopped** | ServerDock does not start a second one. Try again later. |

## Good to know

ServerDock makes sure that two of these commands of **one app** never run at the same time. Two apps that migrate the same database can: let only one of them do it. After one was stopped or cut off, look at the database before you deploy again.

A copy of a project or environment keeps the command. Check `DATABASE_URL` and similar variables before the copy's first deploy, so that it does not migrate the original's database.
