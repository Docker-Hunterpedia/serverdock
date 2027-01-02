# Check your server for known security problems

Software has mistakes, and many of them are published. ServerDock can compare what is installed on your server with those published lists and tell you what to do. It is under **ShieldDock › Vulnerabilities**, and it is off until you switch it on.

**You need:** to be a signed-in administrator, and Debian or Ubuntu. Only this server is checked.

**It takes** a minute or two for the first check.

## Turn it on, step by step

### 1. Open Vulnerabilities

In the menu, press **ShieldDock** (1), then **Vulnerabilities** (2).

![ShieldDock. Highlighted: 1, ShieldDock in the menu; 2, the tab Vulnerabilities.](images/vulnerabilities-1-open.webp)

### 2. Turn on the daily check

The card says which hosts are asked. Read it, then press **Turn on the daily check**. The first check is queued.

![The page before the check is on, with the button Turn on the daily check highlighted.](images/vulnerabilities-2-turn-on.webp)

Once a day ServerDock downloads public lists and compares them on your server. These hosts see your server's address:

- `security-metadata.canonical.com` (Ubuntu) or `security-tracker.debian.org` (Debian). The name of your release is in the name of the file.
- `www.cisa.gov`: the list of problems used in attacks.
- `endoflife.date`: end of support dates, once a week.

No package name, version or host name is sent. A day's download is up to 17 MB.

### 3. Press Refresh

While the check runs, the card says **A check is running**. Wait a minute or two, then press **Refresh** (the button with two arrows).

![The page while a check runs, with the button Refresh highlighted.](images/vulnerabilities-refresh.webp)

### 4. Read the list

Each row is one problem in one package: its number (`CVE-...`), its priority, the installed version and what fixes it.

![The list of known problems of the server. Highlighted: See the waiting updates, and Details of the first problem.](images/vulnerabilities-list.webp)

| You see | What it means |
|---|---|
| **Used in attacks** | The problem is on CISA's list. Fix these first |
| **A waiting update fixes it** | Install the updates |
| **Needs a restart** | The fixed version is installed, but the old one still runs |
| **Fix needs Ubuntu Pro** | Canonical gives this fix only to Pro users |
| **No fix yet** | Nothing to install today |
| **Unknown** | ServerDock could not check, or its list is old. It never means "no problems" |

## Decide what to fix first

### 5. Filter the list

Press **Used in attacks** to see the problems that attackers already use. Fix these first. **Fixable now** shows what a waiting update repairs, and **All** shows everything again. A **?** instead of a number means that this is not known.

![The list with the filters Used in attacks, Fixable now and All highlighted.](images/vulnerabilities-filters.webp)

### 6. Open Details

Press **Details** on a row. The window says what the problem is, and **What to do** says your next step, here with the link **Open Updates**. Press **Close** when you have read it.

![The window of one problem, with the link Open Updates highlighted.](images/vulnerabilities-details.webp)

## Install the fixes

### 7. See the waiting updates

Press **See 4 waiting updates** (the number is yours). It opens the Updates page of your server. The button is there when a waiting update fixes a listed problem, and the line under the heading says how many of them do.

![The card Security problems on this server with the button See the waiting updates highlighted.](images/vulnerabilities-update.webp)

### 8. Install them

On the Updates page, press **Install updates**, with the number of yours in the button, such as **Install 4 updates**, and confirm. [Safe server updates](safe-server-updates.md) shows each step. A row that says **Needs a restart** is fixed after you restart the server on the same page.

![The Updates page of the server with the button that installs the updates highlighted.](images/safe-server-updates-5-install.webp)

### 9. Check again

Back on **Vulnerabilities**, press **Check now**. Wait a minute, then press **Refresh**. The fixed problems are gone from the list.

![The card Security problems on this server with the button Check now highlighted.](images/vulnerabilities-check-now.webp)

## Alerts

You get one alert while a problem is used in attacks, and another while a different problem is high or critical and a fix is published (not one that needs Ubuntu Pro). An alert stays until a check finds its problems gone, or you turn the check off. If the check has had no current answer for more than three days, a quiet alert says so.

On Debian the list gives few problems a priority of high together with a fix, so there the alert comes in practice from CISA's list of problems used in attacks. A fix is shown only when Debian's list says your release has one: a problem that is fixed only in Debian unstable reads **No fix yet**.

## Turn it off

1. At the bottom of the page, press **Turn off the daily check**.

   ![The list with the button Turn off the daily check highlighted below it.](images/vulnerabilities-off.webp)

2. Press **Turn off** in the window. Nothing is downloaded any more, and the lists and results are deleted.

   ![The window Turn off the daily check, with Turn off highlighted.](images/vulnerabilities-off-confirm.webp)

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
