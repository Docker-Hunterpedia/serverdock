# Plan 0049 — Root helper and server pages (Phase 3A: A1 to A4 and A6)

**Status:** Revision 2. `security` and `systems` approved revision 1 with changes; every required change is in the text. The code gets both reviews again. **Author:** AI · **Date:** 2026-12-28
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

### D1 — Two helpers, and only one works as root

| | `serverdock-host-read` | `serverdock-host-job` |
|---|---|---|
| Works as | `serverdock-journal`, a user of its own with only the group `systemd-journal` | root |
| Does | list services, read the journal | the jobs of D4 |
| Why apart | The journal holds text that strangers write (a failed sign-in contains the name they typed). **No root process parses it, and neither does one with ServerDock's identity**, which could read the database and ask the root helper | Reads one short request and its own files |
| Socket | `/run/serverdock-host-read.sock` | `/run/serverdock-host-job.sock` |
| Limits | 4 connections, 128 MB, 1 minute | 8 connections (one job runs at a time, by the install lock), 2 hours, no memory limit (killing dpkg or the installer halfway is worse than waiting); every program has a time limit of its own |

- Both: `Accept=yes`, `root:serverdock` 0660, `RemoveOnStop=yes`, `CollectMode=inactive-or-failed`, started through the wrapper, so only a verified copy runs.
- The read helper starts as root, checks the caller, **gives up root in the process** (as `hostshell_session.go` does) and only then reads the request. No capability is left.
- The root unit gets `PrivateTmp`, a fixed environment and `UMask=0077`. A tighter sandbox would only look safer: whoever may talk to systemd as root can do everything.

### D2 — One request, one answer

- The request is one JSON object of at most 16 KiB, sent within 5 seconds, then the caller closes its half. Unknown fields, a second object and trailing bytes are refused. The request is read to its end (up to the limit) before a refusal is sent, so the caller always gets its answer.
- The helper checks the caller (`SO_PEERCRED`) before it reads. Only the user `serverdock`; root is refused too.
- The answer is lines of JSON: `{"step":"…"}` from a fixed list, then one `{"result":…}`. Text of other programs is cleaned (control, escape, bidi and zero-width characters), cut at 4 KiB a line and 1 MiB in all.
- Every program runs with a fixed argument list, a fixed environment and a time limit. There is no shell. A value from the request goes only where the table in D4 says, after `--` where the program knows it.

### D3 — A job is a job

- A change is an action in the registry: administrator, session only, audited before it runs. It queues one `host_job`. One check inside the enqueue transaction allows only one of `host_job`, `host_update` and self-update at a time.
- Restarting Docker or ServerDock, and repair, are refused under the same conditions as restarting the server (other jobs run, an adoption, a self-update).
- **Root writes the record first.** `/var/lib/serverdock-host/jobs/last.json` (root:serverdock 0640, last 20 jobs) gets `running` with a random request id from the panel and the boot id before anything changes, and the end state after it. The helper holds a lock of its own while it lives, like `RunAlivePath` of ADR 0028. It finishes its work when the caller goes away.
- **The panel settles by the request id**, after a start and when the connection ends without a result:

  | Record | State shown |
  |---|---|
  | an end state | that state |
  | running, same boot, lock held | still running: keep following |
  | running, other boot id | interrupted |
  | anything else, or no record | **unknown** |

  It never says "done" from silence. `deploy.ResolveInterrupted` skips `host_job`, as it skips the other two.
- Full disk: the root helper runs `disk.clean` even when its record cannot be written, and refuses every other job then. The panel cannot promise it: it writes the activity log before the job, and the root wrapper needs room in `/var/lib/serverdock-cli`. So when free space is near zero (under 100 MB) the Disk page shows `sudo journalctl --vacuum-time=14d` and `sudo apt-get clean` as fixed text (S6). `host.server_settings` gives `disk_full`, `disk_free_bytes` and `clean_commands`, also when the server cannot be asked.
- **Locks.** A job takes `instLock` without waiting and calls the inner functions that expect it held. `repair.serverdock` does not take it: the installer it starts does.
- Each job, with its request id and values (never a key's text), goes to the server's journal (ADR 0054, point 8).
- Reads are not jobs. They run in the request, with a limit of 10 seconds.

### D4 — The list of jobs

"Code" means `RecentCode`: asked once, then not again for 5 minutes. "Own code" is asked every time and used up, as for opening a terminal: a sign-in counts as a recent code, and what these two jobs leave behind would outlive the session.

| Job | Values | Checked by root | Code |
|---|---|---|---|
| `unit.start`, `unit.stop`, `unit.restart` | a unit name | D5 | for the important ones |
| `check.run` | none | `doctor` without the parts that open the database or read keys in the data folder; the service checks those itself | no |
| `repair.serverdock` | none | `serverdock upgrade --reinstall --yes --version` with **the installed version**; never another address, never below the floor | yes |
| `repair.packages` | none | `dpkg --configure -a` with the options and locks of ADR 0028 | yes |
| `updates.set` | on, off | the inner part of `host-updates enable` and `disable`. Both use `host-updates.off`; its first line says who wrote it, and the dashboard turns on only what it turned off (D13) | yes |
| `autoupdates.set` | on, day (list), hour (list), restart yes or no | D6 | yes |
| `timezone.set` | a zone | must be in `timedatectl list-timezones` | no |
| `swap.make`, `swap.remove` | 1, 2 or 4 GB | D7 | yes |
| `sshkeys.list`, `sshkeys.add`, `sshkeys.remove` | an account, a public key, a fingerprint | D8 | list no, **add own code**, remove yes |
| `terminal.set` | on with an account, off | D9 | on: **own code**, off: yes |
| `folder.allow`, `folder.remove` | a path | D10 | yes |
| `disk.clean` | `logs`, `packages` | `journalctl --vacuum-time=14d`, `apt-get clean` | logs yes (it removes evidence), packages no |

ServerDock's own schedules (backups, scheduled tasks, update windows) each name their own time zone, UTC unless another is chosen, and do not follow the server's zone: the page must not say that they do (S6).

Restarting the server and installing updates stay with ADR 0028's units. The approved dialogs ask for a code there, so `host.reboot` and `host.updates_upgrade` get `RecentCode` as well (amends ADR 0052, point 2). `firewall.*` and `restore.*` are added by their own plans. **A job is added only with a `security` review**; a test pins the list.

### D5 — Services

- A name matches `[A-Za-z0-9@_.:\\-]{1,200}` with the ending `.service` or `.timer`, does not begin with `-`, and is a unit that systemd has loaded from a file.
- **All lists below look at the unit's `Id` and at every entry of `Names`**, so an alias such as `sshd.service` does not pass by.
- **Start and restart** only when `UnitFileState` is `enabled` (not static, indirect or generated), or the unit is active or failed now, or it is on a short list (`fail2ban`, `unattended-upgrades`, `cron`, `systemd-timesyncd`). This keeps `debug-shell`, `rescue`, `emergency` and the power units out.
- **Never touched at all:** `nftables`, `netfilter-persistent`, `iptables`, `ufw`, `firewalld` (they can remove Docker's rules and ours, research 10); D-Bus, `systemd-logind`, the network services, `user@`; the units of ServerDock except a restart of `serverdock.service`.
- **Never stopped:** Docker, containerd, SSH, VPNs (`tailscaled`, `wg-quick@`, `openvpn*`, `zerotier-one`), `getty@`, `serial-getty@`, `systemd-*` except `timesyncd`.
- `apt-daily*` and `unattended-upgrades` are not stopped or restarted while dpkg is locked.
- **What needs a unit counts with it** (`RequiredBy`, `BoundBy`, `ConsistsOf`, `RequisiteOf`, through any number of units, at most 200). A restart or stop of such a unit asks for what its holders ask for: the code, and D3's "other jobs running". Stopping it is refused when a holder is never stopped. More holders than 200: not touched.
- **A code is asked for:** Docker, containerd, ServerDock, SSH, the VPNs, `cloudflared`, `netbird`, `strongswan`, `fail2ban`, `rsyslog`, `unattended-upgrades` and `apt-daily*`.
- A start or restart is a success only when the unit is not `failed` or in `auto-restart` about 3 seconds later.
- SSH: `sshd -t` must pass first, tested where `ssh.socket` starts it on demand and `/run/sshd` may be missing. Docker and ServerDock: a code, and D3.
- Descriptions of well-known services are ours. Others show the unit's own, cleaned.

### D6 — Automatic security updates

- Two files of our own. `/etc/apt/apt.conf.d/52serverdock-auto-upgrades` turns the two periodic settings on, **clears `Allowed-Origins` and `Origins-Pattern` with `#clear`** and then names only the security sources: apt adds lists together, so naming them alone would change nothing. A drop-in for `apt-daily-upgrade.timer` empties `OnCalendar=` and sets day and hour in the server's time zone, `RandomizedDelaySec=0`, `Persistent=true`. The timer is restarted.
- The result is read back from `apt-config dump`. If it is not what was asked, or a step fails, what was there before is put back (the old bytes of ServerDock's files and the timers, or no file) and the job failed. A package the job installed stays, and the job says so.
- A masked `apt-daily.timer` or `apt-daily-upgrade.timer` refuses turning on before anything changes, with the `systemctl unmask` command; the settings read names it.
- Our file sets `APT::Periodic::Enable "1"` too. When a file read after ours still wins, the failure names the setting and, when found, the file.
- Installs `unattended-upgrades` if it is missing. The page says so before.
- Files that somebody wrote by hand are never changed. Where they set the same things the page says "Set by hand on the server" and shows what is in force; taking over is a choice of its own.
- Docker's own repository is not a security source. **The distribution's `docker.io` is**, and an update of it restarts every app: the page says so where it is installed.

### D7 — Swap

- One file, `/var/lib/serverdock-host/swapfile`, written with zeros, with a unit `var-lib-serverdock\x2dhost-swapfile.swap` of ours. `/etc/fstab` is not touched. A failure removes the partial file.
- ext4 and XFS only; another file system is refused with the reason. At least 2 GB must stay free afterwards.
- Swap that exists already is shown and left alone.
- Remove is refused when the memory in use would not fit without it.

### D8 — SSH keys

- Accounts that may sign in: a login shell, not locked, and root when `sshd -T` allows it. ServerDock's own accounts are never listed.
- **The key file belongs to a person who could replace it by a link.** Root checks the key and composes the line. A child that has given up uid, gid and groups in the process opens, reads and writes the file: regular files only, at most 256 KB, a new file and a rename. Root treats what the child says as untrusted.
- `ssh.ParseAuthorizedKey` reads the key. Ed25519, ECDSA, and RSA from 2048 bits. A key with options (`command=…`) or a second line is refused. Written are type, key and the cleaned name only.
- Existing lines are kept byte for byte. A line with options is shown as "with restrictions".
- **A usable key** has no options, is in the file that sshd reads, and belongs to an account that sshd lets in and that is root or may use sudo. **Remove is refused when no usable key would be left** and password sign-in is off or unknown. Anything that cannot be read for sure (`Match`, `AllowUsers`, an unreadable file) counts as unknown. The page also says that this cannot prove your own key still works.
- Another `AuthorizedKeysFile` or an `AuthorizedKeysCommand`: shown, not changed.
- "Last used" is a search for the fingerprint by the read helper of D1, in the sign-ins. Without a hit it says "not known".
- Every added key raises an alert to the administrators.

### D9 — Terminal on or off

- Same checks and the same file as `serverdock host-shell enable`.
- **This changes ADR 0047**, which let only the console turn it on. Root finds out itself whether the account is root in practice. If it is, the request must say `allow_root`, the server's name must be typed, and the page says that whoever takes over the dashboard then has root. On most cloud servers the only account is one of these.
- Turning it on takes its own code and raises an alert.
- Turned off at the console, it stays off (D13).
- Every open terminal still takes its own one-time code. Unchanged.

### D10 — Backup folder

The only job that takes a path. It is narrow on purpose:

- Below `/mnt`, `/media`, `/srv`, `/backup` or `/data`, at most 200 characters. **Every part matches `[A-Za-z0-9][A-Za-z0-9._-]{0,63}`**; everything else is refused, so nothing that means something to systemd (a line break, a space, `%`) can reach a unit file.
- Root walks it from `/` with `openat` and `O_NOFOLLOW`. Every part above the last belongs to root and is closed to writing by others. No links. The last folder is made with mode 0700 and the service as its owner; one that exists must belong to root or the service and is never given to somebody else.
- Refused when it is, contains or lies in: ServerDock's data, the folder Docker reports as its root, another backup folder, or a `--bind-root` of `server.env`.
- Root keeps the list in its own file and writes `60-serverdock-folders.conf` with **`ReadWritePaths=-<path>`**, then restarts ServerDock. With the `-`, a disk that is not mounted makes that backup target unavailable; it never stops ServerDock from starting. A folder of this list that fails the start's checks is left out with a reason. The person's own drop-ins and `server.env` are not touched.
- `doctor` accepts the folders of root's list instead of calling the unit weakened.
- `folder.remove` is refused while a backup target uses the folder. An allowed folder raises an alert.

### D11 — Logs

- Sources: ServerDock, Docker, sign-ins, kernel, one service. Time range, level, and a plain text search. The search is ours, not `journalctl --grep`, which takes a pattern that can be made slow.
- At most 500 lines a page and 20,000 lines read, 5 seconds; when it stops early it says so.
- **The helper never gets the search text.** It does not know the secrets, so what it matched could tell them. For a search it gives up to 20,000 lines or 4 MB; the panel hides secrets, then searches, then cuts lines at 4 KB. The cursor does not depend on the search.
- Hidden are the key files, everything the database keeps sealed, and each project's secrets with their parts. They are read at every opening; following uses what was read at most a minute ago.
- **Follow** asks again from the last position every 3 seconds, only while the page is visible. No connection stays open, so closed pages cannot use up the four places. A fifth reader is told that the server is busy.
- **Download** saves the lines that are on the page. It is no request of its own.
- Shown as text, never as HTML. Known secrets are hidden with `internal/redact`. Session only: **never for API tokens, AI clients, alerts or the activity log.** Opening a source is audited once, without the search text.
- If the server keeps logs only until a restart, the page says so.

### D12 — Check and repair

- The page joins the service's own checks with root's. A check that did not run is "not known", never "ok".
- A Fix button is one of the jobs in D4 or an action that exists. There is no other fix.
- Repair compares the installed files with the signed manifest first and says what differs. "Nothing to repair" is an answer.
- Decided in the reviews of S5:
  - No answer from systemd is "not compared", never "differs". Updates that were never set up are not damage.
  - While a repair runs no other job of ServerDock starts: the download takes minutes and the installer then stops ServerDock.
  - The job keeps the install lock until the new program takes it, so an uninstall at the console cannot be undone by a repair.
  - A job that is killed after ServerDock was stopped starts it again (`ExecStopPost=` of the helper's unit).
  - Files that only root can write differ after an update from the dashboard that changed them: a warning, with the repair as its Fix.
  - A package that must be installed again (`half-installed`) gets a command, no button: `dpkg --configure -a` cannot finish it.
  - One check runs at a time.
- **What the browser cannot repair:** root's helper starts through `/usr/local/bin/serverdock`, which needs the signed list and a release key. When one of these is gone, the check says that the server's own checks did not run, and the way out is the installer with `--reinstall`.

### D13 — Getting the helper, and the way out

- New installs, and `sudo serverdock upgrade`, write the units and the user `serverdock-journal`.
- **Servers with v0.2.0, without SSH.** After the self-update the panel offers **Turn on server buttons**, with a code, and says what it adds. The button makes an empty file `host-requests/enable-jobs` beside the request for a check. Root's next check runs the new, verified program; it removes the file without reading it and writes the units.
  - Only with that file, no marker, no foreign unit file of the same name, and no self-update still on trial. **A plain "Check for updates" never adds the helper.**
  - It happens after the lock is taken and before the checks for apt, so a refused check does not prevent it. The outcome is recorded and shown.
- Once they exist, every root run rewrites our units when their text differs. A self-update alone cannot do this, so a later fix would not arrive otherwise.
- Where updates from the dashboard are off or were never set up, the page shows the one command to run.
- **What the console turns off, only the console turns on.** `sudo serverdock host-jobs disable`, `host-updates disable` and `host-shell disable` leave a marker of root (`host-jobs.off`, `host-updates.off`, `host-shell.off`) that no job removes. What the panel turned off says so in the marker's first line, and the panel may turn it on again. `--no-host-jobs` does the same at install and is passed on by `upgrade`.
- **Going back to an older version:** the older program does not know the helper. Its sockets stay and every connection fails; nothing else happens. The guide says to run `host-jobs disable` first and to remove the swap file.
- Uninstall lists and removes units, drop-ins, the swap file, the automatic-update files and the user. If swap cannot be turned off for lack of memory, the file stays, it says so and goes on.
- After restoring ServerDock on another server, the folder, swap and terminal settings are not there. The pages show what is really set, never what was saved.

### D14 — Connected servers: moved to 3D

The agent has 0.2 MB left under its size ceiling and no root wrapper. In 3A the new tabs of a connected server say **"On this server only"**. What works there today stays.

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | A stolen browser session | Code for each risky job, an own code for what outlives the session (SSH key, terminal), administrator only, CSRF and origin checks, audit before the job, alerts for key, terminal and folder | In the 5 minutes after a sign-in or a code, the other risky jobs ask for none. Services without a mark can be restarted without a code |
| T2 | A panel that was taken over | It can ask for every job in D4 without a code: root does not see codes | It is already root through Docker, and through it could also remove a marker. The switch at the console protects against stolen sessions, **not against this** |
| T3 | Text reaching a shell, an option or a unit file | No shell, fixed arguments, typed values, `--`, names checked against systemd's own list, D10's narrow alphabet | A bug in the parser. It is short, and fuzzed |
| T4 | Root follows a file someone else can change | D8 works as the account, D10 walks without links, all other paths are fixed and root's | – |
| T5 | Hostile text in the journal takes over the reader | A user of its own that can read the journal and nothing else; it cannot ask the root helper. Cleaned, shown as text, not given to AI | It could read or falsify logs shown. An administrator can still be fooled by what a line says |
| T6 | Locking the owner out | SSH, VPNs and network cannot be stopped, firewall services cannot be touched, a usable key stays, `sshd -t` first | The key that stays may be one that is lost, or another administrator's |
| T7 | Filling or blocking the server | One job at a time, limits of connections, time and size | – |
| T8 | An old signed program with a bug in the helper | A security fix raises the manifest's floor, as in ADR 0028 | – |
| T9 | An API token or AI client asks | `SessionOnly` for all, pinned by a test | – |

## Footprint

- Idle: no process, timer or goroutine; two sockets held by systemd. The journal's process lives only while a log page is open.
- Listing services took 1.06 s and 7 MB the first time on the test server (172 units, 26 KB). It runs when the tab opens and on Refresh, not on a timer.
- Panel JavaScript and program size are measured in S7. A raise needs a written reason.

## Steps

| Step | Content | Done when |
|---|---|---|
| **S1** | `internal/hostjob`: protocol, caller check, table, record, `host_job` with settling; units, user, install, upgrade, uninstall, markers, D13. One real job: restart ServerDock | It ends with a true outcome, also when it is killed at each step; a v0.2.0 server gets the units without SSH; the refusals of D3 and D13 are tested |
| **S2** | `serverdock-host-read`: services and logs (D5 list, D11) | The journal is read by a process that is not root |
| **S3** | Service jobs, time zone, disk, swap, automatic updates (D5 to D7), and `updates.set` with its state in the settings read | |
| **S4** | SSH keys, terminal, folder (D8 to D10) | The link tests pass as an unprivileged account that tries to win |
| **S5** | Full check and repair (D12) | A changed file is found and put back |
| **S6** | The pages of the approved preview, with real data, the code dialog and the menus | They match the approved screens; keyboard, 390 px and dark mode checked |
| **S7** | Guides with pictures, website, `docs/security.md`, ADR 0028, 0047 and 0052 marked as changed; sizes measured | |

S1 is built and reviewed first; the rest depends on it. No push before 3A is complete (one pull request for the part).

## Tests

- **Protocol:** each kind of wrong request of research 10; `FuzzRequest`; a caller that is silent, slow, closes early, or is the fifth; the list of jobs pinned; every job is session only; a token, an AI client and a member are refused each one.
- **Services:** `debug-shell`, `rescue.target`, `-H`, `../x`, a unit that does not exist, a masked one; every "never" of D5.
- **Files:** `authorized_keys` and `.ssh` as links to `/etc/shadow`, exchanged during the write; a folder path with a link, with a part that others can write.
- **Outcome:** the panel is killed in each step; the server restarts in the middle; the file is missing, foreign or cut. Expected: failed or unknown, never done.
- **Lock-out:** the last key with passwords off and with an unreadable SSH setting; a broken SSH configuration before a restart.
- **Real systemd:** the existing containers in CI (Debian 12 and 13, Ubuntu 22.04, 24.04 and 26.04) in the nightly run, and once by hand on the test server, including a restart of the server.

## What the reviews decided

| Question | Answer |
|---|---|
| A code once for 5 minutes instead of for each job | Yes, except for adding an SSH key and turning the terminal on: an own code each time |
| The panel may turn on a terminal with root rights | Yes, with an own code, the typed name, an alert, and never against the console's marker |
| Root's update check writes the helper's units | Yes, but only when the button asked for it |
| One job takes a path | Yes, with D10's alphabet |
| Two mechanisms side by side (ADR 0028's three units and this socket) | Yes. The older one is how a v0.2.0 server gets the newer |
| Connected servers in 3A | No, 3D |

**Not tested yet, only known:** the behaviour of systemd, apt and sshd in D5, D6, D7 and D10 on the five systems. The tests with real systemd decide, and the text follows them.

## Server pages: small points left open (2026-12-31)

- `HostRun.svelte`: an unreadable answer to the code check is thrown on, and the dialog says nothing. With no
  connection the page can say "not started" together with "may or may not have gone through".
- A change that ends while another modal dialog is open is filled into an inert region and may not be read out.
- Sizes of what can be freed may be read twice when the Disk tab is opened during a change.
- The sign-in functions that `web/scripts/session.test.mjs` tries are listed by hand.
- Not tested: WebKit, a real screen reader, a real root helper.
