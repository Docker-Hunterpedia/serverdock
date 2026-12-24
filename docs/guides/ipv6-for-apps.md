# IPv6 for your apps

**Visitors need none of this.** They reach your sites over IPv6 already: add an `AAAA` record. This page is about the other direction, apps that **call out** over IPv6. It is off until you switch it on, on each server.

Automatic tests on Docker 27.5, 29.4 and the newest version prove that apps stay separated over IPv6, and that they reach an outside address in a simulated network. No test has reached a real website over IPv6.

## What the server needs

- a working IPv6 route to the internet;
- Docker Engine 27 or later, with its own firewall switched on (the default).

ServerDock checks this at every start. If something is missing, it uses IPv4 as before and says why.

## Before you switch it on

- **Your own firewall may cover IPv4 only.** Rules made with `iptables` do not apply to IPv6. Add the IPv6 rules first (`ip6tables`, or an nftables `inet` table).
- **Apps then reach whatever the server reaches over IPv6,** including services on your local network that only listen there. ServerDock adds no firewall of its own.
- **On Docker 27,** machines on the same local network may reach app ports directly over IPv6, as they can over IPv4. Docker 28 and later block this.
- **If you changed Docker's own settings since the server last started, restart the server.** ServerDock reads the settings files, and those may differ from what the running Docker uses.

## Switch it on

1. On this server, add the option to `/etc/serverdock/server.env`. Keep the options that are there:

   ```
   SERVERDOCK_FLAGS=--app-ipv6=on
   ```

   On a server you added, the file is `/etc/serverdock-agent/agent.env` and the name is `SERVERDOCK_AGENT_FLAGS`.

2. The option counts when the app network is **made**. An existing network stays as it is. To change it, follow [Gateway mode recovery](../architecture.md#gateway-mode-recovery): switch the option on before you start ServerDock again there. Your apps are down until each is deployed again.

## If it is refused

- **Docker's settings changed after Docker started:** restart Docker, then ServerDock. This also applies after `systemctl reload docker`.
- **The firewall was seen switched off, or the settings could not be read:** ServerDock remembers it in `ipv6-filter.json` in its data folder. If the setting was in `daemon.json`, restarting Docker is enough. If it was in Docker's systemd unit, restart the server.
- **In a system container (LXC)** a restart of the container is not enough: restart the host. If you are sure that Docker now runs with its firewall on, you can delete `ipv6-filter.json` and restart ServerDock instead.

ServerDock does not see a Docker service under another name, or a setting that was changed and changed back while ServerDock was not running.
