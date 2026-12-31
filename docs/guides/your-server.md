# Manage your server from the dashboard

Under **Infrastructure › Servers › This server** you do with buttons what you would otherwise do over SSH: restart a service, read a log, install updates, free space, set the time zone, make a swap file, or repair ServerDock itself.

![The overview of a server: its figures, what needs attention, and the Server and Free space menus.](images/your-server-overview.webp)

You need to be an administrator. The tabs work for the server ServerDock runs on. Another server shows its status, its address and its apps under **Overview**; the other tabs say **On this server only**.

## Turn on the server buttons

After an update from an older version the pages may say that the server buttons are not on. Choose **Turn on server buttons**, or run this on the server:

```sh
sudo serverdock host-jobs enable
```

They work on Debian and Ubuntu with systemd, when ServerDock was installed with `sudo`.

**What they can do is a fixed list.** The dashboard cannot send a command of its own. Each job is checked again by a small helper that runs as root, takes one job, and ends; it uses no memory while you do not use it. To turn all of it off, run `sudo serverdock host-jobs disable` on the server. Then only the server turns it on again.

**When a code is asked.** A change that can cut you off, or that gives access, asks for the 6-digit code of your authenticator. A code you gave a few minutes ago counts, so you are not asked twice in a row. Two changes always ask for a new one: adding an SSH key and turning the terminal on.

**What you see is what the server said.** A job shows **Waiting**, **Now**, then **Done**, **Failed** with the reason, or **Unknown** when ServerDock could not see how it ended. You can close the window or open another tab; the job goes on, and the server's page says how it ended. One change runs at a time. Do not reload or close the browser during **Clean all**: the steps still waiting would not run. Signing out also stops them. When ServerDock cannot tell how a change ended, it says so: look at the result before you try again.

## The two menus

**Server** has: Restart ServerDock, Restart server, Check everything, Repair ServerDock, View logs and Open terminal.

- **Restart ServerDock** takes the dashboard away for about 10 seconds. Your apps keep running.
- **Restart server** stops every app for 1 to 3 minutes. The page comes back by itself.

**Free space** shows what can be removed and how much it is: unused images, the build cache, stopped containers that ServerDock did not make, system logs older than 14 days, and downloaded update files. Volumes and databases are never removed here.

## Services

![The system services with their state and the menu to start, stop or restart one.](images/your-server-services.webp)

The list opens on the **Important** services: ServerDock, Docker, SSH and what they need. **Failed** and **All** show the others. The menu at the end of a row starts, stops or restarts the service, or opens its log.

Stopping or restarting an important service asks for a code and says what happens. Restarting Docker stops every app for a moment. ServerDock cannot be stopped from here, because only the server could start it again.

## Logs

Choose a source (ServerDock, Docker, sign-ins, the kernel or one service), a time and a level, or search for a word. **Follow** adds new lines every three seconds. **Download** saves the lines you see.

ServerDock hides the secrets it knows. Other programs can still write their own secrets into their logs. That somebody opened a log is in the activity log.

## Updates

This tab checks for Linux updates, installs them and restarts the server. See [Safely update the server](safe-server-updates.md).

If an update stopped part way, the tab says **An update was interrupted**. **Repair update** finishes it.

## Disk

![What uses the disk, what can be freed, and the largest folders of apps.](images/your-server-disk.webp)

**Clean all** removes everything in the list, one after another; each line says what came of it. When the disk is completely full, cleaning from the dashboard may not work. The page then shows the commands to run on the server.

## Terminal

The terminal is off until you turn it on. See [Use the shell on the server](server-shell.md).

## Settings

![The settings of the server: updates, swap, terminal, time zone, backup folders and SSH keys.](images/your-server-settings.webp)

- **System updates from the dashboard:** whether administrators may install updates and restart the server from here.
- **Automatic security updates:** the server installs security fixes by itself, on the day and at the hour you set. It restarts by itself only if you allow it. Settings somebody made by hand on the server are changed only when you tick **Override**.
- **Swap file:** disk space that helps when memory runs short. A 1 GB server is a good reason for one. Swap that the server already had is left alone.
- **Time zone:** the zone of the server's clock and logs. Scheduled tasks and backups in ServerDock keep the time zone set in them.
- **Backup folders:** a folder on this server that may hold backups, for example a second disk under `/mnt`. Mount the disk first. After you allow the folder, choose it under **Settings › Backups**. ServerDock restarts for this change.
- **SSH keys:** who can sign in with a key. Paste the public half only, the `.pub` file. ServerDock refuses to remove the last way in.

## Check everything

**Server › Check everything** looks at ServerDock, Docker, your apps, the network, security, the disk and the server in one go.

![The check of everything, with a Fix button beside what a button can put right.](images/your-server-check.webp)

- **Fix** asks first, does one thing, and checks again.
- **Unknown** means that the check could not run. It does not mean that all is well.
- **Repair ServerDock** compares ServerDock's own files with the signed release and puts back what changed. It does not touch your apps, your data or your settings. A file that ServerDock did not write is named and left alone.

## When the dashboard does not open

The buttons need the dashboard. On the server, these show the state, check it, and put ServerDock's own files back:

```sh
sudo serverdock status
sudo serverdock doctor
sudo serverdock upgrade --reinstall
```

## Troubleshooting

- **"The server buttons were turned off at the server".** Somebody ran `host-jobs disable`. Run `sudo serverdock host-jobs enable`.
- **"Another job is running".** The server does one job at a time. Wait for it to end.
- **"Unknown" after a job.** ServerDock did not see the end, for example because the server restarted. Look at the state on the page, and at **Logs**.
- **"Open them again" under Logs.** A log stays open for 10 minutes without use.
