# Plan 0062 — Updating several servers, and the root helper on connected servers (Phase 3D: D1)

**Status:** DRAFT, for review (second version: both reviews are worked in, see "Review changes"). Nothing built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), part 3D, D1. **Builds on:** [plan 0049](0049-root-helper-and-server-pages.md) (its D14 is done here), [ADR 0054](../decisions/0054-root-helper-for-buttons.md), ADR 0028.

"To be proven (Sn)" marks a fact nobody has checked yet, with the step that checks it. No test, build or measurement was run for this plan.

## Goal

1. The root helper of plan 0049 reaches connected servers, so the pages Services, Logs, Updates and Restart work there too.
2. An administrator updates the system packages of several servers with one plan: one server first, then a few at a time, the panel's own server last and alone. It stops at the first failure.

**Exit (plan 0048):** three servers in one rollout, one fails, the ones not started stay as they were, and the page says which.

## Out of scope

- Updating ServerDock or its agents. That exists (plan 0032) and stays.
- Repeating rollouts. A plan runs once. Automatic security updates (plan 0049) cover the regular case.
- Going back to older packages, and new releases of the operating system.
- On connected servers: SSH keys, terminal, firewall, backup folders, repair, adoption (plan 0065).
- Systems without apt. Such a server cannot be chosen.

Plan 0063 (uptime) and part A of plan 0064 do not need this plan.

## What exists

| Part | Where | Used for |
|---|---|---|
| Typed root jobs and reads | `internal/hostjob`: `protocol.go`, `table.go`, `record.go` (`Writer`, `Decide`), `client.go`, `units.go` | Same protocol, after the split of D1 |
| The panel's side, in the same package | `service.go`, `actions.go`, `accessactions.go`, `check.go`; they import `internal/jobs` and `internal/actions`, and so SQLite. `access.go` imports `golang.org/x/crypto/ssh`, which the slim agent may not link | Split off (D1) |
| Root's side | `cmd/serverdock/hostjob*.go`, `hostread.go`, `hostlogs.go` (package `main`); `hostJobEnv` hangs on `installEnv`, the whole installer | Moves (D1) |
| Root's record of the last 20 jobs | `/var/lib/serverdock-host/jobs/last.json`, at most 64 KiB: state, reason, times. **Not** the output and not the data | D5 adds a result file |
| Updating the panel's own server | `cmd/serverdock/hostupdate.go` (`guard`, `run`, `end`), `updates/status.json` | The one implementation of D7 |
| Agent install | `internal/agentcmd/install.go`: `docker-page` is kept only for the same `ca-fingerprint`; root's settings in `/etc/serverdock-agent/agent.env` | The model for D4 |
| Signed agent releases | `internal/release/agentmanifest.go`; its parser refuses names it does not know | D3 needs a manifest of its own |
| Pinned ops and imports | `internal/agent/enrolled_test.go`, `cmd/serverdock-agent/deps_test.go` (`TestSlimAgentDeps`) | D1, D5 |
| Leases | `internal/deploy/serverops.go` (`For`, `ForRead`, `ForSync`, `InUse`) | D8 |
| Jobs held back by the database | `internal/jobs/held.go` (`notHeldSQL`, used in `Pick`) | The model for D8 |
| System jobs with a start time | `internal/jobs/system.go` (`EnqueueSystemTx`, `EnsureRecurring`) | D9 |
| A person's rights, looked at again | `internal/auth/jobactor.go` `RefreshJobActor`: refuses when the account, its rights, password or two-factor changed since | D9 |
| A daily window with a time zone | `internal/autoupdate/window.go`; it knows no week days and looks two days ahead | D11 |

## What the trust looks like today

The agent assumes that the hub may be taken over. It refuses folders of the server, published ports and foreign networks. **So a taken-over panel is not root on a connected server today.** A root helper there adds power that the panel does not have now. A connected server therefore gets a shorter list of jobs, and only after its own root agreed.

The agent itself is another matter: its unit has the Docker socket's group, so **a taken-over agent is already root on its server**. The levels of D4 protect against the panel, not against the agent.

## Design

### D1 — Split the packages first

1. **`internal/hostjob`** keeps the protocol, the names and values of jobs and reads, the units, the record and the client. It imports no store, jobs, actions or SSH package. The value checks of the SSH key jobs (`access.go`) go to a package that only the panel's program links, and register themselves in the table there.
2. **`internal/hostpanel`** gets the panel's side: `service.go`, `actions.go`, `accessactions.go`, `check.go`.
3. **`internal/hostroot`** gets the root side. This is not only a move. These become settings, given by the program that starts it: the caller's user (today the constant `serviceUser`), the record's group, the lock's path, the unit names and texts (the panel's text starts `serverdock.service` again after a kill, a connected server's does not), the release address and keys. `hostJobEnv` no longer needs `installEnv`; it gets a small interface with the root prefix, users, lock and systemd.

The jobs that only the panel's server has (keys, terminal, folders, repair, `updates.set`) stay in a package of their own, which only `cmd/serverdock` links.

The import test covers `cmd/serverdock-agent` and `cmd/serverdock-host` and names SQLite, store, jobs, actions and SSH. If `internal/checks` brings in too much weight, its three files about host jobs, host updates and apt move to a small package: to be proven (S1).

### D2 — The program `serverdock-host`

A connected server gets the root side as a program of its own, not as a part of the agent. The slim agent has about 0.2 MB left under its ceiling, and the folder of its program can be written by the agent's user. A program that root runs must not live there.

- Path `/usr/local/lib/serverdock-host/serverdock-host`, folder and file root's, not writable for others.
- Started by the two sockets of plan 0049, one process for each connection. Nothing runs while idle. The accepted caller is `serverdock-agent` (`SO_PEERCRED`).
- **Its own list, refusing by default.** One map `name -> lowest level` for jobs, root reads and reads. It is asked right after a request is decoded, before every branch, the lock and the record. A name that is not in it is `unknown_job`. Today `runHostJob` answers root reads in a branch of its own; here none of them exists. A pinned test holds the exact names of each level.
- **The read helper gives up root first**, as on the panel's server: marker, level and fingerprint are read as root, then it becomes `serverdock-journal`, then it reads the request. Without that user there is no answer. This is so for every read, `updates` included.

**Two homes on one machine.** Both use the same sockets, unit names and folder. So `host on` and the agent installer's `--host` refuse when `serverdock.service` is installed ("This server has its own panel. Use that one."). The panel's installer leaves out its buttons, with a note, when the agent's helper is there. One test each way.

### D3 — How the program arrives and updates

One function for the first install and for every update, always run by root:

1. It takes the release address from root's `agent.env`. It downloads with `/usr/bin/curl` in a process without root (user and group 65534, no other group), https only, into a pipe that root reads with its own limit, hashing into a file in a folder that only root can open. Without a `curl` that is root's alone, nothing is downloaded and the helper in place goes on. A server that reaches the release address only through a proxy cannot update the helper, and neither can one whose root cannot become another user (a user namespace without id 65534).
2. It checks the signature of **its own manifest**, `serverdock-host-release.txt` (own header, own list of names), with the keys in `/etc/serverdock-agent/keys`, without `keys/retired`.
3. It checks hash, architecture and the floor.
4. It runs the new file's own check. Then it keeps the old file beside it and renames.
5. As the agent's user, in a child that has given up root, it asks both sockets for `ping`. No good answer: the old file comes back.
6. Only then is the floor raised. The floor is a file of root's. It is never lowered, and never above what is installed.

Never bytes, a path, an address or a version from the agent or the hub.

- **First install:** the verified installer (`install.sh --agent … --host updates`) calls it. The agent never does.
- **Update:** the job `helper.update`, without values, at most once in 10 minutes. The panel shows "The helper is old" with a button. It asks for nothing by itself.
- If the power fails between rename and `ping`, a good program is in place, since its own check has passed. If it is broken all the same, only root on that server can repair it, by running the installer again. The guide says so.

### D4 — Root on that server chooses, in two levels

`serverdock-host on [--level updates|care]`, `off`, `status`. These commands belong to root's program, not to `serverdock-agent`: root would otherwise run a file the agent's user can change.

| Level | Jobs | Reads |
|---|---|---|
| `updates` | `updates.check`, `updates.install`, `server.restart`, `helper.update` | `ping`, `services`, `updates` |
| `care` | also `unit.start/stop/restart`, `disk.clean`, `timezone.set`, `swap.make/remove`, `autoupdates.set` | also `journal`, `settings` |

- **`/etc/serverdock-agent/host-level`** holds the level and the CA fingerprint of the panel it was given to. Missing, unreadable, not root's, writable by others, an unknown word, or another fingerprint than in `agent.env`: every request is refused.
- **Another panel gets nothing.** The installer compares the fingerprint before it enrolls. Another one and no `--host`: the helper is turned off and the installer says how to allow it for the new panel. The same rule as for `docker-page`.
- **`off` lasts.** It writes a marker that root reads on every request. `--host updates` does not undo it and says so. Only `serverdock-host on` removes it.
- A re-run with `--host updates` for the same panel sets `updates`, also if it was `care`: lowering is safe.
- **`on` makes the user `serverdock-journal`** as `ensureJournalUser` does, and refuses a foreign account of that name. `off` and uninstall remove it.
- **Units on a connected server:** `Protected` stays. In addition `unit.stop` is always refused for `fail2ban`, `rsyslog`, `auditd`, `crowdsec*`, `unattended-upgrades` and `apt-daily*`. On the panel's server a code protects them. Here root cannot know whether a code was given.
- **What the command says:** with `updates`: "The panel can install waiting updates and restart this server, at most 3 times in 24 hours." With `care` also: "It can read the system's logs, stop services that are not protected, turn automatic updates off and restart Docker."

**New servers:** the "Add a server" dialog offers "Updates and restart" and "No root jobs". It never puts `care` into a command. **Existing servers:** nothing changes by itself; the page shows the installer command with `--host updates`.

### D5 — Through the agent, and back

Three new ops, `EnrolledOK`, capability `hostjob/1`:

| Op | Does | `MaxResult`, time |
|---|---|---|
| `host_job` | Sends one typed request. Returns at the first `step` line, which root sends only after its record is written | 4 KiB, 30 s |
| `host_read` | One typed read | 1.5 MiB, 60 s |
| `host_record` | What is known of one request id | 384 KiB, 30 s |

- The agent passes on only what `hostjob` can parse and what is in the same list as D2 (for a good message; root decides). It keeps no state.
- **`ping`** gives the helper's version, level, list of names and the boot id. So "helper too old" is known before a turn, not in the middle of it.
- **The result file.** Root writes data and cleaned output of a job to `r-<id>.json` beside the record, with the same owner and mode, at most 128 KiB each (the newest lines count), **before** the end state. It is removed when its entry leaves the 20. `last.json` stays small.
- **`host_record`** gives the entry, the result, this boot's id, whether the entry is the newest, and whether the alive lock is held. The hub calls `hostjob.Decide` with these, unchanged. So a helper that was killed is `unknown` and not "running" for ever.
- **The same id again** is looked up before the lock is taken. The same job with the same values: the record is the answer, nothing starts. Another job: refused. The entry gets a hash of job and values for this. Today a used id is `bad_request`, and a helper at work answers `busy` first.
- `busy` for another job is asked again until the state's deadline (D9).
- Output goes through `checks.CleanLine`, which also removes credentials in the addresses of package sources.

### D6 — The hub believes nothing

On the panel's server the other end is root's own helper. On a connected server it is the agent. So the hub has **one typed decoder** for each read, for the check's list and for `host_record`, used for both kinds of server:

- every text is cleaned and cut again, with a limit for each field;
- states and reasons come from fixed lists, units pass `ValidUnit`, zones and package names a narrow alphabet;
- every list has a largest count. `maxAnswer` (32 MiB) is not used here;
- **a code is asked for** when `Important(name)` says so **or** the server does. The server can add a code, never take one away;
- a wide read of the journal has 1 MiB after encoding on a connected server, and says `truncated`. The panel searches after hiding secrets, as today.

The decoders are fuzzed. The follow token of the logs gets the server's name, and so does every `host.*` line of the audit log.

### D7 — One implementation for updates and restarts, two doors

New jobs on the job socket, on both kinds of server: `updates.check {docker}`, `updates.install {docker, list_hash}`, `server.restart`. They call **the functions that exist** (`guard`, `run`, `end`), moved to `internal/hostroot`. The path units of ADR 0028 stay as the other door for the page "Updates".

- **One history.** Both doors read and write the same `updates/status.json`: `LastRefresh`, `Reboots`, `LastUpgradeFailed`, `LastCheck`. Both take the run lock and both alive locks. So a restart through one counts for the other. A connected server has the same file.
- **All guards of ADR 0028**, also: a ShieldDock change waits for its confirmation, dpkg was interrupted, too little space in `/var` or `/boot`, a restart after a failed upgrade. A restart is written to the file before it is asked for. If that fails, it is refused.
- **Fixed arguments and environment** as today. The one addition is the preferences file.
- **`docker` is `yes` or `no` in both jobs**, with the same preferences, so check and install see the same list. `LastCheck` gets a field that Docker was left out, and the page "Updates" says it. An older ServerDock must still read the file: to be proven (S7).
- **A check within 5 minutes** of the last refresh does not fail. It simulates with the lists that are there, as the upgrade does today.
- **Docker is left out** with a preferences file at a fixed path in a folder of root's, for this run only, in addition to the server's own preferences. No `apt-mark hold`: a hold left behind after a cut would block security updates silently. To be proven on every supported system (S7). Whatever that finds: after the simulation and before the install, root looks for Docker packages in the list. If `docker` is `no` and one is there, it refuses.
- **`server.restart`** never writes "succeeded": the entry stays "running", and another boot id is its good end. The rule "not within 10 minutes of the last start" makes a restart wait, not fail (D9).

**What the plan promises about packages.** Lists differ between servers and change with time. Each server is checked right before its turn and installs what that check found. The dialog says: "Each server installs what is waiting for it when its turn comes."

### D8 — A server is held by the database

The gate of `serverops.go` cannot do this. While it is exclusive, the new session after a restart cannot sync; it is in memory; and it does not exist for the panel's own server.

**A server is held while its row in `rollout_servers` is in one of the states `holding` to `verifying`.**

- **Jobs wait.** `jobs.Store.Pick` leaves these queued, as `notHeldSQL` does for adoptions: jobs of services whose project is on that server, and jobs of a service with an open move from or to it. A git push during an update is deployed after it and does not fail.
- **The panel's own server:** while it is held, `Pick` gives only the job `rollout`. This is the simple form of "not while other jobs run", and it holds after a restart too.
- **Everything else is refused** by `For` and `Check` with "This server is being updated": agent upgrade, renewal of the agent's certificate, changes on the Docker page, jobs of the helper. Both `TryExclusive` callers (`agentupgrade.go`, `serverrenew.go`) ask too. The renewal comes back by itself.
- **These pass:** `ForSync`, reads, log streams, the parked DNS question, and the rollout's own calls, which name the rollout.
- **A job that meets the refusal** (a build on that server for an app elsewhere, a job picked in the same second) goes back into the queue for one minute and does not lose one of its three attempts. Only a job that has not begun its release does this. To be proven for every caller of `For` (S8).
- The hold is read from the database at each question. There is no copy in memory, so it is known before the scheduler and the hub start.

**The start of a turn:** write `holding` first. Then wait until `InUse` is 0, no open move touches the server and, for the panel's server, `OtherRunning` is empty and no adoption is under way. Only then send anything. After 30 minutes the hold ends: failed, "The server was busy. Nothing was changed."

### D9 — How a rollout runs

A state in the database, moved on by a short system job `rollout`: every 15 s while a server is under way, at the window's start while it waits. No new timer, and no worker is held.

`waiting → holding → checking → updating → restarting → verifying → done`, or `failed`, or `not_started`.

1. **Order:** the chosen first server alone. Then groups of 1 to 3. The panel's own server last and alone, always.
2. **First failure:** no further server starts. Those already started finish. The page names three groups: done, failed, not started.
3. **Then a person chooses:** "Try this server again", "Continue without it", or "End the plan". "Stop after this one" works at any time.
4. **Nothing is lost.** The new state and the next job are written in one transaction (`EnqueueSystemTx`). The finished `rollout` row is deleted in it, so an hour is not 240 rows. At the start of ServerDock, `EnsureRecurring` queues a job if a rollout is open.
5. **Nothing runs twice.** Request id, old boot id and state are written before a request is sent. After a restart of ServerDock the record is asked first. Not there: the same request is sent again with the same id. An id older than 10 minutes without a record is `unknown`.
6. **Every state has a deadline**, stored as a time in the row:

| State | Deadline | How it ends |
|---|---|---|
| `holding` | 30 min | Busy: failed, nothing changed |
| `checking` | 15 min | No answer: failed |
| `updating` | The job's own limit in root, and 10 min | `interrupted` (another boot id) or `unknown`: failed |
| `restarting` | 15 min; 25 when the restart has to wait for the 10 minutes of D7 | **Another boot id is the good end.** The same boot id with `unknown` is normal while a server goes down, so it counts only at the deadline |
| `verifying` | 5 min | D10 |

   An offline server ends in `failed` at the same deadlines.
7. **`list_changed`:** checked and installed once more, then failed. `too_soon` for a restart: asked again after the 10 minutes.
8. **What it keeps out.** `rollouts.start` is refused while an update of ServerDock, a `host_update` or a `host_job` is queued or running. **While a server is held**, these three are refused inside their enqueue transaction (`hostOpTx`). The start of a turn asks the same question in its own transaction and waits.
9. **The person:** before each turn `RefreshJobActor` is asked with the time of the start. An account that is gone, lost its rights, or changed its password or two-factor stops the rollout.
10. One rollout at a time.

If the server needs a restart and the plan does not allow one, it ends as `done` with "Restart still needed".

### D10 — What "it runs again" means

**The snapshot** is taken after the hold and before the check: the long-running containers, the failed units, the boot id. **It is taken once for each server in a rollout.** "Try again" compares with the first one. Otherwise a server broken by the first try would look healthy in the second. "Try again" with nothing left to install goes on with the restart, if one is needed, and with this check. Only "Continue without it" gets past it.

- ServerDock's apps are compared by service, not by container id.
- Containers of scheduled tasks, builds and restore tests do not count.
- A foreign container without a restart policy that the restart ended is named: "Nobody starts it again." It does not fail the server.
- Foreign containers are compared only where the server's Docker page mode lets the panel see them. Otherwise the page says "Containers of others were not looked at."

**Good is:** the agent answers with a new session that has synced (panel's server: ServerDock answers); after a restart, the boot id is another one; every service of the snapshot runs; no unit failed that had not failed before. If plan 0063 is built: uptime checks that point to this server and were up before are up again. Without it this line is not shown.

The hold ends after this, also after a failure.

### D11 — The window

`autoupdate.Window` with one or more week days. The day is the one on which the window **opens**: Saturday 23:00 to 03:00 is still open on Sunday. `NextOpen` is extended to look a week ahead. No server starts after the end. One that has started finishes. After 14 days without an end the plan stops with an alert.

### D12 — Pages of a connected server

Services, Logs, Updates and Restart read through D5. The page says which one is missing: the helper (the command), the level, a newer helper (the button), a newer agent, or the connection (since when). Nothing is shown from an old answer without its time. The journal passes `journalHider` before anybody sees it. Jobs of `care` run as `host_job` with a server, one at a time over all servers, and end by `host_record`. `disk.clean` may run without a record when the disk is full; the page then says "It is not known if this ran."

## Data model

Migration: next free number.

- `rollouts`: id, state, batch size, may_restart, with_docker, days, window start/end/zone, actor, created, started, ended, end reason.
- `rollout_servers`: rollout, server (empty: the panel's own), position, state, deadline, reason code, request id, sent, boot id before, snapshot (JSON, at most 64 KiB), found count, times. Unique (rollout, server). Index on server and state, for `Pick`.
- `rollout_lines`: the output, at most 128 KiB per server. The last 20 rollouts are kept.

A server that is removed while it waits becomes `not_started` with the reason "removed".

## Actions

| Action | Who |
|---|---|
| `rollouts.list`, `rollouts.get` | Administrator, session or read token. Without output **and without the snapshot** |
| `rollouts.log` | Administrator, session only |
| `rollouts.plan` (reads: who can be chosen, and why not) | Administrator, session only |
| `rollouts.start` | Administrator, session only, **a code of its own** (`OwnCode`, as for the terminal): it works for up to 14 days on many servers |
| `rollouts.stop` | Administrator, session only. No code: stopping must be quick |
| `rollouts.retry`, `rollouts.continue` | Administrator, session only, a code of its own |
| `host.*` with a server | As in plan 0049 |

No API token, webhook or MCP client can start, continue or stop one. Every start of a server is a line in the audit log. All are added to `internal/actions/pinned.go`.

## The approved screen: what cannot be true

Mock: `routes/(shell)/preview/fleet`.

| The mock says | True is |
|---|---|
| A list of packages as if fixed | D7: what is waiting at that time |
| Any server can be ticked | Offline, agent or helper too old, no helper, or no apt: shown, not choosable, with the reason |
| "Uptime checks are green" always | Only with plan 0063 and a check that points there |
| "Docker is not updated, so apps keep running unless their server restarts" | True only if D7 is proven. If Docker cannot be left out, that server fails and nothing is installed |
| "Not touched" | "Not started". Its package lists may have been refreshed |
| "Its services run" | "What ran before runs again" |

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | A taken-over panel uses the helper on all servers | D2's list, the level is root's, no values that name a file, address or command | `updates`: it installs waiting updates and restarts each server 3 times in 24 hours. `care`: it also reads the logs, stops services that are not protected, turns automatic updates off and restarts Docker. The command, the dialog and the guide say so |
| T2 | A taken-over agent | None here: it has the Docker socket and is root on its server already | The guide does not promise more |
| T3 | A false helper program | D3 | Whoever holds the release key |
| T4 | Root agreed for one panel, another one gets it | The fingerprint of D4, checked by the installer and by root's program | — |
| T5 | A connected server sends false or harmful answers: hidden characters, "no code needed", endless lists | D6 | It can lie about itself, also about "done". The panel uses what it sees itself where it can: the new session, the containers |
| T6 | Package output tells secrets | Cleaned twice, administrators only, never in alerts, MCP or webhooks | A package script may print anything |
| T7 | A bad package breaks every server | One server first, small groups, stop at the first failure | The first server |
| T8 | A stolen session starts a rollout | A code of its own; D9.9 | — |

## Failure modes

| What happens | What the user sees |
|---|---|
| The line drops during an install | "Updating. The connection was lost at 02:14." The record is read when it is back |
| The helper is killed (memory) | Failed: "It is not known how the update ended." With the command to look by hand |
| A state passes its deadline | Failed, with the state and the time. The hold ends |
| The server does not come back in 15 minutes | Failed: "It restarted and has not answered since 02:20." No other server starts |
| dpkg is broken or asks something | Failed, with the last lines and the command to run by hand. No restart until a check succeeded |
| Docker would be updated against the plan | Failed: "Docker could not be left out. Nothing was installed." |
| The panel stops in the middle | After its start the plan goes on. Held servers stay held |
| The panel's own server does not come back | Nobody can be told by the panel. The page says this before the start |
| Too little space in `/var` or `/boot` | Failed, nothing installed, with that reason |
| A git push during an update | The deploy waits: "Waits until web1 is updated" |

## Footprint

- Panel, idle: 0 timers, 0 goroutines, 0 MB. `Pick` gets one more condition over a small table with an index. While a rollout runs: one short job each 15 s and one row.
- Agent: three handlers. Slim agent: at most 40 KB gzip more, under its ceiling of 4.45 MB (S5).
- `serverdock-host`: 0 MB idle; two sockets held by systemd. On disk at most 2.5 MB gzip; peak while it runs under 20 MB beside apt: both to be proven (S2, S7).
- The panel's program: at most 0.3 MB more.

## Steps

S1 to S3 can each be merged alone and change nothing a user sees. After every step the product is whole.

| Step | Content | Done when | If we stop here |
|---|---|---|---|
| **S1** (M) | D1.1 and D1.2: split `internal/hostjob` | All tests of plan 0049 pass; the import test names SQLite, store, jobs, actions, SSH | As today, with cleaner packages |
| **S2** (L) | D1.3 and D2: `internal/hostroot` with its settings, `cmd/serverdock-host`, its list, size | Panel's helper: tests pass, unit texts byte for byte the same. New program: every name outside the list is refused on both sockets; the keys, terminal, folder and repair code is not linked | As today. The program is built in CI and not released |
| **S3** (M) | D3: manifest, release job, the one function for fetching, floor, the way back | Wrong signature, retired key, older version, wrong architecture, a broken program, a cut before and after the rename | A signed program in the release that nothing uses |
| **S4** (M) | D4: `on/off/status`, `--host`, level, fingerprint, journal user, units, uninstall, two homes on one machine | Each row of D4 as a test; another panel gets nothing; `off` survives a re-run; `ping` gives the uid of `serverdock-journal` | Root can turn it on by hand; the panel does not use it. The dialog does not offer it yet |
| **S5** (M) | D5 and D6: ops, capability, result file, same id, decoders, `helper.update` | Pinned test. A killed helper is `unknown`. Same id twice runs once, also while it runs. Fuzz | Nothing visible |
| **S6** (M) | D12: Services and Logs of connected servers, jobs of `care`, the choice in "Add a server", guide | On a real second server; follow token of A refused for B; accessibility review | **Can be released:** services and logs of connected servers |
| **S7** (M) | D7: one implementation, Docker left out, 5 minutes, both doors; pages Updates and Restart of connected servers, guide | Each supported system in CI: Docker keeps its version, an own pin still counts, a cut leaves nothing. A restart through one door counts for the other | **Can be released:** updating each server by its own button |
| **S8** (M) | D8: the hold, with rows made by a test | ServerDock killed while a server is held: a queued deploy still waits. Sync after a restart works. A push does not fail. The panel's server waits for all jobs | Nothing visible |
| **S9** (M) | D9 and D10 with a fake helper: tables, states, deadlines, snapshot | Every row of "Failure modes". The panel killed in every state and between "written" and "sent". "Try again" on a broken server stays failed | Nothing visible |
| **S10** (S) | D11: window, days, 14 days | Clock changes, over midnight, one day a week | Nothing visible |
| **S11** (M) | The screens, guide with pictures | Accessibility review; no state is told by colour alone | — |
| **S12** (S) | Exit test, footprint run | The goal's exit, on three servers | Done |

S2 is the risky move and gets its own pull request. S8 and S10 need nothing of S3 to S7.

## Tests

- **Unit:** state machine (table and random order), deadlines, window, levels, request parsing and decoders (fuzz), choice of servers with reasons.
- **Integration (CI, systemd in a VM or container):** three servers, one with a package that fails; a cut line; a helper killed in the middle; the panel killed in every state; a deploy, a move and a build that meet a held server.
- **By hand on a 1 GB test server:** install and restart beside three running apps, memory written down. Never on a live server.

## Guide

"Updating several servers" (`docs/guides/`, `site/src/data/guides.ts`, pictures, a Guide link on the page) with S11. "Connecting a server" gets the two levels with S6: what each lets the panel do, that they do not protect against a taken-over agent, and how to repair the helper by hand. It also says: removing a server in the panel does not take the level away, so run `sudo serverdock-host uninstall` (or `off`) there; updating the helper needs `curl`, and does not work through a proxy. Each in the same PR as its page.

## Reviews required

Security (code of S2 to S7), systems (S7 to S9), footprint (S2, S5, S12), accessibility (S6, S7, S11). An ADR "A shorter root helper on connected servers, agreed by their root" with S4. `docs/security.md` changes with S4 to S7.

## Only a person can test

- A rollout over real servers of different providers, with a real restart.
- A real failure of the panel's own server at the end.
- Whether the words of the two levels are understood.

## Review changes

| Change | Solved in |
|---|---|
| Security R1: answers are hostile | D6, `MaxResult` in D5, T5, S5 |
| Security R2: own list, refusing by default | D2, D1.3, S2 |
| Security R3: another panel | D4, T4, S4 |
| Security R4: how the program arrives, whose commands | D3, D4; S3 is before S4 |
| Security R5: all guards, one history | D7, S7 |
| Security R6: the read helper gives up root | D2, D4, S4 |
| Security R7: two homes on one machine | D2, S4 |
| Security R8: a code protects nothing there | D4 (units), T1, S4 |
| Systems 1: hold by the database | D8, S8 |
| Systems 2: a dead helper, deadlines | D5 (`host_record`), D9.6, S5, S9 |
| Systems 3: the result is not in the record | D5 (result file, same id), S5 |
| Systems 4: check and install fit together | D7, D9.7, S7 |
| Systems 5: one implementation | D7, S7 |
| Systems 6: the imports | D1, S1, S2 |
| Systems 7: after a crash, other work | D9.4, D9.5, D9.8, S9 |
| Systems 8: the snapshot | D10, S9 |
| The "should" points of both | D3, D5 (`ping`), D6, D9.4, D9.9, D11, Actions, T2 |

**Where this differs from a review, on purpose:**

1. *Systems 7* wants updates of ServerDock, `host_update` and `host_job` refused while a rollout is **open**. A plan may wait 14 days for its window, and a security update of ServerDock must not wait for it. So they are refused while a server is **held**, and a turn does not start while one of them runs. Nothing can overlap.
2. *Systems 2* wants `unknown` to fail the server. For `restarting` it counts only at the deadline: between the end of the helper and the end of the system, `unknown` is the normal answer.
3. *Systems, should 5* names `serverdock-agent host on`. The command belongs to `serverdock-host` (security R4).

## Built so far (branch wip/rollout)

- **S1:** done and merged.
- **S2:** the list by level and the refusals; `internal/hostbase`; `cmd/serverdock-host` with its import test; the four unit files and the two helpers (`read-helper`, `job-helper`), which answer `ping` and run `helper.update`. **Waits for the firewall merge:** moving the other jobs and reads out of `cmd/serverdock`. Until then they are refused as `unsupported`.
- **S3:** manifest, `mkmanifest --host`, fetch and swap, own check, `ping` as the agent's user. The download is by `curl` without root (third security review, ten conditions, each with a test), and `status` and `on` say when there is none. **Not done:** the release job; the installer's own check of `curl` before it writes a level (there is no installer step yet).
- **S4:** level file, fingerprint; `serverdock-host on`, `off`, `status`; the units written by `on` and removed by `off`, never a file this program did not write; the journal user; the agent installer removes a level given to another panel; ADR 0062. There is no uninstall of the agent to hook into, so removing the helper is `serverdock-host uninstall`. **Not done:** `--host` of the agent installer, the units' extra protection (`Refused` has no caller until the unit jobs are moved), the panel installer's side of two homes (`cmd/serverdock/hostjobunits.go`).
- **S5:** `host_job`, `host_read`, `host_record`, the capability `hostjob/1`, `ping` with version, level, names and boot id, the record with the request's hash, the result file, the same-id rule, the typed decoders. A repeat of a job that has not ended is answered with a step line only: the caller reads the record, where `Decide` tells running from unknown.
- **Tried by hand** in systemd containers of Debian 12 and 13 and Ubuntu 22.04, 24.04 and 26.04: `on`, the socket's owner and mode, `ping` as the agent and nobody else, the refusals, `helper.update` with a swap signed by a throwaway key, the record's owner and mode, `off`, `uninstall`. Not yet a test in the repository: the end-to-end release set has no `serverdock-host` before the release job.
- **Size now:** 2.23 MB gzip amd64, 2.01 MB arm64, with serving and the download. Limit 2.5 MB.
- **Third security review:** an older `.old` below what the server takes is never put back; a program left by a cut first install is asked before it is replaced; `uninstall` removes the level before anything that can be held up; `on` prints the fingerprint; the journal user must have the group `systemd-journal` only; `HostJobResult` and `HostReadResult` have strict decoders (`DecodeSent`, `DecodeReadReply`).
- **Tried again with `curl`** on the same five systems: the swap over https with a test authority trusted by the system, and `no_curl` with `curl` taken away.
- Differences: reasons `level`, `own_panel`, `too_soon`; the off marker is `/etc/serverdock-agent/host-off`, the floor `/etc/serverdock-agent/host-floor`; the floor is raised to the installed version, not the manifest's floor (code review); the lists hold only jobs and reads that exist.

## To tick off as the rest is built (security review of the second part)

- [x] One function in `hostroot` runs `Gate.Check` and then `CheckHostJob`; nothing else on root's side calls `CheckHostJob`.
- [x] `Repeat` is asked before the run lock and again under it, before `Begin`; `Begin` gets `Hash`.
- [x] A "running" answer of `Repeat` goes through `Decide`: root never answers "running" from the record; `host_record` applies `Decide`.
- [ ] A damaged record is an empty one. For `server.restart` and `updates.install`, D9.5 holds: no resend after 10 minutes.
- [x] `ping` on the job socket is answered without the run lock (`helper.update` holds it while it asks).
- [ ] The installer checks for `curl` before it writes a level.
- [ ] The panel's installer, when it takes over a machine, removes the level and the units of `serverdock-host` (two homes).
- [x] `uninstall` and `off` close and remove the sockets and unit files before the journal user is deleted.
- [ ] The installer writes the level before it calls `Updater.Install`; while off, the message says that it is off.
- [x] Uninstall removes `host-level`, `host-floor`, `host-updated`, the program and its `.old`.
- [x] A `WriteResult` that fails does not keep `End` from being written.

## Size of serverdock-host, measured early (amd64, -trimpath -s -w, gzip -9; limit 2.5 MB)

| Build (probe programs through `go build -overlay`, Go 1.27.5) | MB gzip |
|---|---|
| An empty Go program | 0.59 |
| `ping` only, when first measured | 2.21 |
| With `on`, `off`, `status`, `uninstall` | 2.33 |
| With the download (`Updater.Install`) | 3.09 |
| With the download and the parts that serving needs | **3.13** |
| The same with `GOEXPERIMENT=nojsonv2` | 2.94 |
| Signature check and `curl` for the download, no `net/http` | 2.31 |
| Only `checks.CleanLine` (what importing `internal/checks` costs) | 1.91 |
| Only the signature check (`internal/release`) | 1.81 |

ServerDock's own packages are about 130 KB of symbols. The weight is the standard library: `crypto/*` 640 KB, `net/http` 300 KB, `crypto/tls` 260 KB, `encoding/json` 270 KB, `x/text` tables for domain names 150 KB, `crypto/x509` 110 KB.

**Decided:** the limit stays 2.5 MB and no `GOEXPERIMENT`.

- **Done:** `internal/hostbase` holds what `hostjob` needs of `internal/checks` (moved; `checks` has aliases). It saves about 50 KB (2.33 to 2.28 MB amd64, 2.06 arm64), not the 0.3 MB estimated: the standard library that came in with `checks` is used by the helper's own code too. `serverdock-host` no longer links the checks, the agent package or Docker's client, and a test keeps it so.
- **With the download and the serving parts:** 3.10 MB.
- **With `curl` for the download (built):** 2.23 MB amd64, 2.01 MB arm64. The program links neither `net/http` nor `crypto/tls`, and a test keeps it so.
- **At the firewall merge:** `hostjob` will import `internal/hostfw`, which imports `checks` in three files. They must take `hostbase`, or the test of `serverdock-host` fails.

## Questions for the maintainer

1. **Which level does a newly added server get?** Recommended, and planned: `updates`, with the choice "No root jobs" in the dialog. `care` only by a command that root types itself. Both reviews: safe to build on.
2. **May a rollout continue by itself after a failure?** Recommended, and planned: no. Both reviews: safe to build on.
