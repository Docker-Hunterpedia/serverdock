# Install, update and recover ServerDock

The short version is on the install page: <https://serverdock.oday-bakkour.com/install/>. This page is the full reference.

ServerDock is early software (pre-1.0). Use it only for apps whose data is disposable or backed up elsewhere, until app-data backups arrive (M6).

## Requirements

| What | Supported |
|---|---|
| Operating system | Debian 12 and 13, Ubuntu 22.04, 24.04 and 26.04, with systemd. Other systemd distributions are refused unless you pass `--skip-check os` (untested). |
| Architecture | amd64 and arm64. The site lists only the pairs with a recorded real install. |
| Docker | Docker Engine 25 or later, on the default socket. The installer offers to install it from Docker's own apt repository, only after asking. |
| Tools on the server | `curl`, `openssl` (present wherever `ca-certificates` is), `sha256sum` |
| Ports | 80 and 443 free, or held only by containers (see Beside another panel) |
| Memory | 1 GB is the target host size; ServerDock itself uses about 50 to 60 MB |

## Install in one command

One command, as root, on a fresh server:

```sh
curl -fsSL --proto '=https' https://serverdock.oday-bakkour.com/install.sh | sudo sh
```

The script verifies the signed release manifest with `openssl` against the release keys it carries, checks the server, and hands over to the verified binary (`serverdock install`), which does the install. It refuses when it cannot verify; there is no `--no-verify`.

### Verify first (recommended)

The short address forwards to `install.sh` of the latest GitHub release, so the one-line form trusts the project website and GitHub over HTTPS. To use GitHub alone, put `https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh` in the same command instead. To trust only the release keys instead, verify before running anything:

```sh
base=https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download
curl -fsSLO --proto '=https' "$base/install.sh"
curl -fsSLO --proto '=https' "$base/serverdock-release.txt"
curl -fsSLO --proto '=https' "$base/serverdock-release.txt.sig"
# KEY.pem: a release public key from SECURITY.md (or /etc/serverdock/keys/<id>.pem on an installed server)
openssl dgst -sha256 -verify KEY.pem -signature serverdock-release.txt.sig serverdock-release.txt   # must print "Verified OK"
grep ' install.sh ' serverdock-release.txt   # the last field is the SHA-256 install.sh must have
sha256sum install.sh
sudo sh install.sh
```

**What trusts what.** Updates and repairs of a working install (`serverdock upgrade`, `serverdock upgrade --reinstall`, and the self-update) never run a new `install.sh`: the installed binary verifies the new release with its own embedded keys. Every `install.sh` run (a fresh install, `--reinstall` on a broken install, restoring into an emptied data directory) does trust `install.sh` from GitHub over HTTPS, unless you use the verify-first form.

### What the installer does

- Creates the system user `serverdock` (home `/var/lib/serverdock`, no login shell) and gives it the checked Docker group through the unit.
- Puts the binary in `/var/lib/serverdock/bin/serverdock` (writable by the service, so it can update itself) with the signed manifest of each installed version beside it, and a root-owned wrapper at `/usr/local/bin/serverdock` that verifies that binary against its manifest before root runs it.
- Writes the release keys to `/etc/serverdock/keys/`, the security floor to `/etc/serverdock/floor`, `/etc/serverdock/server.env` (yours: written once, never changed), and the unit `/etc/systemd/system/serverdock.service` (ours: replaced on every install; put your changes in a drop-in with `sudo systemctl edit serverdock`).
- Starts the service and reports success only after the server says it is ready.

See [architecture.md, Install shape](architecture.md#install-shape-m7a) for the full layout and the hardened unit.

### First run

Open `https://SERVER-IP/setup` (a self-signed certificate: compare its fingerprint with the one in `journalctl -u serverdock`). The setup token is in `/var/lib/serverdock/setup-token` (read it with `sudo cat`); it is never printed. Create the admin, scan the authenticator code, and keep the recovery codes.

### The panel domain

To reach the panel at a name, point a DNS A (and, if you use IPv6, AAAA) record at the server and set the name in Settings > Panel address. Allow 80 and 443 in the firewall. Behind Cloudflare, use DNS only (grey cloud) until the certificate is issued, or upload a Cloudflare Origin CA certificate. Until passkeys arrive (M4b), prefer reaching the panel over an SSH tunnel (`ssh -L 8443:127.0.0.1:443 you@SERVER`) or allow 443 only from your own addresses.

## Beside another panel

When containers, and only containers, hold ports 80 and 443 (Dokploy, Coolify, your own proxy), the installer asks whether to install beside them. Without a terminal, add `--beside`:

```sh
curl -fsSL --proto '=https' https://serverdock.oday-bakkour.com/install.sh | sudo sh -s -- --beside
```

- Nothing of the other panel is changed. It keeps ports 80 and 443.
- The panel is on port 8443, and port 80 is not opened. Use the SSH tunnel first: `ssh -L 8443:127.0.0.1:8443 you@SERVER`, then `https://localhost:8443/setup`. At `https://SERVER:8443` other apps of this server share the address with the panel.
- ServerDock asks for no certificate. A domain you add shows "Waits for ports 80 and 443". Domains through a Cloudflare tunnel work.
- It needs 250 MB of free memory.
- A program on the host (not a container) on port 80 or 443 is refused as before.
- `sudo serverdock doctor` shows who holds the ports and which other containers publish ports.

Moving apps over is not built yet. The guide: [Install ServerDock beside Dokploy or Coolify](guides/beside-another-panel.md).

## Install the agent on another server

This page is about the hub. To add a **remote server**, use `serverdock servers install` (over SSH) from the hub host or any Linux machine that has the `serverdock` binary, or run the same `install.sh` with `--agent` on the remote server itself. Both run the one verified installer: it checks the signed release with `openssl` exactly as above, then hands over to the verified program, which makes the system user `serverdock-agent`, `/var/lib/serverdock-agent` (0700) with its `bin/`, `/etc/serverdock-agent/agent.env` (root's; it records where the agent fetches signed releases from, which the hub can never change), the hardened systemd unit `serverdock-agent.service`, enrolls the server, starts it and waits for the agent's "connected to hub" line.

- **Worker (default):** the slim `serverdock-agent` binary (about 9.7 MB, 3.9 MB gzipped), verified against its own signed manifest `serverdock-agent-release.txt`. No domains.
- **Edge (`--proxy`):** the full `serverdock` binary as `serverdock agent --proxy`, for a server that serves its own domains on ports 80 and 443.
- Options of `--agent`: `--server URL --ca-fingerprint FP --enroll-token-file FILE [--proxy] [--force] [--install-docker] [--base-url URL] [--version V]`. The options of the hub install (`--reinstall`, `--downgrade-to`, `--skip-check`, `--allow-below-floor`, `--yes`) are refused with `--agent`.
- A re-run keeps the identity and the recorded release address and repairs the unit. Uninstall of an agent is by hand: `systemctl disable --now serverdock-agent`, remove the unit, `/etc/serverdock-agent` and `/var/lib/serverdock-agent`, and `userdel serverdock-agent`.
- If the server had a Cloudflare tunnel, its container keeps running without the agent, and the Cloudflare account still reaches this machine and its network. Remove it and its network, on a server that runs no ServerDock panel: `docker rm -f $(docker ps -aq --filter label=serverdock.tunnel)` and `docker network rm $(docker network ls -q --filter label=serverdock.tunnel)`. Then delete the tunnel in your Cloudflare account.

The guide [Add a server](guides/add-a-server.md) has the whole flow, including upgrades.

## Server checks

The Overview shows three server checks; `sudo serverdock doctor` shows the same and more.

- **Supervision.** ServerDock should run under systemd (`Type=notify`). If it does not look supervised, check `sudo serverdock status`.
- **Free disk space** where ServerDock keeps its data: a warning below 3 GiB, a problem below 1 GiB. Free space with `df -h`, and prune old images with care (`docker image prune`), keeping the images of deploys you may roll back to.
- **Clock.** Certificates and two-factor codes need a synchronised clock: `timedatectl` should say "System clock synchronized: yes".

## State backups and restore

ServerDock backs up its own state every day once a backup passphrase is set (Settings > Backups). Each archive holds the database, `DATA/keys` and `DATA/pki`, encrypted so that only the passphrase opens it: the server keeps only a public key and can back up on its own, but cannot read an archive. Your apps' volumes are **not** in it.

- **Archives are stored only on this server**, in `/var/lib/serverdock/backups/state/` (the newest 7). Copy them off by hand: `scp root@SERVER:/var/lib/serverdock/backups/state/state-<time>.sdstate .`
- **Keep the passphrase safe.** Without it no archive can be restored, and ServerDock cannot show it again. Archives made before a passphrase change still need the passphrase they were made with.
- **Once an archive is copied off**, destroy the raw `DATA` copies you made under the early-use rules: they hold the master key unencrypted.

**Rehearse a restore** (nothing changes; the server can keep running):

```sh
sudo -u serverdock serverdock state restore --rehearse /path/to/state-<time>.sdstate
```

It decrypts into `DATA/tmp/`, checks the database (`integrity_check`), the audit chain and its head against the archive's record, migrates a scratch copy, reports, and removes what it wrote.

**Restore** in the dashboard under Settings › Backups, or on the console with the service stopped:

```sh
sudo systemctl stop serverdock
sudo -u serverdock serverdock state restore /path/to/state-<time>.sdstate
sudo systemctl start serverdock
```

The passphrase is read from the terminal (or the first line of standard input). The restore refuses while the server runs, refuses an archive made by a newer ServerDock, and moves what it replaces to `DATA/backups/pre-restore-<time>/` (delete that once you are sure: it holds the old master key). It records the restore in the restored database's audit log, with the head of the log it replaces. A restore also signs everyone out, revokes every API token, cancels queued jobs and deletes open invitations, then lists who can sign in and which servers are enrolled (with when and from where each enrolled): create the API tokens again. A server removed, revoked or enrolled again since the backup would be accepted with its old certificate. Where the database that is replaced can still be read, the restore revokes such a server (also one that renewed its certificate since) and names it; a machine that is still yours has to be enrolled again. Where it cannot (a fresh install, another machine, or sometimes after the server was stopped by force), the restore says so and names the servers: revoke those you do not want before you start it. If you restored the wrong archive first, the state from before is in the first `pre-restore-` folder. Passwords, two-factor setups and roles are those of the backup's date. People removed after this backup was made can sign in again with their old password and authenticator. Remove them again as soon as the server starts. On a fresh install, install first, then restore the same way. The restore is written down step by step: if it is interrupted, the next start of ServerDock finishes it, and returns the earlier state by itself if ServerDock does not start on the restored one twice. Keep the `pre-restore-` folders until you are sure.

An update that is not over yet must end first: both commands refuse until ServerDock was started and the update ended or rolled back.

To go back to a state that a restore replaced, stop ServerDock and run `sudo -u serverdock serverdock state back`. It lists the kept states, takes the newest one unless you name another, and keeps what it replaces too.

> [!WARNING]
> Restoring an older state removes no app container. Apps added or deployed after the archive was made keep running outside ServerDock: deploy them again (an app the archive does not know must be added again). Until then their domains do not reach them.

## Update

ServerDock updates itself from v0.1.0 on: open Settings > Updates and choose **Update now** (as a signed-in administrator). The daily update check (on by default, one download of the signed release manifest; turn it off on the same page) shows when a release is available. `sudo serverdock update` on the server prints the update state and where to start one.

What an update does:

1. Waits until no other job runs (up to 10 minutes; otherwise it ends **deferred** and the Overview says which job blocked it).
2. Verifies the signed manifest with the running binary's keys, requires the signing key to be in `/etc/serverdock/keys/` and not retired, refuses an older or equal version, downloads the binary and checks its SHA-256, and runs the new binary's self-check.
3. Refuses changes for a moment, takes a rollback snapshot of the database, swaps the binaries and restarts.
4. The new version starts in a **trial**: it migrates, serves only the panel and runs a health check. On success it continues normally. If it crashes, hangs or fails the check three times, it **rolls back by itself**: the database snapshot and the previous binary come back, changes made during the trial are discarded, and the audit log records it.

Apps keep running during an update; the proxy and the panel are away for a few seconds.

**Stored certificates (plan 0027).** The first start after this upgrade moves every certificate you uploaded for a domain into a stored certificate named after the domain (a clash becomes `-2`, `-3`), seals its key again under the new id and checks that it opens, all in one step; the log says "moved uploaded certificates into stored certificates" and Recent activity records it. Your domains keep serving the same certificate. Each old `domain_certificates` row is deleted in the same step, right after its new copy is checked, so a failed move changes nothing. A row that cannot be read is left in place, its domain is marked as needing its certificate saved again, and the start goes on. The upgrade is one-way: to go back to an earlier version restore the state archive made before it. `domains.set_certificate` no longer exists; use `certificates.add` then `domains.use_certificate`.

Updating an install that cannot update itself, or repairing a working install: `sudo serverdock upgrade` (`--reinstall` to repair with the same version). `install.sh --reinstall` is only for an install whose binary is missing or fails the wrapper's check.

## Downgrade

The self-update never goes back. To go back after a bad update that did not roll back by itself: stop the service, restore a state archive (or a raw `DATA` copy) from before the update, then install the older version with explicit consent, which never skips signature verification:

```sh
sudo serverdock upgrade --version X.Y.Z --downgrade-to X.Y.Z
```

It refuses while the database is newer than the target version.

An older version or database may not know which apps are "Only these" or "Only through Cloudflare": they can then be open to everyone, also on enrolled servers. `state restore` and `upgrade --downgrade-to` list them and ask you to type `open`; `--yes` does not answer that.

An older database does not know what was made since. At the next start ServerDock removes the containers and networks of those apps, on enrolled servers too, but keeps their volumes. An older version can also give a new app the id of one of them, so that it starts on that volume. Before you create anything, look at `docker volume ls --filter dangling=true --filter label=serverdock.service` on each server, and copy or remove those volumes. The list can also hold the volume of an app that is only stopped.

A version from before the server buttons does not know them: their sockets stay and every connection fails. Before going back to one, remove ServerDock's swap file on the server's Disk page and run `sudo serverdock host-jobs disable`.

## Master key recovery

Every secret in the database is sealed with `DATA/keys/master.key`. Keep a copy in your state backup (it is included, encrypted).

**Re-key after a suspected exposure.** Stop the server, then as the data owner: `sudo -u serverdock serverdock admin rekey-master`. It checks that every sealed value opens, takes a snapshot (`DATA/backups/pre-rekey-<time>.db`), writes a new key, re-seals everything in one transaction, and keeps the old key in `DATA/keys/retired/<id>.key`. It refuses while the server runs, while a self-update trial is in progress, and when the free space is short (it needs the snapshot plus the write-ahead log plus 10 %).

What it protects: a copy of the old key file taken **without** the database no longer opens future copies of the database. What it does not protect: whoever had the old key **and** a copy of the database or a state archive already has those secrets. After a re-key, rotate the secrets themselves (registry passwords, git tokens, webhook secrets, the GitHub App's key, notification and S3 secrets, API tokens), set up two-factor sign-in again (`admin reset`), consider deleting S3 backups and state archives made before it (they still open with the retired key), delete the `pre-rekey` snapshot once a new state backup is verified, and **take a new state backup**.

**A database from before a re-key.** Restoring an older database (a pre-update snapshot after a rollback, a pre-migrate copy, the pre-re-key snapshot) leaves it sealed with a retired key. The server then refuses to start (exit 78) and says so. Run `serverdock admin rekey-master --resume` to re-seal it with the current key; it is safe to run again after a crash ("nothing to resume" when done). `serverdock state restore` says so and prints this command (it does not run it). If you copy a snapshot over `serverdock.db` by hand, stop the server and delete `serverdock.db-wal` and `serverdock.db-shm` first: a leftover log from the old file is not valid for the copy. `state restore` also keeps the master key it replaces in `DATA/keys/retired/`, so S3 backups made with it still open. A restored database also brings back server certificates that were revoked or replaced after it was made: before you start the server, run `serverdock servers list` and revoke what should not be there (`serverdock servers revoke NAME`; it works while the server is stopped).

**An interrupted re-key** is repaired at the next start: before the transaction committed the new key is discarded; after it, the rename is finished. If the key files and the database do not match at all, the server refuses to start and keeps both files; do not delete either, and open an issue with `serverdock doctor` output.

**Retired keys.** Deleting `DATA/keys/retired/<id>.key` drops that key: S3 backups made under it can then no longer be restored. `serverdock doctor` lists them. They are in state archives and are left out of `doctor --bundle`.

**Servers after a hub restore.** A server whose certificate was renewed after the backup was made no longer matches the restored hub: enroll it again (Servers › Re-enroll).

## Lost password or authenticator

First use a recovery code or ask an administrator. Otherwise, on the server: `sudo -u serverdock serverdock admin reset-login <name>`. It gives that person a code for a new password and authenticator; nobody else is touched and nothing needs to stop. See [Lost login](guides/lost-login.md).

Last resort: `sudo systemctl stop serverdock`, then `sudo -u serverdock serverdock admin reset`, then start the service. `admin reset` removes **every** account, members included. It names them before it asks, and you invite them again afterwards. A new setup token is written to `/var/lib/serverdock/setup-token`.

## Uninstall

`sudo serverdock uninstall` removes the service, the wrapper and `/etc/serverdock`; it keeps `/var/lib/serverdock` (your data) unless you add `--purge`. `--dry-run` shows what it would do. For server updates from the panel (plan 0030, ADR 0028) it also:

1. stops and disables the three `.path` units;
2. removes the six `serverdock-host-update-*` unit files;
3. removes `/etc/serverdock/host-updates.off`;
4. removes `/var/lib/serverdock/host-requests/` (with `DATA`, when `DATA` is removed);
5. keeps `/var/lib/serverdock-host/updates/`, which is outside what `uninstall` deletes (ADR 0019). The uninstall output lists it, with the command to remove it.

Server updates from the panel are on by default on Debian and Ubuntu. Turn them off with `sudo serverdock host-updates disable` (or `--no-host-updates` on `install` and `upgrade`) and on again with `sudo serverdock host-updates enable`.

## Support bundle

`sudo serverdock doctor --bundle` writes a redacted archive for a bug report. It leaves out `DATA/keys`, `DATA/pki`, `DATA/caddy`, the setup token, a leftover `agent.token` from an earlier release (the shared agent token was removed in M10b), and `DATA/backups`, and reads the database read-only.

## Troubleshooting

- **The service stops with exit code 78.** It refused to start for a reason a restart cannot fix (a newer database, a migration that could not finish within 10 minutes, no space for the pre-migrate backup, a bad flag). `journalctl -u serverdock -n 50` says which, and systemd does not retry.
- **Exit code 75** after an update: the trial failed and the previous version was put back; systemd starts it at once.
- **`sudo serverdock status`** shows the service, the jobs, and an update under way (or a stale update file that no version acts on).
