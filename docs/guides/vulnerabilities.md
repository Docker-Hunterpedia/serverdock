# Check your server for known security problems

Software has mistakes, and many of them are published. ServerDock can compare what is installed on your server with those published lists and tell you what to do. It is off until you switch it on.

## 1. Turn on the daily check

Open **ShieldDock › Vulnerabilities** and click **Turn on the daily check**. It needs a signed-in administrator.

You get one alert while a problem is used in attacks, and another while a different problem is high or critical and a fix is published (not one that needs Ubuntu Pro). An alert stays until a check finds its problems gone, or you turn the check off. If the check has had no current answer for more than three days, a quiet alert says so.

On Debian the list gives few problems a priority of high together with a fix, so there the alert comes in practice from CISA's list of problems used in attacks. A fix is shown only when Debian's list says your release has one: a problem that is fixed only in Debian unstable reads **No fix yet**.

Once a day ServerDock downloads public lists and compares them on your server. These hosts see your server's address:

- `security-metadata.canonical.com` (Ubuntu) or `security-tracker.debian.org` (Debian). The name of your release is in the name of the file.
- `www.cisa.gov`: the list of problems used in attacks.
- `endoflife.date`: end of support dates, once a week.

No package name, version or host name is sent. A day's download is up to 17 MB.

## 2. Read the page

![The list of known problems with their fixes.](images/vulnerabilities-list.webp)

- **Used in attacks** means the problem is on CISA's list. Fix these first.
- **A waiting update fixes it**: install the updates.
- **Needs a restart**: the fixed version is installed, but the old one still runs.
- **Fix needs Ubuntu Pro**: Canonical gives this fix only to Pro users.
- **No fix yet**: nothing to install today.
- **Unknown** means ServerDock could not check, or its list is old. It never means "no problems".

**Details** on a row says what to do. The button **See the N waiting updates** opens the Updates page of your server, where you confirm.

## 3. What is not checked

Only the system's own packages are checked. Packages from other sources (for example Docker's own repository) are counted and named as "not checked". So is a running kernel that is not your distribution's (for example your provider's). What is inside your app images is not checked. For the packages your apps use, see [App dependencies](app-dependencies.md).

"No known problems" means nothing is published for your versions. It does not mean the server is safe.

A downloaded list that is not in the expected form, or has fewer than half the entries of the one before, is refused. The last good list stays, no alert is closed, and the page says why. If a publisher really did shorten a list that much, turn the daily check off and on: ServerDock then forgets the old one and takes the new one. This holds for each list: the page also says when CISA's list or the end of support dates could not be renewed, and from which date the one in use is.

## 4. Turn it off

At the bottom of the page, click **Turn off the daily check**. Nothing is downloaded any more, and the lists and results are deleted.

The check needs some free memory for a minute or two. On a busy small server it may wait for the next day and say so. An older ServerDock service file needs **Repair ServerDock** once, and the page tells you.
