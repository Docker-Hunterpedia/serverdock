# Plan 0060 — SSH protection by button (Phase 3C: C3, and a word on C5)

**Status:** DRAFT, for review. Nothing built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), 3C. **Amends:** [plan 0015](0015-abuse-and-host-protection.md) D14 and D15. **Builds on:** [plan 0049](0049-root-helper-and-server-pages.md) (root helper, SSH keys) and [plan 0050](0050-server-firewall.md) (the way back). **Decisions:** [ADR 0054](../decisions/0054-root-helper-for-buttons.md), [ADR 0019](../decisions/0019-abuse-and-host-protection.md). **Screen:** ShieldDock tab SSH protection of the approved mock.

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

`/etc/ssh/sshd_config.d/00-serverdock.conf`, root, 0600. sshd takes the **first** value it finds, so `00-` wins over `50-cloud-init.conf`. Nothing else in `/etc/ssh` is changed. Only these lines can ever be in it:

| Setting | Value | Lines |
|---|---|---|
| Password sign-in | `off` | `PasswordAuthentication no` and `KbdInteractiveAuthentication no` |
| | `own` | none: the server's own setting counts |
| Root sign-in | `keys` | `PermitRootLogin prohibit-password` |
| | `off` | `PermitRootLogin no` |
| | `own` | none |

- Values are chosen from this list. No text from the panel reaches the file.
- `keys` is offered only when root's setting is `yes` now. It never loosens `no`.
- **ServerDock never writes "yes".** Undoing means taking our line away. If the server's own setting is "off", the page says that ServerDock did not turn it off.

### D2 — When a change is refused

| Refusal | When |
|---|---|
| `ssh_unsure` | `sshd -T` fails, or any `Unsure*` reason: `Match`, `AllowUsers` and the like, daemon options, forced commands, revoked keys. The page names the reason and shows what to write by hand |
| `ssh_no_include` | The main file does not include `sshd_config.d` before its own values. Seen by the result (D3, step 4), not guessed |
| `foreign_file` (exists) | A `00-serverdock.conf` that is not ours, or a link |
| `ssh_no_key` | Password off, and no account that can sign in has a usable key |
| `ssh_root_only` | Root off, and no other account has a usable key and is in the `sudo` group |
| `ssh_methods` | `PubkeyAuthentication no`, or `AuthenticationMethods` that need a password |
| `change_waiting` | An SSH or a firewall change waits. Both jobs look at both folders |
| `ssh_console_off` | The marker of D7 exists |

**A usable key is not a key the person has.** The dialog lists the accounts and key names and asks to check that one of them is on this person's computer. For root off it adds: "ServerDock does not check that this account's `sudo` works."

The dialog also names accounts that signed in **with a password** in the journal's last 30 days, because they lose their way in. An empty list says how far back the journal goes.

### D3 — Apply with a way back

Folder `/var/lib/serverdock-host/ssh/` (root:serverdock, 0750, files 0640), written as plan 0050 D4 does: `active.conf` (the confirmed file; with nothing set it holds only our header, which sshd accepts), `settings.json`, and `pending/` while a change waits. The lock is `/run/serverdock-ssh.lock`, 0600 root.

1. Refusals of D2. Make `/run/sshd` if missing (0049). `sshd -t` must pass **before** anything changes. Write `active.conf` if there is none, then `pending/`.
2. Arm the timer, as plan 0050 D5 step 2, with `AccuracySec=100ms`. If it cannot be armed: remove `pending/`, change nothing.
3. Write the new drop-in (temporary name without `.conf`, then rename).
4. `sshd -t`, then `sshd -T` must show **exactly** the wanted values. Otherwise put the old file back, stop the timer, and report the refusal. SSH was never reloaded.
5. `systemctl try-reload-or-restart ssh.service`. It reloads a running SSH and does nothing when SSH is started by its socket and not running. **SSH is never stopped.** Open sessions stay.
6. Save the load time on `CLOCK_MONOTONIC`. The job ends as "applied and waiting", not "done".

Removing a limit (`own`) cannot lock anybody out, so it takes effect at once, without a wait. It raises the alert "protection weakened".

**The way back runs no ServerDock program:**

```
# serverdock-ssh-restore.service: oneshot, UMask=0077, enabled for boot
ConditionPathExists=/var/lib/serverdock-host/ssh/pending
Before=ssh.service ssh.socket
ExecStart=… flock, cp active.conf to a temporary name
ExecStart=… flock, mv -T onto 00-serverdock.conf
ExecStartPost=-… flock, rm -rf pending

# serverdock-ssh-undo.service: oneshot, started by the timer
Requires= and After=serverdock-ssh-restore.service
ExecStart=/usr/bin/systemctl try-reload-or-restart ssh.service
```

Two units, because a boot unit that runs before SSH must not wait for a job of SSH. The exact text is settled in S3.

| During the wait | Result |
|---|---|
| Nobody presses Keep | The timer puts the old file back and reloads |
| ServerDock crashes, stops or updates | The same; the timer is systemd's |
| The helper is killed before / after arming | Nothing changed / the timer goes back |
| The server restarts | The boot unit puts the old file back before SSH starts |
| Going back fails (full disk, somebody broke another SSH file) | The unit stays failed. Page and alert: "The old SSH settings could not be put back", with D7's command |

### D4 — What Keep proves, and what not

**Does the automatic return work for SSH? Yes, as a return.** Root restores a file and reloads; that needs no browser. What cannot be automatic is the **proof**. The browser reaches the panel whatever SSH does.

So Keep is active only after one of these:

1. **ServerDock saw a new sign-in with a key.** The page looks in the journal (D5) for `Accepted publickey` from sshd itself, in this boot, later than the load time. With root off, it must be an account other than root. The page says: "A sign-in with a key was seen at 14:02, account deploy, from 198.51.100.7. Was that you?" It is a sign, not proof: it may be another person or a backup script.
2. **A tick:** "I did not test SSH. If it does not work, I can get in through my provider's console." The activity log keeps which of the two it was.

Always shown: "Your browser cannot prove that SSH still works. Sign in with a key in a **new** window before you press Keep." A second window that shares the first connection (`ControlMaster`) makes no new sign-in, and the guide says so.

Keep is taken only from the session that applied the change; Go back from any administrator; both go to the helper in the request, and Keep twice is harmless (all as plan 0050 D5).

**The time is 3 minutes, not 60 seconds.** Opening a terminal, unlocking a key and signing in takes longer than a page reload. Nothing else is at risk meanwhile. The countdown reads files; it does not ask root. The journal is read when the page is told "I have signed in", at most every 5 seconds.

### D5 — Failed sign-ins

A new read `ssh.signins` in `readTable`. It runs as `serverdock-journal`, **without root**, with `readKeyUses`'s rule: only lines the journal itself marks as root's `sshd` or `sshd-session`. Last 24 hours, at most 20,000 lines, 5 seconds.

- **Counted: connections, not lines.** One attempt writes several lines, so lines are joined by address and port. A connection that ended in `Accepted` is not a failure.
- **The name in a line is typed by a stranger** and can contain "from 192.0.2.1 port 22". The address is taken from the fixed **end** of the line. Tested with such names.
- **Names of failed sign-ins are never shown, stored or sent.** People type passwords there by mistake.
- The page shows the count and the ten most frequent addresses. Limit reached: "more than …". Journal not readable, or younger than 24 hours: "unknown" or "since …". Never 0.
- Nothing is stored except the open episode.

**Alerts**, looked at in the daily housekeeping run and at each page view, with no process that watches:

| Episode | When | Kind |
|---|---|---|
| `ssh_guessed` | An address with 10 or more failures then signs in **with a password** | Loud |
| `ssh_failed` | Password sign-in is on or unknown, and over 500 failed connections in 24 hours | Quiet, with "Turn password sign-in off" |

With passwords off there is no alert for failures: every public server gets them, and they lead nowhere. **The page and guide say that this alert can come up to a day late.** The mock promises no instant alert, and none is claimed. An episode closes at a later look, not after an hour.

### D6 — Jobs and actions

| Job | Values | Code from the last 5 minutes | Action |
|---|---|---|---|
| `ssh.set`, a `host_job`, recorded | `password`: off/own; `root`: keys/off/own; the digest of the settings seen | **yes** | `host.ssh_set` |
| `ssh.keep`, `ssh.back` | the change's id; for Keep which of D4's two | no | `host.ssh_keep`, `host.ssh_back` |
| `ssh.signins` (read helper) | none | no | `host.ssh_signins` |
| `sshkeys.list` (exists) | answers also with D1's settings, waiting state, refusals | no | `host.ssh_keys` |

All: administrator, session only, written to the activity log before they run. **No API token, no MCP, no webhook.** `pinned.go`, the pin tests and `held.go` are extended. No agent message changes and no migration: the state is root's files.

Steps shown: `saving`, `applying`, `verifying` (0050's words).

### D7 — The way out

- `sudo serverdock ssh reset`: stop the timer, remove the drop-in and `pending/`, reload, write `/etc/serverdock/ssh.off`. Only `sudo serverdock ssh enable` removes that marker. From the provider's console.
- Without ServerDock: `sudo rm /etc/ssh/sshd_config.d/00-serverdock.conf && sudo systemctl reload ssh`. The dialog shows it **before** the change, with a copy button.
- **Uninstall** removes the drop-in, units and folder, reloads, and says "Password sign-in follows the server's own setting again".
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
| **S1** (S) | `kbdinteractiveauthentication` in `ParseSSHD` and `passwordLogin`; `ssh.signins` | "Off" never while PAM asks; names with false addresses; 20,000 lines timed on 1 GB. The first part can ship alone as a fix |
| **S2** (S) | Settings to file, refusals of D2 | Golden files; each refusal from fixtures |
| **S3** (M) | Apply, Keep, back, units, lock, both folders in `HostChangeArmed` | Every row of D3's table on real systemd, with a kill at each step |
| **S4** (S) | `ssh reset`, `ssh enable`, marker, uninstall | D7 tested, also with ServerDock stopped |
| **S5** (S) | Actions, pins, alerts, activity entries | Token, MCP and member refused; one alert per episode |
| **S6** (M) | The page and Keep bar | Table above; keyboard, 390 px, dark mode; the countdown is announced sparingly |
| **S7** (S) | Guide with pictures, website, Guide link, `docs/security.md`, ADR (next free number) that amends 0019 point 4 and 0015 D14/D15; sizes | Guide rule met |
| **S8** (S) | Real servers | The list below |

S3 is the risky one: `security` and `systems` see it before S5 starts.

## Tests

- **Real sshd, in the existing containers (Ubuntu 22.04, 24.04, 26.04, Debian 12, 13):** before the change a password works; after it, password and keyboard-interactive are refused and a key works; after going back the password works again. SSH started as a service and by its socket. An open session lives through both. **To be proven (S3):** the reload under socket start, and that `/run/sshd` is always there.
- **cloud-init's file** with `PasswordAuthentication yes` loses to ours; a value above the `Include` line is refused before any reload.
- **Lock-out:** no key; key file with wrong rights; `AuthenticationMethods publickey,password`; root off with root only; broken file of another program before and during the wait; full disk; restart during the wait; the timer against Keep in the last second.
- **Together with the firewall:** each change is refused while the other waits.
- **Fuzz:** `sshd -T`, journal lines, pending files.

**Only a person can test:** a real cloud server with its provider's console; a real sign-in within 3 minutes with a passphrase or hardware key; whether the Keep text is understood.

## Guide

`docs/guides/ssh-protection.md`: make a key, add it, turn passwords off, test in a new window, the way out through the console, what the failed count means and that the alert can be a day late.

## Reviews required

`security` (all), `systems` (D3, D7), `accessibility` (S6), `footprint` (S7), `reviewer`.

## Questions for the maintainer

1. **3 minutes instead of the approved 60 seconds?** Recommended: yes. In 60 seconds many people cannot test SSH and would only tick the box.
2. **Remove the "Block addresses" card until C5 is measured?** Recommended: yes. A card for something that does not exist is a promise.
