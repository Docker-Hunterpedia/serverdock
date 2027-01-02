# Volume backups and backup targets

A volume holds the files an app keeps: uploads, pictures, a SQLite file. ServerDock can copy it on a schedule, encrypted, and restore it beside the one in use.

This works for apps on this server and on [remote servers](#apps-on-a-remote-server).

**Volume copies were tested with a stand-in for S3.** Local folders and SFTP were tested on their own, SFTP with a real SSH server. No real S3 service has been used yet.

**You need:** to be an administrator, and an app with a volume.

**It takes** about 10 minutes the first time.

## Where the copies go

First tell ServerDock where to send the copies. **Settings > Backups > Storage** holds up to 8 targets. One is the default; each schedule may name another. ServerDock's own state backups have their own choice.

### 1. Open Storage

In the settings, open **Backups** (1), then the tab **Storage** (2), and press **Add a target** (3).

![The page Backups: Storage. Highlighted: 1, Backups in the settings menu; 2, the tab Storage; 3, Add a target.](images/volume-backups-1-targets.webp)

| Kind | What to know |
|---|---|
| **S3** | Any S3 service. Up to 160 GB per copy |
| **A folder on this server** | Works without any setup. The copy is lost together with the server or its disk |
| **SFTP** | A folder on a machine you reach over SSH |

### 2a. An S3 target

Choose **S3** (1). Fill in the **Name**, the **Endpoint** (2), the region, the **Bucket** (3), the folder in the bucket if you want one, the access key and the secret key. The secret key is sealed and never shown again. Then press **Save target** (4).

![The form Add a target for S3. Highlighted: 1, the kind; 2, the endpoint; 3, the bucket; 4, Save target.](images/volume-backups-2-s3.webp)

### 2b. A folder on this server

Choose **A folder on this server**. Leave the folder empty for the default one, or enter a folder (1). Press **Save target** (2). A folder on another disk needs the setup in [Another disk of this server](#another-disk-of-this-server) first.

![The form Add a target for a folder on this server. Highlighted: 1, the folder; 2, Save target.](images/volume-backups-3-folder.webp)

### 2c. An SFTP target

1. Choose **SFTP**, enter the server and port, and press **Connect** (1). ServerDock reads the server's key and hangs up without signing in.
2. **Compare the fingerprint** with the one your provider publishes, or run `ssh-keygen -lf` on the server's host key file. Tick **The fingerprint matches: trust this key** (2). If the key ever changes, every backup to this target stops and nothing is sent.
3. Enter the user and the folder. Sign in with an SSH key that ServerDock makes (recommended) or a password. Press **Save target** (3).
4. With a key, the card of the target now shows a line: add it to `authorized_keys` on the other machine, as it is. It allows file transfer only. Then choose **Test**.

![The form Add a target for SFTP. Highlighted: 1, Connect; 2, the box that trusts the key; 3, Save target.](images/volume-backups-4-sftp.webp)

### 3. Test the target

Press **Test** on the target. The result is shown on its card.

![The card Backup targets with the target Offsite. Highlighted: its Test button.](images/volume-backups-5-test.webp)

### Good to know about targets

- A target's place cannot be changed once a copy is in it, only its credentials. For a new place, add a new target.
- Removing a target deletes no copy. The message says how many copies you can no longer reach.
- "Copies to keep" counts for each target on its own. After moving to another target, the old one keeps its copies.
- A target needs room for one more copy than you keep: an old copy goes only after the new one was read back.

### Another disk of this server

The panel cannot choose any folder it likes. Allow a directory on the server first:

1. Mount the disk and make a directory that belongs to ServerDock:

   ```
   sudo install -d -o serverdock -g serverdock -m 0700 /mnt/backup/serverdock
   ```

   No directory above it may be writable by other users.

2. Add the option to `/etc/serverdock/server.env`. Keep the options that are there, all on one line; no value may contain a space:

   ```
   SERVERDOCK_FLAGS=--backup-root /mnt/backup/serverdock
   ```

3. Let the service write there:

   ```
   sudo systemctl edit serverdock
   ```

   ```
   [Service]
   ReadWritePaths=-/mnt/backup/serverdock
   ```

   Keep the `-`: without it ServerDock, and with it every site, does not start while the disk is missing.

4. `sudo systemctl restart serverdock`. Your apps keep running, but your sites and the panel are away for a few seconds.
5. In **Settings > Backups > Storage**, add a target of the kind **A folder on this server** and enter a folder **inside** the directory, for example `/mnt/backup/serverdock/copies`. ServerDock makes it. Then choose **Test**.

A backup folder and a folder allowed with `--bind-root` may not contain each other: ServerDock does not start then.

**If the disk goes away,** ServerDock finds its marker file missing. It then writes nothing, deletes nothing and calls no copy lost. If you unmount the disk yourself, restart ServerDock before you unplug it: until then it can still be using it.

**If the disk is missing, or the directory breaks a rule, when ServerDock starts,** everything else works and the Projects page says why backups to it do not. Mount the disk or correct the directory, then restart ServerDock.

## Copy a volume

### 4. Open the app's volumes

Open the app (**Projects**, then the project, then the app). On its **General** tab, press **Volumes and backups** in the list on the right, or scroll down to it.

![The page of the app shop/web. Highlighted: Volumes and backups in the list on the right.](images/volume-backups-6-open.webp)

### 5. Make a copy

Under **Volume backups**, each volume has its own buttons: **Back up now, stopping the app** (1) or **Back up now, keeping it running** (2), **Schedule** (3) and **Copies** (4). A copy that stops the app asks you first.

![The volume uploads under Volume backups. Highlighted: 1, Back up now, stopping the app; 2, Back up now, keeping it running; 3, Schedule; 4, Copies.](images/volume-backups-7-card.webp)

The button **Load files** below them brings in files from somewhere else: see [Load a dump or files](loading-data.md#files-into-a-volume).

| | Choose it for | What it costs |
|---|---|---|
| **Stop the app** | Anything where files belong together, such as a SQLite file | The app is down while the volume is read and sent. The page shows how long the last copy took |
| **Keep it running** | Uploads and pictures | No downtime. Files that change during the copy may be missing or damaged in it |

For a database, use its own backups under **Databases**. Its volume cannot be copied while it runs.

- **While a copy stops the app,** its scheduled jobs are skipped, not made up for, and one-off commands are refused. If a command is running, a copy by hand is refused, and a scheduled one waits up to 10 minutes, then fails.
- **Deploys of the app wait** until a copy or restore has finished, also with **Keep it running**. For a big volume that can take hours.
- **A copy that hits a limit pauses its schedule** and alerts you, so one volume that is too big costs you one outage and not one every night. The limits are 30 minutes for a stop (you can set 1 to 360), 6 hours otherwise, and 100 GB or 5 million files for each volume. To end the pause, save the schedule again.

### 6. Set a schedule

Press **Schedule**. Give a schedule (five fields, or `@daily`; empty means copies by hand only) and a timezone. Choose **Stop the app** or **Keep it running** (1), **Copies to keep** (2, 1 to 90) and the **Longest stop in minutes** (3, 1 to 360). Then press **Save schedule** (4).

![The schedule form of the volume uploads. Highlighted: 1, Stop the app or Keep it running; 2, Copies to keep; 3, Longest stop in minutes; 4, Save schedule.](images/volume-backups-8-schedule.webp)

### A copy that is much smaller

A copy less than half as large as the one before raises an alert. No older copy is deleted until you press **Accept the new size**, or a later copy is again at least half as large as the old one.

![A volume with a warning that the copy is less than half as large as before. Highlighted: Accept the new size.](images/volume-backups-9-size.webp)

**"Verified" means** that ServerDock read the whole copy back and that it matches what was read from the volume. It does not prove that your app can use the files.

## Something else writes to the volume

**Stop the app** is refused while another running container can write to the volume, directly or through a writable folder mount of it. ServerDock looks before and after reading.

It does not see every way to write. Stop these yourself:

- a program on the server itself, or a container that mounts a folder **above** the volume (backup and monitoring tools often do);
- a container that reaches the folder through a symbolic link, or through another volume whose driver options point at it;
- a container that starts and ends while the copy runs.

Volumes made with driver options are not copied at all. ServerDock's own never have any.

## Apps on a remote server

Copies, schedules, restores, switches and kept volumes work as above. The backup targets and their keys stay on the ServerDock server: the data passes from the remote server through ServerDock to the target, and back the same way for a restore.

- **It is much slower** than for an app on this server, so with **Stop the app** the app is down longer.
- **Long jobs run one at a time for the whole installation.** A slow copy or restore from a remote server can hold back every other backup, database backups included, for up to 6 hours. Deploys are not held back.
- **A server too slow or silent is given up on:** a transfer that averages under 64 KB a second for 10 minutes, a copy that sends nothing for 10 minutes (plus the app's stop grace), a restore whose data the server does not take for 10 minutes, or one it does not confirm in time (at least 30 minutes).
- **An older agent cannot copy volumes.** The page looks the same, but a copy, a restore or deleting a kept volume fails with "update the agent of *server* first". Upgrade it on the server's page.
- **If the connection breaks** during a copy, the copy fails and the agent starts the app again by itself, also when the server restarted and ServerDock is away. Its domains show the maintenance page until ServerDock is back.
- A copy is only as trustworthy as the server it came from: a server that someone has taken over can send wrong data, which would be stored as a normal copy.

## Restore

### 7. Choose a copy

Press **Copies** on the volume, then **Restore into a new volume** on the copy you want.

![The list Copies of uploads. Highlighted: Restore into a new volume on the newest copy.](images/volume-backups-10-copies.webp)

### 8. Confirm the restore

Press **Restore into a new volume** in the window. The app keeps running on its present volume, and nothing is overwritten. The new volume is read back and compared. Only one restored volume can wait: switch to it or delete it before the next restore.

![The window Restore copy 5 of uploads. Highlighted: the button Restore into a new volume.](images/volume-backups-11-restore.webp)

### 9. Switch to it

Press **Refresh** until the restored volume is listed as **Restored and ready**, then press **Switch to it**.

![The volume uploads with a restored volume beside it. Highlighted: Switch to it.](images/volume-backups-12-switch.webp)

### 10. Confirm the switch

Type `<project>/<app>` (1) and press **Switch** (2). ServerDock stops the app and starts the same version with the restored volume, so the app is down in between. If it does not become healthy, ServerDock goes back by itself. Follow the deploy it queues.

![The window Switch uploads of shop/web. Highlighted: 1, the field to type shop/web; 2, the button Switch.](images/volume-backups-13-switch-confirm.webp)

### 11. Keep or delete the old volume

The old volume is **kept**. Switch back the same way. Changes since the switch stay in the other volume.

ServerDock never deletes a kept volume by itself. The page lists each with its age and, if known, its size. To remove one, press **Delete** and type the app's name as shown (`project/service`).

![The volume uploads with a kept volume beside it. Highlighted: its Delete button.](images/volume-backups-14-delete.webp)

A database's volume can be switched too, but restoring the database from its own backup is usually better. After an upgrade, use the [way back](database-upgrades.md#go-back) on the database's page.

## Copies asked for by a CI job

An API token may ask for a copy of a volume that has a schedule. See [Managed databases](databases.md#backups-from-ci-api-tokens) for the limits.
