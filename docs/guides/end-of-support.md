# See when your software stops getting fixes

Every operating system, database and language runtime has a date after which it gets no more security fixes. It keeps working, but new holes stay open. ServerDock shows these dates.

## 1. Open the page

Open **ShieldDock › End of support**. It lists this server's system, Docker, your databases and apps.

![The list of software with the date its security fixes end.](images/end-of-support-list.webp)

- **Supported**: fixes still arrive.
- **Ends soon**: within 90 days. Plan the upgrade now.
- **Ended**: no more fixes.
- **Unknown**: ServerDock cannot tell the version or has no date for it. This is not the same as supported.

## 2. Where the dates come from

ServerDock carries dates with it. With the [daily check](vulnerabilities.md) on, it also reads new dates from `endoflife.date` once a week. The page says how old the dates are.

## 3. What to do

- **System**: move to a newer release of Ubuntu or Debian, usually on a new server. See [Move an app to another server](moving-apps.md).
- **Database**: see [Upgrade a database](database-upgrades.md).
- **App**: raise the runtime version in your repository (for example the image your Dockerfile starts from) and deploy.

You get an alert for the system, one for Docker and one for each database product and version, which says how many databases use it (for example "PostgreSQL 14: support has ended (3 databases)"). Apps are listed on the page only.

For apps, ServerDock asks Docker what each image runs. If Docker does not answer within a few seconds, the rows say so; refresh the page later.
