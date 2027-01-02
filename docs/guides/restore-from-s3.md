# Restore ServerDock from a backup

ServerDock backs up its own data every day: accounts, settings, secrets, certificates and the activity log. This guide brings ServerDock back from one of those backups. Your apps' files and databases are not in it. Database backups are restored afterwards, from their own tab. You find it under **Settings › Backups**.

**You need:**

- to be an administrator;
- the **backup passphrase** that was set when the backup was made. ServerDock does not keep it, and without it the backup cannot be opened;
- the code from your authenticator app.

**It takes** about 10 minutes. The dashboard is away for usually under a minute.

> Restore only a backup that you made yourself: whoever made it decides who can sign in afterwards. ServerDock refuses a backup whose database has parts it did not make itself.

## Restore from the dashboard, step by step

### 1. Open the backups settings

In the menu, under **Settings**, press **Maintenance**, then **Backups**.

![The Backups page with the menu. Highlighted: Backups in the menu.](images/restore-from-s3-1-open.webp)

### 2. Open the restore page

Go down to the card **Restore** and press **Restore ServerDock…**.

![The card Restore. The button Restore ServerDock is highlighted.](images/restore-from-s3-restore-button.webp)

### 3. Say where the backup is

Under **1. Where is the backup**, choose one:

- **Storage**: the copies in your S3 storage, SFTP server or folder that this ServerDock recorded.
- **This server**: the newest seven on the server's disk.
- **Upload a file**: a backup file from your computer, at most 512 MiB.

![The card Where is the backup, with Storage chosen and highlighted.](images/restore-from-s3-2-where.webp)

On a new server nothing is recorded, so the storage list is empty. Download the file from your storage, choose **Upload a file** and pick it under **Backup file**.

![The card Which backup after choosing Upload a file. The field Backup file is highlighted.](images/restore-from-s3-upload.webp)

### 4. Choose the backup and type the passphrase

Under **2. Which backup**, choose one by its date (1) and type the **Backup passphrase** (2).

![The card Which backup. Highlighted: 1, the newest backup; 2, the field Backup passphrase.](images/restore-from-s3-3-which.webp)

### 5. Try it first

Press **Try it first**. This practice run changes nothing.

![The card Try it first with its button highlighted.](images/restore-from-s3-4-try.webp)

### 6. Read the result

It shows what would change: who can sign in, apps that are not in the backup, apps deployed after it, and apps that would be open to more people. Read every box. Then press **Restore…**.

![The result of the practice run, with boxes of what would change. The button Restore is highlighted.](images/restore-from-s3-5-result.webp)

### 7. Confirm

Type the name of the dashboard (1), enter a new **Code from your authenticator** (2) and press **Restore ServerDock** (3). If apps would open to more people, you also tick that you accept it.

![The window Restore ServerDock. Highlighted: 1, the name typed to confirm; 2, the code field; 3, Restore ServerDock.](images/restore-from-s3-6-confirm.webp)

### 8. Keep the page open while it restarts

The page shows each step. ServerDock waits for running jobs, prepares the restored data and restarts. Everyone signs in again. If anything fails before the restart, nothing is changed. If ServerDock cannot start on the restored data twice, it goes back by itself.

![The card Restoring ServerDock with its four steps. The step in progress is highlighted.](images/restore-from-s3-7-running.webp)

If the page says that ServerDock does not answer, the restore may still be running: wait, or look on the server with `sudo systemctl status serverdock`.

### 9. Sign in and check the result

Sign in with the account as it was when the backup was made. The restore page says which backup ServerDock now has.

![The card Restored. Highlighted: ServerDock is as it was in the backup of the chosen date.](images/restore-from-s3-8-done.webp)

### 10. Check your apps

The card **Check your apps** lists containers that run on without the restored ServerDock knowing them. Nothing is removed until you decide. For an app deployed after the backup, press **Open to deploy again** (1). For an app added after it, **Remove…** (2) takes its containers away; its volumes stay.

![The card Check your apps. Highlighted: 1, Open to deploy again; 2, Remove.](images/restore-from-s3-9-apps.webp)

## After the restore

Sign in with the account as it was when the backup was made. Then open **Check your apps** from the notice.

- Containers keep running and their data is not changed.
- An app **deployed after** the backup is not reachable until you deploy it again. If it has a volume, ServerDock stops the old container first, so two versions never write to the same data.
- An app **added after** the backup runs on outside ServerDock. **Remove** takes its containers away; its volumes stay.
- Apps deleted after the backup come back, stopped.
- An app that was stopped when the backup was made: if it runs now, it keeps running and its page offers **Start** and a new **Stop**; if it does not run, it stays stopped. Confirming that a held app may run again also starts one that the backup calls stopped.
- Public ports wait until you confirm them, and database access from outside is closed.
- API tokens stop working: make them again. Previews are removed.
- Some apps from templates go into maintenance, because their first account may be unclaimed. For each: add a site login, deploy, end maintenance, check your account, then remove the login.
- People removed after the backup can sign in again. Remove them again.
- A server added or renewed after the backup has to be connected again.
- Apps made with `serverdock up` have to be sent again on a new machine: the backup holds no images and no uploaded folders.

## Go back

For 7 days the restore page offers **Try going back (changes nothing)**, to how ServerDock was before the restore.

1. Press **Try going back (changes nothing)**.
2. Read what will change, then press **Go back to before the restore…**.
3. Type the name, enter a new code and press **Go back**.

![The card Restored. The button Try going back is highlighted.](images/restore-from-s3-go-back.webp)

Going back is not exact: everyone signs in again, API tokens stay ended, and what you changed since the restore is lost.

If you cannot sign in after a restore (an old password, or an old dashboard address), run these on the server:

```
sudo systemctl stop serverdock
sudo -u serverdock serverdock state back
sudo systemctl start serverdock
```

The second command asks you to type `back`.

## If something goes wrong

| What you see | What to do |
|---|---|
| The practice run fails | Choose another backup, or check the passphrase |
| After five wrong passphrases in 15 minutes | Wait: ServerDock does not take another one for a while |
| The restore does not start | It does not start while an app is being moved or adopted, data is being loaded, or an update is not finished. After a restore or an update that was taken back, wait the time the message names. |
| **Nothing would start ServerDock again here** | The page can only try a backup. [Restore on the console](#restore-on-the-console). |

## Restore on the console

Use this when the dashboard cannot restore: ServerDock is not started by systemd, or the backup needs more memory than the running server may use.

1. On a new server, install ServerDock, do **not** complete setup, and stop it:

   ```
   sudo systemctl stop serverdock
   ```

2. Get the file. In the bucket the copies are under `<prefix>serverdock-state/` and are named `state-<time>.sdstate`. Settings › Backups lists each one's size, SHA-256 and key fingerprint: check them, so that nobody swapped in an older copy.

   ```
   aws s3 cp s3://BUCKET/PREFIXserverdock-state/state-20261211T031500.000Z.sdstate .
   sha256sum state-20261211T031500.000Z.sdstate
   ```

3. Try it, then restore it. Both ask for the passphrase.

   ```
   sudo -u serverdock serverdock state restore --rehearse state-20261211T031500.000Z.sdstate
   sudo -u serverdock serverdock state restore state-20261211T031500.000Z.sdstate
   ```

4. Start ServerDock:

   ```
   sudo systemctl start serverdock
   ```

## Things to know

- **Networks go back to the backup.** A separation between services, or "No internet", that was set after the backup is gone once the saved networks are applied. While an app runs outside ServerDock after the restore, ServerDock changes no network on that server by itself: the services say **Not applied yet**. Look at each project's Networks page before you deploy or remove the last such app: that ends the wait, a member can do it too, and the networks of the backup then apply to every project on the server. **Apply now** applies them at once.
- A copy holds the master key and every secret, encrypted with the passphrase. Treat the storage and the passphrase as the keys to the server.
- A new passphrase does not change old copies. They need the passphrase they were made with.
- On a new server nothing is recorded, so the storage list is empty: download the file and upload it.
- After five wrong passphrases in 15 minutes, ServerDock waits before it takes another.
