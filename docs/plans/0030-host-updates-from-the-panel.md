# Plan 0030 — Server (Linux) updates from the panel: check, install and restart from Settings › Updates

**Status:** DRAFT. Needs reviewer approval before the implementer starts. Ships in the same PR as M10a (branch `claude/gracious-euler-svaajc`).

**Author:** planner (AI) · **Date:** 2026-12-13

**Roadmap:** Phase 1, the ShieldDock host line (`docs/roadmap.md` line 129) and plan 0023 (host update awareness). This plan turns "announced" into "run from the panel".

**Maintainer request (2026-12-13, verbatim):** "Also one important thinks in seeting / Like linux updates and like so / They need to be run from the dashboard itself / Not just announced".

**Binding inputs:**
- The adviser's recommendation (2026-12-13). It is binding direction, and D1 to D12 follow it.
- `CLAUDE.md`; ADR 0016 (install shape, the root wrapper); ADR 0018 (self-update as a system job); ADR 0019 (decision 3: the panel never triggers root); **ADR 0028** (proposed with this plan, which amends ADR 0019 decision 3 for this case only).
- Plan 0023: `checks.UpdatesFromFiles` and `checks.RebootRequired`, the `restart-needed` row, `RestartWatch` (boot_id, D6), and the safe-update guide.
- Code: `cmd/serverdock/installtmpl.go` (the unit and the wrapper), `cmd/serverdock/installenv.go` (paths, `installEnv`, fixed-PATH runners), `internal/installsteps` (`Place`), `internal/checks/hoststatus.go` (the root-written, service-read file pattern), `internal/actions` (`Sensitive`, `SessionOnly`, `ConsoleOnly`, `RiskDestructive` + `Confirm == target`), `internal/jobs/system.go` (system kinds, lock keys, `EnqueueUpdate`), `internal/jobs/scheduler.go` (`Pause`/`Paused`; a job cancelled with `ErrShutdown` stays `running` for the boot pass), `internal/deploy/interrupted.go` (`KindUpdate` is skipped and settled later), `internal/update` (`update.json`, phase `trial`), `web/src/routes/(shell)/settings/updates/+page.svelte`, `web/src/lib/FormDialog.svelte` (typed confirmation).

## Out of scope

- `apt full-upgrade`, `dist-upgrade`, `autoremove`, release upgrades (`do-release-upgrade`), holding or pinning packages.
- Restarting Docker or single services from this page. A reboot is the only restart.
- Scheduling, maintenance windows, automatic installs. `unattended-upgrades` stays the admin's own setting; the page only shows whether it is on (existing `Updates.Automatic`).
- Any package name, version, flag or source chosen in the panel. The panel sends no argument.
- Remote agents (Phase 2). Only the control node's own host.
- The RHEL family (`dnf`), snaps, flatpaks, firmware (`fwupd`), Livepatch.
- Container installs: no units, the panel says so.
- Recent activity lines for these runs (a follow-up; the audit log has them).
- The ShieldDock deadman itself (plan 0015 P3). This plan only adds the hook that refuses while one is armed (D9).

## Design

### D1. The trigger: three path units, a file's existence only

The installer writes six static root files (root 0644), each starting with `unitHeader`:

```ini
# /etc/systemd/system/serverdock-host-update-<kind>.path
[Unit]
Description=ServerDock: <kind> when the panel asks (server updates)
[Path]
PathExists=/var/lib/serverdock/host-requests/<kind>
Unit=serverdock-host-update-<kind>.service
TriggerLimitIntervalSec=60s
TriggerLimitBurst=5
[Install]
WantedBy=paths.target

# /etc/systemd/system/serverdock-host-update-<kind>.service
[Unit]
Description=ServerDock: server update (<kind>)
After=network-online.target
[Service]
Type=oneshot
ExecStart=/usr/local/bin/serverdock host-update run <kind>
TimeoutStartSec=<check 20min | upgrade 2h | reboot 2min>
```

- `<kind>` is one of `check`, `upgrade`, `reboot`. It is written by the installer from a constant list, never from input.
- The request directory `/var/lib/serverdock/host-requests/` is created by the installer (owner `serverdock`, 0700). The service writes an empty file `<kind>` there (`O_CREAT|O_EXCL|O_NOFOLLOW`, 0600). **Nothing in the file is ever read.**
- `ExecStart` is the **wrapper** (ADR 0016), so root runs only a verified copy of the binary, never the service-writable `DATA/bin/serverdock`.
- The service unit is not hardened beyond the defaults: apt needs to write the system. It has no `Restart=`. The upgrade timeout is long on purpose: killing dpkg halfway is worse than waiting (the status then says to run `sudo dpkg --configure -a`).
- `TriggerLimit*` stops a loop if the file cannot be removed (F3).

### D2. Root: `serverdock host-update run <kind>`

A new root-only subcommand in `cmd/serverdock/hostupdate.go`, with a test env like `installEnv` (root prefix, fake runner, fake clock). In order:

1. **Who and what.** `euid == 0`, otherwise exit 2. `kind` must be one of the three constants, otherwise exit 2. No other argument is accepted.
2. **Consume the request without following it.** Open `/var/lib/serverdock` with `O_DIRECTORY|O_NOFOLLOW`, then `openat(host-requests, O_DIRECTORY|O_NOFOLLOW)`. `fstat` it: a directory owned by the `serverdock` uid and not writable by group or others. `fstatat(<kind>, AT_SYMLINK_NOFOLLOW)` for its mtime, then `unlinkat(<kind>)`. A missing entry exits 0 with nothing done (a spurious trigger). The unlink comes first, so the path unit does not trigger again. Any check failing: unlink anyway when possible, record `refused` (D3), exit 0.
3. **One run at a time.** `flock(LOCK_EX|LOCK_NB)` on `/run/serverdock-host-update.lock` (root 0600). Held: `refused`, reason `busy`. Also refused while `/run/serverdock-install.lock` (`instLock`) is held, with the same lock mechanism `install` uses: reason `serverdock_upgrade`.
4. **Guards** (each a fixed reason code, D3):
   - `unsupported`: not Debian or Ubuntu (`ParseOSRelease`), `apt-get` missing, or `RunningInContainer`;
   - `deadman`: `checks.HostChangeArmed` is true (D9);
   - `stale`: the request's mtime is more than 120 s old or more than 60 s in the future (a leftover from before a crash or boot must not start an upgrade);
   - reboot: `too_soon` when `/proc/uptime` is under 600 s; `dpkg_busy` when a non-blocking `F_SETLK` write lock on `/var/lib/dpkg/lock-frontend` fails (the lock is then held until `systemctl reboot` returns, F5);
   - upgrade: `no_check` when the status file has no successful `check` in the last 24 h; `low_disk` when `/var` has under 500 MiB free (`statfs`).
5. **Run.** `seq` = last `seq` + 1; status `running`; the log file is truncated. Programs run with a fixed argument vector, stdin `/dev/null`, and this environment only: `PATH=/usr/sbin:/usr/bin:/sbin:/bin`, `LC_ALL=C`, `DEBIAN_FRONTEND=noninteractive`, `NEEDRESTART_MODE=l`, `APT_LISTCHANGES_FRONTEND=none`. stdout and stderr go through the sanitizer (D4) to the log.
   - **check:** `apt-get -o DPkg::Lock::Timeout=300 update`, then `apt-get -s -o Debug::NoLocking=1 --with-new-pkgs upgrade`. The `Inst` lines are parsed (D5).
   - **upgrade:** `apt-get -y -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold --with-new-pkgs upgrade`. It does **not** run `apt-get update`: it installs from the lists the last check previewed. Afterwards the simulated upgrade runs again to refresh the counts, and `checks.RebootRequired` is read.
   - **reboot:** write status `rebooting` with the current `boot_id` (synced), then `systemctl reboot` (no `--force`). Exit.
6. **Finish.** Status `succeeded` or `failed` with the exit code and a fixed reason (`apt_failed`, `dpkg_interrupted` when the output names `dpkg --configure -a`, `timeout`). Exit 0 unless writing the status itself failed (then exit 1, so `systemctl status` shows it).

### D3. Status and log files (root writes, service reads)

New in `internal/checks/hostupdates.go`, the same pattern as `hoststatus.go` (strict decoder, `DisallowUnknownFields`, one document, enumerations, root-owned, not group or world writable, no link):

- Directory `/var/lib/serverdock-host/updates/` (root 0755).
- `status.json` (0644, at most 64 KiB, `Format: 1`):

```go
type HostUpdates struct {
    Format    int        `json:"format"`
    Seq       int64      `json:"seq"`        // +1 per run, any kind
    Run       *UpdateRun `json:"run,omitempty"`        // the latest run
    LastCheck *CheckResult `json:"last_check,omitempty"` // the latest successful check, or the refresh after an upgrade
}
type UpdateRun struct {
    Seq        int64     `json:"seq"`
    Kind       string    `json:"kind"`   // check | upgrade | reboot
    State      string    `json:"state"`  // running | succeeded | failed | refused | rebooting
    Reason     string    `json:"reason,omitempty"` // a fixed code from D2
    ExitCode   int       `json:"exit_code,omitempty"`
    StartedAt  time.Time `json:"started_at"`
    FinishedAt time.Time `json:"finished_at,omitzero"`
    BootID     string    `json:"boot_id,omitempty"` // set with rebooting
    LogBytes   int64     `json:"log_bytes"`
    LogCut     bool      `json:"log_cut,omitempty"`
    RestartNeeded checks.Tri `json:"restart_needed,omitempty"` // after an upgrade
}
type CheckResult struct {
    At       time.Time `json:"at"`
    Pending  int       `json:"pending"`
    Security int       `json:"security"`
    Docker   bool      `json:"docker"`    // a package that restarts the Docker daemon is in the list
    Packages []PendingPackage `json:"packages"` // at most 500, then More
    More     int       `json:"more,omitempty"`
}
type PendingPackage struct {
    Name     string `json:"name"`     // ^[a-z0-9][a-z0-9+.-]{0,99}$
    From     string `json:"from,omitempty"` // version pattern, else dropped
    To       string `json:"to"`
    Security bool   `json:"security,omitempty"`
}
```

- `log.txt` (0644): the sanitized output of the latest run, **at most 1 MiB**. Past that, root stops appending, writes one line "… output cut at 1 MiB …" and sets `LogCut`; the last 50 lines are kept in memory and appended after the cut line at the end of the run, so the error is visible.
- Both written atomically (temp file `O_EXCL|O_NOFOLLOW`, fsync, rename, directory fsync). The log is appended in place during the run (root-owned directory, so no race with the service).
- The service reads `status.json` with `ReadFileNoFollow` and the log with a new `checks.FS.ReadAtNoFollow(path, off, max)` (64 KiB per call), after the same `Lstat` ownership checks.

### D4. The sanitizer (untrusted apt output)

`checks.SanitizeAptLine` (pure, fuzzed):
- `\r` ends a progress segment: only the last segment of a line is kept;
- removes bytes below 0x20 except `\t`, removes 0x7f, U+0080–U+009F, and the ANSI escape sequences (CSI and OSC) as wholes; invalid UTF-8 becomes U+FFFD;
- redacts credentials in URLs: `scheme://user:pass@` and `scheme://token@` become `scheme://***@`;
- caps a line at 1000 characters.

The log is never copied into job errors, the audit log, alerts, `jobs.error`, `serverdock status`, tokens, MCP or AI tools (D8).

### D5. The preview: counts, security, Docker

From `Inst <name> [<old>] (<new> <origins> [<arch>])` lines (F4):
- `Name` must match the Debian name pattern; versions must match `^[A-Za-z0-9.+~:-]{1,100}$`, otherwise the line is dropped and counted in `More`.
- `Security` when an origin contains `-security` (Ubuntu `jammy-security`, Debian `bookworm-security`, `Debian-Security`).
- `Docker` when a name is `docker-ce`, `docker.io`, `containerd.io` or `containerd` (upgrading them restarts the Docker daemon or containerd; research note 07).
- Kept-back packages are not listed; they are not installed by `upgrade`.

### D6. Availability, opt-in default and opt-out

- **Installed** by `serverdock install` and `serverdock upgrade` in a new `Place` step `host-units` (after `wrapper`): write the six files, `daemon-reload` (the existing one), `enable --now` the three `.path` units, create the request directory. Only on Debian-like hosts not in a container. A unit file without `unitHeader` is never replaced (it is the admin's).
- **Opt-out:** `--no-host-updates` on `install` and `upgrade`, and `sudo serverdock host-updates disable`, stop and disable the path units, remove the six files, and write the marker `/etc/serverdock/host-updates.off` (root 0644, content fixed). Later upgrades see the marker and skip the step. `sudo serverdock host-updates enable` removes the marker and installs the units. `sudo serverdock host-updates status` prints the state. `uninstall` removes the units and the marker.
- **The service tells the states apart** (files only, `checks.FS`; no D-Bus):

| State | Test | Panel text |
|---|---|---|
| `on` | the three `.path` files exist with `unitHeader`, and `/etc/systemd/system/paths.target.wants/serverdock-host-update-<kind>.path` links exist | the section works |
| `off` | the marker exists | "Turned off on this server. Turn it on with `sudo serverdock host-updates enable`." |
| `not_set_up` | neither | "Not set up: run `sudo serverdock upgrade` on the server." |
| `unavailable` | not Debian or Ubuntu, or a container install | "Not available on this system. ServerDock runs apt updates on Debian and Ubuntu installs only." plus the guide link |

- A request not picked up within 30 s (no `seq` change) fails the job: "The server did not pick up the request. Check `sudo systemctl status serverdock-host-update-<kind>.path`." The request file is removed.

### D7. Actions

| Action | Risk | Scope | Flags | Notes |
|---|---|---|---|---|
| `host.updates_status` | read | read | | availability (D6), `last_check` (counts, security, Docker, at most 50 package names), the latest run (kind, state, reason, times), the notifier counts (`UpdatesFromFiles`) when no check exists, `restart_needed` (plan 0023's `RebootRequired`), `hostname`, `uptime_s`. **No log text.** |
| `host.updates_log` | read | admin | SessionOnly | `{from}` → `{text, next, cut, running}`, at most 64 KiB per call; only users see apt output |
| `host.updates_check` | mutate | admin | Sensitive, SessionOnly | `{}`; target = hostname |
| `host.updates_upgrade` | destructive | admin | Sensitive, SessionOnly | `{}`; `Confirm` must equal the hostname (the policy's destructive rule) |
| `host.reboot` | destructive | admin | Sensitive, SessionOnly | `{}`; `Confirm` must equal the hostname |
| `host.update_recorded` | mutate | admin | ConsoleOnly, System | the job's outcome: `{kind, state, seq}`; fixed words only |

- **Hostname:** `os.Hostname()` read once at start, kept only if it matches `^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`; otherwise the fixed word `this-server`.
- **Refusals** (each action, before queuing, and again when the job starts): availability not `on`; an `update` job queued or running, or `update.json` in phase `trial` or `rolling_back` ("ServerDock is updating itself"); `Scheduler.Paused()`; `HostChangeArmed` (D9); a `host_update` job already queued or running; upgrade without a successful check in 24 h or with 0 pending ("Check first"); reboot with `uptime_s` under 600.
- Tokens, MCP and webhooks are denied by `SessionOnly` and `Sensitive`. Nothing new is in the unattended destructive list (no System reason on the destructive actions). OpenAPI lists the five non-system actions.

### D8. The job: one system kind `host_update`

- `KindHostUpdate = "host_update"`, lock key `install:host_update`, payload `{kind, seq_before, boot_id, requested_by}`. At most one queued or running (the action refuses a second). Timeout: check 25 min, upgrade 130 min, reboot 15 min. Enqueued with `Notify`, like `EnqueueUpdate`. The self-update's quiesce check already waits for it (generic over running jobs, ADR 0018).
- **Run:**
  1. Re-check the refusals (D7).
  2. Write the request file (D1). Wait up to 30 s for `Seq > seq_before` with this `kind` (poll `status.json` every 2 s; this is active work during a run, not idle work).
  3. Follow until a terminal state: `succeeded`, `failed`, `refused` → the job ends `succeeded` or `failed` with a **fixed** error text per reason code (never apt output). Invoke `host.update_recorded`.
  4. **Reboot:** after `rebooting` is seen, the job waits on `Stopping()`/the context. The shutdown cancels it with `ErrShutdown`, which leaves the row `running`. If no shutdown comes within 10 minutes, it fails: "The server did not restart within 10 minutes."
- **After a ServerDock restart** (`ResolveInterrupted` skips `host_update`, as it skips `update`; a new `hostupdate.SettleInterrupted` runs right after it):
  - reboot: the current `boot_id` differs from the payload's → `succeeded` "The server restarted" (plan 0023 D6 records "Server restarted" and queues its restart check); the same `boot_id` → `failed` "The server did not restart".
  - check or upgrade: the root run for `seq_before + 1` is terminal → its state; still `running` → `failed` "ServerDock restarted during the run. The server's update went on by itself; its result shows in Settings › Updates."
  - Leftover request files in `host-requests/` are removed at start.
- **Alerts:** one loud alert of the new kind `host_update` when an upgrade fails ("Server update failed. See Settings › Updates.") or a reboot is settled as not happened. Fixed text only. Success sends nothing (the admin is watching).

### D9. The deadman hook

`checks.HostChangeArmed(fs FS) bool` answers whether a ShieldDock confirm-or-revert change is armed. The deadman is not built yet (plan 0015 P3), so today it returns false; the P3 plan must make it read its own root-written marker under `/var/lib/serverdock-host/`. Both the actions (D7) and the root runner (D2) call it, and a test pins that both do.

### D10. UI: Settings › Updates › "Server (Linux) updates"

A second `Card` below "Updates" (ServerDock's own), `id="server-updates"`, title "Server (Linux) updates":

- **States** (D6): the off, not-set-up and unavailable texts replace the body, with the guide link "How to update the server safely (opens GitHub)".
- **Facts** (`dl.kv`): "Pending" ("12 updates, 3 security" or "Not checked yet"), "Last check" (absolute time), "Automatic security updates" (On/Off/Not known), "Restart needed" (plan 0023's row text, short).
- **Preview:** a disclosure "Show the 12 packages" with name and versions, security marked by word and glyph. When `docker` is true, a warning line: "Docker is in this update. Installing it restarts Docker: every app stops for tens of seconds, then comes back. ServerDock checks them two minutes later."
- **Buttons:** "Check now" (step-up); "Install updates…" (shown when the last check is under 24 h old and pending > 0; otherwise "Check first" text); "Restart server…" (shown when a restart is needed, or right after an upgrade that set `restart_needed`).
- **Dialogs** (`FormDialog` with typed text = the hostname):
  - Install: "Install 12 updates on <host>?" Lines: what runs (`apt-get upgrade`, kept config files), how long it may take, the Docker line when flagged, "Your edited configuration files are kept. Nothing is removed." Type the server's name.
  - Restart: "Restart <host>?" Lines: "Every app stops, usually for a minute or two. This panel goes away and comes back by itself. After the boot, ServerDock checks every service." Type the server's name.
- **Live log:** while a run is `running`, a `<pre>` region (`role="log"`, `aria-live="off"`, a visually hidden live status line announcing only the state changes) polls `host.updates_log` every 2 s, only while the page is visible (`document.visibilityState`). It stops when the run ends. "Copy log" button.
- **Reboot screen:** after `rebooting`, the card says "Restarting <host>. This page reconnects by itself." It polls the health endpoint every 5 s and reloads when it answers. It never says "done": after reconnect the job's settled state says "The server restarted at 10:04 UTC" or that it did not.
- **ShieldDock** `updates` row: when availability is `on`, its text gains "Install them in Settings › Updates." (link) instead of only `sudo apt upgrade`.
- A small mockup in `docs/design/host-updates-run/` (desktop and 390 px, the four states, the two dialogs, the live log, the reconnect screen) is signed off before step 7.

### D11. `serverdock status`

The Host line (plan 0023 D5) gains a second line: "Server updates from the panel: on | off (sudo serverdock host-updates enable) | not set up (sudo serverdock upgrade) | not available on this system", plus the latest run ("last check 2026-12-13 10:04 UTC: 12 pending, 3 security"). `--json`: `host.updates: {panel, last_check_at, pending, security, run: {kind, state, reason}}`. No log text.

### D12. API and RPC summary

| Item | Change |
|---|---|
| actions | `host.updates_status`, `host.updates_log`, `host.updates_check`, `host.updates_upgrade`, `host.reboot`, `host.update_recorded` (system-only) |
| jobs | system kind `host_update` |
| alerts | kind `host_update` |
| `serverdock` CLI | `host-update run <kind>` (root, units only), `host-updates enable/disable/status`, `--no-host-updates` on `install` and `upgrade` |
| agent ↔ control plane | **none** (control node only) |
| files | D1, D3, D6 |

Regenerate `docs/api/openapi.json` and the web types.

## Footprint budget

| Item | Expected | Gate |
|---|---|---|
| Idle RAM / CPU (S2, S4) | **No change.** Path units are inotify watches in PID 1 (a few KB of kernel memory, not ServerDock's). No goroutine, timer, ticker or cache is added. Files are read only on `host.updates_status`/`host.updates_log` calls and during a run. | bench vs `main`, median of 3 |
| During a run | the job polls a ≤ 64 KiB file every 2 s; the page polls the log every 2 s while visible. apt itself runs in its own unit, outside `serverdock.service`'s `MemoryMax` and its RSS. | — |
| Go binary | about +40 KB gzip (subcommand, parser, sanitizer, actions); no new module. Ceiling 22 MB gzip. | the PR states the delta |
| SPA JS | about +2 KB gzip, measured, own track `JS_TRACKS.hostUpdatesRun`. E = the measured delta rounded up to 100 B, **capped at 2 KB** under the maintainer's standing approval for measured raises; `BUDGET` = the smallest multiple of 500 B at or above the current `BUDGET` + E, with the reason in the comment and the "SPA first load" row of `docs/architecture.md`. Over the cap: cut the package disclosure first. | `size-check.mjs` |
| Disk | six unit files (< 3 KB), `status.json` ≤ 64 KiB, `log.txt` ≤ 1 MiB + 50 lines. | unit tests pin caps |

## Security notes

- **The lever the service gains** (ADR 0028): it can make root run three fixed operations. It cannot choose a package, version, flag, source, environment variable or command, because the file's content is never read and the kind comes from the unit. Worst case from a compromised service: a reboot every 10 minutes (uptime guard), repeated package-list refreshes (trigger limit, one run at a time) and an upgrade from already-configured sources. The service is root-equivalent through Docker already, so this is defence in depth, not a new trust level.
- **File system races:** the request directory is opened with `O_NOFOLLOW|O_DIRECTORY` and its owner checked; the entry is `fstatat`/`unlinkat`ed through that descriptor, never opened. A symlinked `host-requests` (pointing at `/etc`, say) is refused, so root cannot be made to unlink a file elsewhere. Root writes only into its own 0755 directory, which the service cannot write.
- **Root runs only the verified binary** (the wrapper, ADR 0016). A tampered `DATA/bin/serverdock` makes the unit fail, and the job reports "not picked up" or the failed state.
- **Untrusted output:** apt and dpkg output (and maintainer scripts' output) is sanitized (D4) before it reaches disk; it is shown only to signed-in users via `host.updates_log`, as text (never HTML). It never reaches alerts, audit rows, job errors, tokens, MCP, webhooks or AI tools. A test plants a credential URL and escape sequences and checks every outbound path.
- **Fresh two-factor and typed name** for upgrade and reboot; fresh two-factor for check. Audit intent first, then the job outcome (`host.update_recorded`).
- **Lockout:** `--force-confold` keeps edited sshd and firewall configuration. A kernel that does not boot is the same risk as `sudo reboot`; the dialog and guide name the provider console as the way back. Firewall and sshd changes stay CLI-only with the deadman (ADR 0019).
- **Stale requests** cannot start an upgrade at boot (the 120 s age rule, and the service removes leftovers at start).
- **New inputs:** none from users beyond the typed confirmation. New files read by the service: `status.json`, `log.txt`, the unit files and links (names and `unitHeader` only), the marker.
- `security` review is **required** (root path, ADR 0019 amendment). `docs/security.md` gets the new root path, the actions, and the threat-model rows.

## Steps

Each step is one implementer session, ends green (`go test ./...`, `make lint`), and is testable alone.

1. **Files, parser, sanitizer** (`internal/checks/hostupdates.go`). `HostUpdates` types, strict decoder, writer (as `WriteHostStatus`), `ReadHostUpdates`, `FS.ReadAtNoFollow` (OS and memory fakes), `SanitizeAptLine`, `ParseAptSimulate`, the Docker list, `HostChangeArmed` (false), availability reader (D6). Tests G1–G6.
2. **Root runner** (`cmd/serverdock/hostupdate.go`). `host-update run <kind>` with a test env: request consumption through dir fds, both locks, guards, fixed argv and env, log writing with the cut, status writing, the reboot path. Tests G7–G13.
3. **Units and lifecycle.** Unit templates in `installtmpl.go`; the `host-units` step in `installsteps.Place` and the installer; `--no-host-updates`; `host-updates enable|disable|status`; `uninstall` removal; `TestUnitMatchesDoctorsExpectations` unaffected. Tests G14–G17.
4. **Service: job and settle.** `jobs.KindHostUpdate` (in `IsSystemKind`, `systemLockKey`, `systemTimeout`), `EnqueueHostUpdate`; `internal/hostupdate` (request writer, follow loop, `SettleInterrupted`, leftover clean-up at start); `ResolveInterrupted` skips the kind; alert kind `host_update`. Tests G18–G23.
5. **Service: actions.** The six actions with refusals; wiring in `cmd/serverdock/server.go`; `serverdock status` lines; OpenAPI and web types. Tests G24–G28.
6. **Mockup** (`docs/design/host-updates-run/`), signed off by the maintainer. May be done during steps 1–5.
7. **Web.** The card, dialogs, live log, reconnect screen, the ShieldDock row link; JS measurement and `JS_TRACKS.hostUpdatesRun`. Tests E1–E7.
8. **Docs** (list below), screenshots, site data. Bench S2/S4 and the binary delta into the PR.

## Test plan

**Go unit and integration** (`go test ./...`, memory `checks.FS`, fake runner and clock):

- G1 `TestHostUpdatesDecodeStrict`: unknown field, two documents, bad enum, over 64 KiB, missing times → refused; a fuzz target `FuzzDecodeHostUpdates`.
- G2 `TestReadHostUpdatesOwnership`: a link, a non-root owner, group-writable → refused.
- G3 `TestSanitizeAptLine` + `FuzzSanitizeAptLine`: CSI/OSC sequences, `\r` progress, C1 bytes, invalid UTF-8, `https://user:pass@` and `https://tok@` redacted, 1000-char cap; the output never contains a byte below 0x20 except `\t`.
- G4 `TestParseAptSimulate`: Ubuntu and Debian `Inst` lines (real samples from F4), security origins, bad names and versions dropped and counted, 600 lines → 500 kept + `More`, `Docker` for each of the four names.
- G5 `TestHostUpdatesAvailability`: the four states from files only (units, `paths.target.wants` links, marker, os-release, container).
- G6 `TestReadAtNoFollow`: offset and cap; link refused.
- G7 `TestRunConsumesRequestWithoutOpeningIt`: the fake records syscalls: `unlinkat` on the dir fd, no `open` of the entry; a missing entry exits 0 with no status change.
- G8 `TestRunRefusesSymlinkedRequestDir`: `host-requests` → `/etc` (or owned by another uid) → `refused`, nothing unlinked outside.
- G9 `TestRunOneAtATime`: the host lock held → `busy`; the install lock held → `serverdock_upgrade`.
- G10 `TestRunGuards`: `unsupported`, `deadman` (hook forced true), `stale` (old and future mtime), `too_soon`, `dpkg_busy`, `no_check`, `low_disk`, each with no program run.
- G11 `TestRunFixedArgvAndEnv`: the exact argument vectors and the exact environment per kind; upgrade never runs `apt-get update`; stdin is `/dev/null`.
- G12 `TestRunLogCutKeepsTail`: 3 MiB of output → 1 MiB, the cut line, the last 50 lines, `LogCut`.
- G13 `TestRunRebootWritesBootIDFirst`: status `rebooting` with `boot_id` is synced before `systemctl reboot`.
- G14 `TestHostUnitsText`: the six files, the wrapper in `ExecStart`, `PathExists` paths, header first.
- G15 `TestInstallWritesHostUnits` / `TestUpgradeRespectsOptOut`: step order, `enable --now`, the marker skips them, a foreign unit file is not replaced, a container or non-Debian host gets none.
- G16 `TestHostUpdatesDisableEnable`: files, links, marker.
- G17 `TestUninstallRemovesHostUnits`.
- G18 `TestHostUpdateJobFollowsRootRun`: fake status file sequence → job states; error texts are from the fixed list (no apt text).
- G19 `TestHostUpdateNotPickedUp`: no `seq` change for 30 s → failed with the systemctl hint, request removed.
- G20 `TestRebootJobLeftRunningOnShutdown` and `TestSettleRebootByBootID`: changed → succeeded; same → failed + loud alert.
- G21 `TestSettleCheckAfterServerDockRestart`: terminal and still-running cases.
- G22 `TestLeftoverRequestsRemovedAtStart`.
- G23 `TestSelfUpdateWaitsForHostUpdate`: the update's quiesce check sees the running `host_update`.
- G24 `TestHostActionsPolicy`: token, MCP, webhook and console denied for check/upgrade/reboot/log; no fresh 2FA → `mfa_required`; wrong typed name → `confirm`.
- G25 `TestHostActionsRefusals`: each refusal of D7 (trial, update queued, paused, deadman, busy, no check, uptime).
- G26 `TestHostUpdatesStatusHasNoLogText` and `TestAptOutputNeverLeaves`: planted credential URL and escape sequence are absent from `host.updates_status`, alerts, audit rows, job errors, `serverdock status --json` and MCP tool results.
- G27 `TestServerdockStatusHostUpdatesLine`.
- G28 OpenAPI golden; `TestEveryUnattendedDestructiveActionIsListedInTheThreatModel` unchanged; `TestNoPackageLevelWorkInNewPackages`; the idle goroutine count after READY unchanged.

**Web e2e** (Playwright, mocked API):
- E1 the four availability states and their texts.
- E2 Check now → step-up → live log appears, polls stop when the run ends and when the page is hidden.
- E3 Install dialog: the button stays disabled until the hostname is typed; the Docker line shows only when flagged.
- E4 Restart shown only when a restart is needed; dialog; the reconnect screen never says "done"; after reconnect the settled text.
- E5 keyboard only and screen reader names: dialogs trap focus, the log region is labelled, state changes are announced once.
- E6 390 px layout.
- E7 the ShieldDock `updates` row link to Settings › Updates.

**Manual on a 1 GB VPS** (Ubuntu 24.04 and Debian 12, fresh install):
1. Install: the three path units are enabled and idle; `systemctl status` shows them waiting; S2 RSS unchanged.
2. Check now: counts match `apt list --upgradable` (allowing for phased updates, F6).
3. Install updates including a Docker package (pin an older `docker-ce` first): apps stop and return; plan 0023's restart check alert arrives; the panel stays up.
4. Restart server: the panel reconnects; the job says the server restarted; "Server restarted" in Recent activity.
5. `sudo serverdock host-updates disable`, then `sudo serverdock upgrade`: units stay off; panel says "Turned off".
6. Replace `DATA/bin/serverdock` with a different binary: Check now fails as "not picked up"/failed; root never ran it (`journalctl -u serverdock-host-update-check`).
7. Run `sudo apt upgrade` by hand at the same time as Install: the second waits on the dpkg lock, then reports honestly.

## Specialist reviews required

- **security** (required): the root path, ADR 0028 amending ADR 0019, request-file handling, the sanitizer, the action policy.
- **systems** (required): job settle across reboots and ServerDock restarts, interaction with self-update and the deadman, apt/dpkg failure modes, unit lifecycle on upgrade/uninstall.
- **footprint** (required): no idle work, binary and JS deltas.
- **accessibility** (required): the new card, dialogs, the live log and the reconnect screen.

## Docs to amend (step 8)

- `docs/decisions/0019-abuse-and-host-protection.md`: under decision 3, a pointer "Amended by ADR 0028 for argument-free, fixed operations that cannot lock the admin out (server updates and reboot)."
- `docs/decisions/0016-install-shape.md` layout table: the six unit files, `/var/lib/serverdock/host-requests/` (serverdock 0700), `/var/lib/serverdock-host/updates/` (root 0755, files 0644), `/etc/serverdock/host-updates.off` (root 0644).
- `docs/plans/0023-host-update-awareness.md`: the first out-of-scope line gets "Superseded for apt upgrade and reboot by plan 0030 / ADR 0028."
- `docs/shielddock.md`: the `### updates` and `### restart-needed` sections say where to install and restart; the root-path section lists the new units.
- `docs/security.md`: the root path, the six actions, the threat-model rows (lever, races, untrusted output).
- `docs/architecture.md`: the Background work table (path units are dormant in PID 1, no ServerDock work at idle); the scheduler row gains `host_update`; the SPA first load row.
- `docs/guides/safe-server-updates.md`: section 1 rewritten ("ServerDock can run the updates for you from Settings › Updates, or you can run them yourself"); the panel path first, the SSH path second; opt-out and not-available cases.
- `docs/features.md`: the ShieldDock host checks row and a new row "Server (Linux) updates from the panel".
- `docs/roadmap.md`: a Phase 1 line with plan 0030 and ADR 0028.
- `CHANGELOG.md` `## Unreleased`: "Server updates from the panel (plan 0030)", with the upgrade note (new units installed by `sudo serverdock upgrade`; opt out with `--no-host-updates`).

## Facts for the researcher (confirm; not blocking)

- **F1.** `apt-get --with-new-pkgs upgrade` installs new kernel ABI packages pulled in by `linux-image-generic` (Ubuntu) and `linux-image-amd64`/`-cloud-amd64` (Debian), and still never removes a package. Which Ubuntu and Debian versions behave this way (22.04, 24.04, 26.04; 12, 13)?
- **F2.** needrestart under `DEBIAN_FRONTEND=noninteractive`: does `NEEDRESTART_MODE=l` prevent automatic service restarts on Ubuntu 22.04+ (where the default became `a` in noninteractive runs)? Does it ever restart `serverdock.service` or `docker.service` in mode `l`?
- **F3.** systemd path units: `TriggerLimitIntervalSec=`/`TriggerLimitBurst=` availability (systemd version) and defaults on Debian 12/13 and Ubuntu 22.04–26.04; behaviour of `PathExists=` when the file is created while the service is still running (re-trigger after the oneshot ends?); `PathExists=` on a path inside a 0700 directory of another user; what happens when the parent directory is missing at boot.
- **F4.** The exact `apt-get -s upgrade` `Inst` line format on Debian 12/13 and Ubuntu 22.04–26.04, including the origin strings for security updates.
- **F5.** Whether holding an `F_SETLK` write lock on `/var/lib/dpkg/lock-frontend` is a correct "dpkg is idle" test, and that unattended-upgrades and apt-daily respect it.
- **F6.** Ubuntu phased updates: are phased packages shown as "kept back" by `apt-get -s upgrade`, and how does that make our count differ from update-notifier's?
- **F7.** A running oneshot unit's behaviour when `systemd` itself is upgraded (daemon-reexec) during `apt-get upgrade`.
