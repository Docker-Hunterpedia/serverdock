# See when your software stops getting fixes

Every operating system, database and language runtime has a date after which it gets no more security fixes. It keeps working, but new holes stay open. ServerDock shows these dates under **ShieldDock › End of support**.

**You need:** to be an administrator. Only this server is listed.

**It takes** a minute.

## Look at the dates, step by step

### 1. Open End of support

In the menu, press **ShieldDock** (1), then **End of support** (2).

![ShieldDock. Highlighted: 1, ShieldDock in the menu; 2, the tab End of support.](images/end-of-support-1-open.webp)

### 2. Read the list

Each row is one thing: this server's system, Docker, each database and each app, with its version and the date its security fixes end.

![The list of software with the date its security fixes end.](images/end-of-support-list.webp)

### 3. Read the column State

| You see | What it means |
|---|---|
| **Supported** | Fixes still arrive |
| **Ends soon** | Within 90 days. Plan the upgrade now |
| **Ended** | No more fixes |
| **Unknown** | ServerDock cannot tell the version or has no date for it. This is not the same as supported |

### 4. Press Refresh after an upgrade

Press **Refresh** (the button with two arrows) to read the list again.

![The page End of support with the button Refresh highlighted.](images/end-of-support-refresh.webp)

## What to do when a row says Ends soon or Ended

Under the state, the row says the next step.

### The system

Move to a newer release of Ubuntu or Debian, usually on a new server. **How to move apps** opens [Move an app to another server](moving-apps.md).

![The list where the system ends soon, with the link How to move apps highlighted.](images/end-of-support-system.webp)

### A database

1. Press **Upgrade it** in the row of the database. Its page opens.

   ![The list where a database ends soon, with the link Upgrade it highlighted.](images/end-of-support-database.webp)

2. Follow [Upgrade a database](database-upgrades.md).

### An app

Raise the runtime version in your repository (for example the image your Dockerfile starts from) and deploy.

![The list where an app's runtime has ended, with the line Raise the runtime version highlighted.](images/end-of-support-app.webp)

### Docker

Press **Update Docker** in its row. It opens the Updates page of your server: see [Safe server updates](safe-server-updates.md).

## Where the dates come from

ServerDock carries dates with it. With the [daily check](vulnerabilities.md) on, it also reads new dates from `endoflife.date` once a week. The page says how old the dates are.

## If something goes wrong

| What you see | What to do |
|---|---|
| An app's row says Docker did not answer | ServerDock asks Docker what each image runs. Press **Refresh** later |
| A row says **Unknown** | The version cannot be told from the image, or there is no date for it. Look it up yourself |

## Good to know

You get an alert for the system, one for Docker and one for each database product and version, which says how many databases use it (for example "PostgreSQL 14: support has ended (3 databases)"). Apps are listed on the page only.
