# Add a server

ServerDock can manage more than one server. The main server (the **hub**) runs the dashboard. Every other server runs a small program, the **agent**, which dials out to the hub, so the new server opens no port. You can deploy apps to it from the dashboard; with `--proxy` it also serves its own domains. You find it all under **Servers** in the menu.

**You need:** to be an administrator, a second Linux server with Docker (or let the installer add it), SSH access to it (a text login), and an address of the hub that the new server can reach.

**It takes** about 10 minutes.

Each server gets its own identity: a one-time **enrollment token** (a code that joins one server once) is used once to get a client certificate for that one name. The key never leaves the server. ([ADR 0027](../decisions/0027-server-enrollment.md) explains the design.)

## Add it, step by step

### 1. Let the hub accept agents

Remote agents are off by default. Until you turn them on, the **Servers** page says **Remote servers are turned off** and **Add server…** does nothing.

On the hub, edit `/etc/serverdock/server.env` so that it has this line, with your own name for the hub:

```sh
SERVERDOCK_FLAGS="--agent-listen :7443 --agent-san hub.example.com"
```

If `SERVERDOCK_FLAGS=` already has flags, keep them on the same line. Then restart ServerDock:

```sh
sudo systemctl restart serverdock
```

If you start ServerDock yourself, give the two flags to `serverdock server` instead.

Open port 7443 (TCP) to the servers you will add. The hub prints its CA fingerprint at start (the check value of its own certificate authority); it is also in `DATA/pki/ca.fingerprint`, where `DATA` is `/var/lib/serverdock` on an installed server.

![The Servers page with the notice Remote servers are turned off.](images/add-a-server-1-off.webp)

### 2. Open Servers and press Add server

In the menu, press **Servers** (1), then **Add server…** (2).

![The Servers page. Highlighted: 1, Servers in the menu; 2, Add server.](images/add-a-server-2-open.webp)

### 3. Name the server

Type a **Name** (1): letters, digits, `_ . -`, at most 64; `local` is reserved. Choose how long **The token works for**: 15 minutes, 1 hour (the start value), 4 hours or 24 hours. Press **Make token…** (2). ServerDock may ask for the 6-digit code of your authenticator app.

![The window Add server. Highlighted: 1, Name with web2 typed in; 2, Make token.](images/add-a-server-3-name.webp)

### 4. Copy the command

The dashboard shows the token and the command to run **once**. Choose how to install (1): **Over SSH** or **On the server itself**. **Over SSH is the first choice**: one command installs and enrolls the agent as a service, including the user, the directories and the systemd unit (systemd is the program that runs services on Linux). Tick **It serves domains (an edge server)** or **Show everything Docker holds there** only if you want that; the command changes with the tick.

Press **Copy command** (2). Only then press **I have copied it** (3). If you lose the command, add the server again for a new token.

![The window Enroll web2. Highlighted: 1, How to install the agent; 2, Copy command; 3, I have copied it.](images/add-a-server-4-command.webp)

Prefer the console? With ServerDock **stopped**, `serverdock servers add NAME --server wss://hub.example.com:7443/agent/connect` prints the same thing. (The running server holds the database, so `add` and `revoke` from the console need it stopped; `serverdock servers list` works at any time.)

### 5. Run the command

Use one of the two ways.

**Over SSH (one time).** Run it on a **Linux machine that has the `serverdock` binary** (the hub host works), with your own SSH access to the new server. ServerDock never sees your SSH login: it only prints a command that uses your OpenSSH client. Replace `USER@HOST` and `SHA256:...`. The part that matters looks like this:

```sh
serverdock servers install --ssh admin@203.0.113.7 --host-key SHA256:… \
  --server 'wss://hub.example.com:7443/agent/connect' --ca-fingerprint 'sha256:…' \
  --enroll-token-file "$T"
```

- **Host key:** the key of the new server is always checked. Give `--host-key` (the fingerprint from your provider's console, or `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the machine) and the command compares it before it sends anything. Without `--host-key` the host must already be in your `known_hosts`. Through a jump host, use `known_hosts` (a pinned `--host-key` cannot be checked there, and the command says so).
- **Two SSH connections:** the first uploads the installer and the token (it may ask for your SSH password); the second runs it as root with `sudo` (it may ask for your sudo password, on your terminal). The token is never on a command line on either machine.
- **Worker or edge:** the default is a **worker**: it runs apps and has no domains. Add `--proxy` for an **edge server** that serves its own domains from its own proxy on ports 80 and 443 (the full `serverdock` binary runs as `serverdock agent --proxy`). A worker uses about 13 MB of memory; an edge server about as much as the hub's proxy.
- **Docker page:** by default the dashboard sees only ServerDock's own containers, volumes, networks and images on the new server, and disk use as totals. `--docker-page=view` lets it show everything Docker holds there (never variables, commands or host paths); nothing of others can be removed. `clean` also lets it remove others' unused objects, and only root on that server can set it (`serverdock-agent install ... --docker-page=clean`, or the flag in `/etc/serverdock-agent/agent.env`, then restart the agent): **a compromised ServerDock panel can then delete every stopped container and every unused volume on this server, without anybody confirming it.** A re-run of the install for the same panel keeps the choice (for another panel it goes back to `own`); `--docker-page=own` takes it back. Images pulled by an agent from before this version are not counted as ServerDock's.
- **Docker:** it must be installed (version 25 or newer). `--install-docker` installs it from Docker's apt repository on Debian 12 and 13 and Ubuntu 22.04, 24.04 and 26.04; ServerDock never replaces Docker packages that are already there.
- The command prints what it saw. It says "connected" only after the agent's own log line says the agent reached the hub. If it could not tell, it says so and the server shows **Waiting to enroll** until the token is used.
- It needs a release build (it carries the keys that verify the installer). A development build refuses.

**By hand.** On the new server, with the `serverdock` binary installed, run the command you copied. It looks like this:

```sh
umask 077
T=$(mktemp) && cat > "$T" <<'EOF'
sde_…
EOF
serverdock agent enroll --server 'wss://hub.example.com:7443/agent/connect' --ca-fingerprint 'sha256:…' --enroll-token-file "$T"
rm -f "$T"
```

The token goes through a new private file (`mktemp`), never the command line (which other users can see). Pasted into an interactive shell, the token is kept in the shell's history; it works once and expires, but if enrollment fails before using it, clear it (`history -c` in bash) or revoke the server. Enrollment writes `DATA/identity/agent.key` and `agent.crt` (the folder is 0700).

Then start the agent; the name comes from the certificate:

```sh
serverdock agent --server 'wss://hub.example.com:7443/agent/connect' --ca-fingerprint 'sha256:…'
```

### 6. Watch the list

Until the token is used, the server shows **Waiting to enroll** and how long the token works.

![The list of servers with the row of web2, Waiting to enroll, highlighted.](images/add-a-server-5-waiting.webp)

### 7. Check that it is connected

The server shows **Connected**. Press **Refresh** (the button with two arrows) if it still waits.

![The list of servers with the row of web1, Connected, highlighted.](images/add-a-server-6-connected.webp)

### 8. Open the server

Press its name. The **Overview** tab shows the status, what runs there, and the buttons of this server at the foot of the card **Status**, each in a row that says what it does. The other tabs work for the hub only.

![The page of the server web1 with its card Status.](images/add-a-server-7-page.webp)

To move an app between servers, see [Move an app to another server](moving-apps.md).

## Upgrade the agent

**Upgrade the hub first, then the agents.** An older agent keeps working for what it can do.

1. Open the server and press **Upgrade agent** in the card **Status**.

   ![The buttons of the server with Upgrade agent highlighted.](images/add-a-server-8-upgrade.webp)

2. Read the question and press **Upgrade web1** (with your server's name).

   ![The window Upgrade the agent on web1, with its button highlighted.](images/add-a-server-9-upgrade-confirm.webp)

- **From the dashboard:** a server's page shows **Upgrade agent** when the agent can upgrade itself and is older than the hub. The hub sends only its own version; the agent fetches the signed release itself, from the address recorded at install, checks the signature, floor and hash, runs a self-check, then swaps its program and restarts. **Its connection drops for a few seconds; on an edge server its sites are unreachable for those seconds.** It is refused while a deploy runs on that server.
- **On trial:** the new program must reach the hub within five minutes. If it cannot start three times, or finds no hub, the old program is put back, and the page says so under **Needs attention** with the reason. A hub that cannot be reached because it is down also counts: stop the hub during an upgrade and the agent rolls back (unless the old version is below the security floor, in which case it stays and says so).
- **By hand, on the server,** as the agent user, with the full command: `sudo -u serverdock-agent /var/lib/serverdock-agent/bin/serverdock-agent upgrade --base-url https://github.com/Docker-Hunterpedia/serverdock/releases` (an edge server: `sudo -u serverdock-agent /var/lib/serverdock-agent/bin/serverdock agent upgrade --base-url ...`), then `sudo systemctl restart serverdock-agent`. It refuses to run as another user, and `--base-url` is needed because the address recorded at install is in root's `/etc/serverdock-agent/agent.env`; the command prints the address it uses. `--version V` picks a release; `--downgrade-to V` goes back (by hand only: the hub never downgrades). Either way the release must be signed by a key in `/etc/serverdock-agent/keys/` that is not listed in `keys/retired`; run the agent install again to refresh that set.
- **No route out (air-gapped):** put `serverdock-agent-release.txt`, `serverdock-agent-release.txt.sig` and `serverdock-agent-linux-amd64` (or `-arm64`) from the release in a directory and run `serverdock-agent upgrade --from DIR`. They are verified exactly like downloaded ones. An edge server uses `serverdock-release.txt`, its `.sig` and `serverdock-linux-ARCH`.
- **Manual rollback** (an upgrade hung after it said ready, which the five-minute timer should catch): `sudo systemctl stop serverdock-agent`, `sudo -u serverdock-agent mv /var/lib/serverdock-agent/bin/serverdock-agent.prev /var/lib/serverdock-agent/bin/serverdock-agent` (`serverdock` for an edge server), `sudo systemctl start serverdock-agent`.
- If both the new and the old program fail to start, systemd can stop trying (`start-limit-hit`): run `sudo systemctl reset-failed serverdock-agent`, read `journalctl -u serverdock-agent`, and start it again. Running the install again does the reset for you.
- **Going back with certificates of your own:** an agent from before they existed refuses the saved routes that list one, so after a rollback all apps of that server wait for the panel to be reachable. The certificates and keys stay on the server and are used again after the upgrade.
- An agent from before this version has no self-upgrade: run `serverdock servers install` again for it, or replace its program by hand.

## Revoke or replace

The buttons are in the card **Status** of the server: **Renew certificate** (1), **Re-enroll** (2) and **Revoke** (3).

![The buttons of the server. Highlighted: 1, Renew certificate; 2, Re-enroll; 3, Revoke.](images/add-a-server-10-keys.webp)

**Revoke** closes the server's connection at once and refuses its certificate from then on. `serverdock servers revoke NAME` with the hub stopped does the same.

1. Press **Revoke**.
2. Read the question and press **Revoke web1** (with your server's name).

   ![The window Revoke web1, with its button highlighted.](images/add-a-server-12-revoke.webp)

**Re-enroll** is for a lost key or a rebuilt machine.

1. Press **Re-enroll** on the server's page, or add the same name again and tick **Re-enroll** (1).
2. Press **Make token…** (2). **Whoever uses that token takes the name over, so treat it like a password.**

   ![The window Re-enroll web1. Highlighted: 1, Re-enroll ticked; 2, Make token.](images/add-a-server-11-reenroll.webp)

3. Run the enroll command with `--force` on the server; its old identity is kept if the new enrollment fails. A running agent picks up the new identity at its next connection attempt (within about 10 minutes; restart it to connect at once).

Also good to know about certificates:

- Certificates last one year and **renew by themselves**: the hub checks once a day and, at 120 days or less (and not before), asks a connected agent for a new key pair, signs it and installs it. The private key never leaves the server. The server page shows the expiry, the last renewal and, when a renewal did not happen, why (busy, paused, failed).
- **Renew certificate** on the server page renews at any time, not only when one is due, as long as the server is connected, idle and has a stable connection; otherwise it says why in plain words. It is not a way to rotate a key you think was stolen: for that, **revoke and enroll again**.
- An expired certificate is never renewed (that would let a stolen key renew itself): enroll the server again with a new token.
- Enrolling a server again keeps its domains’ certificates of your own authority: the server goes on using its old keys for certificates of your own authority. If it was taken over, revoke them there and make a new signing request.
- A **takeover alert** (two live connections with one certificate, or a certificate that was replaced still in use) pauses renewals for that server for 24 hours. Treat it as a possible stolen key; if in doubt, revoke the server.
- A new connection from a new address is shown on the page as information only.

## Take a server out of service

1. **Move or delete its apps.** An app can be moved to another server from its Settings, while the server is still connected: after a revoke it can only be deleted. Deleting the last app of a project deletes the project.
2. **Point other things elsewhere**, if they use it: the default builder (Settings), the server of previews, and a Cloudflare tunnel (remove it on the server's page).
3. **Revoke** it (above). Delete the DNS records that point at it, when the window offers to: a name may otherwise keep pointing at an address that a stranger gets next.
4. **On that machine**, stop the agent and remove its files, as root:

   ```sh
   systemctl disable --now serverdock-agent
   rm -rf /etc/systemd/system/serverdock-agent.service /etc/serverdock-agent /var/lib/serverdock-agent
   systemctl daemon-reload
   userdel serverdock-agent
   ```

   Its containers, volumes and images stay: `docker ps -a`, `docker volume ls`. Remove what you no longer want by hand, after you have the data you need. Containers left there keep the apps' variables in plain text, so remove them before giving the machine away. The keys of its certificates are in the agent's data and go with the folder. The commands fit the SSH install. After an enrollment by hand, delete the folder given as `--data`.

   If the machine is lost or was taken over, its site certificates stay valid until they expire. Revoke them at their authority, and change the registry passwords and app secrets it had.
5. **Remove** the server from the list with **Remove** in the card **Status** (2). The row above it has **Delete its DNS records** (1), for records that are still there.

   ![The rows with the buttons of a revoked server. Highlighted: 1, Delete its DNS records; 2, Remove.](images/add-a-server-13-remove.webp)

6. Type the server's name (1) and press **Remove web1** (2), with your server's name. It takes a signed-in administrator and the server's name. It is refused, by name, while anything still points to the server. The history of deploys and builds keeps the name.

   ![The window Remove web1. Highlighted: 1, the field for the name; 2, Remove web1.](images/add-a-server-14-remove-confirm.webp)

**After a restore of the panel** from a backup made earlier, check the list of servers the restore prints. A server removed, revoked or enrolled again since that backup would be accepted with its old certificate. Where the database that is replaced can still be read, the restore revokes such a server and names it; enroll again a machine that is still yours. Where it cannot (another machine, or sometimes after the panel was stopped by force), it says so: revoke those you do not want before the first start, `serverdock servers revoke NAME --data DATA`.

## If something goes wrong

| Message | What to do |
|---|---|
| `the hub refused the enrollment (401: …)` | The token is used up, expired or mistyped: add the server again for a new one |
| `hub certificate not trusted` | Check `--ca-fingerprint` and `--server` |
| `the hub's answer was lost, so the token is probably used up` | Add the server again (with **Re-enroll** if it now shows as enrolled) and run the command again |
| `this server is already enrolled … pass --force` | The server already has an identity; add `--force` only if you mean to replace it |
| `the hub refused this server's certificate` | It was revoked, re-enrolled elsewhere, or expired: re-enroll |
| `ServerDock is running; use the Servers page in the panel` | Use **Servers** in the menu of the dashboard, or stop the hub to use the console |
| A deploy fails with "a container ServerDock does not own uses this name" | The host also runs its own ServerDock, and a container of that install has the name this hub's deploy chose (two installs on one host can pick the same project and service names). The deploy fails safely and nothing is touched. Rename the project, or don't mix the two on one host |
| After a project was deleted, `docker network ls` on that server still lists its network `serverdock-…-p…` | A network that Docker made late can stay behind. It is empty and does no harm: remove it with `docker network rm NAME` |

## Moving off the shared agent token

The shared agent token (`SD_AGENT_TOKEN`, `DATA/agent.token`, `--agent-token-file`) was removed. For each server that used it: add the same name here (**Servers** › **Add server…**), run the printed command on that host, then restart the agent without the token. The order is free: a hub that already supports enrollment accepts both until you upgrade. The server's `--agent-token-file` flag is ignored for one release (one warning at start), and `serverdock doctor` lists a leftover flag, variable or file. An agent with no identity exits with code 78 and says to run `serverdock agent enroll`.
