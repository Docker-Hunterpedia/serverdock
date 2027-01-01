# Update ServerDock

When a newer ServerDock is out, administrators see **Update** in the top bar. On a phone it is in the menu. You update from there, or from **Settings › Updates**. Both open the same window.

![Settings, Updates: the running version, the newest release and the Update button.](images/update-serverdock-page.webp)

## How you hear about it

ServerDock looks for a new release once a day, and when you choose **Check now** on **Settings › Updates**. If you turn the daily check off, the button shows only what a check by hand found.

## Before you start

The window says which version you run and, for some releases, what is new. **Release notes** has the full list.

![The update window: what is new, what happens during the update, and Update now.](images/update-serverdock-dialog.webp)

- Choose **Back up now** in **Settings › Backups** first. The copy the update makes for itself only helps when the new version does not start: it is deleted once the new version works. To go back later you need a backup of your own.
- Your apps keep running, but visitors may not reach them until ServerDock is back: the proxy and the dashboard are away while ServerDock restarts, usually under a minute. A change to the database can make it longer.
- After the new program is downloaded and checked, ServerDock waits for running jobs, such as a deploy or a backup, for up to 10 minutes.
- Open terminals end.
- Connected servers keep working. Update their agents afterwards on the **Servers** page.

## While it runs

Choose **Update now**. The window shows each step as ServerDock reports it:

1. **Checking the signature**: the release was signed with ServerDock's release key.
2. **Downloading**: the new program arrives and is checked.
3. **Waiting for running jobs**: only when there are some.
4. **Backing up**: a copy of ServerDock's database, to go back to if the new version does not start.
5. **Restarting**.
6. **Checking**: the new version must start properly.

You can close the window. The update goes on.

It says **ServerDock is updated** only when the new version answers and has passed its check.

## If it does not work

| The window says | What happened |
|---|---|
| The update did not start. Nothing was changed. | Something was wrong before the program was replaced. The reason is under it. |
| The update was interrupted | ServerDock restarted before the update ended. The window says which version runs. |
| Not updated: a job was still running | ServerDock waited 10 minutes. Try again when the job has ended. |
| A version did not start properly | ServerDock put the version you had back by itself. Changes made in ServerDock during the try are gone. Your apps were not touched. If the disk was full, the new version may be fine: free space, then update again. Wait 10 minutes before you try a failed update again. |
| ServerDock does not answer yet | No answer for 5 minutes. On the server, run `sudo serverdock status`. If the disk is full, free space, then run `sudo systemctl reset-failed serverdock`, then `sudo systemctl restart serverdock`. Free space with your own files, logs or images; do not delete files in ServerDock's data folder. While the disk is full, your sites can be unreachable. If it stays full for more than about 10 minutes during an update, ServerDock can go back to the version you had, even though the new one was fine; update again afterwards. If systemd gave up (`sudo serverdock status` says so), run `sudo systemctl reset-failed serverdock`, then `sudo serverdock start`. A server installed with 0.2.1 or older gives up sooner until you have run **Check everything > Repair ServerDock**, or `sudo serverdock upgrade --reinstall`, after the update. |

## If the window says this install cannot update itself

Some installs keep the program outside the data folder. Update those on the server:

```sh
sudo serverdock upgrade
```

## Server updates are something else

This page updates ServerDock. For the updates of Linux itself, see [Update the server safely](safe-server-updates.md).
