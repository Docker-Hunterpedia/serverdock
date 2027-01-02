# Update ServerDock

Move ServerDock to a newer version with one button. Your apps keep running. You update from the **Update** button at the bottom of the menu, or from **Settings › Updates**; both open the same window.

**You need:** to be an administrator, and a newer release.

**It takes** a few minutes. The dashboard is usually away for under a minute.

## How you hear about it

ServerDock looks for a new release once a day, and when you choose **Check now** on **Settings › Updates**. If you turn the daily check off, the button shows only what a check by hand found.

## Update, step by step

### 1. Notice the Update button

When a newer ServerDock is out, administrators see **Update** at the bottom of the menu on the left. On a phone it is in the menu.

![The dashboard with the button Update at the bottom of the menu highlighted.](images/update-serverdock-1-button.webp)

### 2. Open Settings, Updates

In the menu, press the heading **Settings** (1), then the card **Updates** (2).

![The Settings page. Highlighted: 1, the heading Settings in the menu; 2, Updates.](images/update-serverdock-2-settings.webp)

### 3. Look at what you run

The card **ServerDock updates** shows **Running**, **Newest release**, **Daily check** and **Last update**. Press **Check now** (1) to look for a release at once. **Turn the daily check off** (2) stops ServerDock from looking by itself.

![The card ServerDock updates. Highlighted: 1, Check now; 2, Turn the daily check off.](images/update-serverdock-3-page.webp)

### 4. Make your own backup

Open **Settings › Backups** and press **Back up now**. It needs a backup passphrase, which you set on the same page. The copy that the update makes for itself only helps when the new version does not start: it is deleted once the new version works. To go back later you need a backup of your own.

![The Backups page with the button Back up now highlighted.](images/update-serverdock-4-backup.webp)

### 5. Open the update window

Back on **Settings › Updates**, press **Update to** with the new version number.

![The card ServerDock updates with the button Update to 0.4.0 highlighted.](images/update-serverdock-5-open.webp)

### 6. Read and start

The window says which version you run and, for some releases, what is new. **Release notes** (1) has the full list. Before you press **Update now** (2), know this:

- Your apps keep running, but visitors may not reach them until ServerDock is back: the proxy (which passes visitors to your apps) and the dashboard are away while ServerDock restarts, usually under a minute. A change to the database can make it longer.
- After the new program is downloaded and checked, ServerDock waits for running jobs, such as a deploy or a backup, for up to 10 minutes.
- Open terminals end.
- Connected servers keep working. Update their agents afterwards on the **Servers** page.

![The update window. Highlighted: 1, Release notes; 2, Update now.](images/update-serverdock-6-dialog.webp)

Press **Later** to update another time.

### 7. Watch it

The window shows each step as ServerDock reports it:

1. **Checking the signature**: the release was signed with ServerDock's release key.
2. **Downloading**: the new program arrives and is checked.
3. **Waiting for running jobs**: only when there are some.
4. **Backing up**: a copy of ServerDock's database, to go back to if the new version does not start.
5. **Restarting**.
6. **Checking**: the new version must start properly.

You can close the window. The update goes on.

![The window Updating to 0.4.0, with its steps and Backing up in progress.](images/update-serverdock-7-running.webp)

### 8. Check that it worked

The window says **ServerDock is updated** only when the new version answers and has passed its check. Press **Reload this page**.

![The window ServerDock is updated, with the button Reload this page highlighted.](images/update-serverdock-8-done.webp)

## If something goes wrong

| The window says | What happened |
|---|---|
| The update did not start. Nothing was changed. | Something was wrong before the program was replaced. The reason is under it. |
| The update was interrupted | ServerDock restarted before the update ended. The window says which version runs. |
| Not updated: a job was still running | ServerDock waited 10 minutes. Try again when the job has ended. |
| A version did not start properly | ServerDock put the version you had back by itself. Changes made in ServerDock during the try are gone. Your apps were not touched. If the disk was full, the new version may be fine: free space, then update again. Wait 10 minutes before you try a failed update again. |
| ServerDock does not answer yet | No answer for 5 minutes. See below. |

### When ServerDock does not answer

1. On the server, run `sudo serverdock status`.
2. If the disk is full, free space with your own files, logs or images. Do not delete files in ServerDock's data folder. Then run `sudo systemctl reset-failed serverdock`, then `sudo systemctl restart serverdock`.
3. If systemd (the program that runs services on Linux) gave up (`sudo serverdock status` says so), run `sudo systemctl reset-failed serverdock`, then `sudo serverdock start`.

While the disk is full, your sites can be unreachable. If it stays full for more than about 10 minutes during an update, ServerDock can go back to the version you had, even though the new one was fine; update again afterwards.

### A server installed with 0.2.1 or older

Such a server gives up sooner until ServerDock's own files are renewed. Do this once after the update, in this order:

1. Turn on the server buttons. Where the page **Check everything** shows a command and no button, run `sudo serverdock host-jobs enable` on the server.
2. Press **Repair ServerDock** in the **Server** menu of **This server**.

Without the buttons, run `sudo serverdock upgrade --reinstall` on the server instead.

## If the window says this install cannot update itself

Some installs keep the program outside the data folder. Update those on the server:

```sh
sudo serverdock upgrade
```

## Server updates are something else

This page updates ServerDock. For the updates of Linux itself, see [Update the server safely](safe-server-updates.md).
