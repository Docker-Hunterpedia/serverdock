# Handover: the server's firewall (plan 0050)

Branch `wip/firewall`, with `feat/phase-3a` merged in. Delete this note when the branch is merged.

## State

Built (S1 to S8), with the required points of the security, systems (two rounds) and accessibility reviews, and the five "should" points of the first note. No migration.

## Proven on a real machine

- `TestE2EHostFirewall` passed on Ubuntu 22.04, 24.04, 26.04, Debian 12 and 13.
- Debian 13 in QEMU, real restarts: after a clean restart the kept rules are loaded, also with `nftables.service` enabled; a power cut during a waiting change ends with the old rules, both when they were on and when it was off. No ordering cycle.

## Not tested

- IPv6 on a real kernel.
- Keep in a real browser over HTTPS and through Cloudflare. A screen reader.

## Still needed

- Guide pictures `docs/guides/images/firewall-overview.webp` and `firewall-rules.webp`.
- Screens with demo data for the maintainer (`npm run demo`; the firewall can be turned on, kept and taken back).
- When SSH protection is merged: one gate in `runHostJob` that takes back what is overdue of both and then refuses every job while either waits (no exception for `firewall.set` or `ssh.set`); separate lock files and units; its `HostChangeArmed` takes both paths. It should use `web/src/lib/host/KeepBar.svelte` (spec `web/e2e/keep-bar.spec.ts`).

## Known, not changed

From the second systems review, "should":

- After a start, the panel's timer can ask root for a sync before the public ports were sent once; with a lost timer this closes public ports until they are.
- With damaged settings and rules that are on, a change whose timer was lost cannot be taken back until `firewall off` or a restart.
- The order "ServerDock and SSH are scanned first" has no test; a scan over its limit fails as a whole, so the order shows nowhere.

SSH moved to another port by hand is noticed by a look at the Firewall tab, a change of the public ports, Keep or a start of ServerDock. Nothing polls.
