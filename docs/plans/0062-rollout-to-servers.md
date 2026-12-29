# Plan 0062 — Updating several servers, and the root helper on connected servers (Phase 3D: D1)

**Status:** DRAFT, for review. Nothing built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), part 3D, D1. **Builds on:** [plan 0049](0049-root-helper-and-server-pages.md) (its D14 is done here), [ADR 0054](../decisions/0054-root-helper-for-buttons.md), ADR 0028.

"To be proven (Sn)" marks a fact nobody has checked yet, with the step that checks it. No test, build or measurement was run for this plan.

## Goal

1. An administrator updates the system packages of several servers with one plan: one server first, then a few at a time, the panel's own server last and alone. It stops at the first failure.
2. The root helper of plan 0049 reaches connected servers, so the pages Updates, Restart, Services and Logs work there too.

**Exit (plan 0048):** three servers in one rollout, one fails, the ones not started stay as they were, and the page says which.

## Out of scope

- Updating ServerDock or its agents. That exists (plan 0032) and stays.
- Repeating rollouts. A plan runs once. Automatic security updates (plan 0049) cover the regular case.
- Going back to older packages. apt has no safe way.
- New releases of the operating system (`do-release-upgrade`).
- On connected servers: SSH keys, terminal, firewall, backup folders, repair, adoption (plan 0065).
- Systems without apt. Such a server cannot be chosen.

Plan 0063 (uptime) and D5 of plan 0064 do not need this plan.

## What exists

| Part | Where | Used for |
|---|---|---|
| Typed root jobs and reads | `internal/hostjob`: `protocol.go`, `table.go` (`jobTable`, `readTable`), `client.go` `Call`, `service.go` (`RunJob`, `Decide`, `SettleInterrupted`) | Same protocol, same tables |
| Root's side of them | `cmd/serverdock/hostjob*.go`, `hostread.go`, `hostlogs.go` (package `main`) | Must move, so a second program can use it (D2) |
| Root's record of the last 20 jobs | `/var/lib/serverdock-host/jobs/last.json`, with request id and boot id | Outcome after a lost line or a restart |
| Updating the panel's own server | `internal/hostupdate`, `cmd/serverdock/hostupdate.go` (`guard`, `refreshAllowed`, `run`) | Rules for apt, dpkg and restarts |
| Agent install, root-only settings | `internal/agentcmd/installunit.go`; `/etc/serverdock-agent/` belongs to root | Where root's choice is kept |
| Root opt-ins on a connected server | `builder on`, `--docker-page own\|view\|clean` | The model for D3 |
| Signed agent releases | `internal/release/agentmanifest.go` (`ParseAgentManifest` allows two names only) | D2 needs a manifest of its own |
| Capabilities, pinned ops | `internal/agent/serverinfo.go`, `protocol.go` (`EnrolledOK`), `enrolled_test.go` | D4 |
| Leases, "server is upgrading" | `internal/deploy/serverops.go` (`TryExclusive`, `MarkUpgrading`, `Transient`) | D8 |
| Jobs with a start time | `internal/jobs` (`EnqueueSystem`, `run_after`, `MaxWorkers = 2`) | D7: no new timer |
| A daily window with a time zone | `internal/autoupdate/window.go` (`Window`, tested over clock changes) | D9 |

## What the trust looks like today

The agent assumes that the hub may be taken over. It refuses folders of the server, published ports and foreign networks. **So a taken-over panel is not root on a connected server today.** A root helper there adds power that the panel does not have now. This plan therefore gives a connected server a shorter list of jobs, and only after its own root agreed.

## Design

### D1 — One helper, two homes

The panel's own server keeps the helper of plan 0049. A connected server gets the same job code in a small program of its own, `serverdock-host`. Both are started by a socket, do one thing and end. Neither uses memory while idle.

It is not part of the slim agent: that has about 0.2 MB left under its ceiling (ADR 0042), and the agent's program folder can be written by the agent. A program that root runs must not live there.

### D2 — The program on a connected server

- Path: `/usr/local/lib/serverdock-host/serverdock-host`, owner root, mode 0755. The folder is root's.
- The root side moves out of `cmd/serverdock` into `internal/hostroot`, without a change of behaviour. `cmd/serverdock` and the new `cmd/serverdock-host` call it. A test checks that `serverdock-host` does not import the deploy, store, proxy or web packages.
- Sockets `/run/serverdock-host-read.sock` and `/run/serverdock-host-job.sock`, as in plan 0049. The accepted caller is `serverdock-agent` (`SO_PEERCRED`). The agent's unit already allows Unix sockets.
- **Own signed manifest**, `serverdock-host-release.txt`. Older parsers refuse names they do not know, so the agent's manifest cannot be extended.
- **Updating itself:** the job `helper.update` takes no values. Root fetches the release from the address in root's own settings, checks the signature with root's keys and never goes below the last version. No address, version or bytes come from the hub. The old program is kept and comes back if the new one does not answer `ping`.
- Size: to be proven (S2). Aim: 2.5 MB gzip at most, on disk only.

### D3 — Root on that server chooses, in two levels

`serverdock-agent host on [--level updates|care]`, `host off`, `host status`. The choice is written to `/etc/serverdock-agent/host-level`, which only root can write. The hub can ask for the level and never change it.

| Level | Jobs | Reads |
|---|---|---|
| `updates` | `updates.check`, `updates.install`, `server.restart`, `helper.update` | `ping`, `services`, `updates` |
| `care` | also `unit.start/stop/restart`, `disk.clean`, `timezone.set`, `swap.make/remove`, `autoupdates.set` | also `journal`, `settings` |

- The root side checks the level on every request. The agent's check is only for a good message.
- `Protected` and `Important` units (`internal/hostjob/units.go`) stay as they are. `serverdock-agent.service` is added to the protected ones.
- `host off` writes a marker that a later agent update respects, as in plan 0049.
- **New servers:** the "Add a server" command carries `--host updates`. The dialog says what that allows and has a choice "No root jobs".
- **Existing servers:** nothing changes by itself. The page shows the one command to run as root.

### D4 — Through the agent

Three new ops, `EnrolledOK`, capability `hostjob/1`:

| Op | Does | Limits |
|---|---|---|
| `host_job` | Sends one typed request to the job socket. Returns as soon as root has accepted it and written its record | 16 KiB in, 30 s |
| `host_read` | One typed read | The limits of plan 0049 |
| `host_record` | The record of one request id: running, done, failed, reason, boot id, and the last output lines | 64 KiB, 30 s |

- The agent only passes on what `hostjob.Request` can parse. It holds no state.
- The helper goes on when the caller leaves. The answer is always read from root's record by request id, never from the open line.
- A second `host_job` with the same id starts nothing. It returns the record.
- `MaxCaps` is 32 and about 20 are used, so no change is needed.

### D5 — The new typed jobs

- **`updates.check`**: refreshes the lists, at most once in 5 minutes, and returns the packages, a hash of the list, and whether a restart is needed.
- **`updates.install`** `{list_hash, docker: yes|no}`: root compares the hash first, as `internal/hostupdate` does. Another list: refused, `list_changed`.
- **`server.restart`** `{reason: updates|asked}`: ADR 0028's rules, held by root: not within 10 minutes of the last start, at most 3 in 24 hours, not while dpkg is busy.

The panel's own server gets the same three jobs, so a rollout has one code path. The path units of ADR 0028 stay for the page "Updates" of the panel's server, unchanged. Both take the same lock (`lockFile`, `lockDpkg`).

**Docker is left out** by a preferences file that root writes to `/run` for this one run and adds to the server's own preferences. No `apt-mark hold`: a hold left behind after a cut would block security updates silently. To be proven on every supported system (S1): the server's own pins still count, and nothing else is held back.

### D6 — What the plan promises about packages

Lists differ between servers and change with time, and Ubuntu gives some updates to a part of the servers first. So the plan does not promise a list. Each server is checked right before its turn and installs what that check found. The dialog says: "Each server installs what is waiting for it when its turn comes." The number shown while planning is marked with the time of its check.

### D7 — How a rollout runs

A state in the database, moved on by a short system job `rollout`. It looks, does one small thing, and queues itself again with `run_after`: after 15 s while a server is under way, at the start of the window while it waits. There is no new timer and no worker is held (there are two).

Per server: `waiting → checking → updating → restarting → verifying → done`, or `failed`, or `not_started`.

1. **Order:** the chosen first server alone. Then groups of 1 to 3. The panel's own server last and alone, always.
2. **First failure:** no further server starts. Those already started finish. The rollout becomes `stopped`, and the page names three groups: done, failed, not started.
3. **Then a person chooses:** "Try this server again", "Continue without it", or "End the plan".
4. **"Stop after this one"** works at any time and is the same stop without a failure.
5. A restart of ServerDock loses nothing: the state and the request ids are in the database, and root's record says what happened.
6. The panel's own server: the state `restarting` and the old boot id are written before the request. After the start, `SettleInterrupted` compares the boot id and the job goes on.

One rollout at a time. While one is open, the pages "Updates" and "Restart" of its servers point to it.

### D8 — A server's turn

1. **Ask for the server alone:** `TryExclusive`. A running deploy, backup or move is waited for. After 30 minutes: failed, "The server was busy. Nothing was changed."
2. **Mark it:** new deploys there wait with "This server is being updated" (as `MarkUpgrading`).
3. **Take a snapshot:** running containers, failed units, boot id.
4. **Check, install, restart** only if it is needed and the plan allows it.
5. **Verify, for up to 5 minutes:**
   - the agent answers with a new session (panel's server: ServerDock answers);
   - after a restart, the boot id is another one;
   - every container that ran before runs, and no unit failed that had not failed before;
   - if plan 0063 is built: uptime checks that point to this server and were up before are up. A check that was down before does not count. Without 0063 this line is not shown.
6. **Release the server**, also after a failure.

If the server needs a restart and the plan does not allow one, it ends as `done` with "Restart still needed".

### D9 — The window

`autoupdate.Window` for one or more week days. "To" before "from" crosses midnight, and the page says so. No server **starts** after the end. One that has started finishes. The rest wait for the next window. After 14 days without an end the plan stops with an alert, so a forgotten plan never surprises anybody.

### D10 — Pages of a connected server

Updates, Restart, Services and Logs read through D4. For each: the level is missing (the command), the agent is too old (update it), or the server is offline (since when). Nothing is shown from an old answer without its time. The journal passes the panel's `journalHider` before anybody sees it.

## Data model

Migration: next free number.

- `rollouts`: id, state, batch size, may_restart, with_docker, days, window start/end/zone, actor, created, ended, end reason.
- `rollout_servers`: rollout, server (empty: the panel's own), position, state, reason code, request id, boot id before, snapshot (JSON, at most 64 KiB), found count, times. Unique (rollout, server).
- `rollout_lines`: the output, at most 256 KiB per server. The last 20 rollouts are kept.

A server that is removed while it waits becomes `not_started` with the reason "removed".

## Actions

| Action | Who |
|---|---|
| `rollouts.list`, `rollouts.get` | Administrator, session or read token. Without output |
| `rollouts.log` | Administrator, session only |
| `rollouts.plan` (reads: who can be chosen, and why not) | Administrator, session only |
| `rollouts.start` | Administrator, session only, a fresh code |
| `rollouts.stop` | Administrator, session only. No code: stopping must be quick |
| `rollouts.retry`, `rollouts.continue` | Administrator, session only, a fresh code |
| `host.*` with a server | As in plan 0049 |

No API token, webhook or MCP client can start, continue or stop one. Before each server starts, the person's account is checked again: removed or no longer an administrator means the rollout stops. Every start of a server is a line in the audit log. All are added to `internal/actions/pinned.go`.

## The approved screen: what cannot be true

Mock: `routes/(shell)/preview/fleet`.

| The mock says | True is |
|---|---|
| A list of packages as if fixed | D6: what is waiting at that time |
| Any server can be ticked | Offline, agent too old, no helper, or no apt: shown, not choosable, with the reason |
| "Uptime checks are green" always | Only with plan 0063 and a check that points there |
| "Docker is not updated, so apps keep running unless their server restarts" | True only if D5 is proven. Some updates (for example of containerd from the distribution) belong to Docker too and are left out with it |
| "Not touched" | "Not started". Its package lists may have been refreshed |
| "Its services run" | "What ran before runs again". A service that was broken before is not counted |

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | A taken-over panel uses the helper on all servers | Typed jobs only, level set by that root, no values that name a file, address or command | It can install waiting updates and restart each server 3 times a day. With `care` it can also stop services that are not protected, and read the logs. The guide and the install dialog say so |
| T2 | A taken-over agent (the edge kind faces the internet) | The same list: the caller is checked, but it is the agent | The same as T1, for one server |
| T3 | A false helper program | Root's folder, signature, version floor, address from root's settings | Whoever holds the release key |
| T4 | Package output tells secrets or carries control characters | Cleaned and cut as in plan 0049, administrators only, never in alerts, MCP or webhooks | A package script may print anything |
| T5 | A lying server says "done" | Checks use what the panel sees itself where it can (new session, containers) | A taken-over server can always lie about itself |
| T6 | A bad package breaks every server | One server first, small groups, stop at the first failure | The first server |

## Failure modes

| What happens | What the user sees |
|---|---|
| The line drops during an install | "Updating. The connection was lost at 02:14." The record is read when it is back |
| The server does not come back in 15 minutes | Failed: "It restarted and has not answered since 02:20." No other server starts |
| dpkg is broken or asks something | Failed, with the last lines and the command to run by hand |
| The panel stops in the middle | After its start the plan goes on |
| The panel's own server does not come back | Nobody can be told by the panel. The page says this before the start |
| The disk has less than 1 GB free | Not started, with that reason |
| No record for a request id | "It is not known if this ran." Failed, never tried again by itself |

## Footprint

- Panel, idle: 0 timers, 0 goroutines, 0 MB. While a rollout runs: one short job each 15 s.
- Agent: three handlers. Slim agent: at most 40 KB gzip more. It must stay under 4.45 MB (S3).
- `serverdock-host`: 0 MB idle; two sockets held by systemd. Peak while it runs: to be proven (S2), aim under 20 MB beside apt.
- The panel's program: at most 0.3 MB more.

## Steps

| Step | Content | Done when |
|---|---|---|
| **S1** (M) | Proof first: `updates.*` and `server.restart` on the panel's server, with Docker left out | On each supported system in CI: Docker keeps its version, an own pin still counts, a cut in the middle leaves no hold |
| **S2** (M) | `internal/hostroot`, `cmd/serverdock-host`, import test, size | All tests of plan 0049 pass unchanged. Size and peak memory written down |
| **S3** (M) | Ops `host_job`, `host_read`, `host_record`, capability | Pinned test updated. Same id twice runs once. A cut line settles by the record |
| **S4** (M) | `host on/off/status`, units, levels, uninstall | Each job is refused at the wrong level by root itself. `off` leaves nothing |
| **S5** (M) | Signed manifest, `helper.update`, the release job | Wrong signature, older version and a broken new program are all refused or undone |
| **S6** (S) | Pages of D10 on connected servers | Works on a real second server |
| **S7** (M) | Tables and the state machine with a fake helper | Every row of "Failure modes" as a test. A stop of the panel in each state goes on correctly |
| **S8** (S) | Window, days, 14 day end | Clock change tests |
| **S9** (M) | Verify after an update, exclusive use, the panel's own server last | A container that stays down fails the server |
| **S10** (M) | The screens | Accessibility review; no state is told by colour alone |
| **S11** (S) | Guides with pictures, links, footprint run | Exit test of the goal |

S1 to S5 come first. S6 and S7 can then go side by side.

## Tests

- **Unit:** state machine (table and random order), window, levels, request parsing (fuzz), choice of servers with reasons.
- **Integration (CI, systemd in a VM or container):** three servers, one with a package that fails; a cut line; a helper that ends in the middle; the panel killed in every state.
- **By hand on a 1 GB test server:** install and restart beside three running apps, memory written down. Never on a live server.

## Guide

"Updating several servers" (`docs/guides/`, `site/src/data/guides.ts`, pictures, a Guide link on the page). The guide "Connecting a server" gets the two levels and what each lets the panel do. In the same PR.

## Reviews required

Security (S3, S4, S5: new power on connected servers), systems (S7, S9), footprint (S2, S3, S11), accessibility (S10). An ADR for "a shorter root helper on connected servers, agreed by their root" is written with S4.

## Only a person can test

- A rollout over real servers of different providers, with a real restart.
- A real failure of the panel's own server at the end.
- Whether the words of the two levels are understood.

## Questions for the maintainer

1. **Which level does a newly added server get?** Recommended, and planned: `updates`, with the choice "No root jobs" in the dialog. `care` only by an own choice, because it lets the panel stop services there.
2. **May a rollout continue by itself after a failure?** Recommended, and planned: no. A person decides.
