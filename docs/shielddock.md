# ShieldDock

ShieldDock is ServerDock's host and abuse protection ([plan 0015](plans/0015-abuse-and-host-protection.md), [ADR 0019](decisions/0019-abuse-and-host-protection.md)). [Plan 0018](plans/0018-shielddock-revision-2.md) and [ADR 0022](decisions/0022-shielddock-classification-and-opt-in-budgets.md) extend it: one weakening check, alerts that say whether they need you, and protected alert delivery (below). Phase 1 ships three parts:

- **Host checks** on the Overview and the ShieldDock page.
- **The panel IP allowlist**, with a five-minute trial and a console reset.
- **Alerts**, one per episode, for the checks, a sign-in surge and allowlist changes.

Protection of your apps' traffic has its own guide: [App protection](guides/app-protection.md).

ServerDock never changes the host from the panel. The service runs without root, so it reads files only. `sudo serverdock doctor` adds what needs root and writes it to `/var/lib/serverdock-host/status.json`. Root owns that file, and the panel only reads it.

## Host checks

Each check shows a word and a symbol, where its answer came from, and how old the answer is. "Unknown" means ServerDock could not read what it needs. Unknown is never shown as OK.

Answers are kept for 60 seconds. There is no timer: the checks are read again when somebody looks.

### ssh-password

Whether SSH accepts passwords. ServerDock reads `/etc/ssh/sshd_config` and the files it includes, the way sshd does: the first value of a setting wins.

- **Warning:** passwords work, because `PasswordAuthentication` is yes or unset, or because `KbdInteractiveAuthentication` and `UsePAM` are both yes.
- **Unknown:**
  - an included file cannot be read (cloud-init's drop-in is often readable by root only);
  - a `Match` block sets one of these settings;
  - `AuthenticationMethods` is set.

  Run `sudo serverdock doctor`: it asks `sshd -T`, and the panel then shows that answer with its time.

To turn passwords off, sign in with a key first. Then add a file such as `/etc/ssh/sshd_config.d/00-keys-only.conf` with `PasswordAuthentication no` and `KbdInteractiveAuthentication no`, and run `sudo systemctl reload ssh`.

### updates

Pending updates, from Ubuntu's update-notifier file, and whether unattended upgrades are on (`20auto-upgrades`).

- **Warning:** security updates are pending and automatic updates are off.
- **Unknown:** there is no notifier file (Debian, for example). Check with `apt list --upgradable`.
- How to install them without surprises: [Safely update the server](guides/safe-server-updates.md).
- **Where to install them:** a warning has an **Install updates** button, on this row and on the Projects page, that opens the **Updates** tab of the server (Servers › This server), where check, install and restart run (plan 0030, ADR 0028). When server updates from the panel cannot be used, the row says why and shows the command instead. The `restart-needed` warning works the same way with **Restart server**.
- **For API and AI clients:** `detail` holds the facts only; on a warning the command is in `command`.

### restart-needed

Whether installed updates need a restart of the server to finish. The server restarts only when you ask: from the **Updates** tab of the server (**Restart server**, when server updates from the panel are on; plan 0030) or with `sudo reboot`. It reads two signals, from files only and without root:

- **The restart flag**, `/run/reboot-required` (and the package list in `/run/reboot-required.pkgs`). It counts only as a "yes". On Ubuntu its absence means "no". On Debian it means nothing, because stock Debian writes the flag only when `unattended-upgrades` is installed.
- **The kernel:** the running kernel (`/proc/sys/kernel/osrelease`) against the newest `/boot/vmlinuz-*` of the same flavour. A newer one installed means a restart is needed.

- **Warning:** a restart is needed. The row names up to 5 packages, then "and N more". It opens one quiet alert per episode, and the Overview shows it under Needs attention.
- **OK:** no restart is needed. On Debian this covers the kernel only: libc and systemd updates are not marked there. `serverdock status` then says "no kernel restart needed (Debian does not flag other updates)" and `host.restart` is `kernel_current`, not `not_needed`.
- **A kernel replaced in place (Debian):** if the running kernel's own file in `/boot` changed after the server booted (compared with `/proc/uptime`), the row says a restart is needed. The doctor warns if the unit sets `ProcSubset=pid`, which hides `/proc/uptime`.
- **Unknown, "Not checked on this system":** ServerDock runs in a container, the system is not Ubuntu or Debian, or neither signal could be read. Check yourself with `ls /run/reboot-required`.
- ServerDock reads this once a day too, in the daily housekeeping run, whatever the task switches say, so a server nobody opens still raises the alert.
- What to do: [Safely update the server](guides/safe-server-updates.md).

### open-ports

TCP ports that listen on an address other than loopback, from `/proc/net/tcp` and `/proc/net/tcp6`.

- **Warning:** a port listens that is not one of these: SSH (22), 80, 443, ServerDock's own listeners, or a service's public port.
- To see which program owns each port, run `sudo ss -tlnp`.

### firewall

Whether ufw or firewalld is active. This needs root, so it comes from the last `sudo serverdock doctor`.

- **Warning:** neither is active, and unexpected ports are open.
- **OK, with no firewall:** only the expected ports listen.

Other nftables or iptables rules are not judged.

## Server updates from the panel (plan 0030, ADR 0028)

**Servers › This server › Updates** checks, installs and restarts from the panel on Debian and Ubuntu hosts. The other server buttons are in [Manage your server](guides/your-server.md). Updates are three fixed operations: `check` (refresh the package lists and simulate an upgrade), `upgrade` (`apt-get upgrade`, never removing a package, keeping the configuration files you edited) and `reboot`. The panel sends no argument.

How it works: the service creates an empty request file; a dormant systemd path unit sees it and starts a static root service that runs `serverdock host-update run <kind>` through the root wrapper; root writes `status.json` and `log.txt`, and the panel only reads them. The units, all written by `install` and `upgrade` (unless you opted out):

- `serverdock-host-update-check.path` and `.service`
- `serverdock-host-update-upgrade.path` and `.service`
- `serverdock-host-update-reboot.path` and `.service`

They add no idle work: a path unit is an inotify watch held by systemd. Turn the feature off with `sudo serverdock host-updates disable` (or `--no-host-updates`). The panel then says "Turned off". It never claims success before the root run has ended, and after a restart it says only that the server restarted.

## Panel IP allowlist

Limits the panel to chosen addresses. Apps are not affected. This is only for the panel.

- **Loopback is never blocked.** An SSH tunnel (`ssh -L 8443:127.0.0.1:443 you@server`, then `https://localhost:8443`) always reaches the panel.
- **Your own address must be on a new list,** unless you are on loopback.
- **A new list is on trial for five minutes.** It applies at once. Keep it with "Keep the new list" from an address on the list, before the deadline. Otherwise the previous list comes back by itself, even if the page is closed. A restart drops a list that was not kept.
- **Cloudflare:** behind Cloudflare's proxy, ServerDock sees Cloudflare's address, not yours. A list cannot be set from there, and Cloudflare's ranges cannot be on a list. Reach the panel directly or through an SSH tunnel.
- **Limits:** at most 64 entries. Each entry is an IPv4 or IPv6 address or range.
- **Signed-in session needed:** every change needs one; API tokens are refused. API tokens and MCP clients cannot change or read the list.
- **Audit:** every change is recorded, and so is a revert or a reset. Each change also gets a `shield.classified` row that says whether it `weakens` the protection and why (`reasons`).
- **Warnings before you save:** `access.check` says what a list would do before it is saved. It warns when other signed-in sessions, or addresses you signed in from in the last 30 days, would be blocked; when you are on IPv6 and the list has no IPv4 entry (or the other way round); and when the list holds you only through your single address. The texts name counts and address families, never other people's addresses. While warnings exist, `access.set` answers 409 `needs_ack` until it is sent again with `ack_warnings`. An IPv6 address counts as blocked unless its whole /64 sits inside one list entry.
- **Weakening is always announced:** turning the list off, turning "webhooks must also pass the allowlist" off and a console reset raise a loud alert, whoever does it. A new list that admits an address the active list did not raises a quiet one, because the trial applies at once.

### Console reset

If the list locks every admin out, run this over SSH on the server:

```
sudo -u serverdock serverdock access reset --data /var/lib/serverdock
```

This command differs from `serverdock admin reset`: the server does not need to be stopped, so apps keep running.

- **Server stopped:** the command clears the list in the database.
- **Server running:** the command leaves a file, `DATA/run/access-reset`. The server clears the list at the next refused request to the panel, within a second. Open the panel after running it.

## Alerts

ShieldDock raises one alert per episode, not one per event. An episode opens when a source turns bad. It closes after an hour of good. Each opening and closing is in the audit log, and the alert goes to the notification channels (Settings › Notifications: e-mail, webhook, Telegram). With no enabled channel an alert shows in the panel only, and ShieldDock says so.

| Source | Opens when | Urgency | Closes |
|---|---|---|---|
| Host check | a check turns Warning | loud (restart-needed opens quiet) | after an hour of OK |
| Sign-in surge | 50 failed sign-ins within 10 minutes | quiet | after an hour below that |
| Allowlist reverted | a list on trial was not kept | handled | an hour after the event |
| Allowlist reset | the console reset ran | loud | an hour after the event |
| Protection weakened | a change made protection weaker | loud for turning the list or the webhook rule off, quiet for a wider trial list | an hour after the event |

### Loud, quiet and handled

- **Loud** is the default: sent at once, with sound. Every alert kind that does not say otherwise (deploys, disk, certificates, backups) stays loud.
- **Quiet** alerts are sent at once, silently (Telegram's silent flag; the webhook body has `"needs_action": false`; the e-mail subject has no "action needed" marker).
- **Handled** alerts healed themselves. They are not sent on their own. The daily digest (below) lists them.
- A quiet episode that receives a louder event becomes loud and sends again.
- Of the 30 notifications an hour, 5 are kept for loud alerts, so a flood of quiet messages cannot stop a loud one.

### The daily digest

The housekeeping task `shield_digest` runs with the daily housekeeping job (on by default; switch it in Settings › Housekeeping). It first reverts a trial whose deadline passed and closes quiet event episodes, then sends one quiet message: the handled alerts and the ShieldDock alerts that closed since the last digest, as counts and fixed words, never client addresses. Nothing to report means no message. The alerts are marked as sent only after a channel accepted the digest, so a restart can repeat a digest but never skip one. Settings › Notifications shows these alerts as "Held for the daily digest".

### Alert delivery is protected

Silencing the alarm is the first thing a hijacked session would do, so changing where alerts go is itself guarded:

- Removing, disabling or retargeting a channel, or turning the digest off, needs a signed-in session. **API tokens, MCP clients and webhooks can no longer change channels or housekeeping task switches.**
- Before such a change applies, a loud alert goes to every enabled channel, including the one being changed (at its old destination). If that send fails, the change still goes ahead: a broken channel must stay removable. The alert row shows the failure.
- Adding or enabling a channel, and changing only a secret or a name that leaves the destination as it was, are not weakening.

### On the server

`serverdock status` has a ShieldDock section: the allowlist state (off, on, on trial until a time, or unreadable), the webhook rule, the open alerts (marked needs action, quiet or handled) and the reset command. It reads the database read-only, also while the server runs, and prints stored text with control characters replaced. `--json` has the same under `shield`. A Host line says whether a restart is needed (or that it was not checked), with the same reading as the panel; `--json` has it under `host`.
