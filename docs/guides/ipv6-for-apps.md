# IPv6 for your apps

**Visitors need none of this.** They reach your sites over IPv6 already: add an `AAAA` record. This page is about the other direction, apps that **call out** over IPv6. It is off until you switch it on, on each server.

Automatic tests on Docker 27.5, 29.4 and 29.10 show that apps stay separated over IPv6. On 29.4 and 29.10 they also reach an outside address in a simulated network. No test has reached a real website over IPv6.

## What the server needs

- **A working IPv6 route to the internet.** If the server learns it from router advertisements, set `net.ipv6.conf.<interface>.accept_ra=2` first, in a file in `/etc/sysctl.d` so that it survives a restart. Docker turns IPv6 forwarding on, and the server could lose its own IPv6 otherwise.
- **Docker Engine 27 or later,** with its firewall switched on and using iptables (the default), not nftables.

ServerDock checks this when it makes the app network. **Go through the list first:** you only learn that something is missing after the network was made again, and then with IPv4.

## Before you switch it on

- **Your own firewall may cover IPv4 only.** Rules made with `iptables` do not apply to IPv6. Add the IPv6 rules first (`ip6tables`, or an nftables `inet` table).
- **Apps then reach whatever the server reaches over IPv6,** including services on your local network that only listen there. ServerDock adds no firewall of its own.
- **On Docker 27,** machines on the same local network may reach app ports directly over IPv6, as they can over IPv4. Docker 28 and later block this.
- **If you changed Docker's own settings since the server last started, restart the server.** ServerDock reads the settings files, and those may differ from what the running Docker uses.

## Switch it on

Your apps are down from step 3 of the recovery until each is deployed again.

1. Add the option at the end of the line. **Keep what is there:** without `--server` and `--ca-fingerprint` an agent cannot connect.

   | Server | File | Line |
   |---|---|---|
   | This server | `/etc/serverdock/server.env` | `SERVERDOCK_FLAGS=--app-ipv6=on` |
   | One you added | `/etc/serverdock-agent/agent.env` | `SERVERDOCK_AGENT_FLAGS=--server … --ca-fingerprint … --app-ipv6=on` |

2. An existing network stays as it is, so the app network has to be made again. Follow [Gateway mode recovery](../architecture.md#gateway-mode-recovery) from its step 2, on that server. In its step 4, remove only `serverdock-<first 8 characters of the instance id>`, not the networks that end in `-p` and a number.

   On a server you added, stop and start `serverdock-agent` instead of ServerDock. It has its own instance id: read the label there.

Installing the agent again on a server writes `agent.env` anew: add the option again afterwards.

## If it is refused

The server's page in the panel shows the reason under "IPv6 for apps". It is also in the log: `journalctl -u serverdock`, or `journalctl -u serverdock-agent` on a server you added. The app network now has IPv4, so after you fixed the cause, do "Switch it on" again.

![The status card of a connected server, where the IPv6 for apps line reads Not reported as on.](images/ipv6-for-apps-server.webp)

- **Docker's settings changed after Docker started:** restart Docker, then ServerDock. This also applies after `systemctl reload docker`.
- **Docker's firewall was switched off, or its settings could not be read:** correct that first. ServerDock remembers it in `ipv6-filter.json` in its data folder. If the setting was in `daemon.json`, restart Docker, then ServerDock. If it was in Docker's systemd unit, restart the server.
- **In a system container (LXC),** where the setting was in Docker's systemd unit, restarting the container is not enough: restart the host. If you are sure that Docker now runs with its firewall on, you can delete `ipv6-filter.json` and restart ServerDock instead.

A network that already has IPv6 keeps it when a later check fails. The Projects page then shows a warning.

ServerDock does not see a Docker service under another name, or a setting that was changed and changed back while ServerDock was not running.
