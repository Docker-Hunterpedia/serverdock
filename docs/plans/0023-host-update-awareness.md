# Plan 0023 — Host update awareness: "Restart needed", Docker and server restart checks, and a safe-update guide

**Status:** APPROVED (reviewer, 2026-12-11), Revision 1. It answers review round 1 (see "Review round 1" at the end). **F1 and F2 resolved, 2026-12-11** (see "Fact checks resolved" at the end); D1, D2 and D9 follow them. The maintainer accepted the recommended defaults Q1 to Q9. Q4 (a measured JS raise of at most 800 B) is approved under the maintainer's standing approval for measured raises.

**Author:** planner (AI) · **Date:** 2026-12-11

**Roadmap:** Phase 1, before the first release (v0.1.0). It extends two existing lines:
- the ShieldDock host checks (`docs/roadmap.md` line 118, QSEC-1; plan 0015 P1-1);
- the M8 alerts (plan 0011 step 2).

People update their own servers with `apt`. ServerDock does not, by design: the service runs without root and never changes the host. Today ServerDock says nothing when an update needs a restart, or when Docker or the whole server restarted under the apps. This plan closes that gap and adds no idle work.

**The maintainer approved three items (2026-12-11):**
1. a "Restart needed" notice;
2. a "Docker was restarted" notice, with a check that every service came back (a host reboot counts too);
3. a "Safely update the server" guide.

**Binding inputs:**
- `CLAUDE.md`, `docs/architecture.md` (Footprint budget, Background work, the lazy list), `docs/shielddock.md`, `docs/ui.md`.
- Code at `main` (`9819485`):
  - `internal/checks/hostsec.go`: `UpdatesFromFiles` reads files only, through `checks.FS`, and never runs a program;
  - `internal/shield/hostchecks.go`: `HostChecks.Get`, a 60 s lazy cache with no timer, the four rows, and `DocsURL + "#" + id`;
  - `internal/shield/actions.go` `status`: looking is when the host checks feed `Episodes.Observe` (one alert per episode);
  - `internal/shield/episodes.go`: `Observe`, `ObserveQuiet`, and episodes kept in the `meta` row `shield_episodes`;
  - `internal/deploy/reconciler.go` `Run` and `session`: the events stream, the reconnect back-off, and `Engine.Observe` called once per successful connection after the resync;
  - `internal/deploy/engine.go`: Docker facts are read only at a (re)connect;
  - `internal/deploy/activity.go`: `activity.recent` merges allowlisted audit actions, and it never selects `args_json` or `error`;
  - `cmd/serverdock/lifecycle.go`: the pattern for system-only actions (`ConsoleOnly` with a `System` reason, run by the `SystemInvoker` and audited);
  - `internal/alerts/alerts.go`: `Alert.Quiet` (the zero value is loud), keys, and the hourly cap with its loud reserve;
  - `internal/jobs/system.go`: `IsSystemKind` and `enqueueSystemTx` (at most one queued row per kind; the earliest wins);
  - `internal/checks/status.go`: `serverdock status`;
  - `internal/checks/container.go`: `RunningInContainer`;
  - `cmd/serverdock/installtmpl.go`: the unit has `Wants=docker.service`, not `Requires=`, so ServerDock keeps running while Docker restarts. It also sets **`ProtectProc=invisible`** (line 50), so `/proc/<pid>` of another user's process (root's dockerd) is hidden from the service. **This plan never weakens the unit**;
  - `internal/deploy/housekeeping.go`: `Housekeeping.Daily` (lines 74–76) is called by every daily run, from `CertificatesTask` (lines 172–182).
- Web:
  - `web/src/lib/shield.ts` and `web/src/routes/(shell)/shield/+page.svelte`: the host check rows and the "Read about … (opens GitHub)" link;
  - `web/src/lib/overview.ts` `attentionEntries`: shield checks in state warning already become Needs attention entries;
  - `activityLine` and `labels.ts` `kindLabel`.
- Parallel plans, which this plan must not clash with:
  - **No migration** here. 0014 belongs to plan 0019 and 0015 to plan 0021. Everything new is stored in `meta` rows and existing tables.
  - **No ADR is needed.** "ServerDock never changes the host" is already ADR 0019 and `docs/shielddock.md`. If the reviewer asks for one, it is **0026** (0023 to 0025 are taken).
  - Plan 0021 also adds a system job kind (`autoupdate`) to `IsSystemKind`. The two one-line edits merge trivially.
  - Plan 0020 D7: shield warnings are "problems", which cannot be dismissed. The restart-needed entry follows that rule as it stands.
- Memory rules: UI work starts from a mockup and ends with a visual review with screenshots. Use the lighter review process: steps batched, one combined review per batch. Every PR updates the site data and screenshots.

## Out of scope

- **ServerDock running `apt`, rebooting the host, or restarting Docker.** It never does, from the panel or anywhere else. The guide and every text say the user does it. **Superseded for apt upgrade and reboot by plan 0030 / ADR 0028.**
- Live-patch detection (Canonical Livepatch, kpatch), `needrestart`'s per-service restart list, and the RHEL family (`needs-restarting`). On those systems the row says "Not checked on this system".
- Scheduling reboots or maintenance windows.
- A "Docker is upgrading" warning before it happens. ServerDock only learns afterwards.
- Remote agents (Phase 2). The detection reads the control node's own files.
- Re-running the restart check on a timer, or watching services continuously. The existing per-container alert (`service_unhealthy`) still covers a service that stops later.
- Publishing guides on the website. The site's docs allowlist (`site/src/docs.config.ts`) does not include `docs/guides/`; that choice is left as it is (Q8).

## Design

### Part A — "Restart needed"

#### D1. What is read, and how

A new function `checks.RebootRequired(fsys FS, inContainer bool) Reboot` sits in `internal/checks/hostsec.go`, next to `UpdatesFromFiles`. It follows the same rules: files only, `checks.FS`, a size cap, and "unknown" whenever something cannot be read.

```go
type Reboot struct {
    State    Tri      // TriOn: a restart is requested; TriOff: none; TriUnknown
    Reason   string   // why unknown: a fixed text, never a path the admin wrote
    Packages []string // cleaned, de-duplicated, in file order, at most 50 kept
    More     int      // valid names beyond the 50 kept
    ListRead bool     // the .pkgs file was read (false: missing or unreadable)
    Running  string   // the running kernel release ("" when not read)
    Newer    string   // the newest installed kernel release, set only when it is newer than Running
}
```

- **Paths (constants):** `RebootFlagPath = "/run/reboot-required"` and `RebootPkgsPath = "/run/reboot-required.pkgs"`. `/var/run` is a link to `/run` on every supported system, and the docs name both.
- **The order of the rules:**
  1. `inContainer` (`RunningInContainer`, already worked out once at start): **Unknown**, "Not checked on this system: ServerDock runs in a container, so it cannot see the host's restart flag."
  2. `/etc/os-release` (read with the existing `ParseOSRelease`, capped at 4 KiB) must have `ID` or `ID_LIKE` containing `debian` or `ubuntu`. Otherwise **Unknown**, "Not checked on this system: ServerDock reads the restart signals of Ubuntu and Debian." The same answer applies when os-release cannot be read. **Ubuntu** means `ID=ubuntu` or `ID_LIKE` containing `ubuntu` (rule 5).
  3. **Signal A, the restart flag. It is a "yes" signal only** (F1). `Lstat(RebootFlagPath)`:
     - exists (any type): **yes**;
     - not-exist: no yes. This counts as a readable "no" **only on Ubuntu**, where the flag is reliable for kernel updates. On Debian it says nothing: stock Debian 12 and 13 write it only when `unattended-upgrades` is installed, and Debian's `libc6` never writes it;
     - any other error (`EACCES`, for example): not readable.

     The flag's content is never read. It is a fixed banner and carries no information. Only when it is a yes: `ReadFile(RebootPkgsPath, 16 KiB)`.
     - A missing file, an unreadable file, or one larger than 16 KiB gives `ListRead=false`, and the row says so without a list.
     - Each line is trimmed (CR and spaces). A line is kept only if it matches the Debian package-name pattern `^[a-z0-9][a-z0-9+.-]{0,99}$`, so control characters, spaces and markup are dropped. Names are de-duplicated (packages append themselves more than once), and 50 are kept, with the rest counted in `More`.
  4. **Signal B, the kernel** (F1), on every Debian-like system:
     - **The running kernel:** `ReadFile("/proc/sys/kernel/osrelease", 256 B)`, the same string `uname -r` prints. It is trimmed and must match `^[0-9][A-Za-z0-9.+~_-]{0,99}$`. `ProtectKernelTunables=yes` makes `/proc/sys` read-only, not unreadable, and it is not a `/proc/<pid>` path, so `ProtectProc=invisible` does not hide it.
     - **The installed kernels:** `ReadDir("/boot")`, **names only, never the contents**, keeping `vmlinuz-<release>`. Plain `vmlinuz` and `vmlinuz.old` (links) are dropped, and so is any release that fails the pattern above. `ProtectSystem=strict` leaves `/boot` readable (read-only), and listing it needs only the directory's usual 0755. **`/lib/modules` is not used:** the unit's `ProtectKernelModules=yes` makes `/usr/lib/modules` (and so `/lib/modules`) inaccessible to the service, so it would always fail. That signal is dropped.
     - **Flavour:** the flavour is the release's suffix starting at its first `-`-separated part that contains a letter, for example `generic` in `6.8.0-51-generic` and `cloud-amd64` in `6.1.0-28-cloud-amd64`. When the running release has a flavour, only installed releases with the same flavour are compared. This stops an installed `lowlatency` kernel from flagging a `generic` server.
     - **Order:** releases are compared with the dpkg version algorithm (`checks.debVersionCompare`, a small pure function: alternating non-digit and digit runs, digits compared as numbers, `~` sorting first), so `6.8.0-100-generic` beats `6.8.0-99-generic`.
     - **The answer:** if the newest installed release is newer than the running one, **yes**, with `Newer` set. If it is the same or older (for example the running kernel's file was removed), it is a readable "no". If either read fails, or `/boot` has no `vmlinuz-*` of the running flavour (`/boot` on an unmounted partition, for example), it is not readable.
  5. **Combining:**
     - **On** if either signal says yes.
     - **Off** if neither says yes and at least one gave a readable "no": signal B, or signal A on Ubuntu.
     - **Unknown** otherwise: "Not checked on this system: neither the restart flag nor the installed kernels could be read." On Debian with no flag, "no flag" alone is never taken as Off.
- No program is run and nothing is written. The patterns are compiled on first use (`sync.OnceValue`), as in `updatePatterns`, so `TestNoPackageLevelWorkInNewPackages` holds.
- **Livepatch** (out of scope): on Ubuntu with Livepatch, the flag may be removed after a kernel install, but signal B still reports the newer kernel. That is true: a restart is still needed to run it.
- **libc and systemd on Debian** are not detected, because no signal exists for them without reading other processes' memory maps, which the unit forbids. The Off text on Debian says so (D2).

#### D2. The host check row `restart-needed`

`HostChecks.read` (in `internal/shield/hostchecks.go`) adds a fifth row after `updates`, in the same 60 s lazy read (no timer). Its fields: `ID: "restart-needed"`, `Title: "Restart needed"`, `Source: "service"`.

| State | `state` | `detail` (server-written, fixed words plus cleaned names) |
|---|---|---|
| On, list read | `warning` | "Updates were installed that need a restart of the server to finish: linux-image-6.8.0-51-generic, libc6, systemd and 2 more. Restart when it suits you: your apps stop, usually for a minute or two, then Docker and ServerDock start them again and ServerDock checks them." The list shows at most 5 names, then "and N more" (N counts the names beyond the 5 shown, plus `More`). |
| On, no list | `warning` | "Updates were installed that need a restart of the server to finish (the list of packages could not be read). Restart when it suits you: …" (the same ending as above) |
| On, kernel only (signal B) | `warning` | "Restart needed: a newer kernel, 6.8.0-52-generic, is installed, but the server still runs 6.8.0-51-generic. Restart when it suits you: …" (the same ending). When the flag is also on, the flag text comes first and this sentence follows it: "A newer kernel, 6.8.0-52-generic, is installed (running 6.8.0-51-generic)." |
| Off, Ubuntu | `ok` | "No restart is needed: no installed package asked for one, and the running kernel is the newest installed." When signal B could not be read, the clause after the comma is left out. |
| Off, Debian | `ok` | "No restart is needed for the kernel: the running kernel is the newest installed. Debian does not mark every other update (libc, for example) as needing a restart." |
| Unknown | `unknown` | `Reason` (D1). **Never "OK".** |

- `HostCheck` gains **`guide`** (`json:"guide,omitempty"`, doc "a how-to guide (https), on the updates and restart-needed checks"). It is a constant, never built from input:
  `GuideURL = "https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/guides/safe-server-updates.md"`.
  It is set on **`updates`** and **`restart-needed`**. `docs` stays `DocsURL#<id>`, with a new `### restart-needed` section in `docs/shielddock.md`.
- The `id` doc string becomes "ssh-password, updates, restart-needed, open-ports or firewall".
- The `updates` row's text is unchanged (it already says "Install them with: sudo apt upgrade", meaning the user runs it). It only gains the guide link.

#### D3. The alert: one per restart-needed episode, quiet

- In `shield.status`, the observation loop uses **`ObserveQuiet`** for `restart-needed` and `Observe` (loud) for the others, as today. A restart that is needed is not an emergency. ADR 0022 says loud is the default, and this is a deliberate quiet choice.
- **Dedupe comes from the existing episodes.** The flag appearing opens an episode and sends one quiet alert. While it stays, nothing more is sent. An hour of OK observations after the reboot closes the episode, and the next flag opens a new episode with a new alert. Unknown neither opens nor closes an episode (existing rule). The episode title is "Restart needed: warning", cleaned and capped by `Episodes` as today.
- **When it is observed (no new timer):**
  - whenever somebody looks (`shield.status`, which the Overview and the ShieldDock page call), as with every host check today;
  - **once a day, from a step of the daily housekeeping run that always runs** (R3). This is the `Housekeeping.Daily` hook, which every daily run calls from `CertificatesTask`, before any task that has a switch. It is **not** the switchable `shield_digest` task: turning the digest off must not silence this check. The server's `Daily` function (wired in `cmd/serverdock`, next to the certificate check and the alert pruning) calls a new `HostChecks.ObserveRestartNeeded(ctx, eps)`. That reads only this row (through the same cache) and feeds only this episode. The other host checks keep their behaviour.
    - If the implementer finds that `CertificatesTask` itself can be switched off, the call moves to the housekeeping job's runner, before the task loop. Either way, it is a step no switch can skip, and Go test 4 proves it.
  Without the daily call, a server nobody opens would never hear about it. This adds two small file reads to an existing daily job (Footprint, Q1).

#### D4. Needs attention on the Overview

- This works today with no server change: a shield check in `warning` becomes an entry "▲ Warning: Restart needed." with "Open ShieldDock".
- **Change (web):** for `id === 'restart-needed'`, the entry text is "Restart needed: " followed by the check's `detail` (server-cleaned; at most 5 package names). The entry gains a second link, from `guide`: "How to restart safely (opens GitHub)". `Entry` gains `guide?: string`, which the generic branch of the Overview template renders after `href`.
- It stays a problem (plan 0020 D7), so it has no Dismiss button. It leaves when the flag is gone.

#### D5. `serverdock status`

A new **Host** line, after ShieldDock, from the same `checks.RebootRequired` (read-only; root makes no difference):
- "Host:      restart needed (requested by linux-image-6.8.0-51-generic, libc6 and 2 more). See docs/guides/safe-server-updates.md";
- "Host:      no restart needed" (Ubuntu: the flag file is a full signal, so its absence means no restart is needed);
- "Host:      no kernel restart needed (Debian does not flag other updates)" (Debian: only the kernel is known, so the answer is never a blanket "no restart needed");
- "Host:      restart not checked on this system (<reason>)".

`--json` gains `host: {restart: "needed"|"not_needed"|"kernel_current"|"not_checked", packages: [...≤5], more: n, reason}`. All text goes through `terminalSafe`. This bumps `StatusFormat` only if the format's rules require it for an added field. The implementer checks `TestStatusJSONShape`.

### Part B — Docker and server restarts

#### D6. Detection: once per events (re)connect, no polling

The reconciler already reconnects after every Docker restart. When the daemon stops, the events stream ends. When it is back, the next session opens, resyncs (starting any service that did not come back) and calls `Engine.Observe`. That moment is the hook, so **no new loop, timer or goroutine is added.**

- `ReconcilerConfig` gains `OnConnected func(ctx context.Context, first, dockerEnded bool)`. It is called on the reconciler's goroutine, right after `Engine.Observe`, once per successful connection.
  - `first` means this is the first connection of this process.
  - `dockerEnded` means that, since the last successful connection, a session ended because the events call returned (the `<-done` paths), not because of ServerDock's own `errRoutesNotApplied`, `errTooManyEvents` or a drain error. It is sticky until the next `OnConnected`.
  - The hook runs under a 5 s context and never fails the connection.
- **`deploy.RestartWatch`** (new file `internal/deploy/restartwatch.go`) implements it. It reads the **identity** of the host and the daemon, from files only (`checks.FS`):

| What | Source | Check |
|---|---|---|
| Host boot | `/proc/sys/kernel/random/boot_id` (≤ 64 B). It is not under `/proc/<pid>`, so `ProtectProc=invisible` does not hide it, and `ProtectKernelTunables=yes` makes it read-only, not unreadable | a 36-character UUID, otherwise unknown |
| Docker daemon PID | `/var/run/docker.pid` (≤ 32 B, read through `checks.FS`) | a positive integer, otherwise unknown |
| Which pidfile this is | **one `Stat` of `/var/run/docker.pid`** (it follows the `/var/run` → `/run` link): its **inode** and its **mtime in nanoseconds**. dockerd writes this file when it starts and removes it when it stops, so a restart gives a new file: a new mtime, and usually a new inode | a regular file, otherwise unknown |
| Boot time, for display only | `/proc/uptime` (≤ 64 B, the first number), taken from the watch's one clock: boot = now minus uptime. It is not under `/proc/<pid>` | a non-negative number, otherwise unknown |

- **The identity** is the tuple `(boot_id, pid, inode, mtime_ns)`. Any change in the last three, within the same boot, is a daemon restart.
- **The daemon's start time is shown as the pidfile's mtime** (to the second, UTC). It is the moment dockerd wrote the file at start, within a fraction of a second of its start.
- **Nothing under `/proc/<pid>` is read**, so `ProtectProc=invisible` does not matter. That also removes the clock-tick (`USER_HZ`) dependency, so fact check F3 is gone.
- **What this costs:** a stale pidfile (dockerd killed with `-9`, and the same PID and file left behind) cannot be told from a live one. The next real start rewrites the file anyway, so that start is still detected. Accepted.
- **The read happens only after a successful connection**, meaning dockerd is up and answered, so the pidfile is the running daemon's.
- `checks.FS` gains nothing new: `Lstat` exists, and `FileInfo` must expose the inode and the mtime. If it does not, add `Stat(name) (FileInfo, error)` with `Ino` and `ModTimeNS` fields to the interface and to the OS and memory fakes. This is a small change to `internal/checks/env.go`.
- **Stored state:** one `meta` row, `restart_watch`, holding JSON `{boot_id, docker_pid, docker_ino, docker_mtime_ns}`. Each field may be empty, which means unknown.
  - It is written **only when a known value changes or an unknown one becomes known** (one small write after a restart, none on an ordinary reconnect).
  - **An unknown reading never overwrites a known stored value** (R4). A pidfile that could not be read this time keeps the stored daemon identity, so the next good reading is compared with the last known one.
- **The decision**, made in this order (the first row that matches decides):

| # | Case | Event recorded | Check queued | Stored row |
|---|---|---|---|---|
| 1 | No stored row (a new install, or the first start of this version) | none | no | the current reading, silently |
| 2 | `boot_id` known now and different from the stored one | **server**, at the boot time | yes | the whole new reading (a new boot replaces the old daemon identity, even with an unknown pidfile) |
| 3 | The same boot; the daemon identity known now and stored, and different | **docker**, at the pidfile's mtime | yes | the new daemon identity |
| 4 | The same boot; **stored unknown, now known** (R4) | **docker_connection**, now, **only when `!first && dockerEnded`**; otherwise none | only with the event | the now-known identity, silently |
| 5 | The same boot; the daemon identity **unknown now** (stored known or unknown) | **docker_connection**, now, only when `!first && dockerEnded`; otherwise none | only with the event | **unchanged** (an unknown reading never overwrites) |
| 6 | The same boot and the same daemon (ServerDock restarted alone, for example during a self-update) | none | no | unchanged (no write) |

- `boot_id` unknown now: rows 3 to 6 apply as if the boot were the same, and the stored `boot_id` stays. This is honest because a reboot also changes the pidfile, so it still shows as a **docker** event, never as nothing.
- A host reboot records **only** the server event, because the pidfile is new after every boot.
- Docker restarted while ServerDock was down (for example, `apt` restarting both) is still a **docker** event at the first connection, by row 3.
- An unknown daemon identity is logged once per process: "Docker restarts are detected only by the event stream on this system: <reason>". The pidfile may be missing or unreadable (snap, rootless Docker), or ServerDock may run in a container.
- **Docker's `/info` has no start time, and its `ID` survives restarts** (it is stored in Docker's data root), so the Docker API cannot answer this. That is why files are used.

#### D7. Recording: the audit and Recent activity

There are two new **system-only actions** (`ConsoleOnly` with a `System` reason, as `system.lifecycle_recorded` has). Every actor except the `SystemInvoker` is denied, and REST and OpenAPI do not show them. Both are risk `mutate`, not destructive, so the unattended destructive list does not change.

- **`system.restart_recorded`**, input `{what: "docker"|"server"|"docker_connection", at: RFC 3339}`. `Validate` checks the enum and that `at` parses and lies within [now − 30 days, now + 5 min]. The target is `"<what> <at>"`. Its effect writes the `restart_watch` row in the same transaction, so the event is recorded once even if a crash happens between the intent and the commit.
- **`system.restart_check`** (D8), input `{what, at}`. The target is `"<what> <bad>"`, where `<bad>` is the number of services that did not come back (digits only). It fails, so the audit result is `failed`, when `<bad>` is above 0.
- **`activity.recent`** adds both to `activityActionList` and `activityAudit`. The existing test checks that the list matches the map. The targets are parsed strictly; a target that does not parse drops the item:
  - `docker` gives kind **`docker_restarted`**, `docker_connection` gives **`docker_reconnected`**, and `server` gives **`server_restarted`**. The item's `at` is the event time from the target (Docker's start, or the boot), not the row's time, and the item is sorted by it. There is no subject.
  - `system.restart_check` gives kind **`restart_checked`**, `count` = bad, and `result` ok or failed. The `count` doc changes to "sign_in_refused: …; restart_checked: services that did not come back healthy".
- **The web labels** (`kindLabel`, `activityLine`):
  - "Docker restarted";
  - "Server restarted";
  - "Docker connection lost and restored (ServerDock could not tell whether Docker restarted)";
  - "Every service came back healthy after the restart";
  - "N services did not come back healthy after the restart".

  The time column shows the clock as today ("10:04 UTC"), so the line reads "Docker restarted · 10:04 UTC". The by-word is "ServerDock".

#### D8. The check: once, two minutes later

- **Queued as a system job, so no timer of ours is added.** A new system kind, **`restart_check`**, has the lock key `install:restart_check`. It is not a long kind, and its `timeout_s` is 150. Its payload is `{first: {what, at}, latest: {what, at}, events: n}`. It goes through a new `jobs.EnqueueRestartCheck(ctx, what, at)` (the `EnqueueUpdate` pattern), with **one write transaction**:
  - **No `restart_check` row is queued:** insert one with `first` = `latest` = this event, `events` = 1, and `run_after` = now + **2 minutes** (`RestartCheckDelay`).
  - **A row is already queued** (a second restart inside the window, R2): **update it in the same transaction.** `run_after` becomes the latest restart's notice time + 2 minutes, `latest` becomes this event, `events` + 1, and `first` stays. The check therefore always runs 2 minutes after the **latest** restart, never seconds after it.
  - A row that is already **running** is not touched. The new event inserts a new queued row, which runs after it (the same lock key), so the second restart gets its own check.
  - This does not use the generic "earliest wins" path of `enqueueSystemTx`, whose rule is wrong for this kind.

  The row survives a ServerDock restart, and the scheduler's existing next-due timer runs it. The scheduler is woken (`Notify`) after an update as after an insert, so a later `run_after` re-arms its timer.
- **The job** invokes `system.restart_check` through the `SystemInvoker` with the payload's `latest` event, which runs `RestartWatch.Check(ctx, what, at)`:
  1. If the reconciler is not `Up()` (Docker is not answering), the result is "Docker is not answering, so the services could not be checked", which counts as bad: loud.
  2. It lists the live services: rows with `active_deploy_id` set, at most 200, ordered by id.
  3. For each service, in order, under the job's overall deadline of 120 s:
     - a service whose lock key has a queued or running job is **not checked: "a deploy, restart or delete was running"**. This is the same rule as `containerChanged`, and plan 0021's auto-updates fall under it;
     - the state from the reconciler's state map must be `running` (the derivation `svcDeps.state` uses). Otherwise the service is bad, with the state's word;
     - its health check from the active deploy's snapshot: `running` passes as is; `tcp` and `http` run the existing `HealthCheck` op against the deploy's address and port, **up to 3 tries, 5 s apart**, and one pass is enough;
     - when the deadline is reached, the rest are **not checked: "time ran out"**.
  4. The output is `{checked, healthy, bad: [{service, why}], not_checked: [{service, why}]}`. The `why` words are fixed ("exited", "restarting", "missing", "health check failed (HTTP 502)", "health check failed (no answer)"). The HTTP status is a number; no app output and no error text is included.
- **The alert:** `alerts.Engine.RestartChecked(payload, out)` raises one alert of the new kind **`host_restart`**. **Its key stays on the first event:** `host_restart:<first.what>:<unix first.at>` (R2). It is raised once per key: like `ShieldEpisodeWith`, a key already in `alerts` is not raised again, so a retried job does not send twice.
  - **Loud** when `bad` is not empty (this includes "Docker is not answering"). Title: "Docker restarted: 2 services did not come back" (or "Server restarted: …"; `latest.what` names it). Detail: "Docker restarted at 10:04 UTC. Not healthy 2 min 10 s after that restart: shop/api (exited), blog/web (health check failed (HTTP 502)). Their logs are in the panel." At most 10 names are listed, then "and N more".
    - **The time is measured, never assumed** (R2): it is the check's own start time minus `latest.at`, rounded down to 10 s. It is never the fixed words "2 minutes later", because a late scheduler, a busy worker or a restart of ServerDock can delay the job.
    - With `events` > 1 the detail begins "Docker restarted 3 times between 10:01 and 10:04 UTC." and measures from the latest restart.
  - **Quiet** otherwise. Title: "Docker restarted: all 7 services came back". When some were not checked: "…; 1 not checked (a deploy was running)".
  - `docker_connection` titles say "Docker connection restored", never "Docker restarted".
  - `AlertOut.kind` doc and the web alert label ("Restart check") list the new kind.

### API and RPC summary

| Item | Change |
|---|---|
| `shield.status` `checks[]` | a fifth row `restart-needed`; a new `guide` field on `updates` and `restart-needed` |
| `activity.recent` | four new kinds; the `count` doc |
| `alerts.recent` | the new kind `host_restart` in the doc |
| `system.restart_recorded`, `system.restart_check` | new, system-only (not in REST or OpenAPI) |
| `serverdock status` | a Host line; `host` in `--json` |
| jobs | a new system kind `restart_check` |
| agent ops | **none new**: the check reuses `health_check` and the state map |

Regenerate the OpenAPI golden and `api-types.ts` (`make openapi`, `make web-types`).

### Part C — The guide

#### D9. `docs/guides/safe-server-updates.md`

This is a user guide in the voice of `docs/guides/first-deploy.md`, with short sections:

1. **What ServerDock does and does not do.** ServerDock never runs `apt`, restarts Docker or reboots the server. You do, when it suits you. ServerDock tells you what is pending (System updates), when a restart is needed (Restart needed), and whether your services came back afterwards.
2. **Before you start.** Open the panel, check that Needs attention is empty or understood, and check that recent database backups exist (Databases) and that a state backup ran (Settings › Backups and updates). Pick a quiet time.
3. **Update the packages:** `sudo apt update`, then `sudo apt upgrade`. Read the list before you answer yes. `apt list --upgradable` shows it beforehand. Automatic security updates (unattended-upgrades) may already install some of them.
4. **If Docker is in the list** (`docker-ce`, `containerd.io`). The guide states this plainly, from research note 07 (F2):
   - **Upgrading `docker-ce` restarts the Docker daemon once and stops every container.** Your apps are unreachable until their containers start again: expect tens of seconds.
   - **What comes back by itself depends on the restart policy.**
     - `always` and `unless-stopped`: the container starts again when Docker is back. (`unless-stopped` stays down only if it was stopped by hand before the upgrade.)
     - `on-failure` and `no`: the container **stays down**.
   - **ServerDock's services use `unless-stopped`.** ServerDock sets it on every container it creates for a service (`internal/deploy/spec.go`), its policy check refuses anything else, and a Compose file may say only `unless-stopped` or `always`. So your services come back, and ServerDock's reconnect also starts any of them that did not.
     - The only ServerDock container with policy `no` is the temporary BuildKit builder. It stays down until the next git build starts it again, which is expected.
     - Containers that ServerDock did not create keep their own policies.
   - **`live-restore`** (in `/etc/docker/daemon.json`) keeps containers running across a daemon restart **only between patch releases** (for example 28.3.1 to 28.3.3). Across a minor or major upgrade, plan for every container to stop.
   - **Upgrading `containerd.io` restarts containerd.** Running containers are **expected** to keep running (the container shims are not killed), but this is not guaranteed. When both packages upgrade together, as in a normal `apt upgrade`, the Docker restart above is what you will see.
   - **ServerDock keeps running.** It is a system service, not a container, and its unit only *wants* Docker. The panel stays reachable;
   - ServerDock notices the restart, starts any service that did not come back by itself, records "Docker restarted" in Recent activity, and checks every service two minutes later. You get a quiet message when all came back, and a loud one naming any that did not;
   - deploys started during the restart wait or fail honestly;
   - optional: to upgrade Docker separately, `sudo apt-mark hold docker-ce docker-ce-cli containerd.io`, and later `sudo apt-mark unhold …`. Do not leave it held: Docker's security fixes come through these packages.
   - The guide ends this section with a dated source line: "Sources: Docker's live-restore and restart-policy docs, and the docker-ce and containerd.io packaging, as of 2026-12-11 (research note 07)."
5. **Check ServerDock:** `sudo serverdock status` (the service is running, the installed program is the running one, and the Host line). Then check the panel: Overview, Needs attention, Recent activity.
6. **If "Restart needed" shows:** `sudo reboot` (or your provider's console). Your apps stop, usually for a minute or two. After the boot, Docker starts containers with a restart policy, ServerDock starts the rest, records "Server restarted", and checks every service two minutes later.
7. **Confirm the services are healthy:** the restart check's message, the Services list (every service Running, never Unknown), and each service's page for anything marked. What to do when one did not come back: open its logs, then Restart or Roll back.
8. **Troubleshooting:**
   - "Restart needed" says "Not checked on this system": what that means (not Ubuntu or Debian, a container install, or the flag cannot be read), and how to check yourself: `ls /run/reboot-required`;
   - Docker restarts are not detected (snap or rootless Docker): ServerDock still sees the connection drop and says "Docker connection lost and restored".

**Links to the guide:**
- the `guide` field on the System updates and Restart needed rows (D2), shown on the ShieldDock page and on the Overview entry (D4);
- `docs/shielddock.md` (`### updates` and `### restart-needed`);
- the "Server" or "Keeping it running" part of `docs/guides/first-deploy.md` (one line);
- `serverdock status`'s Host line (D5).

#### D10. UI screens

| Screen | Change |
|---|---|
| ShieldDock › Host checks | a fifth row "Restart needed" (word and glyph, detail, "Read by ServerDock just now"); rows with `guide` gain a second link, "How to update the server safely (opens GitHub)", with a hidden suffix ": <check title>" so the two links can be told apart in a links list. `withCommands` learns `sudo reboot`. The summary line counts 5 checks (it is computed). |
| Overview › Needs attention | the restart-needed entry text and its guide link (D4) |
| Overview › Recent activity | the four new lines (D7) |
| Settings › Notifications (alerts list) | the "Restart check" label for `host_restart` |

There is no new component, colour or dialog. A small HTML mockup (`docs/design/host-updates/`, labelled as a preview) shows the ShieldDock row in its three states, the Overview entry, and the activity lines at desktop and 390 px. The maintainer signs it off before step 5.

## Footprint budget

| Item | Expected | Gate |
|---|---|---|
| Idle RAM (S2, S4) | **No change.** No goroutine, timer, ticker or cache is added. `RestartWatch` holds one identity (about 100 B). | bench, batch 1 |
| Idle CPU | **No change.** Nothing runs at idle. | bench |
| Host checks | per 60 s cache miss **only when somebody looks**: one more `Lstat`; one `osrelease` read (≤ 256 B) and one `ReadDir` of `/boot` (a few dozen names); and, only when the flag is set, one read of at most 16 KiB. os-release is read at most 4 KiB. Plus the same once a day in the daily run's `Daily` step. | unit tests pin the caps |
| Per Docker (re)connect | 3 small file reads and one `Stat` (`boot_id`, the pidfile and its `Stat`, and `/proc/uptime`), and the `meta` read. **Writes only after a restart:** one `meta` write, one audit pair and one job row. An ordinary reconnect writes nothing. | `TestRestartWatchWritesOnlyOnChange` |
| Per restart | one `restart_check` job on the existing scheduler: ≤ 200 services, ≤ 3 `health_check` ops each, ≤ 120 s, on a worker that exists anyway; one alert. | unit tests; the Background work row of the scheduler gets the kind |
| Go binary | about +15 KB gzip, with no new module. **The release ceiling is 22 MB gzip** (21.79 MB measured). | the PR states the delta |
| SPA JS | **about +0.6 KB gzip, measured, with its own track `JS_TRACKS.hostUpdates`:** the guide link and `sudo reboot` (≈ 0.1 KB), the Overview entry (≈ 0.15 KB), four activity labels and one alert label (≈ 0.3 KB). **The raise is approved (Q4) and follows plan 0019's rule:**<br>1. Measure the total gzip JS before and after step 5, on the same build.<br>2. **E** = the measured delta rounded **up** to the next 100 B, **capped at 800 B**.<br>3. `JS_TRACKS.hostUpdates` = E.<br>4. **`BUDGET` = the smallest multiple of 500 B at or above the current `BUDGET` + E**. The current `BUDGET` is whatever is merged when step 5 lands, including plan 0019's raise. The reason is recorded in the comment above `BUDGET` and in the "SPA first load" row of `docs/architecture.md`.<br>5. If E would pass 800 B, cut code until it fits; do not raise further. Cut the Overview's custom text first (the generic "Warning: Restart needed." entry remains). | `size-check.mjs` |
| SPA CSS | none | — |
| Disk | two `meta` rows (< 200 B), audit rows per restart, alert rows pruned at 30 days as today | — |

`docs/architecture.md` changes:
- the **lazy list** adds "the restart watch: three small file reads and one `Stat` at each Docker events (re)connect, one `meta` write only after a restart";
- the **scheduler row** adds `restart_check` to the jobs its next-due timer can find ("2 minutes after the latest detected Docker or server restart; at most one queued, pushed later by a further restart");
- the **daily housekeeping row** adds "every run (whatever the task switches) observes the restart-needed check in its `Daily` step".

## Security notes

- **Files read, and as whom.** The service user (`serverdock`, not root) reads these:
  - `/run/reboot-required` (by `Lstat` only) and `/run/reboot-required.pkgs` (0644);
  - `/proc/sys/kernel/osrelease` (≤ 256 B) and the **names** in `/boot` (`ReadDir`; no file under `/boot` is opened). `/lib/modules` is never opened, because `ProtectKernelModules=yes` makes it inaccessible;
  - `/etc/os-release`;
  - `/proc/sys/kernel/random/boot_id` (0444) and `/proc/uptime`;
  - `/var/run/docker.pid` (0644), read and `Stat`ed.

  **No `/proc/<pid>` path is read.** The installed unit sets `ProtectProc=invisible` (`installtmpl.go:50`), which hides other users' processes from the service. **The plan keeps it as it is, and no unit hardening line changes.**
  - This is the same model as `hostsec.go`: the unit's `ProtectSystem=strict` allows reads, and nothing needs root. `serverdock status` reads the same files with the same code, whoever runs it.
  - **Nothing is executed and nothing is written outside the database.** All paths are constants. The PID from the pidfile is parsed with `strconv` and stored as a number. It is never used to build a path, so it cannot become a path traversal.
- **Hostile or odd content.** Every read is capped (16 KiB, 4 KiB, 64 B). Package names must match the Debian name pattern, and anything else is dropped, so no control character, markup or long string reaches the panel, an alert or the terminal. A pidfile that is not a regular file, or whose content is not a positive integer, is unknown. A stale pidfile left by a killed dockerd is a known limit (D6): it can hide nothing worse than one restart until the next real start rewrites the file. Every failure is "unknown", never a guess. An unknown reading never overwrites a stored known one.
- **Text that leaves ServerDock** (alerts to e-mail, Telegram and webhooks): fixed words, times, counts, validated `<project>/<service>` names, and an HTTP status number. It never contains app output, error text, a path, a package version string beyond the validated name, or a secret. A sentinel test checks this.
- **New actions.** Both are system-only (`ConsoleOnly` with a `System` reason). Sessions, tokens, MCP, webhooks and a console admin are all denied, and REST and OpenAPI do not list them. The inputs are an enum and a bounded time. They are audited intent-first, then outcome. They are not destructive, so `TestEveryUnattendedDestructiveActionIsListedInTheThreatModel` is unaffected. `docs/security.md` lists them with the other system-only actions.
- **Activity.** It still never selects `args_json` or `error`. The new targets are parsed against a strict pattern (`^(docker|server|docker_connection) <RFC 3339>$` and `^(docker|server|docker_connection) \d{1,4}$`); anything else drops the item.
- **A spoofed restart** would need someone able to write `/run` or `/var/run/docker.pid` (or to touch its mtime), which means root. The worst a fake "restart" can do is queue one bounded read-only check and send one alert.
- **What tokens and MCP can newly read:** the restart-needed row (package names) through `shield.status`, and the new activity kinds. Both are facts about the host of the same kind as the updates row.
- `security` review is **required** for batch 1.

## Steps

There are two batches, each one PR with one combined review (the lighter review process). Each step fits one implementer session.

### Batch 1 — Go and the guide

**Step 1. Restart needed (D1–D3, D5, D9).**
- **F1 and F2 are resolved** by `docs/research/07-host-update-facts.md`. Step 1 builds D1's two signals as written. F3 is not needed (R1).
- `checks.RebootRequired` with its constants and caps.
- The `restart-needed` row, `HostCheck.guide`, `GuideURL`, and `ObserveQuiet` for this row in `status`.
- `HostChecks.ObserveRestartNeeded`, called from the server's `Housekeeping.Daily` function, which runs on every daily run whatever the task switches (wired in `cmd/serverdock`, R3).
- The `serverdock status` Host line and the `host` JSON.
- **Write `docs/guides/safe-server-updates.md` now**, so the `guide` link never points at a missing file. Add the `### restart-needed` section and the guide links in `docs/shielddock.md` (and update the Alerts table: "Host check: restart-needed opens quiet").
- The OpenAPI golden and `api-types.ts`.
- Test: Go items 1–5.

**Step 2. The restart watch and recording (D6, D7).**
- `ReconcilerConfig.OnConnected` with `first` and `dockerEnded` (sticky).
- `deploy.RestartWatch`:
  - the identity: `boot_id`, the pidfile's PID, and one `Stat` for its inode and mtime in nanoseconds. Add `checks.FS.Stat` with `Ino` and `ModTimeNS` if `FileInfo` lacks them;
  - the `restart_watch` meta row, where an unknown reading never overwrites a known value;
  - the six-row decision table;
  - the log-once line.
- `system.restart_recorded` (system-only, writing the meta row in its effect).
- The `activity.recent` allowlist, kinds, target parsing and `count` doc.
- `docs/security.md` lines; `docs/architecture.md` lazy-list line.
- Test: Go items 6–10.

**Step 3. The restart check and the alert (D8).**
- The `restart_check` system kind, and `jobs.EnqueueRestartCheck`: insert, or update the queued row (`run_after` and `latest`) in one transaction (R2). Then the enqueue from `RestartWatch`, `system.restart_check`, `RestartWatch.Check`, `alerts.KindHostRestart` and `Engine.RestartChecked` (once per key, loud or quiet).
- The `AlertOut` doc; the `docs/architecture.md` scheduler row.
- Bench: S2 and S4 idle RSS and CPU against `main` (median of 3), and the binary delta.
- Test: Go items 11–16, plus integration items I1 and I2.

### Batch 2 — screens, docs and the site

**Step 4. Mockup.** The mockup in `docs/design/host-updates/` (D10), signed off by the maintainer before step 5. It may be made during batch 1.

**Step 5. Web.**
- The ShieldDock row and guide link, `sudo reboot` in `withCommands`, the Overview entry (`Entry.guide`), the activity labels, and the alert label.
- Measure the JS, then add `JS_TRACKS.hostUpdates` = E and set `BUDGET` by the rule in the Footprint table (E capped at 800 B; `BUDGET` the smallest multiple of 500 B at or above the current `BUDGET` + E).
- Test: e2e items E1–E6.

**Step 6. Docs, site and screenshots.**
- `docs/features.md`:
  - the ShieldDock host checks row: "SSH password sign-in, system updates, restart needed, open ports, firewall";
  - the alerts row: "a check that every service came back after Docker or the server restarted".
- `docs/guides/first-deploy.md`: one line linking the guide.
- `CHANGELOG.md` `## Unreleased`: a "Host update awareness (plan 0023)" section. Upgrade note: a fifth host check, and the `guide` field.
- **Website** (`site/src/pages/features/index.astro`):
  - the ShieldDock card: "Checks for SSH password sign-in, system updates, a restart the updates need, open ports and the firewall, …";
  - the M8 card: "…, and a check that every service came back after Docker or the server restarted".
  - If the Overview capture shows Needs attention, add the restart-needed row to the `screens.capture.ts` mocks and refresh the Overview screenshot in `site/src/data/screens.json`. Put the batch screenshots in `docs/design/host-updates/shots/`.
- `docs/roadmap.md`: the ShieldDock host checks line names restart-needed.
- Test: e2e item E7, and the capture.

## Test plan

**Go unit** (`go test ./...`, `make lint`, the OpenAPI golden). All use the in-memory `checks.FS` fake (`newMemFS`), fake clocks and fake ops.

1. **`RebootRequired`:**
   - Ubuntu os-release with no flag gives Off.
   - The flag with a `.pkgs` file holding duplicates, CRLF lines, a line with an ESC sequence, a line with spaces, an upper-case name and 60 valid names gives On, the valid names de-duplicated in order, 50 kept, `More` = the rest, and the bad lines dropped.
   - The flag with no `.pkgs`, or a `.pkgs` over 16 KiB, or with `EACCES`, gives On with `ListRead=false`.
   - `Lstat` `EACCES` on the flag gives Unknown "could not be read".
   - Debian (`ID=debian`), and Mint-like (`ID_LIKE="ubuntu debian"`), are read. Fedora, Alpine, a missing os-release and an unreadable one give Unknown "Not checked on this system".
   - `inContainer` gives Unknown.
   - The flag's content is never read (the fake fails any `ReadFile` of it).
   - **The kernel signal (F1), `TestRebootKernelSignal`:**
     - running `6.8.0-51-generic` with `/boot` holding `vmlinuz-6.8.0-51-generic`, `vmlinuz-6.8.0-52-generic`, `vmlinuz` and `vmlinuz.old` gives On, `Newer` = `6.8.0-52-generic`, with no flag;
     - `6.8.0-100-generic` beats `6.8.0-99-generic` (dpkg order). A table test for `debVersionCompare` also covers `~`, letters against digits, and equal strings;
     - an installed `6.8.0-60-lowlatency` does not flag a `generic` server;
     - Debian `6.1.0-28-cloud-amd64` compares only with `cloud-amd64` releases;
     - newest installed equal to or older than running gives a readable "no";
     - a name with a space, a control character or `../` is dropped;
     - only names are listed: the fake fails any `ReadFile` under `/boot`.
   - **Combining (F1):**
     - Debian with no flag and kernel "no" gives Off, with the Debian text;
     - **Debian with no flag and `/boot` unreadable (or `osrelease` unreadable) gives Unknown, "Not checked on this system", never Off;**
     - Ubuntu with no flag and `/boot` unreadable gives Off, with the Ubuntu text minus the kernel clause;
     - Ubuntu with the flag present and kernel "no" gives On, from the flag;
     - Debian with the flag present gives On (a "yes" is believed on any Debian-like system);
     - the flag `EACCES` together with `/boot` unreadable gives Unknown.
   - **Under the unit (`ProtectKernelModules=yes`):** the fake answers `ENOENT` (as an inaccessible path) for `/lib/modules` and `/usr/lib/modules`, and the result does not change. The code never opens them.
2. **The row:**
   - five rows in order;
   - the three state texts, with at most 5 names and "and N more" counting correctly with `More`;
   - unknown is never `ok`;
   - `guide` is set exactly on `updates` and `restart-needed`, and `docs` is `DocsURL#restart-needed`;
   - the existing four-row tests are updated.
3. **The episode:**
   - `status()` opens a **quiet** episode for restart-needed (`Transition.Episode.Quiet`) and loud ones for the others;
   - two looks give one transition;
   - Unknown neither opens nor closes;
   - OK for an hour (fake clock, two looks) closes it, and a new flag opens a second episode with a second alert (`TestRestartNeededAlertsOncePerEpisode`).
4. **The daily read (R3):**
   - every daily run calls `ObserveRestartNeeded` once, and observes no other host check (the fake episodes record keys);
   - **with the `shield_digest` switch off, and with every other switchable task off**, a run still observes it, and a flag present then opens the quiet episode (`TestDailyRestartNeededIgnoresTaskSwitches`).
5. **`serverdock status`:** the three Host texts and the `host` JSON; control characters are replaced; the read happens with no database.
6. **Identity reading:**
   - a pidfile with `"12\n"`, `"-1"`, `"abc"` or 40 bytes: only the first is accepted;
   - the pidfile as a directory or a FIFO gives unknown;
   - its `Stat` gives the inode and mtime in nanoseconds;
   - a pidfile rewritten with the same PID but a new mtime (or a new inode) is a different identity;
   - a `boot_id` that is not a UUID gives unknown;
   - the display time is the pidfile's mtime in UTC, to the second;
   - **`TestIdentityWithProcPidHidden` (R1):** the fake FS answers `ENOENT` for every `/proc/<pid>/…` path, as `ProtectProc=invisible` does, and the identity is still fully known. The fake also fails the test if any `/proc/<digits>/` path is opened at all.
7. **The decision table (`TestRestartWatchDecisions`):** every row of D6, with the fake files and a fake meta:
   - row 1, the baseline, is silent;
   - row 2, a reboot, gives only a server event, also with the pidfile unreadable;
   - row 3, a changed daemon (a new mtime, the same PID), gives a docker event at the new mtime, also when `first` is true;
   - row 6, a ServerDock-only restart, gives none and writes nothing;
   - **row 4 (R4), stored unknown and now known within the same boot:** stored silently with no event when `first`, or when `!dockerEnded`; `docker_connection` is recorded when `!first && dockerEnded`;
   - **row 5 (R4), stored known and now unknown:** the stored identity is **not overwritten** (the meta value is byte-for-byte the same afterwards). A later known reading equal to the stored one gives no event, and a different one gives a docker event;
   - an unknown identity with `dockerEnded` and `!first` gives `docker_connection`, and with `first` none;
   - `dockerEnded` false (a reconnect after `errRoutesNotApplied`) gives none;
   - `boot_id` unknown now with a changed pidfile gives a docker event, and the stored `boot_id` is kept.
8. **`TestRestartWatchWritesOnlyOnChange`:** 50 ordinary reconnects make zero writes (counted by the store fake). One restart makes exactly one meta write, one audit pair and one job row.
9. **Reconciler:** `OnConnected` is called once per successful connection, with `first` true only once. `dockerEnded` is true after a stream EOF, including after failed opens in between, and false after `errRoutesNotApplied` or `errTooManyEvents` (`recOps` fake). `TestBackoffOnlyWhileDown` and the idle goroutine count after READY are unchanged.
10. **The system-only actions:** a session, a write token, an admin token, MCP, a webhook and a console admin are all denied. The `SystemInvoker` is allowed. They have intent and outcome rows, are absent from the OpenAPI golden, and REST answers 404. `Validate` refuses a bad `what` and an `at` outside the window.
11. **Activity:**
    - the four kinds;
    - `at` comes from the target, and the items sort by it;
    - a malformed target drops the item;
    - `count` is set on `restart_checked`;
    - the allowlist SQL equals the map (the existing test);
    - `args_json` is still never selected (the existing query test).
12. **The check job (R2):**
    - the first restart inserts one row, with `run_after` = now + 2 min and `first` = `latest`;
    - a second restart 90 s later, while the row is queued, leaves **one** row whose `run_after` = the second notice + 2 min, `latest` = the second event, `first` unchanged, and `events` = 2. A test hook between the read and the write shows the insert-or-update is one transaction;
    - a restart while the check is **running** inserts a new queued row and does not touch the running one;
    - the alert key is built from `first`, and the detail measures from `latest` with the check's real start time: a job delayed to 5 min 20 s after the latest restart says "5 min 20 s", never "2 minutes";
    - with `events` = 3, the detail says "3 times between …";
    - the scheduler is notified after an update, so its timer moves to the later `run_after` (fake timer);
    - the row survives a simulated restart (store reopen).
13. **The check:**
    - all running and healthy gives a quiet alert, "all N came back", and audit `ok`;
    - an exited service gives a loud alert naming it "(exited)";
    - an HTTP check failing 3 times gives a loud alert "(health check failed (HTTP 502))";
    - a check failing once and then passing counts as healthy;
    - a `running`-kind check needs no op;
    - a service with a queued job is "not checked" and is not bad;
    - `Up()` false gives a loud "Docker is not answering";
    - the 120 s deadline (fake clock) lists the rest as "time ran out";
    - 15 bad services give 10 names and "and 5 more";
    - more than 200 services: only 200 are checked, and the rest are said "not checked (more than 200 services)".
14. **The alert:**
    - key `host_restart:<what>:<unix>`;
    - a retried job sends nothing new (one row, one send);
    - quiet uses the non-loud cap slice and loud uses the reserve;
    - `docker_connection` titles never say "restarted".
15. **Sentinel:** a service whose health check returns a body containing a token-like sentinel. The sentinel is absent from the alert title and detail, the audit row and `activity.recent`.
16. **No package-level work** in the new files (`TestNoPackageLevelWorkInNewPackages`), and `make lint` is clean.

**Integration** (CI, real Docker):
- **I1** (`internal/deploy/reconciler_integration_test.go`, which already restarts Docker): after `systemctl restart docker`, a `system.restart_recorded` row with `what=docker` and an event time after the restart (the CI runner has `/var/run/docker.pid`). The `restart_check`, run with a test delay of 5 s through the config field, reports the test service healthy and raises a quiet alert.
- **I2** (`internal/e2e`, the host harness): this runs ServerDock **under the real installed unit**, so `ProtectProc=invisible` and the other hardening lines apply (R1). `TestE2EDockerRestartRecordedAndChecked` restarts `docker.service` with a deployed nginx service. It checks that ServerDock is not restarted (`InvocationID` unchanged), that `activity.recent` has `docker_restarted` (not `docker_reconnected`, which proves the identity was readable under the unit) with the pidfile's new mtime, and that within 4 minutes the alert row `host_restart:docker:*` exists, quiet. A second service whose image exits after the restart (a `sh -c 'test -f /flag || exit 1'` image built in the harness) makes it loud and names that service. `TestE2ERebootRequiredRow`: `sudo touch /run/reboot-required` and write a `.pkgs` file, and `shield.status` shows the warning with the names; remove both, and the row is `ok` after the cache's 60 s (or a restart). A real host reboot is not done in CI: decision-table unit tests plus the manual check below.

**Web e2e** (Playwright, mocked actions, with the existing axe, 200 % zoom and forced-colours runs):
- **E1:** ShieldDock in warning shows the "Restart needed" row with its word, glyph and detail, and the guide link (exact accessible name "How to update the server safely (opens GitHub): Restart needed", https href, `target=_blank`, `rel=noopener noreferrer`).
- **E2:** Unknown shows "Not checked on this system …" and the word "Unknown", never "OK".
- **E3:** the System updates row has its guide link, and `sudo reboot` and `sudo apt upgrade` render as `<code>`.
- **E4:** the Overview's Needs attention has the restart-needed entry with the package text and two links. It is absent when the row is `ok` or `unknown`, and has no Dismiss button.
- **E5:** Recent activity shows the four lines with their times, and "2 services did not come back healthy after the restart".
- **E6:** the alerts list labels `host_restart` as "Restart check". The summary "All 5 host checks are OK" (existing tests updated from 4).
- **E7:** the screenshot capture runs with the new mocks.

**Manual check on a 1 GB VPS** (Ubuntu 24.04, the release candidate build):
1. Run `apt upgrade` with a kernel update pending. The row turns Warning with `linux-image-…`, the Overview entry appears, and **one** quiet alert arrives. Reloading the panel ten times sends nothing more.
2. `sudo systemctl restart docker`. Recent activity shows "Docker restarted · hh:mm" with Docker's real start time. About 2 minutes later a quiet message says all services came back. `serverdock status` still shows the service running with the same main PID.
3. Deploy a service with an HTTP check on a path that returns 500 after a restart. Restart Docker: a loud message names it.
4. `sudo reboot`. After the boot: "Server restarted · hh:mm" (the boot time), one check message, the Restart needed row is OK, and no separate "Docker restarted" line appears.
5. On a Debian 12 VPS without `unattended-upgrades`: install a newer kernel, and the row says "a newer kernel … is installed" with no flag present. After the reboot, the Debian Off text appears. Under the installed unit, confirm the `/boot` listing works. On a Fedora VPS, if available: "Not checked on this system".
6. Follow the guide end to end on the first VPS, and fix any step that does not match.
7. Idle RSS (S2) before and after: unchanged within run-to-run spread.

## Required reviews

| Review | Why |
|---|---|
| `reviewer` | the plan, then each batch |
| `security` | **required, batch 1:** new host file reads, PID-derived `/proc` paths, two system-only actions, alert text sent off the server, and activity parsing |
| `systems` | **required, batch 1:** restart identity and its persistence, the decision table, the sticky `dockerEnded`, the job's interaction with deploys and auto-updates, and a restart during the check |
| `footprint` | **required:** the "no idle cost" claim (bench), the binary delta, and the JS track with the `BUDGET` question |
| `accessibility` | **required, batch 2:** the new row, the second link and its name, the Overview entry, and the activity lines (mockup and screenshots) |

## Defaults (accepted by the maintainer, 2026-12-11)

| # | Question | Decision |
|---|---|---|
| Q1 | Observe "Restart needed" only when someone looks, or also daily? | **Also once a day**, for this check only, from the daily run's always-run `Daily` step, not from a switchable task (R3). Otherwise an unopened server never alerts. It is two file reads in an existing daily job, with no timer. |
| Q2 | Loud or quiet "Restart needed" alert? | **Quiet**, one per episode. A restart is needed but not urgent. |
| Q3 | Delay and depth of the restart check? | **2 minutes after the latest restart** (R2), one pass, up to 3 health tries 5 s apart per service, ≤ 120 s in all, ≤ 200 services. **Loud** only when a service is not running or not healthy, or Docker does not answer; **quiet** otherwise, naming any that were not checked. |
| Q4 | JS budget | **Approved** under the maintainer's standing approval for measured raises. E is the measured track rounded up to 100 B, capped at 800 B, and `BUDGET` is the smallest multiple of 500 B at or above the current `BUDGET` + E (plan 0019's rule; see Footprint). |
| Q5 | Detection when the pidfile cannot be read | Record "Docker connection lost and restored (ServerDock could not tell whether Docker restarted)" and still run the check. Never claim a restart it cannot prove. |
| Q6 | Debian | Settled by F1: the flag is a "yes" signal only, and the kernel comparison from `/boot` is the second signal. When neither can be read, the row says "Not checked on this system". |
| Q7 | Package list shown | At most **5 names** in the row and the Overview, then "and N more". At most 50 are kept in memory. Only valid Debian package names are kept. |
| Q8 | Website docs | The guide stays on GitHub, as the other guides do. The site publishes no guides today, and adding `docs/guides/` to the code-owned allowlist is a separate decision. |
| Q9 | `serverdock status` | **Yes**, a Host line for Restart needed, so the guide's "check `serverdock status`" step shows it. |

## Review round 1

The review verdict was CHANGES NEEDED (2026-12-11). Each finding and where it is resolved:

| # | Finding | Resolution | Where |
|---|---|---|---|
| R1 | The installed unit sets `ProtectProc=invisible` (`installtmpl.go:50`), so `/proc/<pid>/comm` and `/proc/<pid>/stat` of root's dockerd are hidden, and that identity would always be unknown. | The daemon identity is now `boot_id` + the PID from `/var/run/docker.pid` + the pidfile's inode and mtime in nanoseconds, from one `Stat`. The pidfile's mtime is shown as the daemon's start time. Every `/proc/<pid>` read is dropped, and so is fact check F3 (`USER_HZ`). `boot_id` and `/proc/uptime` are not per-process and still work. The unit is not changed. I2 runs under the real installed unit, and a unit test hides `/proc/<pid>` (ENOENT) and still gets a known identity. | D6 identity table and notes; Security notes; Step 1 gates; Step 2; Go tests 6 and 7 (`TestIdentityWithProcPidHidden`); I2 |
| R2 | A second restart inside the 2-minute window joined a check that could run seconds after it. | When a `restart_check` row is already queued, `EnqueueRestartCheck` moves its `run_after` to the latest restart + 2 min and records the latest event in the payload, in the same transaction. A running check is not touched, and a new row follows it. The alert key stays on the first event. The detail states the measured time since the latest restart (and "N times between …" when there were several), never a fixed "2 minutes". | D8 (queuing, the alert); Footprint (architecture scheduler row); Step 3; Go test 12; Q3 |
| R3 | The daily Restart needed read sat in the switchable `shield_digest` task, so turning the digest off would silence it. | The call moves to the server's `Housekeeping.Daily` function, which every daily run calls from `CertificatesTask` before any switchable task. If that task proves switchable, the call goes into the job runner before the task loop. A test turns every switch off and still sees the observation. | D3; Footprint (daily row); Step 1; Go test 4; Q1 |
| R4 | An unknown reading could overwrite a known stored identity, and "stored unknown, now known" had no row. | An unknown value never overwrites a known stored one. The new row 4, "stored unknown, now known, same boot", stores it silently, and records `docker_connection` only when `!first && dockerEnded`. Row 5 keeps the stored identity when the reading is unknown. Both are in `TestRestartWatchDecisions`. | D6 (stored state, rows 4 and 5); Security notes; Go test 7 |
| R5 | The budget wording was loose and named a binary ceiling that is not decided. | The JS row states plan 0019's rule: E is the measured track rounded up to 100 B, capped at 800 B; `BUDGET` is the smallest multiple of 500 B at or above the current `BUDGET` + E. Q4 is approved. The binary row says the ceiling is 22 MB gzip, and the 22.5 MB mention is removed. | Footprint (Go binary and SPA JS rows); Step 5; Q4 |

F1 and F2 were resolved after the approval (see "Fact checks resolved" below).

## Fact checks resolved

**F1 and F2 resolved, 2026-12-11**, from [research note 07](../research/07-host-update-facts.md). Earlier drafts called it note 09; it took number 07.

| # | Finding | What changed in the plan |
|---|---|---|
| F1 | Ubuntu writes `/run/reboot-required` reliably for kernel updates (and for libc6). Stock Debian 12 and 13 write it only when `unattended-upgrades` is installed: `linux-base` 4.13+ with its hook is only in forky/sid and backports. Debian's `libc6` never writes it. | D1: the flag is a **"yes" signal only**, and its absence counts as "no" on Ubuntu alone. A second signal compares the running kernel (`/proc/sys/kernel/osrelease`) with the newest installed `/boot/vmlinuz-*` name, using the same flavour and dpkg version order. When neither signal can be read, the row says "not checked". `/lib/modules` is not used, because the unit's `ProtectKernelModules=yes` makes it inaccessible. `/boot` stays readable under `ProtectSystem=strict`, and `/proc/sys` stays readable under `ProtectKernelTunables=yes`. D2 gains the kernel and Debian texts. Go test 1 and manual check 5 cover it. |
| F2 | Upgrading `docker-ce` restarts dockerd once and stops every container. `always` and `unless-stopped` come back; `on-failure` and `no` stay down. `live-restore` holds only across patch releases. Upgrading `containerd.io` restarts containerd, and containers are expected (not guaranteed) to survive. | D9 section 4 states this plainly, with a dated source line. It says that ServerDock's services use `unless-stopped` (`spec.go:82`, enforced by `policy/create.go:308`; Compose allows `unless-stopped` or `always`), and that only the temporary BuildKit container uses `no`. |
| F3 | Not needed: no `/proc/<pid>` path is read (R1). | none |

## Review round 2 (security and systems) and deviations

| # | Finding | What was done |
|---|---|---|
| S1 | Debian can replace the running kernel's file in place (the same version string), which the "newer version" rule cannot see. | `RebootRequiredAt` also `Lstat`s `/boot/vmlinuz-<running>`: if its change time (`st_ctim`, new in `FileInfo.CtimeNS`) is later than the boot time (now minus `/proc/uptime`, plus 30 s of slack) the state is on, and the row says the running kernel's file was replaced after the server booted. `ProcSubset=pid` would hide `/proc/uptime`; with no uptime the signal says nothing. |
| S2 | On Debian "no restart needed" over-claims: only the kernel was looked at. | Status JSON `host.restart` is `not_needed` on Ubuntu and `kernel_current` on Debian, with the text "Host:      no kernel restart needed (Debian does not flag other updates)" (D5 above). `TestStatusHostLine`. |
| S3 | The check was not queued when only the audit outcome could not be written. | The check is queued when the action's error is nil, `audit.ErrAuditOutcome`, or its output says `Recorded`. **Deviation:** the restart watch's own state and the audit row are two transactions (the action's `meta` write, then the audit outcome), so one can succeed without the other. The state is what makes the restart "seen once", so the check follows the state. `TestRestartWatchQueuesAfterRecordedRestart`. |
| S4 | Times were clamped to now, which invents a time. | A time that is missing, older than 30 days or in the future is not used: the event carries `Unknown` and the time it was noticed. The audit target is `<kind> noticed <RFC 3339>`, Recent activity sets `time_unknown`, and the alert says "the time of the restart is not known; ServerDock noticed it at ...". The boot time comes from `/proc/uptime`, and every time of the watch uses its one clock (`Now`). |
| S5 | `ProcSubset=pid` on the unit would hide `/proc/sys` and `/proc/uptime`. | The doctor's unit check (`unit-overrides`) warns when `systemctl show` reports `ProcSubset=pid`. |
| S6 | "Docker did not answer" was recorded as one service that did not come back. | `system.restart_check` has its own `docker_down` input, the target `<kind> docker_down`, the Recent activity kind `restart_docker_down` and its own label. |
| S7 | A service whose state was not known yet counted as Bad. | It goes to "not checked" with the fixed reason "its state was not known yet". |
| S8 | A mostly unchecked result could be quiet. | The alert is loud when more services were not checked than were. |
| S9 | An agent restart can end the events call. | Documented on `ReconcilerConfig.OnConnected`: it can set `dockerEnded`, which records "Docker connection lost and restored", never "Docker restarted". |
| S10 | The count caps differed (10000 and 9999). | Both are 9999. |
