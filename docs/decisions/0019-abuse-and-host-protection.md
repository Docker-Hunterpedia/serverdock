# 0019 — ShieldDock: abuse and host protection. Enforce in the proxy, change the host only through root commands with a deadman, add-ons opt-in

**Status:** Accepted (plan [0015](../plans/0015-abuse-and-host-protection.md), Revision 1a). Follows the maintainer's decisions of 2026-12-08. · **Date:** 2026-12-08

**ShieldDock** is the product name for this whole feature: the proxy guard, the panel allowlist, host checks, the host firewall, SSH hardening and the add-ons. Its UI page is called "ShieldDock".

**Context.**

- ServerDock puts apps on the internet through its embedded Caddy (ADR 0004). Today it has no rate limit, no IP rules and no ban for app traffic, and no host firewall or SSH checks. Competitors ship some of this: Dokploy has fail2ban for SSH, SSH hardening with a 60 s rollback and a UFW status view; Cloudron manages iptables, a blocklist and rate limits; YunoHost enables fail2ban by default; Coolify only documents it.
- The service runs unprivileged with only `CAP_NET_BIND_SERVICE`. Root actions go only through the verified root wrapper (ADR 0016). The service is root-equivalent through the Docker socket anyway, so new root paths are defence in depth. They must still never give the service a typed lever on the host.
- The idle tripwire is 80 MB on a single node (ADR 0011). CrowdSec (about 100 MB, the maintainer's figure) and fail2ban (30 MB or more) each cost more than ServerDock's remaining headroom.
- No Caddy server sets `trusted_proxies` (plan 0006). Behind a CDN, every visitor looks like the CDN, so a per-IP rule that ignores this blocks everyone.
- A host change made over SSH can lock the admin out of the only way back in.

**Decision.**

1. **App and panel traffic is enforced in-process.**
   - A small `serverdock_guard` handler runs in front of `serverdock_app`, and a panel allowlist runs in the control plane.
   - Rules are immutable in-memory tables. They are swapped by `proxy_apply`; the only exceptions are the first rule an admin adds and the last one removed, which each cost one Caddy load (plan 0015 D8).
   - Maps have a fixed size. There are no new idle timers, and bans expire when looked up.
   - App enforcement **fails open** on an internal error. The panel allowlist **fails closed**, except for loopback peers, so the SSH tunnel always works.
2. **Per-IP rules know about CDNs.**
   - Peers in Cloudflare's ranges, or in another configured edge range, are a separate peer class. Until the admin configures the edge for that route, per-IP rules do not enforce on that class (**blind**). Direct peers are still enforced.
   - Only the admin can clear blind.
   - Trusted proxies are set per route, never server-wide.
3. **Host changes happen only through root CLI commands, run through the wrapper.**
   - **Root never reads the database.** Service state that root needs (app ports, the never-block list) comes from a child process run as the `serverdock` uid with no capabilities. The child prints capped, strict JSON. Root shows the parsed struct to the admin, applies only that struct, and strips terminal escape characters from anything it prints.
   - **The panel never triggers root.** It prints the full, validated command with its flags, for example `sudo serverdock firewall apply --allow 8443/tcp`.
   - **Amended by [ADR 0028](0028-host-updates-from-the-panel.md) for argument-free, fixed operations that cannot lock the admin out (server updates and reboot).**
4. **Every remote-dangerous change has a confirm-or-revert deadman.**
   - It applies to the firewall, sshd, and any add-on that bans.
   - The confirmed state is kept as files under a root-owned `/var/lib/serverdock-host/`. A new change goes live, but those files are updated only when the admin confirms.
   - Revert means re-applying the confirmed files. One static oneshot unit, `serverdock-host-restore.service`, does it, using only `nft`, `install` and `systemctl` with fixed arguments. A transient timer starts that unit, and so does every boot. The revert never runs the binary that the service can write.
   - Confirmation must come from a **different** login session than the one that applied the change.
   - Every change auto-detects and always allows the current SSH port(s) (sshd's listeners and `ssh.socket`) and the admin's IP (from the session's sshd peer). If the IP is unknown, the command refuses unless the admin passes `--admin-ip`.
   - Firewall rules live in ServerDock's own nftables table, generated as JSON. They are removed by deleting that table only. Docker's rules and anyone else's are never touched.
   - Everything is off by default. Installing ServerDock changes nothing on the host.
5. **Add-ons are opt-in, installed and managed by root commands** (`sudo serverdock protect install fail2ban|crowdsec`).
   - Defaults by use: fail2ban for SSH, CrowdSec for the proxy and community blocklists. On a 1 GB host, the nftables-only path is offered first.
   - Each add-on has its memory stated against the budget, a `MemoryMax=` drop-in, and apt sources narrowed by `signed-by` and pinning.
   - fail2ban and CrowdSec ship in separate releases, each gated on measurements from real hosts.
   - When an add-on is off, ServerDock's footprint is unchanged.
6. **JS challenge ("under attack" mode) is opt-in per app:** off, on, or auto.
   - It is stateless. The cookie is an HMAC of the UTC day, the host and the client's /24 or /64, and is accepted for today and yesterday.
   - Each app has a path exclude list. ACME and probe paths are always exempt.
   - It is never used on panel hosts, never on plain-HTTP ports, and never while an app is blind.
7. **A plugin gate for third-party Caddy modules.** A module must meet all of these:
   - an AGPL-compatible licence;
   - server binary growth of at most 1 MB gzip per module and 2 MB for all plugins together;
   - a cap on new transitive modules (`go mod graph`);
   - S2 unchanged with the module compiled in but not configured: no goroutine, no timer, no init allocation over 100 KB;
   - no fetch at run time;
   - govulncheck clean, and an upstream commit within 12 months.

   Every version bump needs a `security` review, never an auto-merge. The default is our own code on `internal/limits`.

**Consequences.**

- The protection most installs need adds a few MB at most, bounded and gated by tests. It costs nothing at idle and one atomic load per panel request when it is off. Heavy tools run outside ServerDock's process and budget, and only on purpose.
- **The attack surface grows (marked in plan 0015):**
  - edge-header parsing and the challenge endpoint in the request path;
  - root commands that read the child's JSON and the files they wrote themselves;
  - new apt sources for add-ons;
  - one static root unit.
- **Host changes started in the panel take one SSH command.** That is the price of keeping root out of the service, and only a new SSH session proves SSH still works.
- Small changes to M7a are needed:
  - `upgrade` and `uninstall` refuse while a deadman is armed;
  - `uninstall` lists ShieldDock's host changes and the commands to remove them;
  - `/var/lib/serverdock-host/` is outside what `uninstall` deletes.
- Lockout is unlikely, not impossible. The guardrails are the deadman, the SSH port and admin IP that are always allowed, loopback, the console reset and the never-block list.
- CrowdSec's community lists share attack signals with CrowdSec and can block shared or CGNAT addresses. The never-block list is pushed to it as a LAPI allowlist.

**Alternatives rejected.**

- **Report only.** Overruled by the maintainer.
- **Giving the service capabilities or a sudoers rule.** It breaks ADR 0016.
- **A root path unit that applies whatever the service writes.** The same lever, with less review.
- **Change tickets read from the database by root.** Root would parse service-written data. A printed command does the same job with no shared state.
- **A root helper on a socket for panel actions.** It adds a root process that parses input from the service, and it still cannot prove that a new SSH login works. Kept as a one-paragraph alternative in plan 0015.
- **Full netfilter snapshot restore.** It would delete rules that Docker adds during the window.
- **CrowdSec or fail2ban on by default.** Either one breaks the 1 GB promise.
- **A JS challenge on by default, or on API paths.** It breaks APIs and webhooks.
- **Shirudo (kernel eBPF/TPM protection).** Out of scope.
