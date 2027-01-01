# Check your server for known security problems

Software has mistakes, and many of them are published. ServerDock can compare what is installed on your server with those published lists and tell you what to do. It is under **ShieldDock › Vulnerabilities**, and it is off until you switch it on.

**You need:** to be a signed-in administrator, and Debian or Ubuntu. Only this server is checked.

**It takes** a minute or two for the first check.

## Turn it on, step by step

### 1. Open Vulnerabilities

In the menu, press **ShieldDock** (1), then **Vulnerabilities** (2).

![ShieldDock. Highlighted: 1, ShieldDock in the menu; 2, the tab Vulnerabilities.](images/vulnerabilities-1-open.webp)

### 2. Turn on the daily check

Read which hosts are asked, then press **Turn on the daily check**. The first check is queued.

![The page before the check is on, with the button Turn on the daily check highlighted.](images/vulnerabilities-2-turn-on.webp)

Once a day ServerDock downloads public lists and compares them on your server. These hosts see your server's address:

- `security-metadata.canonical.com` (Ubuntu) or `security-tracker.debian.org` (Debian). The name of your release is in the name of the file.
- `www.cisa.gov`: the list of problems used in attacks.
- `endoflife.date`: end of support dates, once a week.

No package name, version or host name is sent. A day's download is up to 17 MB.

### 3. Read the result

Press **Refresh** until the list is there. Press **Details** (2) on a row to see what to do. The button **See the waiting updates** (1) opens the Updates page of your server, where you confirm.

![The list of known problems. Highlighted: 1, See the waiting updates; 2, Details of a problem.](images/vulnerabilities-list.webp)

| You see | What it means |
|---|---|
| **Used in attacks** | The problem is on CISA's list. Fix these first |
| **A waiting update fixes it** | Install the updates |
| **Needs a restart** | The fixed version is installed, but the old one still runs |
| **Fix needs Ubuntu Pro** | Canonical gives this fix only to Pro users |
| **No fix yet** | Nothing to install today |
| **Unknown** | ServerDock could not check, or its list is old. It never means "no problems" |

## Alerts

You get one alert while a problem is used in attacks, and another while a different problem is high or critical and a fix is published (not one that needs Ubuntu Pro). An alert stays until a check finds its problems gone, or you turn the check off. If the check has had no current answer for more than three days, a quiet alert says so.

On Debian the list gives few problems a priority of high together with a fix, so there the alert comes in practice from CISA's list of problems used in attacks. A fix is shown only when Debian's list says your release has one: a problem that is fixed only in Debian unstable reads **No fix yet**.

## Turn it off

At the bottom of the page, press **Turn off the daily check**, then **Turn off**. Nothing is downloaded any more, and the lists and results are deleted.

![The list with the button Turn off the daily check highlighted below it.](images/vulnerabilities-off.webp)

## If something goes wrong

| What you see | What to do |
|---|---|
| The page says the service file is old | Press **Repair ServerDock** on the server's Check page once |
| The check waits and says there was too little memory | The check needs some free memory for a minute or two. On a busy small server it tries again the next day |
| A list was refused | A list that is not in the expected form, or has fewer than half the entries of the one before, is refused. The last good list stays, no alert is closed, and the page says why. If a publisher really did shorten a list that much, turn the daily check off and on: ServerDock then forgets the old one and takes the new one |
| CISA's list or the end of support dates could not be renewed | The page says so, and from which date the one in use is |

## Good to know

- Only the system's own packages are checked. Packages from other sources (for example Docker's own repository) are counted and named as "not checked". So is a running kernel that is not your distribution's (for example your provider's).
- What is inside your app images is not checked. For the packages your apps use, see [App dependencies](app-dependencies.md).
- "No known problems" means nothing is published for your versions. It does not mean the server is safe.
