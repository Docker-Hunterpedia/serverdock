# Volume backups and backup targets

A volume holds the files an app keeps: uploads, pictures, a SQLite file. ServerDock can copy it on a schedule, encrypted, and restore it beside the one in use.

This works for apps on this server and on [remote servers](#apps-on-a-remote-server).

**Volume copies were tested with a stand-in for S3.** Local folders and SFTP were tested on their own, SFTP with a real SSH server. No real S3 service has been used yet.

## Where the copies go

**Settings > Backups > Storage** holds up to 8 targets. One is the default; each schedule may name another. ServerDock's own state backups have their own choice.

![The backup targets: an S3 target and a folder on this server, each with Test, Change and Remove.](images/volume-backups-targets.webp)

| Kind | What to know |
|---|---|
| **S3** | Any S3 service. Up to 160 GB per copy |
| **A folder on this server** | Works without any setup. The copy is lost together with the server or its disk |
| **SFTP** | A folder on a machine you reach over SSH |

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

### SFTP

1. Enter the host, port, user and folder, and choose **Connect**. ServerDock reads the server's key and hangs up without signing in.
2. **Compare the fingerprint** with the one your provider publishes, or run `ssh-keygen -lf` on the server's host key file. If the key ever changes, every backup to this target stops and nothing is sent.
3. Sign in with an SSH key that ServerDock makes (recommended) or a password. The key appears after **Save target**: add the line it shows to `authorized_keys` on the other machine, as it is. It allows file transfer only. Then choose **Test**.

## Copy a volume

Open the service, then **Settings > Storage and backups**. You choose what happens while the volume is read:

![The Volume backups card for an uploads volume, with its last copy, its schedule and the Back up now buttons.](images/volume-backups-card.webp)

| | Choose it for | What it costs |
|---|---|---|
| **Stop the app** | Anything where files belong together, such as a SQLite file | The app is down while the volume is read and sent. The page shows how long the last copy took |
| **Keep it running** | Uploads and pictures | No downtime. Files that change during the copy may be missing or damaged in it |

For a database, use its own backups under **Databases**. Its volume cannot be copied while it runs.

- **While a copy stops the app,** its scheduled jobs are skipped, not made up for, and one-off commands are refused. If a command is running, a copy by hand is refused, and a scheduled one waits up to 10 minutes, then fails.
- **Deploys of the app wait** until a copy or restore has finished, also with **Keep it running**. For a big volume that can take hours.
- **A copy that hits a limit pauses its schedule** and alerts you, so one volume that is too big costs you one outage and not one every night. The limits are 30 minutes for a stop (you can set 1 to 360), 6 hours otherwise, and 100 GB or 5 million files for each volume. To end the pause, save the schedule again.
- **A copy less than half as large as before** raises an alert. No older copy is deleted until you choose **Accept the new size**, or a later copy is again at least half as large as the old one.

**"Verified" means** that ServerDock read the whole copy back and that it matches what was read from the volume. It does not prove that your app can use the files.

### Something else writes to the volume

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

1. Choose a copy, then **Restore into a new volume**. The app keeps running on its present one, and nothing is overwritten. The new volume is read back and compared. Only one restored volume can wait: switch to it or delete it before the next restore.
2. Choose **Switch to it**. ServerDock stops the app and starts the same version with the restored volume, so the app is down in between. If it does not become healthy, ServerDock goes back by itself.
3. The old volume is **kept**. Switch back the same way. Changes since the switch stay in the other volume.

ServerDock never deletes a kept volume by itself. The page lists each with its age and, if known, its size. To remove one, choose **Delete** and type the app's name as shown (`project/service`).

A database's volume can be switched too, but restoring the database from its own backup is usually better. After an upgrade, use the [way back](database-upgrades.md#go-back) on the database's page.

## Copies asked for by a CI job

An API token may ask for a copy of a volume that has a schedule. See [Managed databases](databases.md#backups-from-ci-api-tokens) for the limits.
