# Plan 0060 — SSH protection by button (Phase 3C: C3, and a word on C5)

**Status:** APPROVED with required changes by `security` and `systems`; all of them are folded in below (revision 2). **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), 3C. **Amends:** [plan 0015](0015-abuse-and-host-protection.md) D14 and D15. **Builds on:** [plan 0049](0049-root-helper-and-server-pages.md) (root helper, SSH keys) and [plan 0050](0050-server-firewall.md) (the way back). **Decisions:** [ADR 0054](../decisions/0054-root-helper-for-buttons.md), [ADR 0019](../decisions/0019-abuse-and-host-protection.md). **Screen:** ShieldDock tab SSH protection of the approved mock.

## Review changes, and where they are solved

`sec N` and `sys N` are the numbered required changes of the two reviews; `S` marks their "should" points.

| Review change | Where solved |
|---|---|
| sec 1, sys 1: boot unit makes an ordering cycle | D3 units; test "boot order" |
| sec 2: SSH dies at the reload and stays dead | D3 steps 2 and 8, "go back" starts what was active |
| sec 3: an old "password off" comes back | D3: `active.conf` is gone; the way back is a copy of the file as it is now; `reset` removes it |
| sec 4, sys 2: restore and Keep cross | D3: one command under one lock; Keep under the same lock |
| sec 5, sys 2: full disk | D3: the old file is written before the timer is armed; going back is a rename; `OnFailure` removes our file |
| sec 6: "can become root" judged too weakly | D2 `ssh_no_key`, `ssh_root_only`; D4 |
| sec 7: the reload puts unloaded edits in force | D2 `ssh_unloaded`; D3 "which changes wait" |
| sec 8, sys 5: `without-password` | D3 step 7; D2; tests on each system |
| sys 3: a failed reload after a good restore | D3 `restore_failed` |
| sys 4: removing a limit can add one | D3 "which changes wait" |
| sys 5: key and one-time code | D2 `ssh_methods` |
| sec S1: file mode, alert state | D1 (0644); D5 alert asks root |
| sec S2: options in a full unit file | S1, D2 `ssh_unsure` |
| sec S3: "the server's own setting" | D6 |
| sec S4: manual way out | D7 |
| sec S5: `sshd-auth` | D5 |
| sys S1: a flood hides the one sign-in | D5 |
| sys S2: helper killed before the timer | D3 step 3 and "overdue" |
| sys S3: sign-in that began before the reload | D4 |
| sys S4: ship the keyboard-interactive fix alone | S1a |
| sys S5: install lock | D3 |

**Choices made while folding in** (the safest reading): there is no `settings.json`; the drop-in itself is the only saved setting (sys 2 removes `active.conf`, and a second copy could disagree with the file, sec 3). The overdue rule of sys S2 is built for SSH only: the firewall's code is on another branch.

## Goal

An administrator turns off SSH sign-in by password, limits root's sign-in, and sees failed sign-ins, all from the browser. A change that is not kept goes back by itself. The page never claims that SSH still works. Roadmap: Phase 3C, C3, v0.5.0.

## Out of scope

- Blocking addresses: fail2ban and CrowdSec (see C5 below), the SSH rate limit of 0015 D12.
- `MaxAuthTries` and `PerSourcePenalties` of 0015 D14. Newer OpenSSH (9.8 and later) has penalties on by default; the rest gains little once passwords are off.
- SSH's port, ciphers, two-factor for SSH, `Match` blocks, starting or stopping SSH.
- Connected servers (3D): "On this server only".
- The `serverdock ssh …` commands of 0015. Buttons replace them, except one way out (D7).

## What exists

| Piece | Where |
|---|---|
| Typed root jobs, their list pinned by a test | `internal/hostjob/table.go` (`jobTable`, `rootReadTable`, `readTable`) |
| sshd's settings from `sshd -T`, and what makes them unsure | `internal/hostjob/access.go` (`ParseSSHD`, `Unsure*`), `cmd/serverdock/hostjobs_ssh.go` (`sshdState`) |
| Keys per account, which are usable, add and remove | `usableKeys`, `runKeyAdd`, `runKeyRemove`; actions `host.ssh_keys`, `host.ssh_key_add`, `host.ssh_key_remove` |
| Key sign-ins read from the journal, without root | `cmd/serverdock/hostread.go` (`readKeyUses`) |
| The service's own check of password sign-in | `internal/checks/hostsec.go` (`SSHPasswordFromConfig`) |
| One question "does a change wait?" | `checks.HostChangeArmed` (made real by plan 0050) |

**Two gaps to close first:**

1. `ParseSSHD` does not read `kbdinteractiveauthentication`. With `UsePAM yes` that method still asks for a password, so `passwordLogin` can say "off" while passwords work. The rule that refuses to remove the last key depends on it.
2. No way back for SSH exists. Plan 0050's is approved, not built. **This plan starts after 0050 S3.**

## Design

### D1 — One file, two settings

`/etc/ssh/sshd_config.d/00-serverdock.conf`, root, **0644** (it holds no secret, and ServerDock's own check must be able to read it). sshd takes the **first** value it finds, so `00-` wins over `50-cloud-init.conf`. Nothing else in `/etc/ssh` is changed, except the copy `00-serverdock.conf.old` while a change waits (sshd's `Include *.conf` does not read that name). Only these lines can ever be in it:

| Setting | Value | Lines |
|---|---|---|
| Password sign-in | `off` | `PasswordAuthentication no` and `KbdInteractiveAuthentication no` |
| | `own` | none: the server's own setting counts |
| Root sign-in | `keys` | `PermitRootLogin prohibit-password` |
| | `off` | `PermitRootLogin no` |
| | `own` | none |

- Values are chosen from this list. No text from the panel reaches the file.
- A file that is not **byte for byte** one of the files this table can make is not ours.
- `keys` is offered only when root's setting is `yes` now, or when it is already our choice. It never loosens `no`.
- **ServerDock never writes "yes".** Undoing means taking our line away.

### D2 — When a change is refused

| Refusal | When |
|---|---|
| `ssh_unsure` | `sshd -T` fails, or any `Unsure*` reason: `Match`, `AllowUsers` and the like, daemon options, forced commands, revoked keys. Daemon options are read from drop-ins **and** from what systemd says it runs (`systemctl show -p ExecStart -p Environment -p EnvironmentFiles`) |
| `ssh_config` (exists) | `sshd -t` fails before anything changes |
| `ssh_unloaded` | The ports and addresses of `sshd -T` are not the ones that `ssh.socket` or the main sshd really listens on: somebody changed SSH's files and did not load them, and our reload would. The page names both. Also for `own` |
| `ssh_no_answer` | No SSH banner from SSH's own port before the change: nothing could be checked after it |
| `ssh_no_include` | After the write, `sshd -T` does not show the wanted value. Seen by the result (D3 step 7), not guessed |
| `foreign_file` (exists) | A `00-serverdock.conf` or `00-serverdock.conf.old` that is not ours, or a link |
| `ssh_no_key` | Password off, or root limited, and **no account that can act as root** has a usable key (`usableKeys` > 0, judged with the settings **as they will be**; an account whose `sudo` could not be read counts as none) |
| `ssh_root_only` | Root off, and no other account with `sudo` has a usable key |
| `ssh_methods` | Password off and `PubkeyAuthentication no`, or a key alone is not enough (`Alone("publickey")` is false, also `publickey,keyboard-interactive`) |
| `ssh_changed` | The settings are not the ones the person saw (digest) |
| `change_waiting` | An SSH change waits. While a firewall change waits, the firewall's reason is said. One gate refuses every job for either |
| `ssh_console_off` | The marker of D7 exists |

`without-password` (what `sshd -T` prints) and `prohibit-password` are **one value** everywhere.

**A usable key is not a key the person has.** The dialog lists the accounts and key names and asks to check that one of them is on this person's computer. For root off it adds: "ServerDock checks the rule that lets this account use `sudo`, not your password for it."

The dialog also names accounts that signed in **with a password** in the journal's last 30 days, because they lose their way in. An empty list says how far back the journal goes.

### D3 — Apply with a way back

Folder `/var/lib/serverdock-host/ssh/` (root:serverdock, 0750, files 0640): `pending/change.json` while a change waits, and `last.json` (the last change: id, outcome, how it was kept, what was running). The lock is `/run/serverdock-ssh.lock`, 0600 root. Apply runs as a host job, so it also holds **the install lock**, as every job does: two host changes cannot pass `HostChangeArmed` at the same moment. The wait is **one constant: 3 minutes**.

1. Refusals of D2, under the SSH lock. Make `/run/sshd` if missing (0049).
2. Note whether `ssh.service` and `ssh.socket` are active.
3. Write `pending/change.json` **with the deadline** (on `CLOCK_MONOTONIC`, with the boot id), then the present drop-in (or only our header, when there is none) as `00-serverdock.conf.old`, both with fsync. A copy left by an earlier run is replaced.
4. Stop left-over units, then arm: `systemd-run --collect --unit=serverdock-ssh-timer --on-active=180s --timer-property=AccuracySec=100ms systemctl start serverdock-ssh-undo.service <what step 2 found>`. If it cannot be armed: remove `.old` and `pending/`, change nothing.
5. Write the new drop-in (temporary name without `.conf`, then rename).
6. `sshd -t` must pass.
7. `sshd -T` must show exactly the wanted values (`without-password` = `prohibit-password`), and the key rules of D2 must hold on this answer too. Otherwise put `.old` back, stop the timer, refuse. SSH was never reloaded.
8. `systemctl try-reload-or-restart ssh.service` (it does nothing to a unit that is not running). **SSH is never stopped.** Then: what was active in step 2 still is, and an SSH banner comes from SSH's own address (loopback for "all addresses"), a few tries within 5 seconds. If not, **go back at once**.
9. Save the load time and the sshd processes that run now. The job ends as "applied and waiting", not "done".

**Which changes wait** is decided by the result, not by the words, comparing `sshd -T` before and after (`yes` > keys only > `no` for root; `yes` > `no` for the two password lines). No wait only when **no value became stricter** and the request does not remove one limit while it sets the other. Then, after step 8 has passed, the change is kept at once. A removed limit raises the alert "protection weakened". Everything is armed first in both cases.

**The way back runs no ServerDock program** (full paths, constant text, `…old`, `…conf` and `…pending` are the paths above):

```
# serverdock-ssh-restore.service
[Unit]
DefaultDependencies=no
RequiresMountsFor=/etc/ssh
After=local-fs.target
Before=ssh.service ssh.socket shutdown.target
Conflicts=shutdown.target
ConditionPathExists=|…old
ConditionPathExists=|…pending
OnFailure=serverdock-ssh-open.service
StartLimitIntervalSec=0
[Service]
Type=oneshot                      # no RemainAfterExit: every start runs it again
UMask=0077
ExecStart=/usr/bin/flock -w 30 /run/serverdock-ssh.lock /bin/sh -c 'if [ -e …old ]; then /bin/mv -T …old …conf || exit 1; fi; /bin/rm -rf …pending || true'
[Install]
WantedBy=sysinit.target

# serverdock-ssh-undo.service: oneshot, started by the timer
Requires=serverdock-ssh-restore.service
After=serverdock-ssh-restore.service ssh.service
ExecStart=/usr/bin/systemctl try-reload-or-restart ssh.service

# serverdock-ssh-open.service: oneshot, only when the restore failed
After=ssh.service
ExecStart=/bin/rm -f …conf …old
ExecStart=-/bin/rm -rf …pending
ExecStart=-/usr/bin/systemctl --no-block try-reload-or-restart ssh.service
```

`ConditionPathExists=|` twice means "one of them": the restore also clears a `pending/` that Keep left half. **Going back is a rename**, so a full disk cannot stop it. If it fails all the same, our file is removed: **open, not closed**, as in 0050.

**Go back** (the button) starts the undo unit **and** what was active, stops the timer, and says "went back" only after the check of step 8; else the failure notice.

**Keep**, under the same lock: the id and the session match, `.old` is there (else "it already went back"); write `last.json`; remove `.old` (from here on it is kept); remove `pending/`; stop the timer. A timer that fires later finds no `.old` and changes nothing. A second Keep finishes a Keep that was cut short.

**`restore_failed`** is true when the restore, the undo **or** the open unit is failed: the old file may be back while the running sshd has the new settings. Text: "The old settings are saved, but SSH did not load them", or "The old SSH settings could not be put back", with D7's command. The next good change clears it (`reset-failed`).

**Overdue:** when `pending/` of this boot is more than one minute past its deadline (a helper killed before it armed the timer), the next job or page view starts the undo unit.

| During the wait | Result |
|---|---|
| Nobody presses Keep | The timer puts the old file back, starts what was active and reloads |
| ServerDock crashes, stops or updates | The same; the timer is systemd's |
| The helper is killed before / after arming | Nothing changed, cleared when overdue / the timer goes back |
| The server restarts | The boot unit puts the old file back before SSH starts |
| Going back fails | Our file is removed, the unit stays failed; page and loud alert |

### D4 — What Keep proves, and what not

**Does the automatic return work for SSH? Yes, as a return.** Root renames a file and reloads; that needs no browser. What cannot be automatic is the **proof**. The browser reaches the panel whatever SSH does.

So Keep is active only after one of these:

1. **ServerDock saw a new sign-in with a key.** The page looks in the journal (D5) for `Accepted publickey` from sshd itself, in this boot, later than the load time, **from a process that did not exist when SSH was reloaded** (a sign-in that began before belongs to the old settings). It counts only for an account that passed the check of D2, and only with a fingerprint found in that account's usable keys. Another account's sign-in is shown, but does not make Keep active. The page says: "A sign-in with a key was seen at 14:02, account deploy, from 198.51.100.7. Was that you?" It is a sign, not proof: it may be another person or a backup script.
2. **A tick:** "I did not test SSH. If it does not work, I can get in through my provider's console." The activity log keeps which of the two it was.

Always shown: "Your browser cannot prove that SSH still works. Sign in with a key in a **new** window before you press Keep." A second window that shares the first connection (`ControlMaster`) makes no new sign-in, and the guide says so.

Keep is taken only from the session that applied the change; Go back from any administrator; both go to the helper in the request, and Keep twice is harmless (as plan 0050 D5).

**The time is 3 minutes, not 60 seconds.** Opening a terminal, unlocking a key and signing in takes longer than a page reload. The countdown reads files; it does not ask root. The journal is read at most every 5 seconds while the page waits.

### D5 — Failed sign-ins

A new read `ssh.signins` in `readTable`. It runs as `serverdock-journal`, **without root**, with `readKeyUses`'s rule: only lines the journal itself marks as root's `sshd`, `sshd-session` or `sshd-auth` (OpenSSH 10; which program writes the failure lines is checked on Ubuntu 26.04 and Debian 13). Last 24 hours, oldest first, **counted while it streams, no line is kept**; bounded by 5 seconds, by the number of addresses (10,000) and of open connections remembered.

- **Counted: connections, not lines.** One attempt writes several lines, so lines are joined by address and port. A connection that ended in `Accepted` is not a failure. Loopback is not counted (ServerDock's own banner check).
- **The name in a line is typed by a stranger** and can contain "from 192.0.2.1 port 22". The address is taken from the fixed **end** of the line. Tested with such names.
- **Names of failed sign-ins are never shown, stored or sent.** People type passwords there by mistake.
- The page shows the count and the ten most frequent addresses. A limit reached: "more than …", and the alert "could not be judged". Journal not readable, or younger than 24 hours: "unknown" or "since …". Never 0.
- Nothing is stored except the open episode.

**Alerts**, looked at in the daily housekeeping run and at each page view, with no process that watches:

| Episode | When | Kind |
|---|---|---|
| `ssh_guessed` | An address with 10 or more failures then signs in **with a password** | Loud |
| `ssh_failed` | Password sign-in is on or unknown **as root says it** (the daily run asks the root read; the service alone cannot read cloud-init's 0600 file), and over 500 failed connections in 24 hours | Quiet, with "Turn password sign-in off" |

With passwords off there is no alert for failures: every public server gets them, and they lead nowhere. **The page and guide say that this alert can come up to a day late.** An episode closes at a later look, not after an hour.

### D6 — Jobs and actions

| Job | Values | Code from the last 5 minutes | Action |
|---|---|---|---|
| `ssh.set`, a `host_job`, recorded | `password`: off/own; `root`: keys/off/own; the digest of the settings seen | **yes** | `host.ssh_set` |
| `ssh.keep`, `ssh.back`, quick: SSH lock only | the change's id; for Keep which of D4's two | no | `host.ssh_keep`, `host.ssh_back` |
| `ssh.signins` (read helper) | none | no | `host.ssh_signins` |
| (files only) | none | no | `host.ssh_wait`: the change that waits |
| `sshkeys.list` (exists) | answers also with D1's settings, waiting state, refusals | no | `host.ssh_keys` |

All: administrator, session only, written to the activity log before they run. **No API token, no MCP, no webhook.** `pinned.go`, the pin tests and `held.go` are extended. No agent message changes and no migration: the state is root's files.

"Use the server's own setting (now: on)" cannot be read from `sshd -T` while our file is in force: it is worked out from the files without ours, or says "unknown".

Steps shown: `saving`, `applying`, `verifying` (0050's words).

### D7 — The way out

- `sudo serverdock ssh reset`: stop the timer, remove the drop-in, `.old`, `pending/` and `last.json`, reload, start what had been running, write `/etc/serverdock/ssh.off`. Only `sudo serverdock ssh enable` removes that marker. From the provider's console.
- Without ServerDock: `sudo rm /etc/ssh/sshd_config.d/00-serverdock.conf && sudo systemctl try-reload-or-restart ssh`. The dialog shows it **before** the change, with a copy button, and says that a change that waits must be ended first (`sudo serverdock ssh reset`), or the timer writes the file again.
- **Uninstall** removes the drop-in, `.old`, units and folder, reloads, and says "Password sign-in follows the server's own setting again".
- **Upgrade** changes nothing. **Downgrade:** the settings stay as they are, but an older page cannot change them.
- **`host-jobs disable`** stops the buttons; SSH stays as set. It says so.
- While a change waits, key changes, server updates, upgrade, self-update and uninstall are refused (`HostChangeArmed`).

## The approved screen: what cannot be true

| On the screen | Fact | Smallest change |
|---|---|---|
| Keep bar of 60 seconds | Too short to test SSH (D4) | 3 minutes |
| Keep can be pressed at once | It would prove nothing | D4's sign or tick |
| "Nobody can sign in as root. Sign in as … and use sudo" | Only if that account has a usable key and `sudo` | Names a real account, or the button is off with the reason |
| "Turn password sign-in on" | ServerDock only takes its own line away | "Use the server's own setting (now: on)" |
| Card "Block addresses" with fail2ban and CrowdSec | Not built (C5) | **Remove the card** |
| Failed sign-ins as a plain number | The journal may be unreadable, cut or short | Unknown, "more than", "since" |
| (nothing) | A `Match` block, console marker, failed return | One notice with the fact and the way out |

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | Lock-out | D2, the way back, D7 | A person who ticks "I did not test SSH" and has no console |
| T2 | Stolen browser session | Code, administrator, alert on each change | Within 5 minutes of a code it can go back to the server's own setting |
| T3 | Taken-over panel | Two settings with fixed values; the panel can never write "yes" | It can press Keep. It is already root through Docker |
| T4 | False log lines from the network or a local user | The journal's own marks, parsed from the end, text only | An attacker can raise the count |
| T5 | A password typed as a name | Never shown, stored or sent | It is in the server's own journal, as always; the log page shows it to administrators |
| T6 | An account stops its own key check or plants links | As 0049 D8 | — |

`docs/security.md` gets T1, T2 and the late alert in plain words.

## Footprint

Idle: nothing. One transient timer only while a change waits; one conditional oneshot unit at boot. A page view: one root read as today (about 8 MB, 0.05 s in 0049) and one journal read. Its time on a server under attack is **to be proven (S1)**. Program at most +25 KB gzip, page at most +4 KB. The slim agent gets nothing. The daily read is added to "Background work" in `docs/architecture.md`.

## C5 — fail2ban and CrowdSec: not built now

No button, card or package for them is part of v0.5.0. Before either gets a plan, this must be measured on a 1 GB server with Docker and two apps running, on Ubuntu 24.04 and Debian 13: RSS and CPU when idle and under a real flood of failed sign-ins, for fail2ban and for CrowdSec **with** its firewall bouncer; `MemAvailable` before and after; disk use after a week; what happens when a `MemoryMax=` limit is reached (does blocking stop, and does anybody notice?); whether their rules live beside `inet serverdock` and Docker 29's; whether fail2ban reads the journal where no `auth.log` exists; whether an allow-list keeps the administrator's own address from being blocked. Known today: about 35 to 40 MB for fail2ban (reports only, not measured), and CrowdSec's own minimum of 100 MB RAM and 1 GB disk, which is more than the whole panel's budget of 80 MB. fail2ban comes first, CrowdSec only if fail2ban is not enough, each with its own plan and release (0015 D16). With passwords off, the gain is mostly a quieter log.

## Steps

| Step | Content | Proof |
|---|---|---|
| **S1a** (S) | Ships alone: `kbdinteractiveauthentication` in `ParseSSHD` and `passwordLogin` ("off" only when both are off; not reported is unknown); daemon options also from full unit files | "Off" never while PAM asks |
| **S1b** (S) | `ssh.signins` | Names with false addresses; 20,000 lines timed |
| **S2** (S) | Settings to file, refusals of D2 | Golden files; each refusal from fixtures |
| **S3** (M) | Apply, Keep, back, units, lock, both folders in `HostChangeArmed`, the four refusals (upgrade, uninstall, self-update, root helper). **After 0050 S3**; the approach is copied from it. The system-container scenario is written first | Every row of D3's table on real systemd, with a kill at each step |
| **S4** (S) | `ssh reset`, `ssh enable`, marker, uninstall | D7 tested, also with ServerDock stopped |
| **S5** (S) | Actions, pins, alerts, activity entries | Token, MCP and member refused; one alert per episode |
| **S6** (M) | The page and Keep bar | Table above; keyboard, 390 px, dark mode; the countdown is announced sparingly |
| **S7** (S) | Guide with pictures, website, Guide link, `docs/security.md`, ADR (next free number) that amends 0019 point 4 and 0015 D14/D15; sizes | Guide rule met |
| **S8** (S) | Real servers | The list below |

S3 is the risky one: `security` and `systems` see it before it is merged, with the units' text and the results of the boot tests.

## Tests

- **Real sshd and systemd, in the existing containers (Ubuntu 22.04, 24.04, 26.04, Debian 12, 13):** before the change a password works; after it, password and keyboard-interactive are refused and a key works; after going back the password works again. SSH started as a service and by its socket. An open session lives through both. After **every** path SSH answers: timer, Go back, Keep, Keep in the last second, a full disk, a restart of the container during the wait, `reset`, a drop-in that breaks SSH.
- **Boot order:** `systemd-analyze verify` finds no cycle; no "ordering cycle" in the journal of a boot; SSH reachable after a restart with and without a waiting change, service and socket.
- **`without-password`:** "root with keys only" is accepted on each system.
- **cloud-init's file** with `PasswordAuthentication yes` loses to ours; a value above the `Include` line is refused before any reload.
- **Lock-out:** no key; key file with wrong rights; `AuthenticationMethods publickey,password`; root off with root only; an account with `sudo` and no password; a file of another program broken during the wait; unloaded port change; SSH that dies at the reload.
- **Old settings never come back:** password off kept, the file removed by hand, another change that goes back.
- **Together with the firewall:** each change is refused while the other waits.
- **Fuzz:** `sshd -T`, journal lines, pending files.

**Only a person can test:** a real cloud server with its provider's console; a real sign-in within 3 minutes with a passphrase or hardware key; whether the Keep text is understood.

## As built: choices and differences

- **Way back:** plan 0050's approach is copied (its own timer and boot units, a quick job under its own lock, `HostChangeArmed` over both pending files). Nothing of its packages is used.
- **No settings file:** the drop-in is the only saved setting. After a change goes back, a drop-in with only its two comment lines stays.
- **The overdue rule** (a change past its time with no timer) runs for SSH, from the next job or page view.
- **Keys card:** the page lists accounts and keys and links to the server's settings, where keys are added and removed.
- **Failure lines** are written by `sshd-session` on Debian 13 and Ubuntu 26.04 (checked in containers); all three program names are read.
- **`sshd.service`** on Debian and Ubuntu is a link to the packaged `ssh.service`: a link into the packaged unit folders is an alias and does not make the answer unknown.

- **Socket activation (found in the containers):** sshd of Debian 12 and 13 exits on a reload while `ssh.socket` holds the port. With `ssh.socket` active, ServerDock and its units restart `ssh.service` after `sshd -t` instead of reloading it, and health means the socket is active and SSH answers.
- **Found in the containers:** going back from the job held the lock the restore unit takes, so the open unit ran instead. Fixed; the lock is released first, and SSH is started plainly if it is still down.

## Code review changes, and where they are solved

| Review change | Where |
|---|---|
| Security 1, `ssh reset` ends with SSH running or says it is not | `sshprotectunits.go` `reset`/`bringUp`; `TestSSHResetEndsWithSSHRunning` |
| Security 2 / systems 8, "keys" never loosens | `sshRefusal`; `TestSSHNeverLoosensTheServersOwn` |
| Security 3, "Off" from sshd alone | `acceptsPasswords`, `SSHInfo.AcceptsPasswords`; `TestSSHAcceptsPasswords` |
| Security 4, other sshd and grouped options | `otherSSHServer`, `setsOptions`; `TestSSHAnotherServer`, `TestSSHGroupedOptions` |
| Security 5, a sign-in from here is no proof | `fromhere.go`, `newSignIns`; `TestSSHSignInFromThisServer` |
| Security 6, the dialog's warnings | `SSHProtection.Provers`, `shield/ssh`; `TestSSHProtectionListsWhoPassed`, the page's spec |
| Security 7 / systems 1, words when going back fails | `goBack`, reasons `ssh_back_failed`, `ssh_not_restored`; `TestSSHDiedForGood`, `TestSSHBackFailed` |
| Security 8, address and account | `alerts.go`; `TestSSHGuessedIsNeutralForReadTokens` |
| Systems 2, the timer stays | `goBack`; `TestSSHBackKeepsTheTimer` |
| Systems 3, "kept" is read | `SSHKept`, `last.json` written once before arming; `TestSSHKeptIsWhatTheFilesSay`, `TestSSHKeepBeatsBack`, `TestSSHKeepOnAFullDisk` |
| Systems 4, overdue is reachable | `changeArmed`, `EndOverdue`; `TestSSHOverdueWithoutAPage`, `TestSSHOverdueAskedByThePanel` |
| Systems 5, `reset` lets the lock go | `reset`; `TestSSHResetWhileTheTimerFires`, `TestSSHSetEndsBeforeTheTimer` |
| Systems 6, an SSH turned off stays off | `bringUp`; `TestSSHTurnedOffStaysOff` |
| Systems 7, a failed way back alerts | `judgeNotice`, `CheckSSHWayBack`, `SSHWayFailed`; `TestSSHAlertsTold`, `TestSSHEpisodes` |
| Systems 9, tests | the played systemd answers as the real one; `TestE2EHostSSH` in the workflow; the restarts are `TestHostSSHBoot*` |
| Should: marker under the lock, upgrade asks again, unfinished change, `KillMode`, record size, alert per address and "not judged" | done |

The piece shared with the firewall is built (after its merge):

| Shared | Where |
|---|---|
| One gate, no job is exempt, both past-their-time changes end first | `waitingChange`, `runHostJob`; `TestHostJobsWaitForTheFirewall`, `TestFirewallSetWaitsForSSH` |
| One look for upgrade, install, uninstall; self-update ends an overdue change too | `waitingChange`, `startUpdate`; `TestSelfUpdateEndsAChangeThatIsPastItsTime` |
| No restore while either waits, each said by name | `SSHWaits`; `TestNoRestoreWhileAnSSHChangeWaits`, `TestSSHAndFirewallWaitingAreToldApart` |
| Lock, transient timer, file write | `internal/hostchange` |
| The Keep bar | `KeepBar.svelte`, with `backOnly` for a change that was not finished |

The gate keeps the firewall's own reason when its change waits, not one reason for both, so that the firewall's screens say what they did before.

An alert is closed only on a complete reading: a log that reaches back a day, and a port SSH was seen to listen on.

## Found on Ubuntu 22.04 after the firewall merge

- A reload that kills the daemon kills it again at the way back's own reload, so the undo unit fails although the old files are back and the plain start that follows answers. This is "the old settings are back" (`ssh_died`), not `ssh_not_restored`: the undo unit's failure is cleared when the daemon was dead, SSH answers and the files are as before. `TestSSHReloadThatKills`.
- There `ssh.socket` and `ssh.service` conflict, and the socket starts a daemon for every connection (`Accept=yes`). So a change in socket mode restarts nothing: the container test leaves out the failing restart there, and expects no notice about a file that was not loaded.
- **The start limit (Ubuntu 24.04, and any socket start that restarts the service).** systemd refuses the fifth quick restart of `ssh.service` and then fails `ssh.socket` too (`service-start-limit-hit`): nothing listens until someone runs `reset-failed`. A few changes and ways back within seconds, then an uninstall, closed port 22 in the container. So every restart, in the program and in the units, is preceded by `systemctl reset-failed ssh.service`; it restarts only a unit that runs, so it hides no dead one. `TestSSHRestartsStayUnderTheStartLimit`, and `changes-in-a-row` in the container test.

## Guide

`docs/guides/ssh-protection.md`: make a key, add it, turn passwords off, test in a new window, the way out through the console, what the failed count means and that the alert can be a day late.

## Reviews required

`security` (all), `systems` (D3, D7), `accessibility` (S6), `footprint` (S7), `reviewer`.

## Questions for the maintainer

1. **3 minutes instead of the approved 60 seconds?** Recommended: yes. In 60 seconds many people cannot test SSH and would only tick the box.
2. **Remove the "Block addresses" card until C5 is measured?** Recommended: yes. A card for something that does not exist is a promise.
