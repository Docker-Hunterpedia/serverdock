# Plan 0049 — Root helper and server pages (Phase 3A: A1 to A4 and A6)

**Status:** DRAFT, waiting for the `security` and `systems` reviews. **Author:** AI · **Date:** 2026-12-28
**Parent:** [plan 0048](0048-phase-3.md). **Decision:** [ADR 0054](../decisions/0054-root-helper-for-buttons.md). **Proof:** [research 10](../research/10-phase-3a-proof.md). **Screens:** approved by the maintainer on 2026-12-28.

Firewall (A5) and restoring ServerDock (A7) use the frame built here. Each has its own plan.

## Goal

An administrator looks after the panel's server from the browser: services, logs, full check, repair, automatic updates, time zone, swap, SSH keys, terminal, backup folder, clean-up. No SSH after the install.

## What exists and is kept

- `internal/hostupdate` with three path units: check, install updates, restart the server (ADR 0028). Unchanged in how it works.
- `serverdock-host-shell.socket` (ADR 0047): systemd holds a socket and starts one process per connection. The helper uses the same shape.
- The root wrapper `/usr/local/bin/serverdock`, which runs only a verified copy (ADR 0016). **Measured on a small server, v0.2.0 through the wrapper as root: 0.05 s and 7.5 MB; 0.55 s the first time after the file cache was empty.**
- `internal/checks` (`doctor`), with JSON output and the root-written `status.json`.
- `RecentCode` (ADR 0052): a code given in the last 5 minutes.

## Design

### D1 — Two helpers, and only one is root

| | `serverdock-host-read` | `serverdock-host-job` |
|---|---|---|
| Runs as | `serverdock`, with the group `systemd-journal` added | root |
| Does | list services, read the journal | the jobs of D4 |
| Why apart | The journal holds text that strangers write (a failed sign-in contains the name they typed). **No root process ever parses it** | Reads one short request and its own files |
| Socket | `/run/serverdock-host-read.sock` | `/run/serverdock-host-job.sock` |
| Limits | 4 connections, 128 MB, 10 minutes | 2 connections, 512 MB, 30 minutes |

Both: `Accept=yes`, `root:serverdock` 0660, `RemoveOnStop=yes`, `CollectMode=inactive-or-failed`. The read unit gets the sandbox of `serverdock.service` without `NoExecPaths` and with no capability. The root unit gets `PrivateTmp`, a fixed environment and `UMask=0077`; a tighter sandbox would only look safer, because whoever may talk to systemd as root can do everything.

### D2 — One request, one answer

- The request is one JSON object of at most 16 KiB, sent within 5 seconds, then the caller closes its half. Unknown fields, a second object and trailing bytes are refused. The request is read to its end (up to the limit) before a refusal is sent, so the caller always gets its answer.
- The helper checks the caller (`SO_PEERCRED`) before it reads. Only the user `serverdock`; root is refused too.
- The answer is lines of JSON: `{"step":"…"}` from a fixed list, then one `{"result":…}`. Text of other programs is cleaned (control, escape, bidi and zero-width characters), cut at 4 KiB a line and 1 MiB in all.
- Every program runs with a fixed argument list, a fixed environment and a time limit. There is no shell. A value from the request goes only where the table in D4 says, after `--` where the program knows it.

### D3 — A job is a job

- A change is an action in the registry: administrator, session only, audited before it runs. It queues one `host_job` (one at a time on this server, also with updates and a self-update). The page follows it with its steps.
- Root holds the install lock (`instLock`) during a change, so it never overlaps install, upgrade or updates.
- **Root writes the outcome** to `/var/lib/serverdock-host/jobs/last.json` (root:serverdock 0640, last 20 jobs: id, kind, boot id, start, end, state, fixed reason code). Some jobs take the panel down with them, so after a start the panel settles a running job from this file. No record and no lock: the state is **unknown**, and the page says so. It never says "done" from silence.
- Reads are not jobs. They run in the request, with a limit of 10 seconds.

### D4 — The list of jobs

"Code" means `RecentCode`: asked once, then not again for 5 minutes.

| Job | Values | Checked by root | Code |
|---|---|---|---|
| `unit.start`, `unit.stop`, `unit.restart` | a unit name | D5 | for the important ones |
| `check.run` | none | `doctor` without the database part, which the service checks itself | no |
| `repair.serverdock` | none | the same as `serverdock upgrade --reinstall --yes` for the installed version | yes |
| `repair.packages` | none | `dpkg --configure -a` with the options and locks of ADR 0028 | yes |
| `updates.set` | on, off | today's `host-updates enable` and `disable` | yes |
| `autoupdates.set` | on, day (list), hour (list), restart yes or no | D6 | yes |
| `timezone.set` | a zone | must be in `timedatectl list-timezones` | no |
| `swap.make`, `swap.remove` | 1, 2 or 4 GB | D7 | yes |
| `sshkeys.list`, `sshkeys.add`, `sshkeys.remove` | an account, a public key, a fingerprint | D8 | list no, others yes |
| `terminal.set` | on with an account, off | D9 | yes |
| `folder.allow`, `folder.remove` | a path | D10 | yes |
| `disk.clean` | `logs`, `packages` | `journalctl --vacuum-time=14d`, `apt-get clean` | no |

Restarting the server and installing updates stay with ADR 0028's units. The approved dialogs ask for a code there, so `host.reboot` and `host.updates_upgrade` get `RecentCode` as well (amends ADR 0052, point 2). `firewall.*` and `restore.*` are added by their own plans. **A job is added only with a `security` review**; a test pins the list.

### D5 — Services

- A name matches `[A-Za-z0-9@_.:\\-]{1,200}` with the ending `.service` or `.timer`, does not begin with `-`, and is a unit that systemd has loaded from a file.
- **Start and restart** only when the unit is enabled, or active or failed now, or on a short list (`fail2ban`, `unattended-upgrades`, `cron`, `systemd-timesyncd`). This keeps `debug-shell`, `rescue`, `emergency` and the power units out.
- **Never stopped:** Docker, containerd, SSH, everything of ServerDock, D-Bus, the network services, `systemd-*` except `timesyncd`.
- **Never restarted from here:** D-Bus, `systemd-logind`, the network services, `user@`, and `nftables`, `ufw`, `firewalld` (they can remove Docker's rules and ours, see research 10).
- SSH: `sshd -t` must pass first. Docker and ServerDock: a code, and the outcome from D3.
- Descriptions of well-known services are ours. Others show the unit's own, cleaned.

### D6 — Automatic security updates

- Writes two files of our own: `/etc/apt/apt.conf.d/52serverdock-auto-upgrades` (only the security sources, restart yes or no) and a drop-in for `apt-daily-upgrade.timer` with the day and hour, in the server's time zone.
- Installs `unattended-upgrades` if it is missing. The page says so before.
- Files that somebody wrote by hand are never changed. If they set the same things, the page says "Set by hand on the server" and shows what is in force.
- Docker's own repository is not a security source, so Docker is never updated by this.

### D7 — Swap

- One file, `/var/lib/serverdock-host/swapfile`, with a `.swap` unit of ours. `/etc/fstab` is not touched.
- ext4 and XFS only; another file system is refused with the reason. At least 2 GB must stay free afterwards.
- Swap that exists already is shown and left alone.
- Remove is refused when the memory in use would not fit without it.

### D8 — SSH keys

- Accounts that may sign in: a login shell, not locked, and root when `sshd -T` allows it.
- **The key file belongs to a person who could replace it by a link.** The part that reads and writes it runs as that account, never as root (a child that has given up root before it opens anything).
- `ssh.ParseAuthorizedKey` reads the key. Ed25519, ECDSA and RSA from 2048 bits. A key with options (`command=…`) or a second line is refused. Root writes back type, key and the cleaned name only.
- Existing lines are kept byte for byte. A line with options is shown as "with restrictions".
- **Remove is refused** when it is the last usable key of the server and password sign-in is off **or unknown**. The page also says that this cannot prove your own key still works.
- Another `AuthorizedKeysFile` or an `AuthorizedKeysCommand`: shown, not changed.
- "Last used" comes from the journal; without a record it says "not known".

### D9 — Terminal on or off

- Same checks and the same file as `serverdock host-shell enable`.
- **This changes ADR 0047**, which let only the console turn it on. An account that is root in practice needs the server's name typed as well as the code, and the page says that whoever takes over the dashboard then has root. On most cloud servers the only account is one of these.
- Every open terminal still takes its own one-time code. Unchanged.

### D10 — Backup folder

The only job that takes a path. It is narrow on purpose:

- Clean and absolute, below `/mnt`, `/media`, `/srv`, `/backup` or `/data`; at most 200 characters.
- Root walks it from `/` with `openat` and `O_NOFOLLOW`. Every part must belong to root and be closed to writing by others. No links. Not inside ServerDock's or Docker's data.
- Root makes the last folder if it is missing, with the service as its owner.
- It writes our own drop-in `60-serverdock-folders.conf` (`ReadWritePaths=` and the folder list) and restarts ServerDock. The person's own drop-ins and `server.env` are not touched.
- `folder.remove` is refused while a backup target uses the folder.

### D11 — Logs

- Sources: ServerDock, Docker, sign-ins, kernel, one service. Time range, level, and a plain text search. The search is ours, not `journalctl --grep`, which takes a pattern that can be made slow.
- At most 500 lines a page and 20,000 lines read, 5 seconds; when it stops early it says so. Download at most 5 MB. Follow is one connection, ended after 10 minutes or when the page closes.
- Shown as text, never as HTML. Known secrets are hidden with `internal/redact`. Session only: **never for API tokens, AI clients, alerts or the activity log.** Reading is audited as "looked at the logs of X", without the search text.
- If the server keeps logs only until a restart, the page says so.

### D12 — Check and repair

- The page joins the service's own checks with root's. A check that did not run is "not known", never "ok".
- A Fix button is one of the jobs in D4 or an action that exists. There is no other fix.
- Repair compares the installed files with the signed manifest first and says what differs. "Nothing to repair" is an answer.

### D13 — Getting the helper

- New installs, and `sudo serverdock upgrade`, write the units.
- **Servers with v0.2.0, without SSH:** after the self-update, the next `check for updates` is run by root with the new, verified program. That run writes the units when they are missing. The panel offers this as **Turn on server buttons**, with a code, and says what it adds.
- Where updates from the dashboard are off or were never set up, the page shows the one command to run.
- **The way out:** `sudo serverdock host-jobs disable` removes both sockets and leaves a marker of root. Nothing in the panel can undo it. `--no-host-jobs` does the same at install. If `host-updates.off` exists, D13 does not turn the helper on.
- Uninstall removes units, drop-ins, the swap file and the automatic-update files after listing them.

### D14 — Connected servers

The last step (S8), after the rest works: the same package in the slim agent, for services, logs, updates and restart. The agent has 0.2 MB left under its size ceiling, and its root side has no wrapper yet. **If it does not fit, the tabs say "On this server only" until 3D.** S8 gets a short design and a `security` review of its own.

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | A stolen browser session | Code for each risky job, administrator only, CSRF and origin checks, audit before the job | In the 5 minutes after a code, no new one is asked. Services without a mark can be restarted without a code |
| T2 | A panel that was taken over | It can ask for every job in D4 without a code: root does not see codes. It is already root through Docker | New: the same power without Docker. The master switch at the console closes it |
| T3 | Text reaching a shell or an option | No shell, fixed arguments, typed values, `--`, names checked against systemd's own list | A bug in the parser. It is short, and fuzzed |
| T4 | Root follows a file someone else can change | D8 runs as the account, D10 walks without links, all other paths are fixed and root's | – |
| T5 | Hostile text in the journal | Read without root, cleaned, shown as text, not given to AI | An administrator can still be fooled by what a line says |
| T6 | Locking the owner out | SSH and network cannot be stopped, the last key stays, `sshd -t` first | Password sign-in can already be off by hand with a key that is lost |
| T7 | Filling the server | One job at a time, limits of connections, time, memory and size | – |
| T8 | An old signed program with a bug in the helper | A security fix raises the manifest's floor, as in ADR 0028 | – |
| T9 | An API token or AI client asks | `SessionOnly` for all, pinned by a test | – |

## Footprint

- Idle: no process, timer or goroutine; two sockets held by systemd. The journal's process lives only while a log page is open.
- Listing services took 1.06 s and 7 MB the first time on the test server (172 units, 26 KB). It runs when the tab opens and on Refresh, not on a timer.
- Panel JavaScript and program size are measured in S7. A raise needs a written reason.

## Steps

| Step | Content | Done when |
|---|---|---|
| **S1** | `internal/hostjob`: protocol, caller check, table, outcome file, `host_job` with settling after a start; units, install, upgrade, uninstall, switch, D13 | A job that restarts ServerDock ends with a true outcome; a v0.2.0 server gets the units without SSH |
| **S2** | `serverdock-host-read`: services and logs (D5 list, D11) | The journal is read by a process that is not root |
| **S3** | Service jobs, time zone, disk, swap, automatic updates (D5 to D7) | |
| **S4** | SSH keys, terminal, folder (D8 to D10) | The link tests pass as an unprivileged account that tries to win |
| **S5** | Full check and repair (D12) | A changed file is found and put back |
| **S6** | The pages of the approved preview, with real data, the code dialog and the menus | They match the approved screens; keyboard, 390 px and dark mode checked |
| **S7** | Guides with pictures, website, `docs/security.md`, ADR 0028, 0047 and 0052 marked as changed; sizes measured | |
| **S8** | Connected servers (D14) | |

S1 is built and reviewed first; the rest depends on it. No push before 3A is complete (one pull request for the part).

## Tests

- **Protocol:** each kind of wrong request of research 10; `FuzzRequest`; a caller that is silent, slow, closes early, or is the fifth; the list of jobs pinned; every job is session only; a token, an AI client and a member are refused each one.
- **Services:** `debug-shell`, `rescue.target`, `-H`, `../x`, a unit that does not exist, a masked one; every "never" of D5.
- **Files:** `authorized_keys` and `.ssh` as links to `/etc/shadow`, exchanged during the write; a folder path with a link, with a part that others can write.
- **Outcome:** the panel is killed in each step; the server restarts in the middle; the file is missing, foreign or cut. Expected: failed or unknown, never done.
- **Lock-out:** the last key with passwords off and with an unreadable SSH setting; a broken SSH configuration before a restart.
- **Real systemd:** the existing containers in CI (Debian 12 and 13, Ubuntu 22.04, 24.04 and 26.04) in the nightly run, and once by hand on the test server, including a restart of the server.

## Decisions for the reviewers

1. `RecentCode` (5 minutes) instead of one code for each job. An authenticator shows a new code only every 30 seconds, so three changes in a row would mean waiting twice.
2. D9: the panel may turn on a terminal for an account that is root in practice.
3. D13: root's update check writes the helper's units after a self-update.
4. D10: one job takes a path.
