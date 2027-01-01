# See when your software stops getting fixes

Every operating system, database and language runtime has a date after which it gets no more security fixes. It keeps working, but new holes stay open. ServerDock shows these dates under **ShieldDock › End of support**.

**You need:** to be an administrator. Only this server is listed.

**It takes** a minute.

## Look at the dates, step by step

### 1. Open End of support

In the menu, press **ShieldDock** (1), then **End of support** (2).

![ShieldDock. Highlighted: 1, ShieldDock in the menu; 2, the tab End of support.](images/end-of-support-1-open.webp)

### 2. Read the list

It lists this server's system, Docker, your databases and apps, with the date its security fixes end.

![The list of software with the date its security fixes end.](images/end-of-support-list.webp)

| You see | What it means |
|---|---|
| **Supported** | Fixes still arrive |
| **Ends soon** | Within 90 days. Plan the upgrade now |
| **Ended** | No more fixes |
| **Unknown** | ServerDock cannot tell the version or has no date for it. This is not the same as supported |

## Where the dates come from

ServerDock carries dates with it. With the [daily check](vulnerabilities.md) on, it also reads new dates from `endoflife.date` once a week. The page says how old the dates are.

## What to do

- **System**: move to a newer release of Ubuntu or Debian, usually on a new server. See [Move an app to another server](moving-apps.md).
- **Database**: see [Upgrade a database](database-upgrades.md).
- **App**: raise the runtime version in your repository (for example the image your Dockerfile starts from) and deploy.

## If something goes wrong

| What you see | What to do |
|---|---|
| An app's row says Docker did not answer | ServerDock asks Docker what each image runs. Press **Refresh** later |
| A row says **Unknown** | The version cannot be told from the image, or there is no date for it. Look it up yourself |

## Good to know

You get an alert for the system, one for Docker and one for each database product and version, which says how many databases use it (for example "PostgreSQL 14: support has ended (3 databases)"). Apps are listed on the page only.
