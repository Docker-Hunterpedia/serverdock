# Handover: the server's firewall (plan 0050)

Phase 3 was paused on 2026-12-29. Branch `wip/firewall`. This note replaces the review files, which are not kept.

## State

- All steps S1 to S8 are built. `feat/phase-3a` is merged in (merge commit `0a926d5`).
- The systems review did **not** approve the first version. Its 7 required changes, the 6 of the security review and the 6 of the accessibility review are all worked in. **Systems must review again**: the range is `1dd60a5..HEAD`. Security and accessibility should look at their own fixes too.
- It builds (`go build ./...`). It is **not ready to merge**: see "Not tested".

## Done

- A scan of listeners that is not whole changes nothing. A sync never closes a port of SSH, a VPN or a container; it closes only ServerDock's own. A failed sync is tried again and then raises an alert. Public ports opened through domains start a sync too.
- `serverdock firewall off` wins over any waiting or later change. The timer is armed before a change is written and stopped only after the kernel shows the settled rules. A change past its time is taken back by whoever next takes the lock.
- The FORWARD policy that `ufw disable` loses is written down first, put back and read back. What ufw has beyond its listed rules is named and keeps ufw on.
- ShieldDock says "on" only from what root read. A split default route through a trusted interface is seen.
- The wrapper uses `/run` for the two small manifest files only when the disk has no room (a note in plan 0009). The size guess in the plan was corrected.
- Shared pieces for a change that waits (lock, timer, state file): `internal/hostchange`.

## The shared Keep bar

`web/src/lib/host/KeepBar.svelte` and `web/src/lib/host/keep.ts`, spec `web/e2e/keep-bar.spec.ts`. Added in commit `b524836`. SSH protection should use it when it merges after this branch.

- Keep it on the page also while nothing waits (errors stay, focus returns).
- Props: `state` (`waiting`, `seconds`, `canKeep`; a new object for every answer), `read()` (false when nothing answered; use `limited()` for the time limit), `error`, `change`, `blocked` (why Keep is inactive), `busy`, `returnTo` (id of the heading that takes the focus), a slot with what to test before Keep, `onkeep`, `onback`.
- The words for how a wait ends are constants in `keep.ts`.

## Open points from the reviews

None of the required ones. These "should" points are not done:

1. When a new change starts before the panel's timer of the last one ran, log the old change's outcome before `watchChange` replaces it (`internal/hostpanel/firewall.go`).
2. The alert of a change says only "turned on". Name the SSH rule, the addresses and the kept ports. When ufw was replaced, say in the turn-off dialog, in `firewall off` and in uninstall that ufw is off too, with `sudo ufw enable`.
3. Keep needs free disk space (it writes `next-settings.json`), so on a full disk the change goes back. Rename `pending/settings.json` to it instead, and let a second Keep accept that it was moved.
4. `runUpgrade` looks for a waiting change only before the download. Look again in `install` after it has the lock. Also follow a change when the job's success is found later in the record, not only in the helper's answer.
5. Installing nftables holds the firewall lock for up to 5 minutes. Install before the lock, with `-o DPkg::Lock::Timeout=300` and the job's limit.

Rules to keep when SSH protection is merged with this: one gate in `runHostJob` that takes back what is overdue of both and then refuses every job while either waits (no exception for `firewall.set` or `ssh.set`); separate lock files and units; take SSH's `HostChangeArmed` with both paths.

## Tested

- Go tests of the touched packages passed before the last merge, except 8 tests of `cmd/serverdock` that fail only as root (known). The wrapper's container tests passed on Debian 12, 13 and Ubuntu 22.04, 24.04, 26.04.
- `npm run check` (134 of 134), `check:e2e`, and Playwright for the firewall and Keep bar specs (21 of 21: desktop, phone, dark), all before the last merge.
- The system scenario `TestE2EHostFirewall` passed on Ubuntu 22.04, 24.04, Debian 12 and 13 **before the reviews' fixes**.

## Not tested

- Nothing after the merge of `feat/phase-3a` except the build.
- The system scenario since the reviews' fixes, on any system. Its new parts never ran: the open SSH session, the container bridge, `firewall off` on a full disk, the ufw files being untouched on each system. Ubuntu 26.04 never ran it.
- A real restart. It was tried in a QEMU machine (Debian 13 cloud image, no KVM) and the setup failed for reasons of the test machine, so there is no result. To do it: give the machine a second card named `wt0` without any default route (switch IPv6 off on it) to keep a way in, install with the scenario's first two parts (`SERVERDOCK_E2E_RESET=1` when installed already), then check after a clean restart, after enabling `nftables.service`, and after a hard reset during a waiting change.
- IPv6 with a real kernel. Keep in a real browser over HTTPS and through Cloudflare. A screen reader.

## Also needed

- Guide pictures `docs/guides/images/firewall-overview.webp` and `firewall-rules.webp` (not in the branch).

## Next step

Merge the current `feat/phase-3a`, run the Go tests, the web checks and the scenario on Ubuntu and Debian, do the real restart, then ask systems to review `1dd60a5..HEAD` again.
