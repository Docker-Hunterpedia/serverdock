# Phase 3: where it stands

The maintainer paused Phase 3 on 2026-12-29 and had it go on on 2026-12-30. **Stopped again on 2026-12-31 at the maintainer's request.** Branch `feat/phase-3a`. Read this, then [plan 0048](0048-phase-3.md). Remove this file and [handover/](handover/) before the pull request is merged.

## Go on here (stopped on 2026-12-31)

**v0.3.0 is built and pushed.** Left before the pull request:

1. Done on 2026-12-31: all groups of the real Docker tests, with an enrolled server, crashes (`kill -9`) and certificate renewal. `TestTasksInRealDocker` needs cgroup v2; since CI was cut on 2026-12-31 no CI job runs it, so run it by hand on a cgroup v2 machine.
2. Done on 2026-12-31: the last security look at what runs as root.
3. The browser tests in all sizes ran before the last six small fixes for phones; after them, seven specs ran on two phone sizes and the desktop. GitHub's full run (`ci:full`) now covers only Chromium on the desktop, and axe at 390 px and in dark mode: run the other sizes by hand.
4. The maintainer said on 2026-12-31: open the pull request when the tests pass. Then the steps in [the checklist](v0.3.0-checklist.md).

**v0.4.0:** the parts below, and three plans that are not built: missed pushes by themselves ([0066](0066-missed-pushes.md) part 2), the deploy lock ([0074](0074-deploy-lock.md)), the "not available" page ([0075](0075-unavailable-page-reloads.md)). Their security and systems reviews were stopped before a result: start them again before any code.

**Waits for the maintainer:** the screens of known problems, load data and SSH protection, with new pictures. Networks and the restore of a whole server can only be tried on real servers.

## In this branch

| Part | Plan | State |
|---|---|---|
| Root helper, logs, time zone, disk, swap, updates, SSH keys, terminal switch, backup folder, check and repair | 0049 | Built, reviewed, run on Ubuntu 22.04, 24.04, 26.04 and Debian 12, 13 |
| Server pages | 0049 S6 | Built, reviewed, with their accessibility fixes. Small points left open are at the end of the plan. Not tested: Safari, a real screen reader |
| Lost login | 0055 part 2 | Built, reviewed |
| Why it failed | 0055 part 1 | Built. The fixes of its reviews were not reviewed a second time |
| Update button for ServerDock | 0054 part B | Built, all three reviews approved. Real updates, one that works and one that goes back, were watched in a browser on 2026-12-30; the two faults found are corrected |
| Stop and Start | 0052 | Built, reviewed, run with real Docker on Ubuntu 24.04. Merged and approved by the maintainer 2026-12-30 |
| The server's firewall | 0050 | Built, all three reviews approved. Run on real Ubuntu 22.04, 24.04, 26.04, Debian 12 and 13, and through real restarts and a power cut in a virtual machine. Merged at `403dc223`; screens approved on 2026-12-31. Not tested: IPv6 on a real system, Keep through Cloudflare |
| Restore ServerDock from the dashboard | 0054 part A | Built, all three reviews approved. Restored on real systemd (from the page, at the start, going back, going back to an older version). Merged at `1c3e934f`; screens approved on 2026-12-31. Not tested: restoring a whole server on another machine, a real S3 storage |
| Restore tests for databases and volumes (A22) | 0048 | Built, reviewed, run with real Docker (not MySQL 9). They found a real fault, also in v0.2.1, which is corrected: a damaged copy left a live database partly restored |
| Warning when a memory limit is below what the app used (A18) | 0067 part 2 | Built, reviewed, measured with cgroup v1 and v2 on real kernels. Merged at `e46fb033`. The line on "Why it failed" was approved by the maintainer on 2026-12-31 and is in |
| Project page, shared variables | 0051, [ADR 0065](../decisions/0065-shared-variables.md) | Built, reviewed twice by security, systems and accessibility, required points in. Deleting a project run with real Docker. Merged at `03b3edcc`; screens approved on 2026-12-31 |
| "Deploy started" notifications (A19) | 0067 part 3 | Built, reviewed by systems and accessibility. Merged at `58261055`. Not tested: real Telegram, e-mail and webhook delivery |
| Missed pushes, the smaller version (A16) | 0066 part 1 | Built, all three reviews approved. Merged at `06c8c4d2`. Not tested: a real GitHub App and real Git hosts, a real restart from start to end |
| Security review of the `make release` changes | (none) | Two required points fixed, approved, merged at `1b471e83`; wrapper tests on all five images passed. Not tested: a real release, `sesign` on macOS |
| Locked database backups (A17), MySQL 9.7, fixed search path for Postgres | 0067 part 1 | Built, both reviews approved, run with real MySQL 8.4 and 9.7 and Postgres. Merged on 2026-12-31 |
| Logs by time, seconds while stopping (A20, A21), live output without half lines | 0069 | Built, security, systems and accessibility approved, run with real Docker. Merged at `a8872068`. Not tested: a real older agent, Docker restarting in the middle of a read |
| Networks inside a project, shared networks, connection test | 0053 | Built, security, systems and accessibility approved, all 27 real-container tests, one full restore on Ubuntu 24.04. Merged at `3726d767`. Not tested: a real server, a reboot |
| Program size limit 40 MB | ADR 0064 | Done |

**Faults of v0.2.1 that v0.3.0 corrects** (the maintainer decided on 2026-12-31: no v0.2.2, they wait for v0.3.0; name them in the release notes): a damaged database backup could leave a live database partly restored; Redis stayed stopped after a restore that broke off; "You signed out" could be said while the session lived (in `wip/a11y`); a rolled-back update could leave ServerDock stopped; Live output, and log reads by an AI client, could in rare cases show part of a secret in a very long line; a backup of MySQL 9.7 could not be restored into the same database, and its restore test wrongly said that it passed; what ServerDock asks a Postgres database now has a fixed search path; the alert of a failed deploy could be lost when ServerDock stopped at that moment; a restore of ServerDock that was interrupted left a mix of old and new files; after a restore of ServerDock the first start removed apps that were added or deployed since the backup.

## Not in this branch

Each part has its own branch on GitHub (`wip/...`, unfinished code, never merged to `main` as it is) and a handover note with the open points. Merge in this order; each needs its migration renumbered (1 to n without a gap; this branch ends at 0040), `make openapi`, `npm run types`, its guide pictures and its tests.

| Order | Branch | Part | Plan | What is missing | Note |
|---|---|---|---|---|---|
| 4 | `wip/sshprotect` | SSH protection | 0060 | **v0.4.0.** The firewall's shared pieces are used. One container test, another merge of this branch, all tests, security and systems reviews, the yes to the screens | [sshprotect](handover/sshprotect.md) |
| 8 | `wip/vulns` | Known problems, end of support | 0059, 0061 | **v0.4.0.** The points of the last two reviews are written: a short confirmation, the tests on the last commit, new pictures, the yes to the screens | [vulns](handover/vulns.md) |
| 9 | `wip/dbhealth` | Database health | 0064 part A | **v0.4.0.** Reviews and screens approved. The tests after the last merge of this branch | [dbhealth](handover/dbhealth.md) |
| 10 | `wip/loaddata` | Load data | 0057 | **v0.4.0.** The last security point is written: a short confirmation, another merge, the tests, the yes to the screens | [loaddata](handover/loaddata.md) |
| 11 | `wip/movein` | Moving in from Dokploy or Coolify | 0056 | **v0.5.0 or later.** A look at the five security points, the rest of S6b to S13, the screens | [movein](handover/movein.md) |
| 12 | `wip/rollout` | Root program on other servers | 0062 | Security review, the root side moves after the firewall | [rollout](handover/rollout.md) |
| 13 | `wip/uptime` | Uptime and status page | 0063 | Memory: 3.8 MB where 3 MB is allowed; S6 to S9 | [uptime](handover/uptime.md) |
| any | `wip/repack` | Smaller template archive | ADR 0064 | Speed and memory not measured | [repack](handover/repack.md) |

Not started: switch and finish of a move (0058), staging with data (0064 part B), "What already runs" (0065; show the maintainer a picture of A3 before it is built), other intrusion tools and protection against tries through MCP (0048 C5, C6).

At the end: the full tests, sizes, `docs/security.md`, the website, a list of what only a person can test, and then the pull request, on the maintainer's word.

## Added on 2026-12-30

A16 missed pushes (plan 0066); A17 to A19 locked tables, memory limit warning, "Deploy started" ([plan 0067](0067-locks-limits-and-deploy-started.md)); C7 "Is this blocked, and why?", planned only ([plan 0068](0068-is-this-blocked.md)). A passkey in Bitwarden works on a real server with v0.2.1 (tested by the maintainer). Before v0.3.0, one real update has to be watched in a browser.

CI does not build the website for a pull request: before each push that touches `docs/` or `site/`, run `npm run check`, `npm run build` and `node scripts/gates.mjs dist` in `site/`.

## For the pull request

List the changes to `make release` **separately** (they touch signing, and the maintainer wants a security review of their own). The change is the signed news file `serverdock-news.txt`, and what trusts it:

- **Release and signing:** `build/release.sh`, `build/sesign/sesign.swift` (names the file in the Touch ID window; not compiled here; build `bin/sesign` again after the merge), `Makefile` (`release-manifest`), `.github/workflows/release.yml` and `release-preflight.yml`, `.github/scripts/release_test.sh`, `internal/release` (`news.go`, `news_test.go`, `reltool`), `RELEASING.md`, `docs/decisions/0017-release-signing.md`, `.github/CODEOWNERS`.
- **Reads and shows the news:** `cmd/serverdock/maintenance.go`, `internal/housekeeping/actions.go`, `web/src/lib/UpdateDialog.svelte`, `update.svelte.ts`, `maintenance.ts`, `web/src/routes/(shell)/settings/updates/+page.svelte`; `CHANGELOG.md` is the source of the signed text.
- **Root wrapper and service unit:** `cmd/serverdock/installtmpl.go` (checks signatures as root), `scripts_wrapper_test.go`, `wrapper_local_test.go`, `testdata/wrapper-v0.2.1.sh`, `internal/checks/doctor.go`. The wrapper now also checks the kind of file on the first line; a later format number is still accepted (ADR 0017, item 1).
- **Update and rollback:** `internal/update/update.go`, `full_test.go`, `cmd/serverdock/selfupdate.go`, `updatesteps_test.go`, `upgrade.go`.
- **Install and uninstall:** `cmd/serverdock/installenv.go`, `installplace.go`, `installstart.go`, `installhook_off.go`, `installhook_testkeys.go` (test build only: another download address for the repair), `installharness_test.go`, `uninstall.go`.
- **Root helper, update and repair:** `cmd/serverdock/hostjobs_repair.go` and its test, `hostjobs_updates.go`, `hostjob.go`, `hostjobunits.go`, `hostunits.go`, `hostupdate.go`, `internal/hostjob/repair.go`, `internal/hostupdate/{actions,hostupdate,job,settle}.go`, `internal/jobs/hostupdate.go`.
- **Release checks and test releases:** `.github/scripts/binary-size.sh` and its test (limit 28 to 40 MB), `.github/workflows/ci.yml`, `install-e2e.yml`, `internal/e2e/mkrelease/main.go`, `internal/e2e/relset/relset.go`.
- **In the released program:** `web/package.json`, `web/package-lock.json` (new versions of Svelte, SvelteKit, Vite).

The release security review did not cover `uninstall.go` and most root helper files. A last security look on 2026-12-31 did: no way to root, no lockout, nothing of root's left behind. Its one required point (uninstall did not name three settings it takes back) is corrected and approved.

## Decided by the maintainer

- 2026-12-31: after v0.3.0 the rest is split. **v0.4.0:** database health, load data, known problems with end of support and app dependencies, SSH protection, missed pushes by themselves, the deploy lock, the "not available" page. **v0.5.0 or later:** moving in, uptime, other servers and the rest ([plan 0048](0048-phase-3.md#parts-and-releases)).
- 2026-12-30: these screens are approved as they are at `9a34d8f1`: the server pages (overview, services, logs, updates, disk, terminal, settings, check everything), the reason of a failed deploy, and the lost login page. **Only accessibility fixes and real faults may change them.** Anything else on them needs a new question to the maintainer.
- 2026-12-30: still to be shown with demo data before the pull request, each as soon as it is merged into `feat/phase-3a`: [x] firewall, [x] networks, [x] project page with its service menu, [x] restore (all four approved on 2026-12-31, with the memory line and the link "Go to its last output" on "Why it failed", and the Overview's links to a crashed app's output), [x] Stop and Start (approved at `822f1486`; from now on only accessibility fixes and real faults change it).
- 2026-12-30: the scope of v0.3.0 is closed. Project page, networks and restore first. Missed pushes only shown in v0.3.0; by itself in v0.4.0. "Is this blocked?" for AI clients only when an administrator allows it for that token.

- Every server command becomes a button. Only the first install and a lost login stay commands.
- An approved control is delivered unless it cannot be true or is unsafe. "Not built yet" is work, not a reason to drop it.
- "Turn ufw off and use this firewall" is built; ufw stays on until Keep.
- A database in a shared network is `db.<project>.internal`.
- Everything new ships with its guide and a Guide link. One pull request for the whole part.

Set by the author of the plans and told to the maintainer, who may change them: what an administrator stopped, only an administrator starts; automatic deploys never start a stopped app, an API token must say `start: true`; only a signed-in administrator connects a service to a shared variable; networks of Compose files and of adopted containers are read in a later release; until then a file that separates services is refused, as today.

## For the pages (S6)

- The approved Settings screen says scheduled tasks follow the server's time zone. **They do not**: backups, tasks and update windows keep their own. Correct the text.
- Restart and upgrade of the server need a recent 2FA code (`web/src/lib/HostUpdates.svelte`). Adding an SSH key and turning the terminal on need a code of their own each time.
- A completely full disk cannot be cleaned by a button: the page shows the two commands from `clean_commands`. `masked_timers` needs a notice.
- Follow in the logs reads again every 3 seconds; Download saves the lines shown.
- A backup target is a folder **inside** the allowed one. A disk mounted later needs a restart of ServerDock.
- `docs/api/openapi.json` changed: regenerate the web types; the `screens` check is stale until its pictures are refreshed from the CI artifact.
- Check page: `host.check` gives the lines, with `fix.code` saying whether a code is asked. The approved screen also has Version, Backup, Apps, DNS and IPv6: compose them from what the panel already knows.
- The other servers' tabs say "On this server only" until 3D.

## Testing

- The five systems were run as privileged containers with systemd (not as whole machines), on amd64. `/.dockerenv` has to be removed in them, or ServerDock takes them for containers and offers no server buttons; Ubuntu 26.04 needs a cgroup v2 mount.
- Some tests of `cmd/serverdock` (SSH keys, terminal, updates.set) fail when they are run as root; run them as another user.
- `cmd/serverdock` tests do not compile on macOS (`Ctim` in `hostupdate_test.go`); use Linux.
- The scenarios `TestE2EHost*` change the whole machine: only in a throwaway system with systemd, as root, with `SERVERDOCK_E2E_SYSTEMD=1` and a release set from `internal/e2e/mkrelease`. They also need `openssh-server`, `openssh-client`, `sudo` and Docker. In CI the label `ci:full` runs only `TestE2EHostJobs` and `TestE2EHostFirewall`, on ubuntu-24.04; run the other `TestE2EHost*` by hand. Use the label once, at the end.
- Not tested yet: swap, arm64, a real upgrade from v0.2.1 with the button "Turn on server buttons", a restart of a whole server, `golangci-lint`, the full browser tests on the newest commit.
- `ufw disable` with Docker (FORWARD policy) is measured before the ufw button ships.
- The nightly runs on `main` of 2026-12-27 and 2026-12-28 failed; the fixes were merged after them. There is no nightly run any more (2026-12-31), and CI no longer runs the race detector, the real-Docker tests, Pebble or the bench ([CONTRIBUTING.md](../../CONTRIBUTING.md#what-no-automatic-run-covers)): run by hand what a release touches.

## Learned in the reviews

- systemd allows five starts in ten seconds, timers and sockets too: `reset-failed` before a restart.
- An answer cut off by a time limit is never "succeeded".
- A process name proves nothing, and any user can start an `sshd`. Root looks for itself and trusts no value from the panel.
- The service has `NoExecPaths=/`: nothing can be executed inside its mount namespace, in tests either.
- OpenSSH 9.8 and later refuses a caller for a while after wrong keys (`PerSourcePenalties`).

## Limits

Merging, releasing, tags, signing keys and GitHub settings are the maintainer's ([RELEASING.md](../../RELEASING.md)). No direct push to `main`.
