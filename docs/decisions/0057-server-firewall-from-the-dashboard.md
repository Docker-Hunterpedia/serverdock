# 0057 — The server's firewall is changed from the dashboard, with a go-back that needs nothing of ServerDock

**Status:** Accepted (plan [0050](../plans/0050-server-firewall.md)). Amends [ADR 0019](0019-shielddock-abuse-and-host-protection.md) points 3 and 4. · **Date:** 2026-12-29

**Context.** ADR 0019 said the panel never changes the host's firewall: it prints a command, and only a new SSH session proves the change did not lock anyone out. ADR 0054 added a root helper that runs a fixed list of jobs for the dashboard.

**Decision.**

- The panel may turn the firewall on and off and change its rules, through the root helper, with typed values only. Root finds the SSH ports and ServerDock's own ports itself.
- A change waits 60 seconds. A systemd timer, armed before the rules are loaded, brings the old rules back; it runs `nft` and nothing of ServerDock's. A restart does the same. If the old rules cannot be loaded, the firewall is off.
- Keep is taken from the session that made the change, over a connection accepted after the new rules. It replaces "a different login session" for the panel. It proves that the browser reaches the dashboard, not that SSH works; the page and the guide say so.
- Turning the firewall off does not wait.
- `serverdock firewall off` at the server removes the rules and keeps the dashboard from turning them on until `serverdock firewall enable`.

**Consequences.** No second SSH session is needed. A person with the panel's session and a fresh code can change the firewall, and somebody who takes over ServerDock can open ports it listens on or turn the firewall off (accepted; the service is already root-equivalent through the Docker socket). No process and no idle work are added.
