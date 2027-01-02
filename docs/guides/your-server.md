# Manage your server from the dashboard

Under **Infrastructure › Servers › This server** you do with buttons what you would otherwise do over SSH (a text login to the server): restart a service, read a log, free space, install updates, set the time zone, make a swap file, or repair ServerDock itself.

**You need:** to be an administrator. The buttons work on Debian and Ubuntu with systemd (the program that runs services on Linux), when ServerDock was installed with `sudo`.

**It takes** about 10 minutes to go through every tab once.

The tabs work for the server ServerDock runs on. [Another server](add-a-server.md) shows its status, its address and its apps under **Overview**; the other tabs say **On this server only**.

## Look around, step by step

### 1. Open your server

In the menu, press **Servers** (1), then **This server** (2).

![The Servers page. Highlighted: 1, Servers in the menu; 2, This server in the list.](images/your-server-1-open.webp)

### 2. Read the Overview

The page opens on the **Overview** tab. At the top are the figures: **CPU**, **Memory**, **Disk**, **Load** and **Apps**. Under **Needs attention** is what you should look at, each line with a button, such as **Open app** for an app that has stopped or **See updates** for waiting security updates.

![The page of this server with the Overview tab highlighted, its figures and the list Needs attention.](images/your-server-2-overview.webp)

### 3. Open the Server menu

Press **Server** at the top. It has:

- **Restart ServerDock** takes the dashboard away for about 10 seconds. Your apps keep running.
- **Restart server** stops every app for 1 to 3 minutes. The page comes back by itself.
- **Check everything** and **Repair ServerDock**, both [below](#check-everything).
- **View logs** and **Open terminal**.

![The page with the Server menu open and the Server button highlighted.](images/your-server-3-server-menu.webp)

### 4. Open the Free space menu

Press **Free space**. It shows what can be removed and how much it is. **Volumes and databases are never removed here.** (A volume is a folder where an app keeps its data.)

![The page with the Free space menu open and its button highlighted.](images/your-server-4-free-menu.webp)

## Turn on the server buttons

After an update from an older version, the pages may say that the server buttons are not on.

1. Press **Turn on server buttons**. A window says what they can do; confirm it. ServerDock may ask for the 6-digit code of your authenticator app.

   ![The card Server buttons with the button Turn on server buttons highlighted.](images/your-server-5-turn-on.webp)

2. Where the card shows a command and no button, run this on the server:

   ```sh
   sudo serverdock host-jobs enable
   ```

3. If this server was installed with ServerDock 0.2.1 or older, then press [**Repair ServerDock**](#repair-serverdock) once. The buttons come first, because Repair is one of them.

**What they can do is a fixed list.** The dashboard cannot send a command of its own. Each job is checked again by a small helper that runs as root (the all-powerful user of Linux), takes one job, and ends; it uses no memory while you do not use it. To turn all of it off, run `sudo serverdock host-jobs disable` on the server. Then only the server turns it on again.

**When a code is asked.** A change that can cut you off, or that gives access, asks for the 6-digit code of your authenticator app. A code you gave a few minutes ago counts, so you are not asked twice in a row. Two changes always ask for a new one: adding an SSH key and turning the terminal on.

## Start, stop or restart a system service

A system service is a program that runs in the background on the server, such as SSH or Docker.

### 5. Open Services

Press **Services** (1). The list opens on the **Important** services: ServerDock, Docker, SSH and what they need. Press **Failed** (2) for what failed to run, or **All** for the rest. You can also search.

![The Services tab. Highlighted: 1, the tab Services; 2, the filter Failed.](images/your-server-6-services.webp)

### 6. Open the menu of the service

Press **⋯** at the end of its row. Choose **Start**, **Stop** or **Restart**, or **View log**. Only what can be done now is listed. A row where only one thing can be done has that button itself instead of **⋯**.

![The list of services with the menu of ssh open and Restart highlighted.](images/your-server-7-service-menu.webp)

### 7. Read the question and confirm

The window says what happens. Press the button, here **Restart ssh**.

![The window Restart ssh on this server, with the button Restart ssh highlighted.](images/your-server-8-restart.webp)

Stopping or restarting an important service asks for a code. Restarting Docker stops every app for a moment. ServerDock cannot be stopped from here, because only the server could start it again.

## Read the server's logs

### 8. Open Logs and choose what to read

Press the **Logs** tab. Choose a **Source** (1): **ServerDock**, **Docker**, **Sign-ins (SSH and sudo)**, **Kernel** or **One service**. Choose a **Time** and a **Level**, or type a word in **Search** (2).

![The Logs tab. Highlighted: 1, Source; 2, Search.](images/your-server-9-logs.webp)

### 9. Follow or download

Press **Follow** (1) to add new lines every three seconds. Press **Download** (2) to save the lines you see.

![The card Log. Highlighted: 1, Follow; 2, Download.](images/your-server-10-follow.webp)

ServerDock hides the secrets it knows. Other programs can still write their own secrets into their logs. That somebody opened a log is in the activity log. Times are the server's own.

## Free disk space

### 10. Open Disk

Press **Disk**. **What uses the disk** shows apps, ServerDock and its backups, the system, and what can be freed. Further down are the largest folders of your apps. Measuring large folders can take minutes.

![The Disk tab with its bar of what uses the disk.](images/your-server-11-disk.webp)

### 11. Choose what to remove

Press **Free** beside one line (1), or **Clean all** (2) for everything listed. The lines are unused images (old versions of your apps), the build cache, stopped containers that ServerDock did not make, system logs older than 14 days, and downloaded update files.

![The card Free space. Highlighted: 1, Free beside Unused images; 2, Clean all.](images/your-server-12-free.webp)

### 12. Confirm

The window says what each removal means for you, for example that the next build is slower. Press **Clean all of these**.

![The window Clean up this server, with the button Clean all of these highlighted.](images/your-server-13-clean.webp)

The steps run one after another, and each line says what came of it. **Do not reload or close the browser during Clean all**: the steps still waiting would not run. Signing out also stops them. When the disk is completely full, cleaning from the dashboard may not work. The page then shows the commands to run on the server.

## Change the server's settings

### 13. Open Settings

Press the **Settings** tab.

![The Settings tab of this server with its cards.](images/your-server-14-settings.webp)

### 14. System updates from the dashboard

Here you choose whether administrators may install updates and restart the server from the dashboard. Press **Turn off** or **Turn on**.

![The card System updates from the dashboard with its button highlighted.](images/your-server-15-updates.webp)

### 15. Automatic security updates

The server installs security fixes by itself. Choose the **Day** (1) and the **Hour** (2), then press **Save** (3), or **Turn on** when it is off. It restarts by itself only if you tick **Restart in that hour if an update needs it**. Settings that somebody made by hand on the server are changed only when you tick **Override what was set by hand on the server**.

![The card Automatic security updates. Highlighted: 1, Day; 2, Hour; 3, Save.](images/your-server-16-auto.webp)

### 16. Swap file

Swap is disk space that helps when memory runs short. A 1 GB server is a good reason for one. Choose a **Size** and press **Make swap file**. Swap that the server already had is left alone.

![The card Swap file with the button Make swap file highlighted.](images/your-server-17-swap.webp)

### 17. Watch the job

Every change on the server is a job. The window shows **Waiting**, **Now**, then **Done**, **Failed** with the reason, or **Unknown** when ServerDock could not see how it ended. You can close the window or open another tab: the job goes on, and the server's page says how it ended. One change runs at a time. When ServerDock cannot tell how a change ended, look at the result before you try again.

![The window Making the swap file, with its step running.](images/your-server-18-job.webp)

### 18. Time zone

Choose the **Zone of the server's clock** (1) and press **Change time zone** (2). It is the zone of the server's clock and logs. Scheduled tasks and backups in ServerDock keep the time zone set in them.

![The card Time zone. Highlighted: 1, the zone; 2, Change time zone.](images/your-server-19-zone.webp)

### 19. Backup folders

A folder on this server may hold backups, for example on a second disk under `/mnt`. **Mount the disk first.** Type the folder (1), such as `/mnt/backups`, and press **Allow folder** (2). It must be below `/mnt`, `/media`, `/srv`, `/backup` or `/data`. ServerDock restarts for this change. Then choose the folder under **Settings › Backups**.

![The card Backup folders on this server. Highlighted: 1, the field for the folder; 2, Allow folder.](images/your-server-20-folder.webp)

### 20. SSH keys

An SSH key lets somebody sign in without a password. The card lists who can sign in. Press **Add key**.

![The card SSH keys with the button Add key highlighted.](images/your-server-21-keys.webp)

### 21. Paste the public key

Choose the Linux user, paste the **Public key** (1), the one line of the `.pub` file, and press **Continue** (2). **Never paste the private half.** Then read the question, enter a new 6-digit code and press **Add key**.

![The window Add an SSH key. Highlighted: 1, the field Public key; 2, Continue.](images/your-server-22-add-key.webp)

To take a key away, press **Remove** in its row. ServerDock refuses to remove the last way in.

## Check everything

### 22. Start the check

Open the **Server** menu and press **Check everything**. It looks at ServerDock, Docker, your apps, the network, security, the disk and the server in one go.

![The Server menu with Check everything highlighted.](images/your-server-23-check-open.webp)

### 23. Read the result

At the top are the numbers of **Problems**, **Warnings**, **Unknown** and **OK** lines. **Unknown** means that the check could not run. It does not mean that all is well. Press **Check again** after you changed something.

![The page Check everything with the button Check again highlighted.](images/your-server-24-check.webp)

### 24. Fix what has a button

**Fix** asks first, does one thing, and checks again.

![The window Fix nightly-report.service, with its confirm button highlighted.](images/your-server-25-fix.webp)

## Repair ServerDock

1. Under **Repairs** on the page **Check everything**, press **Repair ServerDock** (the **Server** menu has it too). It compares ServerDock's own files with the signed release and puts back what changed. It does not touch your apps, your data or your settings. A file that ServerDock did not write is named and left alone.

   ![The card Repairs with the button Repair ServerDock highlighted.](images/your-server-26-repair.webp)

2. Read the question and press **Repair ServerDock**.

   ![The window Repair ServerDock on this server, with its button highlighted.](images/your-server-27-repair-confirm.webp)

## The other tabs

- **Firewall:** see [Turn on the server's firewall](firewall.md).
- **Updates:** checks for Linux updates, installs them and restarts the server. See [Safely update the server](safe-server-updates.md). If an update stopped part way, the tab says **An update was interrupted**. **Repair update** finishes it.
- **Terminal:** off until you turn it on. See [Use the shell on the server](server-shell.md).

## If something goes wrong

| What you see | What to do |
|---|---|
| **The server buttons were turned off at the server** | Somebody ran `host-jobs disable`. Run `sudo serverdock host-jobs enable` on the server. |
| **Not started: … is still running** | The server does one job at a time. Wait for it to end and try again. |
| **Unknown** after a job | ServerDock did not see the end, for example because the server restarted. Look at the state on the page, and at **Logs**. |
| **Open them again** under Logs | A log stays open for 10 minutes without use. Press the button. |
| The dashboard does not open | Use the commands below. |

## On the server

The buttons need the dashboard. These show the state, check it, and put ServerDock's own files back:

```sh
sudo serverdock status
sudo serverdock doctor
sudo serverdock upgrade --reinstall
```
