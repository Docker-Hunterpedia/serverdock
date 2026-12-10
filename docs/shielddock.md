# ShieldDock

ShieldDock is ServerDock's host and abuse protection ([plan 0015](plans/0015-abuse-and-host-protection.md), [ADR 0019](decisions/0019-abuse-and-host-protection.md)). Phase 1 ships three parts:

- **Host checks** on the Overview and the ShieldDock page.
- **The panel IP allowlist**, with a five-minute trial and a console reset.
- **Alerts**, one per episode, for the checks, a sign-in surge and allowlist changes.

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

### open-ports

TCP ports that listen on an address other than loopback, from `/proc/net/tcp` and `/proc/net/tcp6`.

- **Warning:** a port listens that is not one of these: SSH (22), 80, 443, ServerDock's own listeners, or a service's public port.
- To see which program owns each port, run `sudo ss -tlnp`.

### firewall

Whether ufw or firewalld is active. This needs root, so it comes from the last `sudo serverdock doctor`.

- **Warning:** neither is active, and unexpected ports are open.
- **OK, with no firewall:** only the expected ports listen.

Other nftables or iptables rules are not judged.

## Panel IP allowlist

Limits the panel to chosen addresses. Apps are not affected. This is only for the panel.

- **Loopback is never blocked.** An SSH tunnel (`ssh -L 8443:127.0.0.1:443 you@server`, then `https://localhost:8443`) always reaches the panel.
- **Your own address must be on a new list,** unless you are on loopback.
- **A new list is on trial for five minutes.** It applies at once. Keep it with "Keep the new list" from an address on the list, before the deadline. Otherwise the previous list comes back by itself, even if the page is closed. A restart drops a list that was not kept.
- **Cloudflare:** behind Cloudflare's proxy, ServerDock sees Cloudflare's address, not yours. A list cannot be set from there, and Cloudflare's ranges cannot be on a list. Reach the panel directly or through an SSH tunnel.
- **Limits:** at most 64 entries. Each entry is an IPv4 or IPv6 address or range.
- **Fresh code needed:** every change asks for a fresh two-factor code. API tokens and MCP clients cannot change or read the list.
- **Audit:** every change is recorded, and so is a revert or a reset.

### Console reset

If the list locks every admin out, run this over SSH on the server:

```
sudo -u serverdock serverdock access reset --data /var/lib/serverdock
```

This command differs from `serverdock admin reset`: the server does not need to be stopped, so apps keep running.

- **Server stopped:** the command clears the list in the database.
- **Server running:** the command leaves a file, `DATA/run/access-reset`. The server clears the list at the next refused request to the panel, within a second. Open the panel after running it.

## Alerts

ShieldDock raises one alert per episode, not one per event. An episode opens when a source turns bad. It closes after an hour of good.

Open alerts show on the Overview's ShieldDock card, and each opening and closing is in the audit log. Email, webhook and Telegram delivery come with the notification channels (plan 0011, M8). Until then, an alert is not sent anywhere.

| Source | Opens when | Closes |
|---|---|---|
| Host check | a check turns Warning | after an hour of OK |
| Sign-in surge | 50 failed sign-ins within 10 minutes | after an hour below that |
| Allowlist reverted | a list on trial was not kept | an hour after the event |
| Allowlist reset | the console reset ran | an hour after the event |
