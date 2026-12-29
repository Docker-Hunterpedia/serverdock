# Restore ServerDock from an off-site state backup

ServerDock copies each daily state archive to your S3 target (the one database backups use), unless you switched that off in Settings > Backups. This guide rebuilds a server from such a copy. It restores ServerDock's own data: accounts, settings, secrets, certificates and the audit log. Databases are restored afterwards from their own backups.

![The backup targets: an S3 target that takes the state archives and a folder on this server.](images/restore-from-s3-targets.webp)

You need:

- the **backup passphrase** that was set when the archive was made (the archive cannot be opened without it; ServerDock does not keep it);
- read access to the bucket (any S3 tool: `aws s3 cp`, `mc cp`, or the provider's console);
- a server with ServerDock installed but **not set up**.

Each copy in the bucket holds the master key and every secret, encrypted with that passphrase. Treat the bucket and the passphrase as the keys to the server: use a long random passphrase kept off the server, and turn on bucket versioning or object lock and a lifecycle rule.

## Steps

1. Install ServerDock on the new server as usual, do **not** complete setup, and stop it:

   ```
   sudo systemctl stop serverdock
   ```

2. Download an archive. Copies are under `<prefix>serverdock-state/` in the bucket and are named `state-<time>.sdstate`. Settings > Backups lists them with each one's size, SHA-256 and **key fingerprint**. Choose one whose fingerprint matches the passphrase you have, and check its date and SHA-256 against that list: a bucket writer could have swapped in an older genuine archive.

   ```
   aws s3 cp s3://BUCKET/PREFIXserverdock-state/state-20261211T031500.000Z.sdstate .
   sha256sum state-20261211T031500.000Z.sdstate
   ```

3. Check it without changing anything, then restore it. Both ask for the passphrase.

   ```
   sudo serverdock state restore --rehearse state-20261211T031500.000Z.sdstate
   sudo serverdock state restore state-20261211T031500.000Z.sdstate
   ```

   The rehearsal checks the passphrase, the authentication tag and the whole archive. A restored older state makes ServerDock remove containers that the older database does not know, and the command says so before it writes.

4. Start ServerDock and sign in with the old account:

   ```
   sudo systemctl start serverdock
   ```

5. Restore databases from their own backups (Databases > the database > Backups).

## Things to know

- **Networks go back to the backup.** A separation between services, or "No internet", that was set after the backup is gone once the saved networks are applied. Set it again, and check each project's Networks page.

- **Apps from templates count as not claimed again.** The archive holds no volumes, so such an app can start empty, with its first account open to whoever comes first. This is so for every app whose first account was claimed; those that stood in public (a domain or a public port, no site login) are in maintenance too. The restore says how many there are of each. For each, in this order: add a site login, deploy, end maintenance on the service's page (ServerDock refuses that without the login), make or check your account, claim it on the project's page, and then remove the login.
- **Apps made with `serverdock up` have to be sent again.** The archive holds no images and no uploaded folders: on a new machine, run `serverdock up` again from each app's original folder.
- **The list of off-site copies comes back from the archive.** It shows the copies known when that archive was made, not the archive's own upload or later ones. ServerDock only deletes copies it has recorded, so nothing is lost; copies it no longer tracks can be removed by hand.
- **A passphrase change does not change old copies.** Copies made before the change still need the passphrase they were made with; the key fingerprint tells you which.
- **Weak or unverified passphrases are not uploaded.** If Settings says "Off-site copies wait for a stronger backup passphrase", set the passphrase again there.
- **Very slow links:** the archive and its upload share one 10-minute limit. A timed-out upload is reported as failed and tried again the next day; the copy on the server is kept.
