# IPv6 for your apps

**Visitors need none of this.** They reach your sites over IPv6 already: add an `AAAA` record. This page is about the other direction, apps that **call out** over IPv6. It is off until you switch it on, on each server. You switch it on where ServerDock (or the agent) starts, and you read the result on the server's page.

Automatic tests on Docker 27.5, 29.4 and 29.10 show that apps stay separated over IPv6. On 29.4 and 29.10 they also reach an outside address in a simulated network. No test has reached a real website over IPv6.

**You need:** root access to the server (SSH), Docker Engine 27 or later with its firewall on and using iptables (not nftables), and a working IPv6 route to the internet.

**It takes** about 30 minutes. **Your apps are down** while the app network is made again.

## What the server needs

- **A working IPv6 route to the internet.** If the server learns it from router advertisements, set `net.ipv6.conf.<interface>.accept_ra=2` first, in a file in `/etc/sysctl.d` so that it survives a restart. Docker turns IPv6 forwarding on, and the server could lose its own IPv6 otherwise.
- **Docker Engine 27 or later,** with its firewall switched on and using iptables (the default), not nftables.

ServerDock checks this when it makes the app network. **Go through the list first:** you only learn that something is missing after the network was made again, and then with IPv4.

## Before you switch it on

- **Your own firewall may cover IPv4 only.** Rules made with `iptables` do not apply to IPv6. Add the IPv6 rules first (`ip6tables`, or an nftables `inet` table).
- **Apps then reach whatever the server reaches over IPv6,** including services on your local network that only listen there. ServerDock adds no firewall of its own.
- **On Docker 27,** machines on the same local network may reach app ports directly over IPv6, as they can over IPv4. Docker 28 and later block this.
- **If you changed Docker's own settings since the server last started, restart the server.** ServerDock reads the settings files, and those may differ from what the running Docker uses.

## Switch it on, step by step

### 1. Open the server

In the menu, press **Servers** (1), then the server (2).

![The Servers page. Highlighted: 1, Servers in the menu; 2, the server web1.](images/ipv6-for-apps-1-open.webp)

### 2. Look at the line IPv6 for apps

On the server's **Overview** tab, the card **Status** has the line **IPv6 for apps**. **Not reported as on** means that it is not switched on there, the agent is older, or the server was not checked yet.

![The card Status of a server with the line IPv6 for apps highlighted, reading Not reported as on.](images/ipv6-for-apps-2-status.webp)

### 3. Add the option

Add `--app-ipv6=on` at the end of the line. **Keep what is there:** without `--server` and `--ca-fingerprint` an agent cannot connect.

| Server | File | Line |
|---|---|---|
| This server | `/etc/serverdock/server.env` | `SERVERDOCK_FLAGS=--app-ipv6=on` |
| One you added | `/etc/serverdock-agent/agent.env` | `SERVERDOCK_AGENT_FLAGS=--server … --ca-fingerprint … --app-ipv6=on` |

### 4. Make the app network again

An existing network stays as it is, so the app network has to be made again. Follow [Gateway mode recovery](../architecture.md#gateway-mode-recovery) from its step 2, on that server. In its step 4, remove only `serverdock-<first 8 characters of the instance id>`, not the networks that end in `-p` and a number.

**Your apps are down** from step 3 of that recovery until each is deployed again.

On a server you added, stop and start `serverdock-agent` instead of ServerDock. It has its own instance id: read the label there.

Then deploy each service again.

Installing the agent again on a server writes `agent.env` anew: add the option again afterwards.

### 5. Check that it is on

Open the server's page again. The line reads **On**.

![The line IPv6 for apps highlighted, reading On.](images/ipv6-for-apps-3-on.webp)

## If it is refused

The line reads **Off, although it was asked for.** and says why. The reason is also in the log: `journalctl -u serverdock`, or `journalctl -u serverdock-agent` on a server you added. The app network now has IPv4, so after you fixed the cause, make the network again (steps 4 and 5).

![The line IPv6 for apps highlighted, reading Off, although it was asked for, with the reason under it.](images/ipv6-for-apps-4-refused.webp)

## If something goes wrong

| What you see | What to do |
|---|---|
| **Docker's settings changed after Docker started** | Restart Docker, then ServerDock. This also applies after `systemctl reload docker`. |
| **Docker's firewall was switched off, or its settings could not be read** | Correct that first. ServerDock remembers it in `ipv6-filter.json` in its data folder. If the setting was in `daemon.json`, restart Docker, then ServerDock. If it was in Docker's systemd unit, restart the server. |
| The same, in a system container (LXC), where the setting was in Docker's systemd unit | Restarting the container is not enough: restart the host. If you are sure that Docker now runs with its firewall on, you can delete `ipv6-filter.json` and restart ServerDock instead. |

## Good to know

A network that already has IPv6 keeps it when a later check fails. The **Projects** page then shows a warning.

ServerDock does not see a Docker service under another name, or a setting that was changed and changed back while ServerDock was not running.
