# 10 — Proof for Phase 3A: root helper, firewall beside Docker, networks without a restart

Run on 2026-12-28 on a test server: Ubuntu 24.04 (kernel 6.8, systemd 255, nftables 1.0.9), amd64, Docker 29.7.2 with its iptables backend, eight apps running. Other Docker versions ran inside test containers on the same server. Everything was removed afterwards and compared with the state before. The programs were throwaway code, not the ones that will ship. Plan: [0048](../plans/0048-phase-3.md), A0.

## Root helper ([ADR 0054](../decisions/0054-root-helper-for-buttons.md)): works

A Go program behind a systemd socket (`Accept=yes`), one process for each job, request as one JSON object.

| Question | Result |
|---|---|
| Memory while idle | No process. Peak for one job: 2.5 MB |
| Time for a job, called from Python | 80 to 260 ms |
| Can a service locked down like `serverdock.service` use it? | Yes |
| Who can ask? | Only the panel's user. Another user cannot open the socket; root was refused by the check of the caller |
| Wrong requests | 14 kinds refused: unknown jobs and fields, shell text as a name, options as a name, two requests in one, numbers out of range, text after an address, 5,000 bytes |
| A caller that says nothing | Ended after 5 seconds |
| Ten callers at once, limit four | Four served, six cut off without an answer |
| Can the helper itself be locked down? | Yes: no writable system, two capabilities (`CAP_NET_ADMIN`, `CAP_DAC_READ_SEARCH`), no internet addresses. `systemd-analyze security`: 2.1 |

For the plan: the panel sends one job at a time and waits, because a caller above the limit gets no reason. A request that is refused before it was read must still get its answer.

## Firewall beside Docker ([plan 0015](../plans/0015-abuse-and-host-protection.md) D12, D13): works, two traps

Our own table (`inet`, input hook, priority filter - 10), loaded as JSON.

| Question | Result |
|---|---|
| Blocks a port of the server from outside | Yes. 443, an existing and a new SSH session went on |
| Containers reach the internet and the server | Yes |
| Published ports of Docker | **Not covered**, as expected: they answered with the firewall on |
| Three containers with networks and ports made and removed, fail2ban restarted, Docker restarted | Our table unchanged, Docker's rules the same, all eight apps back |
| Docker 29.10.2 with its nftables backend | Same: published port answers, other ports blocked, unchanged after Docker restarted |
| Second change while the first waits for its confirmation | Refused, nothing changed |

**Trap 1: "60 seconds" was 84.** systemd groups timers within one minute unless told otherwise. With `AccuracySec=100ms` it went back on time (seen after about 65 s, with the time of the calls).

**Trap 2: the distribution's `nftables.service` removes our table.** Its `/etc/nftables.conf` begins with `flush ruleset`. It is off on Ubuntu 24.04. If it is started or reloaded, Docker's rules go too. The panel must read whether our table is really there, never only what was saved, and must refuse or warn when that service is on.

## Networks while running ([ADR 0056](../decisions/0056-networks-of-ones-own.md)): works without a restart

Docker 25.0.5, 28.5.2 and 29.7.2 gave the same results. The container was never restarted, and a connection inside the project network stayed open through all steps.

| Step | Result |
|---|---|
| Join an internal network | Names there answer at once; the way to the internet stays |
| Leave it | Names there stop at once |
| Leave the proxy's network ("internet off") | No internet at once; own networks still work |
| Join it again | Internet at once |
| Join a second network that has a way out | **The default gateway changes**, decided by Docker. It came back after leaving |

For the design: networks of one's own are always `internal`. The only way out is the proxy's network, so the gateway never moves and nothing has to be set for Docker 25 to 27.

So the page may say: joining, leaving, and internet on or off apply at once. An app that is on the internet through a domain needs the proxy's network; "no internet" is offered only to a service without a domain.

## Not tested

- Debian 12 and 13, Ubuntu 22.04 and 26.04, arm64. `nft destroy` may be missing in older versions: use add, delete, add, as D13 says.
- The way back after a restart of the server (`serverdock-host-restore.service`).
- A real deploy by ServerDock with the firewall on: containers and networks were made with Docker directly.
- IPv6 from outside.
- An open connection to the internet while a network is joined or left.
- The helper on connected servers.

## Networks, the rest (2026-12-29, plan 0053 S1)

Docker 25.0.5, 26.0.0, 26.0.1, 28.5.2 and 29.10.2 with iptables, and 29.10.2 with nftables, in `docker:*-dind` systems with a resolver on the host's loopback address. The six agreed. The table of results is in [plan 0053](../plans/0053-networks.md#s1-results-measured-2026-12-29-before-any-code). The kernel used had no IPv6, so link-local reachability was not measured again.
