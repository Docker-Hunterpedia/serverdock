# Plan 0050 — The server's firewall by button (Phase 3A: A5)

**Status:** Approved with changes by `systems` and `security`, all required changes in (revision 3). Built; see "Notes from building". **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md). **Builds on:** [plan 0049](0049-root-helper-and-server-pages.md). **Decisions:** [ADR 0054](../decisions/0054-root-helper-for-buttons.md), [0019](../decisions/0019-abuse-and-host-protection.md), [plan 0015](0015-abuse-and-host-protection.md) D12 and D13. **Proof:** [research 10](../research/10-phase-3a-proof.md). **Screen:** `servers/[name]/firewall` of the approved preview.

**Revision 2** (systems): a failed restore opens the server; one firewall lock; `pending/` counts only for this boot, with the missing checks as work; the proof is the age of the panel's connection; turning off does not wait; root read and `sync` bounded; D9 added. **Revision 3** (security): which process may open a port; no default route through a trusted interface; a lock the service cannot open; alerts and activity entries; Keep only by the applying session; a stricter ufw take-over; accepted risks in plain words.

## Goal

An administrator turns the server's firewall on and off, limits who may use SSH and sees what the internet can reach, from the browser. A change that is not kept within 60 seconds goes back by itself. Roadmap: Phase 3A, A5.

## Out of scope

- Rules written by hand, outgoing rules, forwarded traffic, rate limits (also the SSH meter of 0015 D12), fail2ban and CrowdSec (3C), SSH hardening (3C).
- Changing firewalld, nftables.conf or a cloud provider's firewall. ufw only as in D9.
- Closing or changing containers that ServerDock did not make (ADR 0025).
- Connected servers (3D): their tab says "On this server only".
- The `serverdock firewall plan|apply|confirm` commands of 0015 D12. The buttons replace them.

## What exists

- **No ShieldDock firewall code is built.** `checks.HostChangeArmed` returns false. Only the service's job refusals (`hostjob/service.go`), server updates (`hostupdate/job.go`) and the root update runner ask it. **Upgrade, uninstall, self-update and the root button helper do not.**
- **ServerDock publishes nothing through Docker.** Web ports are Caddy's, public app ports and database access are ServerDock's own forwarder, all in the service's process. So they **do** pass an input firewall and must be let in.
- The panel and the app servers speak HTTP/1.1 and HTTP/2 only: **no HTTP/3**, no UDP listener.
- The helper, its record, markers, `RecentCode` and the step list (0049).

## Design

### D1 — One table, this is ShieldDock's firewall

`inet serverdock`, input hook, priority `filter - 10` (measured in research 10). One table and one way back, so there is no second truth. Policy accept, last rule drop (0015 D12). Loaded as `nft -j` JSON in one transaction: add, delete, add (`nft destroy` is missing in older versions). Nothing else is ever touched.

| # | Rule, in order | Why |
|---|---|---|
| 1 | `iifname lo` accept | The server talks to itself, also the SSH tunnel to the panel |
| 2 | established, related: accept | Open connections go on, outgoing traffic gets its answers |
| 3 | All ICMP and ICMPv6 accept | Neighbour discovery, path MTU and ping; dropping them breaks IPv6 and hides little |
| 4 | DHCP replies (udp 67→68, 547→546) accept | A renewal reply is not always "established" |
| 5 | `iifname docker0`, `docker_gwbridge`, `br-*` accept | Containers reach the server. New project networks need no change |
| 6 | `iifname wg*`, `tailscale0`, `zt*`, `wt0` accept | Whoever is in the VPN keeps every way in. Shown in the rules |
| 7 | SSH ports: from everybody, or from the listed addresses | |
| 8 | ServerDock's ports: from everybody | So the panel can never be closed from the panel |
| 9 | Ports kept open by hand, WireGuard's and docker-proxy's ports | D2 |
| 10 | drop | |

`inet` covers IPv4 and IPv6; an address list is split by family, and a list with only IPv4 addresses closes SSH over IPv6 (the dialog says so). Containers on `virbr0`, `lxdbr0`, `cni0` or a Docker bridge with its own name are **not** covered by rule 5: the page warns when it sees one.

**Rules 5 and 6 must not trust the way to the internet.** If a default route, IPv4 or IPv6, in **any** routing table (`ip route show table all`: `wg-quick` and Tailscale keep theirs outside the main one) leaves by an interface these rules match, turning on is refused and names it. When it appears later, `sync` changes nothing: the loaded rules stay, and the page and an alert say so.

### D2 — Which ports are let in, and their names

Root finds them itself. Nothing about a port of SSH or ServerDock comes from the panel.

- **Listeners:** `/proc/net/{tcp,tcp6,udp,udp6}`, not loopback (UDP: unconnected sockets). Owner and unit from `/proc/<pid>` (`internal/checks/ports.go` has most of it).
- **A name proves nothing:** any user can run an `sshd` or a `docker-proxy` of their own, and `ssh -R` makes listeners held by session processes. For these two a listener counts only when the socket's uid is 0 (a column `ParseProcNetTCP` does not read yet) and the executable is the packaged, root-owned one (`/proc/<pid>/exe` itself is looked at, so a binary replaced by an update still counts).
- **SSH:** the ports of `sshd -T`, of `ssh.socket`'s `Listen`, and of the **main process** of `ssh.service` or `sshd.service`; nothing else. None found: 22. `sshd -T` fails: turning on is refused. Socket-started SSH may lack `/run/sshd`: it is made first, as the service restart job does.
- **ServerDock:** every listener of its unit's main process, and always 80 and 443 TCP. This covers `--listen`, `--agent-listen`, public ports and database access without reading `server.env` or the database.
- **docker-proxy:** let in. Docker's IPv4 goes past the input hook, but its IPv6 may come through the proxy; this keeps both the same.
- **A listener on one address only** is still let in on every address, and the page says so. Matching the address would close SSH or the panel when an address changes.
- **WireGuard:** `wg show all listen-port`, where `wg` exists. Another UDP port without a process (the kernel's) is listed with a warning that it closes.
- **Other programs:** closed, unless the administrator keeps the port open (at most 32, chosen from what listens).
- **Names** on the page: SSH, "ServerDock's proxy", the app's name (the panel joins its own database), the container's name (Docker), else the process name, cleaned, as text.

**Ports that open later.** `firewall.sync` takes **no values**: root reads the listeners again and rewrites the rules from the confirmed settings. It adds what SSH, ServerDock, docker-proxy or WireGuard listen on now, and **closes only ServerDock's own ports**: SSH, a VPN or a container may not be up yet, so their ports stay until the next change with a way back. A scan that is not whole changes nothing.

- It acts only when the table is loaded, no change waits, there is no console marker and the saved rules have this format version. So a new generator takes effect only through a change with a way back.
- The panel calls it after the forwarder's first apply (before that the ports are not bound and a sync would remove them, so it is not called, also not for a page view), after every confirmed open or close of a port (also one that was waiting), after Keep and after a go-back. While a change waits it holds one timer for the deadline, so that a go-back nobody watches is followed; there is none otherwise. Any failure is tried again five times; one that stays raises an alert until a sync succeeds.
- A sync that changes the ports writes an activity log entry with what opened and closed.
- When `sshd -T` fails, the saved SSH ports stay. A change of SSH's port by hand is seen at the next sync or page view; until then new SSH connections are refused and the panel stays open.

### D3 — Other firewalls

| What is there | What happens | Why |
|---|---|---|
| ufw active | A plain turn-on is refused; the page offers "Turn ufw off and use this firewall" (D9) | A packet must pass both, so "Open" would be untrue (0015 D12) |
| firewalld active | Turning on is refused; the page names it and the command | The same |
| `nftables.service` enabled | Allowed, with a warning: a reload removes the table | Our boot unit runs after it (research 10, trap 2) |
| Another input chain whose policy is drop | A warning: a port shown open may still be blocked | Root cannot judge other rules. `iptables-legacy` is not looked at; the guide says so |
| A cloud provider's firewall | Not visible; the page and guide say so | |
| Docker (iptables or nftables backend), fail2ban, CrowdSec, `netfilter-persistent` (iptables only) | Left alone | Docker proven on 29 (research 10) |
| Our table gone while it should be on | The page says so and offers to turn it on again | Never show what was only saved |

**Published Docker ports** are not closed by this firewall. ServerDock makes none; other containers' ports are listed apart, without buttons, with what to change (`127.0.0.1:` in their own start command or Compose file).

### D4 — State, files and units

`/var/lib/serverdock-host/firewall/`, root:serverdock, 0750 and files 0640, written as the job record is (no links, temporary file, fsync of the file, rename, fsync of the folder). The service reads, root writes.

| File | Content |
|---|---|
| `active.json` | The confirmed rules, ready for `nft`. "Off" is add and delete. What boot and the timer load |
| `settings.json` | on, SSH rule, addresses, kept ports, the ports found, format version, the id of the change last kept |
| `pending/` | Only while a change waits: `change.json` (id, boot id, load time and deadline on `CLOCK_MONOTONIC`, the applying session), the new `active.json` and `settings.json` |

The firewall lock is `/run/serverdock-firewall.lock`, **0600 root:root**, so the service cannot open it and hold the timer up (`flock` works on a read-only handle too, and `flock(1)` creates 0644: hence the units' `UMask`). Apply, Keep, sync, `firewall off` and the restore unit hold it.

Two static units, written at the first turn-on and rewritten by root runs as 0049's are (`…` is the folder above):

```
# serverdock-firewall.service
[Unit]
DefaultDependencies=no
RequiresMountsFor=/var/lib/serverdock-host
After=local-fs.target nftables.service
Before=network-pre.target shutdown.target
Wants=network-pre.target
OnFailure=serverdock-firewall-open.service
StartLimitIntervalSec=0
[Service]
Type=oneshot                      # no RemainAfterExit: every start runs it again
UMask=0077
ExecStart=/usr/bin/flock -w 300 /run/serverdock-firewall.lock /usr/sbin/nft -j -f …/active.json
ExecStartPost=-/usr/bin/flock -w 300 /run/serverdock-firewall.lock /bin/rm -rf …/pending
[Install]
WantedBy=sysinit.target

# serverdock-firewall-open.service: oneshot, DefaultDependencies=no
ExecStart=/usr/sbin/nft add table inet serverdock
ExecStart=/usr/sbin/nft delete table inet serverdock
ExecStart=-/bin/rm -rf …/pending
```

The rules load before the network is up and **no ServerDock program runs** (0015 D13). **A restore that fails leaves the server open, not closed:** a lock-out that nothing can undo is worse.

### D5 — Change, Keep, go back

**Turning off does not wait.** It only removes our rules, so it cannot lock anybody out: the job writes `active.json` and loads it. Turning on, and changing the SSH rule or the kept ports, wait.

**Apply** (root, install lock and firewall lock):

1. Refusals of D7. Write `active.json` if there is none.
2. Stop and `reset-failed` any leftover undo units, then arm `systemd-run --collect --unit=serverdock-firewall-undo --on-active=60s --timer-property=AccuracySec=100ms systemctl start serverdock-firewall.service`. Without `AccuracySec` 60 s became 84 s (research 10). Arming fails: apply nothing. Only then write `pending/`.
3. Enable the boot unit, load the new rules, check that the table is there, write the load time, answer. The job ends; the change waits.

**Keep** is taken only from the session that applied the change (the job's payload carries its public id; `change.json` saves it). If that session has ended, nobody can keep it and it goes back; the page says so. **Go back** is open to any administrator. Keep calls the helper in the request, not through the job queue, and takes only the firewall lock; the page retries while the helper is busy. No `pending/`: success when the id is the one last kept, else "it already went back". Otherwise move the new `active.json`, then `settings.json`, into place, remove `pending/`, load `active.json`, release the lock and stop the timer. A timer that fires meanwhile waits for the lock and then loads the confirmed new rules. So does one after Keep was killed midway, and a second Keep finishes the job.

**Go back** starts the restore unit, then stops the timer.

**The timer is stopped only after a reading of the kernel shows the settled rules**, also after a failed step and in `firewall off`. **Overdue:** whoever next takes the lock (apply, Keep, sync, a job, upgrade, uninstall) takes back a change that is past its time or cannot be read, so a killed helper or a lost timer blocks nothing. No job of any kind runs while a change waits.

**Proof of a new connection.** The browser would confirm over the connection it already has, which "established" lets through whatever the new rules say. The panel is served by the embedded Caddy in front of the API, so:

- A small handler on **the panel's own route** (also without a domain) records each connection's accept time on `CLOCK_MONOTONIC` (`Server.RegisterConnContext`) and **sets** it in a header of its own, over whatever the client sent. The app handler, which every app route passes, deletes that header. A client that names it in `Connection` removes it, which only refuses its Keep.
- **Keep counts only if that time is later than the load time.** Else the answer is "retry", marked so that the handler sends `Connection: close` (the reverse proxy drops that header when the API sends it, so the handler sets it). Built with Go 1.27, `golang.org/x/net` 0.65 serves HTTP/2 through `net/http`, which answers this with GOAWAY. The page asks again, up to 20 times within the countdown.
- Apply is refused when the header is absent (no embedded proxy).

**What it proves:** a TCP connection from where this browser comes from, to the panel's port, got in after the new rules stood. **What it does not:** SSH, other ports, other people's addresses, the other IP family. Through a tunnel or proxy that ends on this server (SSH, `cloudflared` and the like, also in a container) it arrives over loopback or a bridge and proves nothing about the firewall; the dialog says so. Behind Cloudflare it proves that Cloudflare gets in. It guards against mistakes, not against a panel that lies.

| What happens during the wait | Result |
|---|---|
| Nobody presses Keep, or the browser is locked out | The timer loads the old rules |
| ServerDock stops, updates or crashes | The same; the timer is systemd's |
| The helper is killed before / after the timer is armed | Nothing was applied / the timer loads the old rules |
| The server restarts or loses power | Boot loads the old rules and removes `pending/` |
| The restore fails | Our table is deleted and `pending/` removed; the unit stays failed, and the page says "The old rules could not be loaded; the firewall is off" |

**Told, not only shown.** A change kept, gone back or timed out is written in the activity log (a time-out when the panel's timer, a read or a start sees it). `restore_failed` (`systemctl is-failed`), `removed` and `not_loaded` raise an alert, looked at when ServerDock starts with the firewall on and at every read. No timer for it.

**What else waits.** `HostChangeArmed` is true while `pending/` exists **with this boot's id** (or cannot be read), so a leftover of an earlier boot blocks nothing. Then other host jobs and server updates are refused, and **the same check is added, with tests, to upgrade, uninstall, self-update and the root button helper.**

### D6 — Who is not locked out

- **The panel:** its ports are open to everybody, always. This page stays the way back for SSH rules.
- **SSH:** its ports are found by root and are never closed while the firewall is on; only *who* may use them can be limited. Open sessions go on.
- **"These addresses only":** the panel refuses a list without the address the person is connected from. When it cannot know it (a local tunnel, Cloudflare) the dialog says so and that Keep proves the browser only, not SSH (ADR 0054, point 6). Changes 0019 point 4: the address is in the visible list, not added in secret.
- **SSH only through a VPN:** rule 6, and WireGuard's port stays open.
- **The console:** `sudo serverdock firewall off` needs no free space (the program's wrapper works in `/run`): take the lock, delete the table, stop the timer, remove `pending/`, disable the unit, unlink `active.json`. Last it writes `/etc/serverdock/firewall.off`; if that fails it says that the dashboard can turn the firewall on again. No job removes the marker; only `sudo serverdock firewall enable` does (it turns nothing on). `firewall status` says what is loaded. Without ServerDock: `sudo nft delete table inet serverdock` and `sudo systemctl disable serverdock-firewall`.
- **`host-jobs disable`** stops the buttons, not the firewall: the rules stay and are loaded at boot. It says so and names `firewall off`. Without the helper, later public ports are not let in.

### D7 — Jobs and actions

All go over the job socket, whose limit rises from 2 to 4 connections.

| Job | Values | Code | Locks, record | Action |
|---|---|---|---|---|
| `firewall.read` | none | no | none | `host.firewall` |
| `firewall.set`, a `host_job` | `state` on/off; `ssh` everybody/these; `addresses` (≤ 16); `keep` (≤ 32 of `tcp/N`, `udp/N`) | **yes** | both locks; recorded | `host.firewall_set` |
| `firewall.keep`, `firewall.back` | the change's id | no (seconds after the code) | firewall lock; journal | `host.firewall_keep`, `_back` |
| `firewall.sync` | none | no | firewall lock; journal | system only |

**The read** needs root (`nft list`, `sshd -T`, `/proc/<pid>/fd`), and the read helper gives root up before it reads. It takes no values and no firewall or install lock; root runs one read at a time (a lock of its own, a second is answered "busy"). The panel runs one at a time and **none while a change waits**: then it answers from the files, with the seconds left from `CLOCK_MONOTONIC`, the timer's clock. So nothing polls root during the countdown or takes Keep's place.

All actions: administrator, session only, audited before they run; no API token, MCP or webhook. `firewall_keep` and `_back` are `Sensitive` and `SessionOnly`, pinned by a test; the job list's pin test and `pinned.go` are extended. The payload limit of 1024 bytes in `decodePayload` rises to 4096.

With the firewall off, `firewall.set` with `state=off` only saves the SSH rule.

**Root checks:** every address parses and is no `/0`; the list is not empty for "these"; a kept port is 1 to 65535. Ports of SSH and ServerDock are root's own findings.

| Refusal (new reason) | When |
|---|---|
| `firewall_console_off` | The marker exists |
| `firewall_other` | ufw (without D9) or firewalld is active |
| `firewall_pending` | A change already waits (nothing changes) |
| `firewall_iface` | A default route leaves by an interface of rules 5 or 6 (D1) |
| `firewall_gone` | Keep or back for a change that already went back |
| `firewall_nft` | `nft` is missing and could not be installed. The job installs `nftables` if needed; the dialog says so before |
| `ssh_config`, `foreign_file` (exist) | `sshd -T` fails; a unit of the same name is not ours |

New steps: `saving`, `applying`, `verifying`.

**What the read answers:** state (`on`, `off`, `waiting` with seconds left, `removed`, `not_loaded`, `restore_failed`, `console_off`, `unknown`), settings, ports with owner and reach, Docker's ports, the person's address (added by the panel), warnings of D1 to D3. A read that fails shows "unknown", never "off". "Succeeded" for `firewall.set` with `state=on` means **applied and waiting**; the page takes "kept" or "went back" from the state, not from the job.

### D8 — Upgrade, downgrade, uninstall

- **Upgrade:** installing changes nothing on the host; everything is off by default.
- **Downgrade:** an older program cannot manage the table, and **new public ports would not be let in**. Guide: run `firewall off` first.
- **Uninstall:** delete the table, units, folder and marker; if the table cannot be deleted, print the command.
- **Restore ServerDock elsewhere:** the firewall is not carried over; the page shows the server's real state.
- **ShieldDock page:** its firewall check reads `settings.json` and says "ServerDock's firewall is on". `status.json` gets no new value, so older readers keep working.

### D9 — Turn ufw off and use this firewall (approved by the maintainer 2026-12-29; step S8)

- `firewall.set` takes `replace_ufw` and `ufw_seen`, a digest of the rules the person saw; root refuses when they have changed. ufw **stays on during the trial** and is disabled (`ufw disable`) only after Keep. Going back needs no ufw step, and a restart in the middle leaves ufw on.
- The page reads `ufw show added`. Allowed to everybody, on no particular interface, and listening: ticked under "Keep open". A source rule for SSH fills the address list. Allowed ports with nothing listening are named as closing.
- **Every SSH or ServerDock port that gets wider** (limited, denied or not allowed by ufw, or `limit`ed) is named and needs its own tick.
- **A rule this firewall cannot express** (an interface, another source, a destination, a range, `deny`, `limit`, a form not read) is never taken as "everybody": it is shown word for word and needs a tick that says it will be lost.
- **Refused**, with the command `sudo ufw disable` and what to check first, when `after.rules`, `after6.rules` or route rules touch `DOCKER-USER`: they guard published ports, which nothing here replaces, so no tick is offered. Refused too when the rules cannot be read.
- `ufw disable` fails: "Kept. ufw is still on", with the command.
- **Measured before it ships:** the FORWARD policy with Docker after `ufw disable` (an ACCEPT policy opens containers to the local network on Docker before 28).

## The approved screen: what cannot be true

| On the screen | Fact | Smallest change |
|---|---|---|
| "shop / api · This app publishes the port itself", on port 9000 | ServerDock's apps publish nothing; the port is ServerDock's and passes the firewall | Text "Public port of this app" |
| "Local only" and "Open again" | No public port bound to the server only exists | Remove both |
| "shop / api restarts and …", `ports: 127.0.0.1:9000 -> 9000` | Closing removes the forward; no restart | "Close" uses `ports.remove` or `databases.close_access`, with their own wording. Open again from the app |
| "Ports that Docker publishes do not pass this firewall; close them here on the app." | Those containers are not ServerDock's | "Containers that publish a port through Docker do not pass this firewall. ServerDock did not make them; change them where they were started. Your provider may have a firewall of its own." |
| Only 22, 80, 443 and one app are listed | Other programs may listen, and turning on closes them | List them with "Open" or "Closed" and the same row buttons ("Keep open", "Close"). The turn-on dialog names what closes |
| Fixed rules in the dialog | The real rules have more | Same list, more lines: real SSH ports, ServerDock's ports, apps' ports, VPN, containers, ping |
| "Checking that ServerDock still answers" | Root can only test over loopback, which proves nothing | "Checking that the rules are in place". The proof is the Keep button |
| Turning off, and Save with the firewall off, start the Keep bar | Neither waits | No bar, and no "goes back by itself" line in their dialog |
| "You are connected from 198.51.100.7" | Not known through a local tunnel (SSH, `cloudflared`) or Cloudflare | Then: "ServerDock cannot see your address" |
| (nothing) | ufw on, removed by something else, restore failed, console off, unknown | One notice card with the fact and the way out; the switch is inactive |

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | Stolen browser session | Code, administrator, audit, alert on every applied change | Within 5 minutes of a code it can open ports, turn the firewall off or limit SSH to its own address |
| T2 | Taken-over panel or service user | Typed values, root finds SSH and ServerDock ports itself, no rules or text from the panel, console marker | It can press Keep itself. It is already root through Docker. The way back guards against mistakes, not attackers |
| T3 | Text into the rules | Only parsed addresses and integers go into JSON; no shell | A bug in the generator: golden tests and fuzz |
| T4 | A local program chooses its name | Names are cleaned, shown as text | A false name can fool the reader |
| T5 | A local user gets a port let in (own `sshd` or `docker-proxy`, `ssh -R`) | uid 0 and the packaged executable; for SSH the unit's main process or `ssh.socket`; for ServerDock its main process (D2) | A port the administrator keeps is let in for whatever listens there later |
| T6 | Lock-out | D5, D6 | A person with a changing address and no VPN loses SSH until they change the list here |
| T7 | The service holds up the way back | The lock is root's alone (D4) | It can keep the helper's connections busy; the timer does not use them |

**Accepted risks, in the words of the guide and `docs/security.md`:**

- Somebody who takes over ServerDock can open any port ServerDock itself listens on, and turn the firewall off.
- A port you keep open stays open for whatever listens there later.
- Containers and members of your VPN reach every port of the server.
- Connections that are already open stay open, also an SSH session you did not want.
- If the old rules cannot be loaded, the server is left open, not locked.

New: root parses `/proc`, `sshd -T` and `ufw` output, two units, one transient timer, one header the API takes from the proxy's socket only. No new port, secret or privilege for the service.

## Footprint

- **Idle: nothing.** No process or timer; a oneshot unit at boot; one time value for each panel connection.
- Page view: one root process (0.05 s, about 8 MB, as measured for 0049). Sync: the same, only on port changes with the firewall on.
- Program **about +135 KB gzip** and page JavaScript about +8 KB gzip. The first guess of 60 KB was wrong, not the code wasteful: it is our own code with no new dependency (the root side about 125 KB of machine code, the panel's side 35, the commands 18, with Go's line tables), and about 10 KB of it is the ufw button (D9). The connection handler is linked into the agent too, which is close to its ceiling. Measured in S6; a raise needs a written reason.

## Steps

Each is one implementer session.

| Step | Content | Done when |
|---|---|---|
| **S1** (M) | `internal/hostfw`: settings and found ports to JSON rules, listeners and SSH ports from fixtures | Golden and fuzz tests; loaded by real `nft` in network namespaces |
| **S2** (S) | `firewall.read`: listeners, owners, other firewalls, table state | Every state of D7 from fixtures |
| **S3** (M) | Root apply, keep, back, off, lock, the units, the timer, `HostChangeArmed` and its four new checks | Every row of D5's table, with a kill at each step |
| **S4** (S) | Console commands, marker, uninstall, unit rewrite | D6 and D8 tested |
| **S5** (M) | Actions, the connection handler, `firewall.sync` and its callers, ShieldDock check | Pin tests; Keep refused on an old connection; a port added with the firewall on answers from outside |
| **S6** (M) | The page with the changes above; guide, website, Guide link, `docs/security.md`, ADR that amends 0019 (points 3 and 4), sizes | Screens match; keyboard, 390 px, dark mode; guide with pictures |
| **S7** (S) | Real systems and browsers | The list below passes |
| **S8** (M) | D9: the ufw button | Its tests below |

Review S1 to S2 together, S3 to S4 together, S5 to S6 together. S3 is the risky one.

## Tests

- **Security cases:** an `sshd` and a `docker-proxy` of an ordinary user and `ssh -R` open nothing; a replaced `sshd` binary still counts; a default route on `br-*` or `wg0` (also in another table) refuses; the service user cannot open or hold the lock; Keep from another session is refused; the header never reaches an app; ufw with a source, interface or `deny` rule is not ticked by itself.
- **Unit and fuzz:** rules for each setting, IPv4 and IPv6 lists, `/0` and empty lists refused; `/proc` and `sshd -T` parsers; settings and pending files foreign, cut, linked or of another boot; every action refused to token, MCP and member; code asked for `firewall_set` only; sync does nothing while waiting, marked, not loaded or before the forwarder's first apply.
- **Connection age (real Caddy), HTTP/1.1 and HTTP/2:** an old connection gets "retry" and is closed (GOAWAY seen), the next passes; a forged and a removed header.
- **Real `nft`, network namespaces (CI, root):** from outside, over IPv4 and IPv6: SSH (also on 2222 and by socket), 80, 443 and a public port answer; another listener does not; bridge, WireGuard and loopback answer; neighbour discovery and a DHCP renewal work; an open SSH session survives; load and delete leave other tables byte for byte.
- **Lock-out cases:** list without the own address; list with IPv4 only while connected over IPv6; port 2222 and `ssh.socket`; SSH port changed by hand; rules that drop the panel's port (injected) must go back; kill at each step of apply and Keep; Keep against the timer at second 60, and Keep twice; second change while waiting; restore with a broken and a missing `active.json` must end open; full disk, then `firewall off`.
- **Real systemd (Ubuntu 22.04, 24.04, 26.04, Debian 12, 13, the existing containers):** `nft` loads the JSON; the timer fires within 62 s; `OnFailure` runs; a restart during the wait brings the old rules; boot order with `nftables.service` enabled; `nft` missing.
- **By hand:** a real restart during and after a wait; Debian with ifupdown and a cloud image's first boot (no ordering cycle, the network comes up); Docker restart, deploy and both backends; Chrome, Firefox and Safari keep a change directly and through Cloudflare's proxy; a server with ufw.
- **D9:** `ufw show added` forms; the `DOCKER-USER` refusal; restart before and after Keep; the FORWARD policy with Docker.

**Not tested yet:** the boot order, GOAWAY with real browsers and through Cloudflare (which may reuse old connections to the server), and everything on systems other than Ubuntu 24.04. If Keep cannot succeed there within 60 s, D5 changes before anything ships.

## Reviews required

`reviewer` (plan and diffs), `security` (D2, D5, D7, D9), `systems` (D4, D5, D8), `accessibility` (the Keep bar, its timer announcement, the port list), `footprint` (sizes).

## Questions for the maintainer

1. **The screen loses "Local only" and gains buttons for other programs' ports.** Recommended: yes. The first cannot be true; without the second a mail or game server cannot run with the firewall on.
2. **"Turn ufw off and use this firewall" (D9):** approved on 2026-12-29. ufw stays on until Keep.

## Notes from building

After the reviews (2026-12-30):

- **Keep writes nothing**, it only renames (`pending/settings.json` becomes `next-settings.json`, then the rules and the settings move into place), so a full disk does not send a change back.
- **nftables is installed before the lock**, so `firewall off`, Keep and Go back never wait for apt; apt waits up to 300 s for dpkg's lock, within the job's 10 minutes.
- `install` looks for a waiting change again after it has the install lock, so an upgrade whose download took minutes does not restart ServerDock under one.
- A sync that cannot read what it needs has failed (tried again, then an alert; a trusted route gets its own text). A look at the page starts a sync when SSH listens on a port the rules do not have; without a look, a port change or a start of ServerDock nothing notices (no polling).
- `firewall off` writes its marker as soon as the rules are gone and goes on past later failures. The go-back waits 300 s for the lock, so the server is opened only for rules that cannot be loaded. `reset-failed` forgets an old failed load once rules are settled.
- `settings.json` remembers that this firewall turned ufw off (`ufw_off`): the turn-off dialog, `firewall off` and uninstall say that ufw is off too.

**The FORWARD policy after `ufw disable` (D9), measured on 2026-12-29** in containers (Ubuntu 24.04 with Docker 29.1 and Debian 13 with Docker 26.1): where Docker had set `-P FORWARD DROP`, `ufw enable` then `ufw disable` leaves `ACCEPT` for IPv4 and IPv6, and a restart of Docker does not set `DROP` again. So `dropUFW` reads both policies before `ufw disable` and sets `DROP` again where it was. If they cannot be read, ufw is not turned off; if they cannot be set, the page says the commands.

**Differences from the text above.**

- The job socket's connection and payload limits were already higher than D7 asks; they are unchanged.
- `next-settings.json` makes the two-file move of Keep recoverable.
- Root also checks the ufw ticks (`ufw_wider`, `ufw_lost`), not only `ufw_seen`. New reasons: `firewall_session`, `firewall_ufw_changed`, `firewall_ufw_docker`, `firewall_ufw_still_on`, `firewall_ufw_forward`.
- A change that went back while ServerDock was not running is not put into the activity log at the next start; the in-process timer records the others.
- `serverdock firewall off` also removes `settings.json`.
- `host.firewall_recorded` is the system action behind the activity entries.
- **Sizes** (built without the web files): the program grew by about 135 KB gzip (see Footprint). JavaScript in normal use is 693.7 KB gzip of the 800 KB budget (about 8 KB more, 5 KB expected).
- **System scenario** `TestE2EHostFirewall` passed on Ubuntu 22.04, 24.04, Debian 12 and 13 (on four of them nftables was installed by the job where the image had none; the timer brought the old rules back after 56 to 57 s). Ubuntu 26.04 was not run: the build machine ran out of disk. The machine's kernel has no IPv6, so nothing was tested over IPv6 with a real kernel. The scenario drives root's helper, not the dashboard over HTTPS.

**After the reviews (2026-12-29).**

- D9: what ufw has beyond the rules it lists (lines in its own files, a hook that runs, a rule from a source port) is named and ufw stays on. Which FORWARD policy was DROP is written down before `ufw disable`, put back whatever it answers, and read back before success is said.
- The shared pieces of a change that waits (lock, timer, state file) are in `internal/hostchange`, for SSH protection to use.
- ShieldDock says "on" only from what root last read.

## Known, not changed

From the second systems review, "should":

- After a start, the panel's timer can ask root for a sync before the public ports were sent once; with a lost timer this closes public ports until they are.
- With damaged settings and rules that are on, a change whose timer was lost cannot be taken back until `firewall off` or a restart.
- The order "ServerDock and SSH are scanned first" has no test; a scan over its limit fails as a whole, so the order shows nowhere.

SSH moved to another port by hand is noticed by a look at the Firewall tab, a change of the public ports, Keep or a start of ServerDock. Nothing polls.

Also from the third reviews: with damaged settings the page shows "unknown" and there is no alert; "ufw could not be asked" is told apart in the page by the words of the warning.

Where it meets the restore (plan 0054): no restore and no going back starts while a change waits; public ports that a restore holds are closed by the next sync and opened when ServerDock listens again.

From the last confirmations, minor: `enable` should refuse when it cannot get the firewall's lock; with the marker of `firewall off` there, `settle` and `Back` drop a waiting change but leave its table loaded when the guide's `nft delete` failed or was not run.

Not tested: IPv6 on a real kernel, Keep through real HTTPS and Cloudflare, a screen reader.
