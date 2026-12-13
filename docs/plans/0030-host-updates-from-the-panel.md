# Plan 0030 — Server (Linux) updates from the panel: check, install and restart from Settings › Updates

**Status:** APPROVED, Revision 2 (implemented). Review round 1 resolved (reviewer and security: changes required, all taken). The reviewer approved Revision 1. Review round 2 (security, five fixes) and the reviewer's three non-blocking fixes are resolved; see the tables at the end. Ships in the same PR as M10a (branch `claude/gracious-euler-svaajc`).

**Author:** planner (AI) · **Date:** 2026-12-13

**Roadmap:** Phase 1, the ShieldDock host line (`docs/roadmap.md` line 130) and plan 0023 (host update awareness). This plan turns "announced" into "run from the panel".

**Maintainer request (2026-12-13, verbatim):** "Also one important thinks in seeting / Like linux updates and like so / They need to be run from the dashboard itself / Not just announced".

**Maintainer constraints:** everything ships in **one PR with M10a and one CI run**. The mockup sign-off step is therefore replaced by an **accessibility review of the built UI** (with screenshots) in the same PR. This overrides the reviewer's advisory R17.

**Binding inputs:**
- The adviser's recommendation (2026-12-13), which is binding direction. D1 to D12 follow it, with the review round 1 changes.
- `CLAUDE.md`; ADR 0016 (install shape, the root wrapper); ADR 0018 (self-update as a system job); ADR 0019 (decision 3: the panel never triggers root); **ADR 0028** (proposed with this plan; it amends ADR 0019 decision 3 for this case only).
- Plan 0023: `checks.UpdatesFromFiles` and `checks.RebootRequired`, the `restart-needed` row, `RestartWatch` (boot_id, D6), and the safe-update guide.
- Code:
  - `cmd/serverdock/installtmpl.go`: the unit and the wrapper;
  - `cmd/serverdock/installenv.go`: paths and `installEnv`;
  - `cmd/serverdock/installplace.go`: `acquireLock` on `/run/serverdock-install.lock`;
  - `cmd/serverdock/installstart.go`: `start`, daemon-reload and enable (line 254);
  - `internal/installsteps`: `Place`;
  - `internal/checks/hoststatus.go`: the root-writes, service-reads file pattern;
  - `internal/actions`: `Sensitive`, `SessionOnly`, `ConsoleOnly`, and `RiskDestructive` with `Confirm == target`;
  - `internal/jobs/system.go` and `scheduler.go`: system kinds, `Paused`, `OtherRunning`, and `ErrShutdown`, which leaves a job `running`;
  - `internal/deploy/interrupted.go`: `KindUpdate` is skipped and settled later;
  - `internal/update`: phase `trial`;
  - web: `web/src/routes/(shell)/settings/updates/+page.svelte`, `web/src/lib/FormDialog.svelte` (typed confirmation), `web/src/lib/observe.ts` (alert labels).

## Out of scope

- `apt full-upgrade`, `dist-upgrade`, `autoremove`, release upgrades, holding or pinning packages.
- Restarting Docker or single services from this page. A reboot is the only restart.
- Scheduling, maintenance windows and automatic installs. `unattended-upgrades` stays the admin's setting; the page only shows whether it is on (`Updates.Automatic`).
- Any package name, version, flag or source chosen in the panel. The panel sends no argument.
- Remote agents (Phase 2), the RHEL family, snaps, flatpaks, firmware, Livepatch, and container installs (no units; the panel says so).
- Recent activity lines for these runs (a follow-up). The audit log has them.
- The ShieldDock deadman itself (plan 0015 P3). This plan only adds the hook that refuses while one is armed (D9).
- A `host-updates status` command (cut, R14). `serverdock status` shows the state (D11).

## Design

### D1. The trigger: three path units, only the file's existence counts

The installer writes six static root files (root 0644). Each starts with `unitHeader`.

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
StartLimitIntervalSec=10min
StartLimitBurst=5
[Service]
Type=oneshot
WorkingDirectory=/
PrivateTmp=yes
ExecStart=/usr/local/bin/serverdock host-update run <kind>
TimeoutStartSec=<check 20min | upgrade 2h | reboot 2min>
```

- `<kind>` is `check`, `upgrade` or `reboot`. The installer takes it from a constant list, never from input.
- **The request directory.** The installer creates `/var/lib/serverdock/host-requests/`, owned by `serverdock`, mode 0700.
- **The request file.** The service writes an empty regular file `<kind>` there (`O_CREAT|O_EXCL|O_NOFOLLOW`, 0600). Nothing in it is ever read.
- **Root runs only a verified copy of the binary.** `ExecStart` is the ADR 0016 wrapper. For root, the wrapper verifies the signed manifests, then runs `/var/lib/serverdock-cli/cache/<sha256>`, a root-owned copy whose hash matches a signed manifest. It never runs the service-writable `DATA/bin/serverdock`. See the release-checklist line under Security notes.
- **The service unit is otherwise unhardened:** apt must write the system. It has no `Restart=`.
- **Long timeouts on purpose.** Killing dpkg halfway is worse than waiting. If a run is killed, D2 records it.
- **Loop limits.** `TriggerLimit*` on the `.path` unit and `StartLimit*` on the `.service` unit stop a loop when a request cannot be removed (F3). A limited path unit stays failed until `systemctl reset-failed`; the D6 hint names that command.

### D2. Root: `serverdock host-update run <kind>`

A root-only subcommand in `cmd/serverdock/hostupdate.go`. Its test env is like `installEnv`: a root prefix, a fake runner, a fake clock, and **the expected owner uid of the request directory as a field** (R15).

**Locks:**
- **Run lock.** This is `instLock` (`/run/serverdock-install.lock`), taken with `acquireLock`'s mechanism, `LOCK_EX|LOCK_NB`, and **held for the whole run** (S2). If it is held (another host run, `install`, `upgrade`, `uninstall`, `host-updates enable/disable`), the run is refused as `busy`.
- **The installer's busy message** (`installplace.go:155`) gains: "or a server update started from the panel (see `systemctl status 'serverdock-host-update-*'`)". G9 and G17 assert it (review round 2, a).
- **Status lock.** `/run/serverdock-host-update-status.lock` (root 0600) is a short **blocking** `flock`, at most 10 s. It is taken around every read-modify-write of `status.json` (S1).

**Steps, in order:**

1. **Who and what.** `euid == 0` and `kind` one of the three constants, with no other argument. Otherwise exit 2.
2. **Check the request directory before anything is unlinked** (S7).
   - Open `/var/lib/serverdock` with `O_DIRECTORY|O_NOFOLLOW`, then `openat(host-requests, O_DIRECTORY|O_NOFOLLOW)`.
   - `fstat` it. It must be a directory owned by the `serverdock` uid and not writable by group or others. If any check fails: **nothing is unlinked**, the outcome is refused `bad_request`, exit 0.
   - Then `fstatat(<kind>, AT_SYMLINK_NOFOLLOW)`:
     - missing: exit 0 and record nothing (a spurious trigger);
     - a regular file: `unlinkat(<kind>, 0)`, then continue;
     - an empty directory: `unlinkat(<kind>, AT_REMOVEDIR)`, refused `bad_request`;
     - any other type (a symlink, FIFO or socket): `unlinkat(<kind>, 0)`, which removes the entry itself and follows nothing, then refused `bad_request`;
     - a non-empty directory cannot be removed: refused `bad_request`. The trigger and start limits stop the loop.

     The entry is never opened.
3. **Take the run lock** (above). If it is held: refused `busy`.
4. **Guards.** Each guard is a fixed reason code. No program runs before every guard has passed.

   | Kind | Guard | Reason |
   |---|---|---|
   | all | not Debian or Ubuntu (`ParseOSRelease`), `apt-get` missing, or `RunningInContainer` | `unsupported` |
   | all | `checks.HostChangeArmed` (D9) | `deadman` |
   | all | the entry's **`st_ctime`** (which the service cannot set) is more than 120 s old or more than 60 s in the future | `stale` |
   | all | `/var/lib/dpkg/updates/` is not empty: dpkg was interrupted | `dpkg_interrupted` |
   | check | `LastRefresh` (the start of the last `apt-get update`, by `check` or `upgrade`) is less than 5 minutes ago | `too_soon` |
   | upgrade | `/var` has less than 500 MiB free (`statfs`) | `low_disk` |
   | upgrade | `/boot` is a separate file system (its `st_dev` differs from `/`'s) with less than 150 MiB free | `low_boot` |
   | reboot | `/proc/uptime` is under 600 s | `too_soon` |
   | reboot | 3 panel reboots already in the last 24 h (`status.json` `reboots`) | `too_many` |
   | reboot | the last upgrade ended `failed`, and no check has succeeded since | `upgrade_failed` |
   | reboot | a non-blocking `F_SETLK` write lock on `/var/lib/dpkg/lock-frontend` fails. The lock is then held until `systemctl reboot` returns (F5) | `dpkg_busy` |

5. **Start the run** (under the status lock): `seq` = last `seq` + 1, `Run` = `running`, with this boot's `boot_id` (R3). Truncate the log. Install a SIGTERM and SIGINT handler that writes `failed`, reason `timeout`, under the status lock, and then exits.
6. **Run the programs.**
   - Each program has a fixed argument vector and stdin `/dev/null`.
   - **The environment is exactly this:** `PATH=/usr/sbin:/usr/bin:/sbin:/bin`, `LC_ALL=C`, `HOME=/root`, `DEBIAN_FRONTEND=noninteractive`, `NEEDRESTART_MODE=l`, `NEEDRESTART_SUSPEND=1`, `UCF_FORCE_CONFFOLD=1`, `APT_LISTCHANGES_FRONTEND=none`, `APT_LISTBUGS_FRONTEND=none`.
   - stdout and stderr go through the bounded line reader and the sanitizer (D4) to the log.
   - **No argument vector ever contains** `--allow-*`, `--force-yes` or `AllowUnauthenticated` (a test checks this).
   - Let `SIM` be `apt-get -s -o Debug::NoLocking=1 --with-new-pkgs upgrade`.
   - **The shared refresh limit** (review round 2, item 3, and b). `LastRefresh` in `status.json` is set, under the status lock, when an `apt-get update` starts. **No `apt-get update` runs within 5 minutes of `LastRefresh`, whatever the kind.**
   - **check:** refused `too_soon` within the limit (the guard table). Otherwise `apt-get -o DPkg::Lock::Timeout=300 update`, then `SIM`. The `Inst` lines are parsed (D5) into `LastCheck`.
   - **upgrade** (R4, S10):
     1. If `LastRefresh` is 5 minutes old or more, run `apt-get -o DPkg::Lock::Timeout=300 update`. Within the limit, the refresh is **skipped**, not refused: the lists are at most 5 minutes old, which is the case right after a check. Then `SIM`.
     2. If `ListSHA256` (D5) differs from `LastCheck`'s, write the new `LastCheck` and refuse as `changed`. The panel then says "The list changed. Review the new list below and install again."
     3. Otherwise run `apt-get -y -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold --with-new-pkgs upgrade`.
     4. Afterwards run `SIM` again to refresh `LastCheck`, and read `checks.RebootRequired`.
   - **reboot:**
     1. Write `Run.State = rebooting`, synced, and append the time to `reboots` (the last 3 are kept).
     2. Run `systemctl reboot --check-inhibitors=yes` (F9).
     3. If it exits non-zero (an inhibitor, or a failure), write `failed`, reason `reboot_failed` (R10), and exit.
7. **Finish** (under the status lock).
   - The outcome is `succeeded` or `failed`, with the exit code and a fixed reason: `apt_failed` or `timeout`.
   - **dpkg_interrupted after a run** is decided from `/var/lib/dpkg/updates/` not being empty. It is never decided from the output text (S3).
   - Exit 0, unless writing the status failed; then exit 1, so `systemctl status` shows it.
8. **Refusals are written to `LastRefusal`** (S1): `{kind, reason, at, seq}`, where `seq` is the current one, not incremented. A refusal **never replaces `Run`**. So a `busy` refusal during an upgrade leaves the running upgrade's status untouched.

### D3. Status and log files (root writes, service reads)

New in `internal/checks/hostupdates.go`, on the `hoststatus.go` pattern: a strict decoder (`DisallowUnknownFields`), one document, enumerations only, no link, owner uid 0, not group or world writable.

- **The directory** `/var/lib/serverdock-host/updates/` is **root:serverdock 0750**. The files are **root:serverdock 0640** (S5). The service reads them through its primary group. Nobody else on the host can.
- **The writer is its own, `WriteHostUpdates`. It does not copy `WriteHostStatus`**, which forces its directory to 0755 (`hoststatus.go:147-150`). Review round 2, item 4:
  - **The directory.** When it is missing, it is created, then set with an explicit `chown(0, serverdock gid)` and `chmod(0750)`, so the umask does not matter. When it exists, it must be a real directory (`Lstat`, not a link) owned by uid 0 and gid `serverdock`, with mode exactly 0750. **Any other owner or mode is refused**; nothing is changed or written, and the run exits 1. `/var/lib/serverdock-host` itself keeps `WriteHostStatus`'s rules (root, 0755).
  - **The files.** The temp file and the log are opened `O_EXCL|O_NOFOLLOW` (the log `O_NOFOLLOW` without `O_EXCL`, after an `Lstat` check that it is a regular file). Then `fchown(0, serverdock gid)` and `fchmod(0640)` are set explicitly before any byte is written.
  - The `serverdock` gid is looked up by name; if it is missing, the write is refused.
- **`status.json`** (at most 64 KiB, `Format: 1`):

```go
type HostUpdates struct {
    Format      int          `json:"format"`
    Seq         int64        `json:"seq"`                    // +1 per run that started (refusals do not count)
    Run         *UpdateRun   `json:"run,omitempty"`          // the latest run that started
    LastRefusal *Refusal     `json:"last_refusal,omitempty"`
    LastCheck   *CheckResult `json:"last_check,omitempty"`   // the latest simulation that succeeded
    LastRefresh time.Time    `json:"last_refresh,omitzero"`  // when the last apt-get update started (check or upgrade)
    Reboots     []time.Time  `json:"reboots,omitempty"`      // the last 3 panel reboots
}
type UpdateRun struct {
    Seq        int64     `json:"seq"`
    Kind       string    `json:"kind"`    // check | upgrade | reboot
    State      string    `json:"state"`   // running | succeeded | failed | rebooting
    Reason     string    `json:"reason,omitempty"` // a fixed code from D2
    ExitCode   int       `json:"exit_code,omitempty"`
    BootID     string    `json:"boot_id"` // every run (R3)
    StartedAt  time.Time `json:"started_at"`
    FinishedAt time.Time `json:"finished_at,omitzero"`
    LogCut     bool      `json:"log_cut,omitempty"`
    RestartNeeded Tri    `json:"restart_needed,omitempty"` // after an upgrade
}
type Refusal struct {
    Kind   string    `json:"kind"`
    Reason string    `json:"reason"`
    At     time.Time `json:"at"`
    Seq    int64     `json:"seq"`
}
type CheckResult struct {
    At         time.Time        `json:"at"`
    Pending    int              `json:"pending"`
    Security   int              `json:"security"`
    Docker     bool             `json:"docker"`
    ListSHA256 string           `json:"list_sha256"` // every sanitized Inst line, valid or not, sorted (D5)
    Packages   []PendingPackage `json:"packages"`    // at most 500
    More       int              `json:"more,omitempty"`
}
type PendingPackage struct {
    Name     string `json:"name"`           // ^[a-z0-9][a-z0-9+.-]{0,99}$
    From     string `json:"from,omitempty"` // ^[A-Za-z0-9.+~:-]{1,100}$, else empty
    To       string `json:"to"`
    Security bool   `json:"security,omitempty"`
}
```

- **Reading a `running` state.** A `Run` in state `running` (or `rebooting`) whose `BootID` differs from the current `boot_id` is **interrupted** (R3). Readers show it as "Interrupted: the server stopped during the run." When `/var/lib/dpkg/updates/` is not empty, they add: "Run `sudo dpkg --configure -a`." The service checks that directory itself (it is world-readable).
- **How each file is written** (R16):
  - `status.json` is **always replaced atomically**: a temp file opened `O_EXCL|O_NOFOLLOW`, fsync, rename, then a directory fsync, under the status lock.
  - `log.txt` is the one exception. It is **truncated at the start of a run and appended in place** during it. Only root can write the directory, so this has no race with the service.
- **`log.txt`** holds the sanitized output of the latest run, at most 1 MiB. Past that, root writes one line, "… output cut at 1 MiB …", sets `LogCut`, keeps draining the pipes, holds the last 50 lines in memory, and appends them at the end of the run.
- **How the service reads them.** `status.json` is read with `ReadFileNoFollow`. The log's last 64 KiB are read with a new `checks.FS.ReadTailNoFollow(path, max)`. Both reads come after the same `Lstat` ownership checks (uid 0, gid `serverdock`).
- `hoststatus.go`'s note "it holds no secret" gains: "`updates/` holds apt output: cleaned and redacted, but treated as sensitive, so it is 0640 and readable by the service's group only" (step 1).

### D4. The line reader and the sanitizer (apt output is untrusted)

- **Bounded line reader.** Each line is read up to 8 KiB; the rest of an over-long line is discarded, and the pipe is **always drained to its end**, so apt never blocks on a full pipe.
- **`checks.SanitizeAptLine`** is pure, and fuzzed in this fixed order (S5):
  1. Take the assembled line (`\n` ends it).
  2. Keep only the last `\r` segment (apt's progress lines).
  3. Remove CSI and OSC escape sequences as wholes, then every byte below 0x20 except `\t`, then 0x7f and U+0080–U+009F. Invalid UTF-8 becomes U+FFFD.
  4. Strip bidirectional controls (U+202A–U+202E, U+2066–U+2069, U+200E, U+200F) and zero-width characters (U+200B–U+200D, U+2060, U+FEFF). This comes **before** redaction, so a hidden character cannot split a URL and escape it (review round 2, item 1).
  5. **Redact every URL on every line**, whatever the line starts with (`Get:`, `Hit:`, `Err:`, `Ign:`, `E: Failed to fetch …`, `W: …`, or anything else). A URL is any `scheme://` run up to whitespace. In each one:
     - userinfo: `scheme://anything@` becomes `scheme://***@`;
     - query values: `?k=v&k2=v2` becomes `?k=***&k2=***`;
     - every path segment of 20 or more `[A-Za-z0-9_-]` characters becomes `***` (repository tokens in paths).
  6. Cap the line at 1000 characters.
- **The log never leaves the session view.** It is never copied into job errors, the audit log, alerts, `jobs.error`, `serverdock status`, tokens, MCP, webhooks or AI tools (D7, D8).

### D5. The preview: counts, security, Docker

The preview is built from `Inst <name> [<old>] (<new> <origins> [<arch>])` lines (F4):
- **Validation.** Names must match the Debian package-name pattern, and versions the pattern in D3. A line that fails is dropped and counted in `More`.
- **`ListSHA256`** (review round 2, item 2; chosen option: hash everything). It is the SHA-256 of **every `Inst` line after sanitizing (D4), valid or invalid**, sorted and joined with `\n`. A change in a line the parser dropped (an odd version string, say) still changes the hash, so the upgrade refuses `changed`. Nothing installed is ever outside what the hash covers.
- **`Security`** is set when an origin contains `-security` or `Debian-Security`.
- **`Docker`** is set when a name is `docker-ce`, `docker.io`, `containerd.io` or `containerd`.
- **Kept-back packages are not listed.** `upgrade` does not install them.

### D6. Availability, on by default, and the opt-out

**Installing and enabling** (R9):
- A new `Place` step, `host-units`, after `wrapper`. It **only** writes the six unit files and creates the request directory, and only on a Debian-like host outside a container.
- A unit file without `unitHeader` is never replaced: it belongs to the admin.
- **Enabling happens in `start()`,** after its `daemon-reload` (`installstart.go:254`): `systemctl enable --now` and `systemctl reset-failed` on the three `.path` units. It is skipped when the opt-out marker exists.

**The opt-out:**
- `--no-host-updates` on `install` and `upgrade`, and `sudo serverdock host-updates disable`.
- Disabling stops and disables the three **`.path`** units, removes the six unit files, and writes the marker `/etc/serverdock/host-updates.off` (root 0644, fixed content). Later upgrades see the marker and skip the step.
- `sudo serverdock host-updates enable` removes the marker, writes the units and enables the `.path` units.
- Both commands take **the run lock and the status lock** (S2), so they cannot overlap a run.
- **Never stopped:** install, upgrade, uninstall and disable stop and disable only `.path` units, never a `.service` unit. They hold the run lock, so no run is in progress anyway.

**The uninstall list** (the same text goes in ADR 0028 and `docs/install.md`, R16):
1. stop and disable the three `.path` units;
2. remove the six `serverdock-host-update-*` unit files;
3. remove `/etc/serverdock/host-updates.off`;
4. remove `/var/lib/serverdock/host-requests/` (with `DATA`, when `DATA` is removed);
5. keep `/var/lib/serverdock-host/updates/`, which is outside what `uninstall` deletes (ADR 0019); the uninstall output lists it with the command to remove it.

**The four states the service tells apart** (from files only, through `checks.FS`; no D-Bus):

| State | Test | Panel text |
|---|---|---|
| `on` | the three `.path` files exist with `unitHeader`, and the `/etc/systemd/system/paths.target.wants/serverdock-host-update-<kind>.path` links exist | the section works |
| `off` | the marker exists | "Turned off on this server. Turn it on with `sudo serverdock host-updates enable`." |
| `not_set_up` | neither | "Not set up: run `sudo serverdock upgrade` on the server." |
| `unavailable` | not Debian or Ubuntu, or a container install | "Not available on this system. ServerDock runs apt updates on Debian and Ubuntu installs only." and the guide link |

### D7. Actions

| Action | Risk | Scope | Flags | Notes |
|---|---|---|---|---|
| `host.updates_status` | read | read | | **Only:** availability (D6), `hostname` (not secret: the UI types it as the confirmation word, and a read token may see it), `pending`, `security`, `docker`, `last_check_at`, `boot_id` (the current one, for the D10 reboot screen), `restart_needed` (plan 0023's `RebootRequired`), the latest run's `{kind, state, reason, started_at, finished_at, interrupted}`, `last_refusal` `{kind, reason, at}`, and the notifier counts when no check exists. **No package names, versions or log text** (S6). |
| `host.updates_packages` | read | admin | SessionOnly | `last_check.packages` (at most 500), `more`, and `at` |
| `host.updates_log` | read | admin | SessionOnly | `{}` → `{text, seq, running, cut}`: **the last 64 KiB** of the log, with no paging (R13) |
| `host.updates_check` | mutate | admin | Sensitive, SessionOnly | `{}`; target = hostname |
| `host.updates_upgrade` | destructive | admin | Sensitive, SessionOnly | `{}`; `Confirm` must equal the hostname |
| `host.reboot` | destructive | admin | Sensitive, SessionOnly | `{}`; `Confirm` must equal the hostname |
| `host.update_recorded` | mutate | admin | ConsoleOnly, System | the job's outcome `{kind, state, seq}`; fixed words only |

- **Hostname:** `os.Hostname()`, read once at start and kept only if it matches `^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`. Otherwise the fixed word `this-server`.
- **Refusals.** Each action checks these before queuing, and the job checks them again when it starts (R6):
  - availability is not `on`;
  - an `update` job is queued or running, or `update.json` is in phase `trial` or `rolling_back` ("ServerDock is updating itself");
  - `Scheduler.Paused()`;
  - `HostChangeArmed` (D9);
  - a `host_update` row is queued or running (decided in `EnqueueHostUpdate`, R7);
  - **reboot:** another job is running (`OtherRunning`, R6), `uptime_s` is under 600, or 3 panel reboots already happened in 24 h;
  - **upgrade (UI only):** "Check first" shows when there is no successful check in 24 h, or 0 pending. Root does not enforce the 24 h rule (R4); it enforces `changed`.
- **Denied actors.** Tokens, MCP and webhooks are denied the session-only actions. Nothing is added to the unattended destructive list. OpenAPI lists the six non-system actions.

### D8. The job: one system kind `host_update`

**The kind.** `KindHostUpdate = "host_update"`, lock key `install:host_update`, payload `{kind, seq_before, boot_id, requested_by}`. Timeouts: check 25 min, upgrade 130 min, reboot 15 min.

**`EnqueueHostUpdate`** (R7) runs one `WriteTx`. It counts `host_update` rows that are `queued` **or** `running`. If there are any, it inserts nothing and returns `inserted=false`, and the action answers that as the refusal "A server update is already running." Otherwise it inserts the row and calls `Notify`. The self-update's quiesce check already waits for this job (generic, ADR 0018).

**Run:**
1. Re-check the refusals (D7), including `OtherRunning` for reboot.
2. Write the request file (D1).
3. **Pick-up (R2).** Poll `status.json` every 2 s, for up to 30 s, until `Seq > seq_before` and `Run.Kind == kind`. This polling is active work during a run, not idle work. A `LastRefusal` with `Seq == seq_before`, `At` after the request and this `kind` ends the job `failed` with the reason's fixed text. When 30 s pass with neither, the job **unlinks the request itself**:
   - the unlink succeeds: nobody took the request, so the job **fails honestly**: "The server did not pick up the request. Check `sudo systemctl status serverdock-host-update-<kind>.path`; if it failed, run `sudo systemctl reset-failed serverdock-host-update-<kind>.path`.";
   - `ENOENT`: root has consumed the request, so the job keeps following. If no run (`Seq > seq_before`) and no matching refusal appears within 60 s of the request, the job fails with the fixed text: "The server took the request but did not start within 60 s; see `journalctl -u serverdock-host-update-<kind>`" (review round 2, c).
4. **Follow** until the run is terminal. The job ends `succeeded` or `failed` with a **fixed** text per reason, never apt output. Then it invokes `host.update_recorded`.
5. **Reboot.** After `rebooting` appears, the job waits on `Stopping()` and its context. The shutdown cancels it with `ErrShutdown`, which leaves the row `running`.
   - If the status turns to `failed`/`reboot_failed`, the job fails: "The server refused to restart (a program is blocking it, or systemctl failed)."
   - If 10 minutes pass with no shutdown, the job fails: "The server did not restart within 10 minutes."

**After a ServerDock restart.** `ResolveInterrupted` skips `host_update`, as it skips `update`. A new `hostupdate.SettleInterrupted` runs right after it:
- **reboot:** the current `boot_id` differs from the payload's → `succeeded`, "The server restarted" (plan 0023 D6 also records "Server restarted" and queues its restart check). The same `boot_id` → `failed`, "The server did not restart", and a loud alert.
- **check or upgrade:**
  - the root run `seq_before + 1` is terminal → its state;
  - it is interrupted (a different `boot_id`, D3) → `failed`, with the `dpkg --configure -a` hint when it applies;
  - it is still running in this boot → `failed`, "ServerDock restarted during the run. The server's update went on by itself; its result shows in Settings › Updates."
- Leftover request files in `host-requests/` are removed at start.

**Alerts.** There is one new alert kind, `host_update`. It is loud, and raised only when an upgrade fails or is interrupted, or when a reboot is settled as not having happened. Its text is fixed: "Server update failed. See Settings › Updates." A success sends nothing. The label "Server update" goes in `web/src/lib/observe.ts` (R12).

### D9. The deadman hook

`checks.HostChangeArmed(fs FS) bool` answers whether a ShieldDock confirm-or-revert change is armed. The deadman is not built yet (plan 0015 P3), so today it returns false. The P3 plan must make it read its own root-written marker under `/var/lib/serverdock-host/`. The actions (D7), the job (D8) and the root runner (D2) all call it, and a test pins that each one does.

### D10. UI: Settings › Updates › "Server (Linux) updates"

A second `Card`, `id="server-updates"`, below ServerDock's own Updates card:

- **States** (D6): the off, not-set-up and unavailable texts replace the body. Each comes with "How to update the server safely (opens GitHub)".
- **Facts** (`dl.kv`):
  - Pending: "12 updates, 3 security", or "Not checked yet";
  - Last check;
  - Automatic security updates: On, Off or Not known;
  - Restart needed: plan 0023's short text;
  - the last refusal, when it is newer than the run, shown as a sentence.
- **Preview.** A disclosure, "Show the 12 packages", loads `host.updates_packages` when opened. Security updates are marked with a word and a glyph. When `docker` is true, a warning line says: "Docker is in this update. Installing it restarts Docker: every app stops for tens of seconds, then comes back. ServerDock checks them two minutes later."
- **Buttons:**
  - "Check now" (step-up);
  - "Install updates…", shown when the last check is under 24 h old and pending is above 0; otherwise the text "Check first";
  - "Restart server…", shown when a restart is needed or the last upgrade set `restart_needed`.
- **Dialogs** use `FormDialog`, with the typed text being the hostname.
  - **Install.** Title: "Install 12 updates on <host>?" The lines say:
    - the package lists are refreshed first (unless they were refreshed in the last 5 minutes); if the list changed, nothing is installed and the new list is shown for review;
    - changed configuration files you edited are kept, and nothing is removed;
    - the Docker line, when flagged;
    - "It can take several minutes."
  - **Restart.** Title: "Restart <host>?" The lines say:
    - "Every app stops, usually for a minute or two. This panel goes away and comes back by itself. After the boot, ServerDock checks every service.";
    - "If the server does not come back, use your provider's console."
- **Live log.** While a run is `running`, a `<pre>` region labelled "Update output" (`role="log"`, `aria-live="off"`) shows the log. A separate visually hidden status line announces only state changes. The page polls `host.updates_log` every 2 s, only while the page is visible, and stops when the run ends. It has a "Copy output" button.
- **Reboot screen** (R8). After `rebooting`, the card says "Restarting <host>. This page reconnects by itself." It probes `host.updates_status` every 5 s. It **reloads only after at least one probe has failed**, and once a probe answers with a `boot_id` different from the one recorded with the reboot. It never says "done". After the reconnect, the settled job says "The server restarted at 10:04 UTC", or that it did not.
- **ShieldDock.** When availability is `on`, the `updates` row adds "Install them in Settings › Updates." (a link).
- **Accessibility review of the built UI, in this PR** (maintainer constraint; it replaces the mockup sign-off). It uses screenshots at desktop and 390 px of: the four states, both dialogs, the live log and the reconnect screen. They go in `docs/design/host-updates-run/shots/`.

### D11. `serverdock status`

The Host line (plan 0023 D5) gains a second line:
- "Server updates from the panel:" followed by one of: on; off (`sudo serverdock host-updates enable`); not set up (`sudo serverdock upgrade`); not available on this system;
- then the latest check ("last check 2026-12-13 10:04 UTC: 12 pending, 3 security") and an interrupted run with the `dpkg --configure -a` hint.

`--json` gains `host.updates: {panel, last_check_at, pending, security, run: {kind, state, reason, interrupted}}`. It carries no package names and no log text.

### D12. API and RPC summary

| Item | Change |
|---|---|
| actions | `host.updates_status`, `host.updates_packages`, `host.updates_log`, `host.updates_check`, `host.updates_upgrade`, `host.reboot`, and `host.update_recorded` (system-only) |
| jobs | system kind `host_update`, `EnqueueHostUpdate` |
| alerts | kind `host_update`, labelled in `web/src/lib/observe.ts` |
| `serverdock` CLI | `host-update run <kind>` (root; the units only), `host-updates enable`, `host-updates disable`, `--no-host-updates` on `install` and `upgrade` |
| agent ↔ control plane | **none** (control node only) |
| files | D1, D3, D6 |

Regenerate `docs/api/openapi.json` and `web/src/lib/api-types.ts` (`make openapi`, `make web-types`).

## Footprint budget

| Item | Expected | Gate |
|---|---|---|
| Idle RAM and CPU (S2, S4) | **No change.** Path units are inotify watches held by PID 1 (a few KB of kernel memory, not ServerDock's). No goroutine, timer, ticker or cache is added. Files are read only on action calls and during a run. | bench against `main`, median of 3 |
| During a run | the job polls a file of at most 64 KiB every 2 s, and the page polls the log tail every 2 s while it is visible. apt runs in its own unit, outside `serverdock.service`'s `MemoryMax` and RSS. | — |
| Go binary | about +45 KB gzip; no new module; the ceiling is 22 MB gzip | the PR states the delta |
| SPA JS | about +2 KB gzip, measured. **Only `JS_TRACKS.hostUpdatesRun` is added**, set to the measured delta rounded up to 100 B. **`BUDGET` and the first-load row are not touched** (R11). If the delta goes past 2 KB, cut in this order: (1) the package disclosure (Settings › Updates then links to `apt list --upgradable` in the guide), (2) "Copy output", (3) the ShieldDock row link. | `size-check.mjs` |
| Disk | six unit files (under 3 KB), `status.json` at most 64 KiB, `log.txt` at most 1 MiB plus 50 lines | unit tests pin the caps |

## Security notes

- **The lever the service gains** (ADR 0028). It can make root run three fixed operations. It cannot choose a package, version, flag, source, environment variable or command. Worst cases from a compromised service:
  - a reboot at most once per 10 minutes of uptime and at most 3 times in 24 h;
  - a package-list refresh (`apt-get update`, by `check` or `upgrade`) at most once per 5 minutes, enforced by root on the shared `LastRefresh` time;
  - an upgrade from sources already configured.

  It is root-equivalent through Docker already, so this is defence in depth.
- **File system races.**
  - The request directory is opened `O_NOFOLLOW|O_DIRECTORY` and its owner is checked **before** anything is unlinked.
  - Entries are handled through that descriptor (`fstatat` and `unlinkat`) and never opened.
  - The stale rule uses `st_ctime`, which the service cannot set.
  - Root writes only into its own directory. That directory is 0750 root:serverdock, so the service can read it but not write. Root sets the owner and mode explicitly and refuses any other (D3).
- **Root runs only a verified copy** (D1). Old signed releases stay runnable through the wrapper, down to the floor. **Release checklist (new line):** a security fix to `host-update run` or to the wrapper must raise the manifest `floor`, so root refuses older, vulnerable binaries.
- **Untrusted output.** It goes through the line reader and the sanitizer (D4). The files are 0640 root:serverdock. The output is shown only to signed-in admins (`host.updates_log`), as text, never HTML. It never reaches alerts, audit rows, job errors, `serverdock status`, tokens, MCP, webhooks or AI tools. Package names and versions are session-only too (`host.updates_packages`).
- **Confirmation.** Upgrade and reboot need fresh two-factor and the typed hostname. Check needs fresh two-factor. The audit intent is written first; the job outcome comes after (`host.update_recorded`).
- **Lockout.**
  - `--force-confold` keeps dpkg configuration files the admin edited. `UCF_FORCE_CONFFOLD=1` does the same for ucf-managed files.
  - debconf questions take their default answers. Whether `openssh-server`'s `sshd_config` (ucf) and `grub-pc`'s device question are always kept or answered safely is research fact F8. Until it is confirmed, the guide and the ADR do not promise that sshd's configuration is never changed.
  - A kernel that does not boot is the same risk as `sudo reboot`. The dialog and the guide name the provider console as the way back.
  - Firewall and sshd changes stay CLI-only, with the deadman (ADR 0019).
- **Stale and interrupted runs.** A leftover request cannot start an upgrade at boot (the `st_ctime` rule; the service removes leftovers at start). A run killed by a timeout or a power loss is reported as interrupted, with the dpkg hint. dpkg's interrupted state blocks every kind until it is repaired.
- **New inputs.** None from users beyond the typed confirmation. **New files the service reads:** `status.json`, `log.txt`, the unit files and their links (names and `unitHeader` only), the marker, and the `/var/lib/dpkg/updates/` listing.
- **`security` review is required.** `docs/security.md` gets the root path, the actions and the threat-model rows.

## Steps

Each step fits one implementer session, ends green (`go test ./...`, `make lint`), and can be tested alone. The whole plan lands in the M10a PR.

1. **Files, parser and sanitizer** (`internal/checks/hostupdates.go`):
   - the `HostUpdates` types, the strict decoder, and the atomic writer `WriteHostUpdates` (its own owner and mode rules, not a copy of `WriteHostStatus`);
   - `ReadHostUpdates`, `FS.ReadTailNoFollow` (OS and memory fakes);
   - the bounded line reader, `SanitizeAptLine`, `ParseAptSimulate` with `ListSHA256`, and the Docker list;
   - `HostChangeArmed` (returns false) and the availability reader;
   - the `hoststatus.go` note.

   Tests: G1–G6.
2. **The root runner** (`cmd/serverdock/hostupdate.go`):
   - request handling through directory descriptors;
   - the run lock (`instLock`), the installer's busy message (`installplace.go:155`), and the status lock;
   - the shared `LastRefresh` limit;
   - the guards, the fixed argument vectors and environment;
   - the log with its cut, the status with `LastRefusal`;
   - the SIGTERM handler, `changed`, the reboot path with `reboot_failed`.

   Tests: G7–G14.
3. **Units and lifecycle:**
   - the unit templates;
   - the `host-units` `Place` step, and enable plus reset-failed in `start()`;
   - `--no-host-updates`, `host-updates enable` and `disable` (both locks);
   - the `uninstall` list.

   Tests: G15–G18.
4. **The service: job, settle and actions:**
   - `KindHostUpdate` (`IsSystemKind`, `systemLockKey`, `systemTimeout`) and `EnqueueHostUpdate`;
   - `internal/hostupdate`: the request writer, pick-up, follow, `SettleInterrupted`, the leftover clean-up;
   - `ResolveInterrupted` skipping the kind, and the alert kind;
   - the seven actions with their refusals, the wiring in `server.go`, and the `serverdock status` lines;
   - OpenAPI and `api-types.ts`.

   Tests: G19–G30.
5. **Web:**
   - the card, the dialogs, the live log, the reconnect screen, the ShieldDock row link;
   - the label in `observe.ts`;
   - measure the JS and add `JS_TRACKS.hostUpdatesRun`.

   Tests: E1–E7. Then the screenshots for the accessibility review.
6. **Docs and bench:** the docs below, the S2 and S4 bench, and the binary delta in the PR.

## Test plan

**Go unit and integration.** These use the memory `checks.FS`, a fake runner and a fake clock, except where real directories are named.

- G1 `TestHostUpdatesDecodeStrict` and `FuzzDecodeHostUpdates`: an unknown field, two documents, a bad enum, over 64 KiB, or a missing time is refused.
- G2 `TestReadHostUpdatesOwnership` and `TestWriteHostUpdatesOwnerAndMode`:
  - the reader refuses a link, an owner other than root, a **gid other than `serverdock`**, or a **mode other than 0640** (group-writable, world-readable);
  - the writer, on a real temporary directory under a umask of 0077 and of 0022, creates the directory root:serverdock 0750 and the files root:serverdock 0640;
  - the writer refuses an existing directory with another owner, another gid, mode 0755 or 0770, or a link, and writes nothing.
- G3 `TestSanitizeAptLine` and `FuzzSanitizeAptLine`:
  - the D4 order is pinned by cases where the order matters (an escape sequence that splits a URL, `\r` inside a credential);
  - userinfo, query values and long path segments are redacted in every URL on every line, including `E: Failed to fetch https://host/<TOKEN>/dists/... ` and `W: …` samples (the 20+ character token becomes `***`);
  - bidi and zero-width characters are removed **before** redaction: a token split by U+200B or U+202E is still redacted;
  - the output never contains a control byte other than `\t`;
  - the output is at most 1000 characters.
- G4 `TestLineReaderDrains`: a 10 MiB line and 1 million lines are read without blocking the writer; over-long lines are cut.
- G5 `TestParseAptSimulate`:
  - real Ubuntu and Debian `Inst` samples (F4);
  - security origins;
  - bad names and versions are dropped and counted;
  - 600 lines keep 500, and the rest count in `More`;
  - `ListSHA256` covers all 600 and does not depend on their order;
  - **a change in a dropped (invalid) `Inst` line changes `ListSHA256`**;
  - `Docker` is set for each of the four names.
- G6 `TestHostUpdatesAvailability`: the four states, from files only.
- G7 `TestRunRequestEntries`, on **real temporary directories**, with the owner uid from the test env:
  - a regular file is unlinked and the run starts;
  - a FIFO and a symlink (to a file outside) are unlinked as entries; the link's target is untouched, the FIFO is never opened, and the outcome is `bad_request`;
  - an empty directory is removed with `AT_REMOVEDIR`, `bad_request`;
  - a missing entry: no status change.
- G8 `TestRunRefusesBadRequestDir`, on real temporary directories: `host-requests` as a symlink to another directory, owned by another uid, or 0770 → `bad_request`, and **nothing is unlinked anywhere**.
- G9 `TestRunLocks`:
  - the run lock is held by a fake install, so the outcome is `busy`, and **a `Run` in state `running` stays byte-for-byte unchanged**; only `LastRefusal` is set (S1);
  - with a host run holding the lock, `install`'s refusal text contains "a server update started from the panel" and the `systemctl status 'serverdock-host-update-*'` hint;
  - the run lock is held for the whole run;
  - status writes wait on the status lock.
- G10 `TestRunGuards`: `unsupported`, `deadman` (the hook forced true), `stale` (an old and a future `st_ctime`), `dpkg_interrupted`, `too_soon` (check and reboot), `low_disk`, `low_boot` (only on a separate `/boot`), `too_many`, `upgrade_failed`, `dpkg_busy`. Each one runs no program.
- G11 `TestRunFixedArgvAndEnv`:
  - the exact argument vectors and the exact environment for each kind;
  - stdin is `/dev/null`;
  - **no argument contains `--allow-`, `--force-yes` or `AllowUnauthenticated`**.
- G12 `TestUpgradeRefusesChangedList`: the refreshed simulation differs from `LastCheck`, so the outcome is `changed`, the new `LastCheck` is written, and `apt-get -y … upgrade` never runs. When it is the same, the upgrade runs.
- G12b `TestRefreshLimitIsShared`:
  - a check 4 minutes after another check → `too_soon`, and no program runs;
  - a check 4 minutes after an upgrade's refresh → `too_soon`;
  - an upgrade 1 minute after a check skips `apt-get update` (the runner records no `update` call) and still simulates and compares;
  - an upgrade 6 minutes after a check runs `apt-get update` and moves `LastRefresh`.
- G13 `TestRunLogCutKeepsTail` and `TestRunSigtermWritesTimeout`.
- G14 `TestRunReboot`:
  - `rebooting` with `boot_id` is synced before `systemctl reboot --check-inhibitors=yes`;
  - a non-zero exit gives `failed`/`reboot_failed`;
  - `reboots` keeps 3;
  - `dpkg_interrupted` comes from `/var/lib/dpkg/updates/` after a run, even when the output says nothing.
- G15 `TestHostUnitsText`: the six files; the wrapper in `ExecStart`; `PathExists`; `WorkingDirectory=/`; `PrivateTmp=yes`; `StartLimit*` and `TriggerLimit*`; the header first.
- G16 `TestInstallHostUnitsOrder`. The harness **cuts at `host-units`**:
  - files are written and nothing is enabled;
  - a full run enables plus reset-failed the `.path` units only after `daemon-reload` in `start()`;
  - the marker skips the step;
  - a foreign unit file is kept;
  - a container or non-Debian host gets nothing.
- G17 `TestHostUpdatesEnableDisable`: both locks are taken; a held run lock refuses with the busy message that names a server update from the panel; only `.path` units are stopped; the files, links and marker are as described.
- G18 `TestUninstallHostUnits`: the D6 list exactly; no `.service` unit is stopped.
- G19 `TestEnqueueHostUpdateOneAtATime`: a queued or a running row makes `inserted=false`; **a race test** runs 20 concurrent enqueues and exactly one inserts.
- G20 `TestHostUpdateJobFollowsRootRun`: fake status sequences give the job states. The error texts come from the fixed list.
- G21 `TestPickUp`:
  - after 30 s the job unlinks the request, the unlink succeeds, and the job fails with the reset-failed hint;
  - the unlink gets `ENOENT` and a run appears by 60 s, so the job follows it and succeeds;
  - the unlink gets `ENOENT` and nothing appears by 60 s, so the job fails with exactly "The server took the request but did not start within 60 s; see `journalctl -u serverdock-host-update-<kind>`";
  - a matching `LastRefusal` fails the job with its text.
- G22 `TestRebootJob`: the row is left running on `ErrShutdown`; `reboot_failed` fails the job; 10 minutes with no shutdown fail it.
- G23 `TestSettleRebootByBootID`: a changed `boot_id` → succeeded; the same one → failed, plus a loud alert.
- G24 `TestSettleCheckAfterRestart`: terminal, interrupted (a different `boot_id`, with the dpkg hint) and still running.
- G25 `TestInterruptedRunIsShownAsInterrupted`: `running` with another `boot_id` is shown as interrupted in `host.updates_status` and `serverdock status`.
- G26 `TestLeftoverRequestsRemovedAtStart` and `TestSelfUpdateWaitsForHostUpdate`.
- G27 `TestHostActionsPolicy`:
  - tokens, MCP, webhooks and the console are denied check, upgrade, reboot, packages and log;
  - without fresh 2FA the answer is `mfa_required`;
  - a wrong typed name gives `confirm`;
  - a read-scope token gets `host.updates_status` with `boot_id` and without package names.
- G28 `TestHostActionsRefusals`: every refusal in D7, including a reboot while another job runs, both at the action and again at job start.
- G29 `TestAptOutputNeverLeaves`: a planted credential URL, an escape sequence and a package name are absent from `host.updates_status`, alerts, audit rows, job errors, `serverdock status --json` and MCP tool results.
- G30 The OpenAPI golden; `TestEveryUnattendedDestructiveActionIsListedInTheThreatModel` unchanged; `TestNoPackageLevelWorkInNewPackages`; the idle goroutine count after READY unchanged; `HostChangeArmed` is consulted by the action, the job and the runner.

**Web e2e** (Playwright, mocked API):
- E1: the four availability states and the last-refusal sentence.
- E2: Check now → step-up → the live log appears. Polling stops when the run ends and when the page is hidden.
- E3: in the Install dialog, the button stays disabled until the hostname is typed. The Docker line shows only when flagged. A `changed` refusal shows "The list changed. Review the new list below and install again." with the new list.
- E4: Restart shows only when a restart is needed. The reconnect screen reloads only after a failed probe and a new `boot_id`, and never says "done".
- E5: keyboard only, and screen reader names. The dialogs trap focus, the log region is labelled, and state changes are announced once.
- E6: the 390 px layout.
- E7: the ShieldDock `updates` row link, and the package disclosure loading `host.updates_packages`.

**Manual check on a 1 GB VPS** (fresh Ubuntu 24.04 and Debian 12 installs):
1. Install. The three `.path` units are enabled and waiting, and S2 RSS is unchanged.
2. Check now. The counts match `apt list --upgradable`, allowing for phased updates (F6).
3. Install updates, including a Docker package (pin an older `docker-ce` first). Apps stop and come back, plan 0023's restart-check alert arrives, and the panel stays up.
4. Run Install more than 5 minutes after a check, after a mirror changed (or after `apt-mark hold` changes the set). The run stops with "The list changed. Review the new list below and install again.", and the new list shows.
5. Restart server. The panel reconnects, and the job says the server restarted.
6. Run `sudo serverdock host-updates disable`, then `sudo serverdock upgrade`. The units stay off, and the panel says "Turned off".
7. Replace `DATA/bin/serverdock` with another binary. Check now still runs the **verified cached copy** (the journal of `serverdock-host-update-check.service` shows the cache path). Empty `/var/lib/serverdock-cli/cache/` and try again: the wrapper refuses, and the job fails honestly. In neither case does root run the replaced file.
8. Run `sudo apt upgrade` by hand at the same time as Install. The second run waits on the dpkg lock, then reports honestly.
9. Kill the upgrade unit halfway (`systemctl kill`). The panel shows "Interrupted" with the `dpkg --configure -a` hint, and Restart is refused until it is repaired.

## Specialist reviews required

- **security** (required): the root path, ADR 0028 amending ADR 0019, request handling, the sanitizer, the action policy.
- **systems** (required): settling across reboots and ServerDock restarts, the locks, the interaction with self-update and the deadman, apt and dpkg failure modes, the unit lifecycle.
- **footprint** (required): no idle work, the binary and JS deltas.
- **accessibility** (required): **a review of the built UI with screenshots, in this PR** (it replaces the mockup sign-off).

## Docs to amend (step 6)

- `docs/decisions/0019-abuse-and-host-protection.md`: under decision 3, add the pointer "Amended by ADR 0028 for argument-free, fixed operations that cannot lock the admin out (server updates and reboot)."
- `docs/decisions/0016-install-shape.md`, the layout table:
  - the six unit files;
  - `/var/lib/serverdock/host-requests/` (serverdock, 0700);
  - `/var/lib/serverdock-host/updates/` (root:serverdock 0750, files 0640);
  - `/etc/serverdock/host-updates.off` (root 0644).
- `docs/install.md`: the D6 uninstall list, word for word as in ADR 0028.
- `docs/plans/0023-host-update-awareness.md`: the first out-of-scope line gets "Superseded for apt upgrade and reboot by plan 0030 / ADR 0028."
- `docs/shielddock.md`: `### updates` and `### restart-needed` say where to install and restart; the root-path section lists the units.
- `docs/security.md`: the root path, the seven actions and the threat-model rows.
- `docs/architecture.md`: the Background work table (path units are dormant in PID 1; ServerDock does no work at idle), and `host_update` in the scheduler row. The SPA first-load row is unchanged.
- `docs/guides/safe-server-updates.md`: section 1 rewritten, with the panel path first and the SSH path second; the opt-out and not-available cases; the provider console.
- `docs/features.md`: the ShieldDock host checks row, and a new row "Server (Linux) updates from the panel".
- `docs/roadmap.md`: a Phase 1 line with plan 0030 and ADR 0028, next to line 130.
- The release checklist (`docs/releasing.md`, or wherever the checklist lives): "A security fix to `host-update run` or to the root wrapper raises the manifest floor."
- `CHANGELOG.md`, `## Unreleased`: "Server updates from the panel (plan 0030)". Upgrade note: `sudo serverdock upgrade` installs new units; opt out with `--no-host-updates`.

## Facts for the researcher (confirm; not blocking)

- **F1.** `apt-get --with-new-pkgs upgrade` installs new kernel ABI packages (Ubuntu `linux-image-generic`, Debian `linux-image-amd64`/`-cloud-amd64`) and never removes a package. Check on Ubuntu 22.04, 24.04 and 26.04, and Debian 12 and 13.
- **F2.** needrestart with `NEEDRESTART_MODE=l` and `NEEDRESTART_SUSPEND=1` under `DEBIAN_FRONTEND=noninteractive`: does it ever restart `serverdock.service` or `docker.service`?
- **F3.** systemd path units:
  - in which version `TriggerLimitIntervalSec=` and `TriggerLimitBurst=` arrived, and their defaults on the target systems;
  - whether a `PathExists=` file created while the service runs triggers again after the oneshot ends;
  - `PathExists=` inside another user's 0700 directory;
  - a missing parent directory at boot;
  - `reset-failed` after the trigger limit.
- **F4.** The exact `apt-get -s upgrade` `Inst` format and the security origin strings on the target systems.
- **F5.** Is an `F_SETLK` write lock on `/var/lib/dpkg/lock-frontend` a correct "dpkg is idle" test, and do unattended-upgrades and apt-daily respect it? Is "`/var/lib/dpkg/updates/` not empty" the right signal for an interrupted dpkg, and does it agree with `dpkg --audit`?
- **F6.** Ubuntu phased updates: are they "kept back" by `apt-get -s upgrade`, and how does that change our count against update-notifier's?
- **F7.** What happens to a running oneshot unit when systemd is upgraded (daemon-reexec) during `apt-get upgrade`?
- **F8.** ucf and debconf under `DEBIAN_FRONTEND=noninteractive` with `--force-confold` and `UCF_FORCE_CONFFOLD=1`:
  - is `openssh-server`'s `/etc/ssh/sshd_config` always kept when the admin edited it?
  - what does `grub-pc`'s install-device question do non-interactively (can the upgrade fail, or leave GRUB unupdated)?
- **F9.** Which systemd version added `systemctl reboot --check-inhibitors=yes`, and is it on every target system? What does it do with no terminal when an inhibitor is held?

## Review round 1 (2026-12-13)

| # | From | Finding | Resolution |
|---|---|---|---|
| 1 | S1, R1 | Status read-modify-write races; a refusal could overwrite a running `Run` | A blocking status lock around every write; refusals go into `LastRefusal`, never `Run` (D2 step 8, D3; G9) |
| 2 | S2 | The runner could overlap install, upgrade or uninstall; stopping `.service` units could kill a run | The run lock is `instLock`, held for the whole run; enable and disable take both locks; lifecycle commands stop only `.path` units (D2, D6; G9, G17, G18) |
| 3 | S3 | Reboot with dpkg interrupted, after a failed upgrade, or with a full `/boot`; dpkg state read from text | `dpkg_interrupted` from `/var/lib/dpkg/updates/`, `upgrade_failed`, `low_boot` at 150 MiB on a separate `/boot` (D2 step 4; G10, G14) |
| 4 | S4, S9, R5 | needrestart, ucf, apt-listbugs, `HOME`, working directory, /tmp; unsafe flags; the sshd claim | Fixed env additions, `WorkingDirectory=/`, `PrivateTmp=yes`; a test bans `--allow-*`/`--force-yes`/`AllowUnauthenticated`; the ADR and plan claims reworded; F8 (D1, D2 step 6; G11, G15) |
| 5 | S5 | The log was world-readable; the sanitizer's order was unspecified; tokens in URL paths; bidi characters; a blocking pipe | 0750/0640 root:serverdock; a fixed, fuzzed order with query and path-segment redaction and bidi stripping; a draining bounded reader; the `hoststatus.go` note (D3, D4; G3, G4) |
| 6 | S6, R18 | Package names and versions were readable by tokens and MCP | `host.updates_status` returns counts and states only; `host.updates_packages` is admin and session-only (D7; G27, G29) |
| 7 | S7 | The stale rule used a time the service can set; the unlink came before the directory checks; non-regular entries | `st_ctime`; the unlink only after the directory checks; regular files only, other entry types removed and `bad_request` (D2 step 2; G7, G8) |
| 8 | S8 | No start limit; reboot and check rates; inhibitors | `StartLimit*` on `.service`; the reset-failed hint; check at most once per 5 min; at most 3 panel reboots per 24 h; `--check-inhibitors=yes` (D1, D2; G10, G15, G21) |
| 9 | R4, S10 | Upgrade without refreshing the lists; the 24 h root rule | The upgrade refreshes, re-simulates, and refuses `changed` when the list differs; the root 24 h rule is dropped and "Check first" stays in the UI; the ADR is fixed (D2 step 6, D7; G12) |
| 10 | S11 | The wrapper claim and manual test 6 were wrong | Root runs the verified cached copy; manual test 7 rewritten; a release-checklist line on raising the floor (D1, Security notes) |
| 11 | R13 (replaces S12) | Log paging was complex | `host.updates_log` returns the last 64 KiB with `seq` and `running`, no paging (D7) |
| 12 | R2 | Pick-up timeout ambiguity | The job unlinks the request itself: success means not picked up (fail), `ENOENT` means keep following (D8; G21) |
| 13 | R3 | A run killed mid-way stayed `running` for ever | `boot_id` on every run; SIGTERM writes `failed`/`timeout`; `running` with another `boot_id` reads as interrupted, with the dpkg hint (D2, D3; G13, G24, G25) |
| 14 | R6 | A reboot could cut other jobs | Reboot is refused while `OtherRunning` is not empty, at the action and at job start (D7, D8; G28) |
| 15 | R7 | The enqueue checked only queued rows | `EnqueueHostUpdate` counts queued and running rows in one `WriteTx`; `inserted=false` is the refusal; a race test (D8; G19) |
| 16 | R8 | The reconnect screen could reload before the reboot | It reloads only after a failed probe and a new `boot_id` (D10; E4) |
| 17 | R9 | `enable --now` ran before `daemon-reload` | The `Place` step writes files only; enable plus reset-failed run in `start()` after `daemon-reload`; G16 cuts at `host-units` (D6) |
| 18 | R10 | A failed `systemctl reboot` was not reported | `failed`/`reboot_failed`, and the job ends on it (D2 step 6, D8; G14, G22) |
| 19 | R11 | The plan touched `BUDGET` and the first-load row | Only `JS_TRACKS.hostUpdatesRun` is added, and the cut order is stated (Footprint) |
| 20 | R12 | The alert label's location; stale types | The label goes in `web/src/lib/observe.ts`; `api-types.ts` is regenerated (D8, D12) |
| 21 | R14 | `host-updates status` was redundant | Cut; `serverdock status` shows the state (Out of scope, D11) |
| 22 | R15 | G7 and G8 ran on fakes | Real temporary directories with FIFO and symlink entries; the owner uid is a test-env field (D2; G7, G8) |
| 23 | R16 | Doc inaccuracies | Roadmap line 130; `Tri` inside package `checks`; D3 says which file is atomic and which is appended; one uninstall list in D6, ADR 0028 and `docs/install.md` |
| 24 | R17 (advisory), maintainer | Split the PR; mockup sign-off | Overridden by the maintainer: one PR with M10a; an accessibility review of the built UI replaces the mockup sign-off (header, D10, reviews) |

## Review round 2 (security, 2026-12-13)

The reviewer approved Revision 1. These are text-only fixes; the design is unchanged.

| # | From | Finding | Resolution |
|---|---|---|---|
| 1 | security | Redaction applied only to `Get:`/`Hit:`/`Err:`/`Ign:` lines, so a token in `E: Failed to fetch …` or `W: …` leaked; bidi stripping ran after redaction | Every URL on every line is redacted; bidi and zero-width stripping moved before redaction (D4 steps 4 and 5); G3 gains an `E: Failed to fetch https://host/<TOKEN>/dists/...` sample and a split-token case |
| 2 | security | `ListSHA256` covered valid pairs only, so a change in a dropped line went unseen | Option chosen: hash **every sanitized `Inst` line, valid or invalid** (D5, D3); G5 case |
| 3 | security | The 5-minute limit covered `check` only, so `upgrade` could refresh at will, and the Security notes claim was false | A shared `LastRefresh` time; no `apt-get update` within 5 minutes of it, whatever the kind. `check` is refused `too_soon`, and `upgrade` skips the refresh and still compares (D2 steps 4 and 6, D3, Security notes); G12b. This agrees with reviewer fix b |
| 4 | security | Copying `WriteHostStatus` would force 0755 (`hoststatus.go:147-150`) | Its own `WriteHostUpdates`: the directory root:serverdock 0750 and the files 0640, set explicitly; any other owner or mode is refused (D3); G2 covers gid and mode, for the reader and the writer |
| 5 | security | The D10 reboot screen needs `boot_id`, which `host.updates_status` did not list | `boot_id` added to the "Only" list (D7); G27 |
| a | reviewer (non-blocking) | The installer's busy message did not mention a host run | `installplace.go:155` gains "or a server update started from the panel (see `systemctl status 'serverdock-host-update-*'`)" (D2); asserted in G9 and G17 |
| b | reviewer (non-blocking) | `too_soon` measurement, and the `changed` text | Measured from the shared `LastRefresh` (the start of the last check's or upgrade's refresh); the text is "The list changed. Review the new list below and install again." (D2, D10, E3, manual 4) |
| c | reviewer (non-blocking) | No fixed failure text after `ENOENT` | "The server took the request but did not start within 60 s; see `journalctl -u serverdock-host-update-<kind>`" (D8 step 3); G21 |

## Code review round (2026-12-13)

Five reviews (security, code, systems, accessibility, footprint) came in after the implementation. Everything below was fixed on the same branch unless a line says otherwise. Tests are named where they exist.

| # | From | Finding | Resolution |
|---|---|---|---|
| B1 | security, code, systems | `ensureHostRequestsDir` used `os.Chmod` and `Lchown` by path: a link planted in place of `host-requests` was followed | `secureDir`: open DATA with `O_NOFOLLOW`, `mkdirat`, `openat(O_DIRECTORY\|O_NOFOLLOW)`, `fstat`, then `fchown` and `fchmod(0700)` on the descriptor. `TestSecureDirRefusesALink` (a link target keeps its mode) |
| B2 | security, code, systems | The "Server update failed" alert fired for refusals, `changed` and not-picked-up jobs | Only a run that started and ended `apt_failed`, `timeout`, `stopped` or `dpkg_interrupted` (an upgrade), an interrupted upgrade, or a reboot settled as not happened. G20 asserts no alert for `changed`, refusals and not-picked-up (`TestNoAlertWithoutARunThatEndedBadly`) |
| B3 | systems H1 | The card never showed job-level outcomes (not picked up, paused, already waiting) | `host.updates_status` carries the newest job `{id, state, error}` (fixed text). The card follows the job it asked for and shows its text; status is for details only. The browser-clock heuristics (`seqBefore`, `since`, the 120 s cut-off) are gone (also M5). E3b |
| B4 | systems H2 | A dead runner left a run `running` for ever and the buttons dead | The runner holds an OFD write lock on `/run/serverdock-host-update-run.alive` (root:serverdock 0640, set on the descriptor every run; a lock that cannot be taken refuses the run as `busy`) for the whole run; the service probes with an `F_WRLCK` `F_OFD_GETLK` (never takes a lock; any lock reads as alive). No lock means a `running` run counts as interrupted in the job's follow, the status, the log and the settle pass. **Deviation:** a separate marker file, not `instLock` with `LOCK_SH`: a `flock` probe on a 0644 file would let any local user block every install and run by holding the shared lock. `TestRunnerAliveProbe`, `TestRunnerHoldsTheAliveLock`, `TestDeadRunnerCountsAsInterrupted` |
| M1 | systems | Refused runs could trip the service's start limit | `StartLimitIntervalSec=0` on the three `.service` units; the path units keep `TriggerLimit*` |
| M2 | systems, security 5 | SIGTERM was always `timeout`, and the program was killed at once | A signal before the unit's limit (minus 60 s) is `stopped` (settle: interrupted text plus the dpkg hint); only an overrun is `timeout`. `cmd.Cancel` sends SIGTERM, `WaitDelay` 10 s. `TestRunSigtermWritesStoppedOrTimeout` |
| M3 | systems | A signal during `systemctl reboot` could end the run | Return 0 and leave `rebooting`; the dead guard in `end` is removed |
| M6 | systems, accessibility | The reconnect screen needed a failed probe before it trusted a new boot | A changed `boot_id` alone reloads; the screen also clears when the followed job ends (E4, E4b) |
| M7 | systems | A ServerDock restart in the middle of an upgrade lost the outcome and the alert | **Done in full:** the settle pass queues a follow-only `host_update` job (`follow_seq`, no request written) that reuses `follow` and `end`. `TestSettleQueuesAFollowOnlyJob` |
| L1 | security, code | The install did not name the list it applied | `host.updates_upgrade` takes `list_sha256`; the action refuses when the last check no longer has it; the UI sends the hash it showed (`TestUpgradeNeedsTheListThatWasShown`, E3) |
| L2 | systems | Refusals were matched with a 2 s slack on the clock | Root records the request's `st_ctime` in the refusal; the service fstats its own file before close and compares (`TestRefusalCarriesTheRequestCTime`, `TestNoAlertWithoutARunThatEndedBadly`) |
| L3 | code | A refusal that could not be written was not in the journal | The reason is in the failure line on stdout |
| L4 | systems | `enable` and `disable` took the status lock | They no longer do (they never write the status) |
| L5 | code | `host-updates enable` printed "turned on" for a foreign unit file | It returns an error naming the file (`TestHostUpdatesEnableRefusesAForeignUnit`) |
| L6 | code | A scheduler timeout and a shutdown were told apart by nothing | `context.Cause`: `ErrShutdown` records nothing; a timeout records a failure and alerts for an upgrade (`TestTimeoutIsAFailureAndShutdownIsNot`) |
| L7 | code | Dead code | `Deps.Stopping`, the two blank assignments and `reasonText`'s unused parameter are removed |
| S2 | security | A `#` or `?` in a password ended the userinfo early | Userinfo is redacted up to the last `@` first, then `#` and `?` (cases and fuzz seeds added) |
| S3 | security | A reboot guard looked at the latest run only | `last_upgrade_failed` in `status.json`; a reboot waits for a later successful check (`TestRebootAfterAFailedUpgrade`) |
| S4 | security | `hostname` is returned to read tokens | Kept on purpose (the UI needs it as the confirmation word); it is in the D7 list and is not secret |
| C3 | code | A dpkg interruption after an upgrade was `apt_failed` | Reason `dpkg_interrupted` with its fixed text and the `dpkg --configure -a` hint (G14) |
| C5 | code | G27 was thin | It also asserts `boot_id`, and that MCP and webhook actors are denied the five actions |
| A1-A17 | accessibility | See the list in the review | All taken in `web/src/lib/HostUpdates.svelte` and `app.css`: stale notice with the time, a first-load error and Try again, a reconnect time-out alert, one announcement channel (the polite status and the assertive alert of `Alerts`), plain words with the reason, an icon on a failed run, restart wording, focus moved to the heading when the focused control goes, `confirmHint` and a disabled style for `.danger-confirm`, an unknown name blocks install and restart (the server refuses too: `SafeHostname` returns "" instead of "this-server"), a visible reason linked with `aria-describedby`, an intro paragraph, unique button names ("Check for server updates", "Refresh server updates"; the other card is "ServerDock updates"), the 24 h and "nothing to install" texts, packages cleared when the list changes and failures shown inside the disclosure, an auto-scrolling log with a visible focus outline (also in forced colours), the changed text once, full-width buttons under 480 px |
| A18 | accessibility | E2E additions | E2, E3, E3b, E4, E4b, E4c (`page.clock`), E5, E5b, E5c, E5d, E6, E7: desktop, phone-320 and forced-colors |
| F1 | footprint | The binary ceiling was exceeded before this plan | [ADR 0029](decisions/0029-raise-binary-ceiling-23mb.md) raises it to 23 MB gzip; measured 22,733,492 B after the review fixes. The JS track is 5,100 B (measured +5,064 B) |

## Last fix round (2026-12-13)

| # | From | Finding | Resolution |
|---|---|---|---|
| 1 | security, systems | `holdAlive` was best effort and left the file 0644 | The file is opened with `O_NOFOLLOW`; owner root and the service group, and mode 0640, are set on the descriptor on every run, also for an existing file; a lock that cannot be taken refuses the run as `busy` before anything runs (`TestHoldAliveRefusesAndResetsModeAndGroup`, `TestRunRefusedWhenTheAliveLockIsTaken`) |
| 2 | security | A read lock read as "not alive" | The probe uses `F_WRLCK`, so any lock reads as alive (`TestRunnerAliveProbeSeesReadLocks`) |
| 4 | code | A failed follow-job insert was silent | It is logged |
| 5 | code | The original row was recorded "failed" when a follow job took over | It is recorded "interrupted"; the follow-only job records the real end |
| 6 | systems | "Did not start" with a live runner | Treated as a follow of the next run; the follow-only job waits up to 60 s for the run to appear |
