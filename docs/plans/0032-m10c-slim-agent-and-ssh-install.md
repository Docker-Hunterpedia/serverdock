# Plan 0032 — M10c: the slim agent, SSH-assisted one-time install, and agent upgrades

**Status:** APPROVED, **Revision 2** (round 3: reviewer, security, systems and footprint approved; round-3 notes applied in the text).
- Review round 1 is resolved (Revision 1, committed at cb9c5b5).
- Round 2: footprint and systems approved; security and the reviewer asked for changes. All round 2 items are taken; see the "Review round 2" table at the end. It builds on [plan 0031](0031-m10b-remote-operations.md) (M10b) and ships in the same PR at the maintainer's request. Steps start after plan 0031's steps are merged into the branch and this revision is approved.

**Author:** planner (AI) · **Date:** 2026-12-13

**Roadmap:** Phase 2: "Remote agent (outbound, enrollment token, mTLS), SSH-assisted one-time install" (the SSH part) and "Slim agent build (no SQLite/SPA/control plane); scenario 3 gate ≤ 20 MB, hard fail 25 (ADR 0008)". It also covers the architecture's "agents self-update from the control plane, signature-checked".

**Binding inputs:** `CLAUDE.md`; [ADR 0003](../decisions/0003-outbound-agent.md) (SSH only for an optional one-time install); [ADR 0008](../decisions/0008-footprint-gates.md) decision 3 and [ADR 0011](../decisions/0011-footprint-ceiling.md); [ADR 0016](../decisions/0016-install-shape.md) (install shape, unit hardening, the binary owned by the service user); [ADR 0017](../decisions/0017-release-signing.md) (signed manifest, `openssl` verification, floor, no `--no-verify`); [ADR 0018](../decisions/0018-self-update-handover.md) (the trial file before the swap, `.prev`, rollback); [ADR 0027](../decisions/0027-server-enrollment.md); [ADR 0030](../decisions/0030-remote-servers-run-their-own-apps.md); `docs/security.md` rules 3, 4 and 10. **This plan proposes [ADR 0031](../decisions/0031-agent-distribution-ssh-install-and-upgrades.md).**

**Code read (references checked in review round 1):**
- `cmd/serverdock`: `agent.go` (`agentMemLimit` 20 MiB); `tokenfile.go`; `installtmpl.go` (the hub unit: `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK` at 68, `MemoryMax=384M`); `installenv.go`, `installplace.go`; `upgrade.go` (the download code); `verifymanifest.go`, `selfupdate.go`.
- `internal/release`, which already exists:
  - `ParseManifest` (`manifest.go:116`); the closed list of allowed file names (`manifest.go:36–41`), whose parser **refuses any other name** (176);
  - `Verify` and `Check` (`verify.go:18, 42`), `KeySet` (`keys.go:43`), `CompareVersions` (`semver.go:159`);
  - `StampInstaller` with the `@@FLOOR@@`/`@@KEY_*@@` places (`stamp.go:13–17`).
- `build/install.sh` (`--install-docker` exists).
- `bench/run.sh`; `bench/report/main.go` (`hardRSS` empty "until the slim agent").
- The packages that import `internal/agent/proxy`: `internal/agent/local.go` and `internal/agentops` (`proxyapply.go`, `certs.go`, `types.go`, `client.go`). `internal/policy` and `internal/agent/dockerapi` do not import it.

## Goal

A worker server runs a small, separately signed `serverdock-agent` binary with no Caddy, which meets the 20 MB scenario 3 gate in CI. A server that serves domains runs the full `serverdock` binary in agent mode. An admin installs and enrolls either from a Linux machine that has the `serverdock` binary (normally the hub host) with one command over SSH. ServerDock never sees an SSH credential, and every host key is checked. The hub can ask an agent to upgrade to the hub's version. The agent fetches and verifies the signed release itself, and a failed start is rolled back from outside the new binary.

## Out of scope

| Not in M10c | Where |
|---|---|
| SSH from the hub process or the panel; stored SSH keys; keys pasted into a form | **Never** for stored keys (rule 4); a hub-run SSH session is rejected in ADR 0031; revisit only with a new ADR |
| Running `servers install` on macOS or Windows | The helper is part of the Linux `serverdock` binary; run it on the hub host or any Linux machine with the release binary (D3) |
| Installing Docker unasked | the existing `--install-docker` opt-in only |
| Non-systemd hosts, the RHEL family, containers as the agent's host | same limits as the hub install |
| Automatic upgrades without an admin's click | a later plan |
| A hang **after** start-up of a new agent (a deadlock while running) | detected by the in-process trial deadline and shown as "not back after 5 minutes"; a systemd watchdog would be idle work (D5) |
| Certificate renewal | [plan 0033](0033-m10d-certificate-renewal.md) |
| The remote features plan 0031 deferred | a later Phase 2 plan |

## Decisions

### D1. Two agent shapes, one new artifact (D-F; ADR 0031 decision 1)

| Shape | Binary | Command | Caddy | Gate |
|---|---|---|---|---|
| **Worker** (no domains) | **`serverdock-agent`**, new, slim | `serverdock-agent run …` | **none** | **S3: 20 MB target, 25 MB hard fail** |
| **Edge** (serves domains) | the existing full `serverdock` | `serverdock agent --proxy …` | yes (edge mode, plan 0031 D1) | S4: tripwire 50 MB |

- **`cmd/serverdock-agent`** is a separate `main` with the subcommands `run` (the default), `enroll`, `install` (D3), `upgrade`, `upgrade-guard` (D5) and `version`. The agent command code moves from `cmd/serverdock/agent.go` and `tokenfile.go` into **`internal/agentcmd`**, which both mains call. `serverdock agent` keeps every flag, including `--proxy`.
- **Refactor first (step 1).** Only `internal/agent/local.go` and `internal/agentops` import `internal/agent/proxy` today (`policy` and `dockerapi` do not).
  - `agentops` gets a `ProxyApplier` interface (`Apply`, `CertStatus`, `CertPut/Drop/List`).
  - The pure data it needs moves to a new Caddy-free package, `internal/proxyspec` (`MaxDomains`, the route and domain types).
  - The Caddy-backed implementation registers only in the full binary.
  - `internal/agent/local.go`'s proxy wiring moves to `cmd/serverdock`.
- **`TestSlimAgentDeps`** (`go list -deps ./cmd/serverdock-agent`) forbids `github.com/caddyserver/*`, `github.com/mholt/*` (certmagic), `internal/agent/proxy`, `internal/store`, `internal/deploy`, `internal/actions`, `internal/api`, `internal/servers`, `internal/jobs`, `internal/auth`, `internal/backup` (the backup ops move behind a server-registered hook) and `modernc.org/sqlite`, and the SPA embed.
- A slim agent lists only `deploy/1` and `upgrade/1` (and `identity/1` after plan 0033); never `proxy/1`. Asked to serve domains, the panel says "web1 runs the worker agent; reinstall it with --proxy".
- `GOMEMLIMIT`: 20 MiB for the slim agent and for `serverdock agent` without `--proxy`; 80 MiB with `--proxy` (plan 0031 D7).

### D2. The S3 gate, measured first (D-F)

- **Step 1 builds the slim agent and measures S3 three times** (enrolled over `wss`, connected, idle 10 min; the median), before anything else depends on it.
- **The metric is VmRSS**, as for every other gate. If the measurement shows that the binary's file-backed pages alone make 20 MB unreachable, the gate changes to **RssAnon plus a binary-size gate**, with the written reason in `docs/research/05`.
- **Exact fallback thresholds, written by step 1 (F6).** In that case step 1 writes the numbers into `docs/research/05` and into `bench/report` as constants (`tripwireRssAnon[3]`, `hardRssAnon[3]`, `maxSlimAgentBinary`), derived from the three-run medians by fixed rules:
  - RssAnon tripwire = 20 MB − the median `RssFile`, rounded down to 0.5 MB;
  - RssAnon hard fail = that tripwire + 5 MB (the same 5 MB margin as VmRSS 20/25);
  - binary-size cap (uncompressed, stripped) = the measured size + 1 MB, rounded up to 0.5 MB.

  The reviewer checks both files carry the same numbers.
- **A miss is re-based, never shipped failing.** The maintainer pre-approved re-basing a budget with a written reason when the measurement misses; a gate that cannot pass is never committed.
- `bench/report`: `hardRSS[3] = 25`, `tripwireRSS[3] = 20` (or the re-based figures); idle CPU < 0.3 %.
- The bench image builds `cmd/serverdock-agent` with the release flags and checks that its version matches the server's.
- S4 is unchanged in shape (the full binary with `--proxy`, plan 0031) and is judged on the median of ≥ 3 runs.
- **The gzip size target for the slim binary is set from step 1's measurement** (recorded there and reported per release; the ceiling by the maintainer after the first release, like ADR 0029).
- **Server binary:** about +20 KB gzip. That is `servers install`: `os/exec`, the embedded stamped `install.sh` (about 10 KB), templates. Fingerprints come from `ssh-keygen -lf -`, so there is no parser of our own. Measured by plan 0031's CI size check at step 8; the pre-agreed raise rule (D-G) applies.

### D3. SSH-assisted install (ADR 0031 decisions 2–4)

**Where it runs:** on a Linux machine where a release `serverdock` binary exists (normally the hub host, as a normal user) and OpenSSH (`ssh`, `ssh-keyscan`, `ssh-keygen`) is installed. Never in the server process. The panel's Add server dialog gains the "Install over SSH" tab with the command, the one-time token written through a `mktemp` here-document as in M10a, and "run this on the hub host or any Linux machine with serverdock":

```
umask 077
T=$(mktemp) && cat > "$T" <<'EOF'
sde_…
EOF
serverdock servers install --ssh 'admin@203.0.113.7' --host-key 'SHA256:…' \
  --server 'wss://hub.example:7443/agent/connect' --ca-fingerprint 'sha256:…' \
  --enroll-token-file "$T" [--proxy] [--install-docker]
rm -f "$T"
```

**Refused before any connection:**
- **An unstamped installer.** A development build embeds `build/install.sh` with its `@@` places unfilled (`stamp.go:13–17`). The command refuses: "this build's installer is not stamped with release keys; use a release binary".
  - Release builds stamp the installer into the embed path before `go build`, from the committed public keys and the floor. The result is deterministic, so `make release-verify`'s rebuild produces the same bytes (the stamp step is part of the pinned build image's recipe, and a test compares the embedded copy with the release's `install.sh`).
- **Bad values:**
  - `--ssh USER@HOST`: user `^[a-z_][a-z0-9_.-]{0,31}$`; host a DNS name or an IP literal; never starting with `-`. `--port` 1–65535.
  - `--server`, `--ca-fingerprint` and the token file follow plan 0028's rules. `--version` defaults to this binary's.
  - `--release-base-url` must be `https://` (default: the official releases).
  - Every value sent to the remote side passes a strict character set before it is single-quoted.
- **`--host-key` through a jump host.** With `--host-key`, `ssh -G` prints the effective configuration for the host. If `proxyjump` or `proxycommand` is set, the command stops: "--host-key cannot be checked through a jump host (ssh-keyscan does not follow it): add the host to known_hosts and leave --host-key out".

**Host key verification:**
- **With `--host-key SHA256:…`:**
  - `ssh-keyscan -T 10 -p PORT -t ed25519,ecdsa,rsa HOST` fetches the keys, and `ssh-keygen -lf -` prints their fingerprints in OpenSSH's own format.
  - Only the matching line is written to a 0600 `known_hosts` file in the run's private directory (`mktemp -d`, 0700, removed at the end).
  - No match stops the command: "the host's keys do not match --host-key (it offered: …)".
- **Without it:** the admin's `known_hosts` must hold the host. Otherwise the command stops and says how to check the fingerprint.
- **Fixed `ssh` options**, on the command line so they win over the user's config:
  - `-o StrictHostKeyChecking=yes`, `-o UserKnownHostsFile=…` (with `--host-key` also `GlobalKnownHostsFile=/dev/null`), `-o UpdateHostKeys=no`;
  - `-o ForwardAgent=no`, `-o ForwardX11=no`, `-o ClearAllForwardings=yes`, `-o PermitLocalCommand=no`;
  - `-o ControlMaster=no`, `-o ControlPath=none`, `-o ConnectTimeout=15`, `-p PORT`.

  Never `accept-new` or `no`.

**SSH credentials:**
- ServerDock never asks for, reads, receives, stores or logs a password, key or passphrase. OpenSSH reads them from the user's agent, key files or terminal.
- For the step that may prompt for `sudo`, `ssh -t` gets the real terminal (`cmd.Stdin = os.Stdin`, no pipe), so the typed password never passes through ServerDock. `TestServersInstallNeverReadsTheTerminal` checks this.

**Two remote stages** (merged so password SSH asks at most twice). Both remote command strings are `sh -c '<CONST>' …`, so the remote user's login shell (bash, zsh, fish, csh) only has to pass one single-quoted word to `sh` (R0032-1). The constants contain no single quote, and a test checks this.

- **A. Upload (one connection).**
  `ssh … HOST "sh -c '<CONST_A>'"`. `<CONST_A>` is:

  `umask 077 && d=$(mktemp -d /tmp/serverdock-install.XXXXXXXXXX) && IFS= read -r t && printf "%s\n" "$t" > "$d/token" && cat > "$d/install.sh" && printf "%s\n" "$d"`
  - The `mktemp` template is fixed.
  - Standard input carries the token line, then the embedded installer. `read -r` reads byte by byte from a pipe, so it never consumes the script's bytes.
  - **The answer must match exactly `^/tmp/serverdock-install\.[A-Za-z0-9]{10}$`** (X0032-1), or the command stops.
- **B. Run as root from a root-owned copy (one connection, `-t`).**
  `ssh -t … HOST "sudo sh -c '<CONST_B>' sh '<d>'"`. When the SSH user is root, `sudo` is left out. `<CONST_B>` is a fixed script in the binary with the installer's SHA-256 built in, written as one `&&` chain (every step must succeed before the next) (X0032-1):
  1. **Check the directory:** `$1` matches the same pattern; it is a real directory and not a symlink (`[ -d "$1" ] && [ ! -L "$1" ]`); and it is owned by the SSH user, `stat -c %u "$1"` = `${SUDO_UID:-0}`. Its mode is exactly 700 (`stat -c %a`). (`stat -c` is GNU coreutils; the supported targets are Debian and Ubuntu.)
  2. **Check each file:** `token` and `install.sh` are regular files and not symlinks (`[ -f … ] && [ ! -L … ]`).
  3. Make a root-owned 0700 `r=$(mktemp -d /tmp/serverdock-root.XXXXXXXXXX)` and `trap` its removal on every exit.
  4. **Copy by content:** `cat < "$1/token" > "$r/token"` and the same for `install.sh`. They are opened as regular files already checked, inside a 0700 directory no other user can change. The copied token must match `^sde_[A-Za-z0-9_-]{43}$` (`grep -Eqx`) before it is used (Z0032-1: a symlink swapped in after step 2 cannot hand over another file's content).
  5. **Remove only the two named files and the directory:** `cd -P -- "$1" && [ "$(pwd -P)" = "$1" ] && rm -f token install.sh && cd / && rmdir "$1"` (Z0032-1: a directory swapped for a symlink after step 1 is caught). **Never `rm -rf`.** `TestStageBChecksHashInRootOwnedDir` adds both swaps (token → symlink after step 2; `$1` → symlink before step 5).
  6. `printf '%s  %s\n' <SHA256> "$r/install.sh" | sha256sum -c --quiet`.
  7. Run `sh "$r/install.sh" --agent …`, every value validated and single-quoted, with `--enroll-token-file "$r/token" --cleanup "$r"`.

  The installer therefore never runs as root from a directory the SSH user can write to, and root never follows a link the SSH user placed.

**Failure handling:**
- After a failure in A, a best-effort `ssh … HOST "sh -c 'rm -f \"\$1/token\" \"\$1/install.sh\" && rmdir \"\$1\"' sh '<d>'"` runs, and only for a `<d>` that matched the pattern.
- B's `trap` removes `$r` on every exit path.
- The command prints which stage failed and that the token may still be unused.

**What runs on the remote host as root** (step 4; D-F item 4: `install.sh --agent` only downloads and verifies, then hands over):
1. `install.sh --agent`: pre-flight (Linux, systemd, amd64/arm64, `openssl`, free disk; Docker ≥ 25 or `--install-docker`). Then it downloads and verifies, with `openssl` against its embedded keys:
   - the **agent manifest** (D4) and `serverdock-agent-linux-<arch>` for a worker;
   - or the **main manifest** and `serverdock-linux-<arch>` with `--proxy`.

   It checks version, floor, arch and hash; there is no `--no-verify`. Then it **execs the verified binary's installer**: `serverdock-agent install …` or `serverdock agent install --proxy …`, with the same arguments.
2. **The Go installer** (`internal/agentcmd`, templates and tests in the style of `installtmpl.go` and the existing script harness):
   - With `--proxy` it checks ports 80 and 443 are free (it names the holder otherwise).
   - It creates the system user `serverdock-agent` (no shell, in Docker's socket group, checked) and `/var/lib/serverdock-agent` (0700) with `bin/` (0755). The binary and the manifest pair are owned by the agent user, so it can upgrade itself (ADR 0016's pattern).
   - **`/etc/serverdock-agent/agent.env`** (root, 0600): `SERVERDOCK_AGENT_FLAGS=--server … --ca-fingerprint … [--proxy]` and **`SERVERDOCK_RELEASE_BASE_URL=…`**, recorded at install (mirrors work). The agent reads it and the hub can never change it.
   - **`/etc/systemd/system/serverdock-agent.service`:**
     - `Type=notify`, `User=serverdock-agent`, `SupplementaryGroups=<docker gid>`, `NoNewPrivileges=yes`;
     - `ProtectSystem=strict`, `ReadWritePaths=/var/lib/serverdock-agent`, `NoExecPaths=/`, `ExecPaths=/var/lib/serverdock-agent/bin/`;
     - `PrivateTmp=yes`, `ProtectHome=yes`, **`RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK`** (netlink for `net.Interfaces`, as in the hub's unit);
     - `AmbientCapabilities=CAP_NET_BIND_SERVICE` only with `--proxy` (otherwise `CapabilityBoundingSet=` empty);
     - `MemoryHigh=48M`/`MemoryMax=96M` for a worker, `MemoryHigh=128M`/`MemoryMax=192M` for edge;
     - `Environment=GODEBUG=disablethp=1`, `TimeoutStartSec=120`, `Restart=always`, **`RestartSec=2`**, `RestartPreventExitStatus=78`;
     - in `[Unit]`, **`StartLimitIntervalSec=60` and `StartLimitBurst=6`** (X0032-2):
       - A crash loop needs four starts: the new binary's three, then the guard's rollback start (D5).
       - With `RestartSec=2`, those four fall within about 10 s, under the burst, so the rollback runs before systemd's `start-limit-hit` stops the unit.
       - A start that hangs until `TimeoutStartSec` is about 120 s from the next, so hangs never reach the limit.
       - `TestGuardRollbackBeforeStartLimit` (systemd container);
     - the upgrade guard line of D5: `ExecStartPre=-/var/lib/serverdock-agent/bin/<binary>.prev upgrade-guard`. The `-` makes a missing `.prev` harmless.
   - It moves the token into the agent's ownership (0600), runs `enroll` as that user, and deletes the token whatever the result.
   - It runs `systemctl daemon-reload`, enables and starts the unit, then waits at most 60 s for the agent's **"connected to hub" log line** (added in step 3: `RunClient`'s `OnConnect` logs it with the server's name) in the unit's journal. It prints "connected", "started but not connected yet (see journalctl -u serverdock-agent)", or the failure.

**Re-running** repairs or changes shape (worker ↔ edge). It keeps `identity/`, `instance`, `proxy-state.json` and the recorded base URL (unless given again), replaces the binary only after verification, and enrolls only with a token given with `--force`. A host that also runs a hub is allowed, with a warning.

**Audit:** the hub records the enrollment (M10a). The SSH session happens outside the hub and is not audited there; the guide says so.

### D4. Release artifacts: a separate agent manifest (review blocker)

- **The main manifest is unchanged.** Its parser refuses unknown names (`manifest.go:36–41, 176`), so adding lines would break `serverdock upgrade` on every existing hub.
- **A new, separately signed agent manifest:** `serverdock-agent-release.txt` and `.sig`.
  - Format: `serverdock-agent-release-manifest 1`, `version`, `floor`, then `file serverdock-agent-linux-amd64 linux amd64 <size> <sha256>` and the arm64 line.
  - Same rules as ADR 0017 (ASCII, ≤ 16 KiB, canonical order).
  - Same key set and the same signing ceremony, signed in the same session as the main manifest.
- `internal/release` gains `ParseAgentManifest`, sharing the line parser with its own allowed list. `Check` and `Verify` are reused unchanged.
- **Tests:**
  - `TestMainManifestFormatUnchanged`: `AllowedNames()` and a golden main manifest from the generator are byte-identical to the previous release's.
  - `TestPreviousParserAcceptsNewMainManifest`: the parser source of the previous release tag, copied under `testdata`, accepts the new main manifest.
  - `TestAgentManifestRefusedByMainParser` and the reverse: neither parser accepts the other format.
- The slim binary carries the same floor constant (`TestAgentFloorMatchesManifest`).
- The release workflow, `make release-verify` and the pre-publish check cover both manifests. The release check installs a worker and an edge agent on its amd64 and arm64 runners.
- **Step 3 is re-scoped:** `internal/release` already has `ParseManifest`, `Check`, `KeySet` and `CompareVersions`. The step moves only the **download code** of `cmd/serverdock/upgrade.go` (capped, HTTPS-only fetch with no HTTPS → HTTP redirect, hash while writing) into `internal/release/fetch.go`, so the slim agent can use it without the server's command code.

### D5. The agent's upgrade path (ADR 0031 decision 5)

**On the host:** `serverdock-agent upgrade [--version V] [--from DIR]` (as the agent user), or `serverdock agent upgrade …` for an edge server. `--from DIR` reads the files from a directory (air-gapped hosts); otherwise they come from `SERVERDOCK_RELEASE_BASE_URL` (D3). Verification is the same either way.

**From the hub: the enrolled op `agent_upgrade`** (`EnrolledOK`, capability `upgrade/1`):
- Arguments `{version}` (≤ 32 bytes). Result ≤ 1 KiB `{accepted, from, to}`. Timeout 10 minutes.
- Idempotent: the same version while its trial runs answers `accepted` and does nothing more.

**The hub's side** (`servers.upgrade_agent {name}`):
- **mutate, admin scope, SessionOnly** (the outage choice below), audited.
- The summary and the dialog say: "Upgrades the agent on web1 to <hub version>. Its session drops for a few seconds; **on an edge server its sites are unreachable for those seconds**".
- The hub sends only its own version, and refuses with 409 while plan 0031's **ops-in-use gate** is busy ("a deploy is running on web1"). It takes the gate exclusively for the call.
- Whoever takes the gate exclusively must close the session (the hub's `Disconnect`) so that open `ForStream` log streams end: they hold a gate slot and would otherwise outlive the upgrade.
- **The server stays "upgrading" after the call (R0032-2).** When the agent accepts, the hub marks the server's bundle `upgrading_until = now + 8 min` (in memory; Y3: 3 × (`TimeoutStartSec` 120 s + `RestartSec` 2 s) + 2 min for the slowest rollback and its sync). Until a **new** session of that server has finished its sync, or that time passes:
  - plan 0031's resolver `For` fails **`ErrServerBusy`** ("web1 is upgrading its agent; retried");
  - no job starts an op against the old or the restarting agent, and none sees a misleading "offline".
  - After 8 minutes without a synced session the mark is dropped, and the normal states (Offline, the trial's `last_upgrade`) apply.
  - A hub restart drops the mark: honest, since the hub no longer knows.
  - `TestServerBusyUntilNewSessionSyncedOrSixMinutes`.

**The agent's checks:**
- the version is newer than its own (downgrade only by hand, `--downgrade-to`, on the host) and at or above its floor;
- no trial is running;
- the manifest (agent or main, by its own shape), signature and binary come from its recorded base URL with its embedded keys, never from the hub;
- downloads are capped and an HTTPS → HTTP redirect is refused; the hash matches;
- `.new version --self-check` passes, and there is room for 2.5 times the binary.

**Swap order** (ADR 0018; a kill point between every step in the tests):
1. Write `bin/<binary>.new` and fsync.
2. **Write `DATA/upgrade.json` before anything is swapped**, atomically: `{from, to, floor (from the verified manifest), phase: "trial", attempts: 0, started_at}`.
3. **Create `.prev` with `link()`** of the current binary (or copy + fsync when `link` fails); **never rename** the running binary away.
4. Copy `DATA/proxy-state.json` to `DATA/proxy-state.prev.json` (fsync), so a rollback brings back a file the old binary wrote.
5. Rename `.new` onto the current name, then fsync the directory.
6. Answer the result line. Wait for every other in-flight handler (`handlers.Wait`, plan 0031 D7). Exit 0. systemd starts the new binary.

**Rollback from outside the new binary:**
- **The guard.** `ExecStartPre=-…/<binary>.prev upgrade-guard` runs the **old** binary before every start while `.prev` exists. It reads `upgrade.json` and acts only on a file whose `from` is its own version.
  - It counts the attempt (atomic write).
  - It rolls back when the file already records 3 failed attempts, that is, at the fourth start. The failures are crashes, or `TimeoutStartSec` kills of a start that hung before `READY=1`.
  - It also rolls back when the file says `phase: hub_timeout` and the verified `floor` is not above the `.prev` version.
  - **Rollback:** rename `.prev` back onto the current name, restore `proxy-state.prev.json`, write `phase: rolled_back` with the reason, fsync.
- **The new binary acts only on a file whose `to` is its own version.**
  - It sends `READY=1` after its start-up checks.
  - It marks **`phase: done` once `hello` succeeded on an enrolled session** (not when `server_info` arrives). It then removes `.prev` and `proxy-state.prev.json`.
  - With no such session within 5 minutes (one timer, only during the trial), it writes `phase: hub_timeout` and exits 75, so the guard decides.
- **The floor rule.** When the verified manifest's floor is above the `.prev` version, a hub timeout never rolls back (the old version is below the security floor). The new binary stays, writes `phase: kept_below_floor_risk`, and is shown under Needs attention. **Crashes still roll back**, and the rollback is reported as running below the floor.
- **Reporting:** every rollback, and every kept-despite-timeout, is recorded in `upgrade.json` and reported by `server_info.last_upgrade {from, to, phase, reason, at}` (sent only with `upgrade/1`). The server page shows it and adds a Needs attention entry. "Upgrading…" is shown while the hub has sent the op and the server is not back.
- **A hang after `READY=1`** (a deadlock while running) is detected only by the in-process 5-minute timer. If that cannot fire, the page shows "not back after 5 minutes" and the guide gives the manual rollback (`systemctl stop`; `mv <binary>.prev <binary>`; start). Out of scope above.
- **Upgrade order** (guide and changelog): the hub first, then agents. Plan 0031's capability rule keeps an older agent working for what it lists. An M10b agent without `upgrade/1` is upgraded by re-running `servers install` or by hand.

### D6. Honest state

- The Add server dialog says the hub cannot see the SSH session. The server shows "Waiting for enrollment" until the token is used, then M10b's states.
- `servers install` prints only what it saw (stage outcomes, the installer's last line, the connection check). It never claims "installed" before the connection check or after a failure.
- The upgrade states of D5, each with its time.

## Footprint budget

| What | Budget |
|---|---|
| S3 (slim worker agent, idle) | **20 MB target, 25 MB hard fail** (VmRSS; or the re-based metric of D2 with its written reason), idle CPU < 0.3 %; median of 3 |
| S4 (full binary, edge mode, no domains) | tripwire 50 MB, median of ≥ 3 (plan 0031) |
| Hub (S2) | unchanged: no goroutine, timer or cache; one action |
| Server binary | about +20 KB gzip; plan 0031's CI size check; the D-G raise rule on a miss |
| Slim agent binary | the gzip target is set from step 1's measurement; reported per release |
| SPA JS | ≤ +1,200 B gzip on the `remoteServers` track (about 340.1 KB total after this plan) |
| Remote idle work | none new; one timer only during an upgrade trial (≤ 5 min); the guard runs only at a start while `.prev` exists |

Background work: one row for the trial timer.

## Security notes

- **No stored or handled SSH credentials** (rule 4). The hub process cannot open SSH, and the `sudo` prompt goes straight from the terminal to `ssh`.
- **Host keys:** `StrictHostKeyChecking=yes`, against the user's `known_hosts` or a supplied fingerprint, with OpenSSH's own fingerprint tool. Refused through a jump host. No trust on first use.
- **Injection:** argument lists locally. Constant remote command strings carry only validated, single-quoted values. Tokens and scripts go over standard input, never in argv on either host.
- **Root runs only a hash-checked copy in a root-owned directory** of the signed installer. The installer verifies the release with `openssl` before it hands over to the verified binary. The agent runs unprivileged under a hardened unit; its Docker group is root-equivalent, as on the hub (documented).
- **Upgrades:**
  - only newer signed releases, fetched by the agent from an address set at install that the hub can never change;
  - no downgrade from the hub;
  - a crash rollback from outside the new binary; a floor rule against timeout rollbacks to a vulnerable version;
  - every rollback reported;
  - session-only and gated, so a token cannot cause the outage and no deploy is cut.
- **The token:** M10a's rules locally; on the remote host a 0700 directory, then the root-owned copy, then the agent's 0600 file, deleted after `enroll`. `TestInstallerNeverEchoesToken`.
- **New action:** `servers.upgrade_agent` (admin, session-only, audited). **New op:** `agent_upgrade` (enrolled, added to plan 0031's pinned allowlist after security review).

## Steps

1. **Refactor and the S3 measurement.**
   - `internal/proxyspec`, the `agentops.ProxyApplier` interface, and the proxy wiring of `local.go` moved to `cmd/serverdock`.
   - `internal/agentcmd`; `cmd/serverdock-agent` (`run`, `enroll`, `version`); the backup-op hook; `TestSlimAgentDeps`.
   - Build the slim binary and **measure S3 three times** (median), and the gzip size. Record both in `docs/research/05`, with D2's metric decision (VmRSS, or RssAnon plus binary size with the written reason; a re-base if needed). For the fallback, write its exact thresholds into `docs/research/05` and the `bench/report` constants (F6).
   - Tests: the agent tests over `internal/agentcmd`, `TestServerdockAgentMatchesServerdockAgentRun`, `TestSlimAgentHasNoProxyCap`.
2. **CI gate.** `bench/run.sh` builds and enrolls the slim agent (plan 0031 step 2's sequence); `bench/report` sets the S3 gate from step 1; the CI bench runs S3 (median of 3). Tests: a report unit test for the gate; a dispatched CI bench recorded in `docs/research/05`.
3. **Release download code, agent manifest, the connected log line.** `internal/release/fetch.go` (moved from `upgrade.go`), `ParseAgentManifest`, the workflow, `make release-verify` and the release check for both manifests, the stamped installer embed path, and the agent's "connected to hub" log line. Tests: `TestMainManifestFormatUnchanged`, `TestPreviousParserAcceptsNewMainManifest`, `TestAgentManifestRefusedByMainParser`, `TestAgentFloorMatchesManifest`, `TestEmbeddedInstallerIsStampedInReleaseBuild`, `TestUpgradeDownloadBehaviourUnchanged`, `TestAgentLogsConnectedToHub`.
4. **`install.sh --agent` and the Go installer.** The script's download-verify-exec part; `serverdock-agent install` and `serverdock agent install --proxy` with templates (the unit with `AF_NETLINK`, the guard line, the memory limits, `agent.env` with the base URL), user, directories, enroll, start and the connection check; re-runs. Tests (the existing script harness, systemd container): fresh worker and edge installs, a re-run keeps the identity and base URL, a bad signature refuses, ports taken with `--proxy`, the token deleted on success and failure, `TestInstallerNeverEchoesToken`, `TestAgentUnitLines` (including `RestartSec` and the start limits), `TestGuardRollbackBeforeStartLimit`.
5. **`serverdock servers install`.** Validation and the unstamped refusal; the host-key modes with `ssh-keyscan`/`ssh-keygen -lf -` and the jump-host refusal; the fixed options; the merged upload stage and the root-owned, hash-checked run stage; clean-up and honest output. Tests (fake `ssh`, `ssh-keyscan` and `ssh-keygen` on `PATH` that record `argv` and standard input): `TestServersInstallArgvHasNoSecretAndFixedOptions`, `TestHostKeyMismatchStopsBeforeConnecting`, `TestHostKeyRefusedThroughJumpHost`, `TestUnknownHostWithoutHostKeyStops`, `TestUnstampedInstallerRefused`, `TestRemoteCommandQuoting` (fuzzed valid values), `TestStageBChecksHashInRootOwnedDir`, `TestStageARemoteDirMustMatchFixedPattern`, `TestStageBRefusesSymlinkDirOrFile` (a symlinked directory, a symlinked `token`, a symlinked `install.sh`), `TestStageBRefusesWrongOwnerOrMode`, `TestStageBNeverUsesRmRf`, `TestStageBIsOneAndChain`, `TestRemoteConstantsHaveNoSingleQuote`, `TestStagesRunUnderNonPosixLoginShell` (the `sshd` container with a `fish` and a `csh` user), `TestUploadStageReadDoesNotEatScript`, `TestServersInstallNeverReadsTheTerminal`; an integration test against a real `sshd` container with a pinned host key and a password-only `sudo` user.
6. **Agent upgrade.** `upgrade`, `upgrade-guard`, the `agent_upgrade` op and its checks, the swap order, the trial, the guard, the floor rule, `last_upgrade`, `servers.upgrade_agent` with the gate, and the allowlist. Tests: `TestUpgradeSwapOrderKillPoints` (a kill between each of steps 1–6 leaves a startable binary and a consistent file), `TestPrevIsALinkNeverARename`, `TestGuardRollsBackAfterThreeFailedStarts` (a new binary that exits during start-up, and one that hangs before `READY=1`), `TestHubTimeoutRollsBackOnlyAtOrAboveFloor`, `TestFileActedOnOnlyByMatchingVersion`, `TestTrialDoneOnHelloNotServerInfo`, `TestRollbackRestoresProxyStateAfterNewBinarySavedState`, `TestUpgradeRefusedWhileOpsInUse`, `TestUpgradeWaitsForHandlers`, `TestUpgradeAgentIsSessionOnlyAndSendsOnlyHubVersion`, `TestServerBusyUntilNewSessionSyncedOrSixMinutes`, `TestAgentUpgradeDownloadsOnlyFromRecordedBaseURL`; the trial timer row.
7. **Panel.** The SSH tab (with "run on a Linux machine with serverdock"), the upgrade button with its outage text, the upgrade states and Needs attention entries, the shape hint (worker vs edge). Tests: `web/e2e/servers.spec.ts` additions; axe in the eight projects; the size track.
8. **Docs and the real-host check.**
   - `docs/guides/add-a-server.md`: SSH first, manual second, the verify-first form, worker vs edge, upgrades and the manual rollback, air-gapped upgrade.
   - `docs/install.md`: the agent install shape.
   - `docs/architecture.md`: agent install shape, the S3 gate, the trial timer row, repository layout.
   - `docs/security.md`: rule 4 as built, the SSH rows. `docs/security-evidence.md`.
   - ADR 0008 (S3 live), the roadmap, the changelog.
   - The server binary delta from plan 0031's size check. ADR 0031 accepted after review.

## Test plan

- **Unit:** per step.
- **Integration (CI):**
  - the `sshd` container test (step 5);
  - worker and edge installs in a systemd container (step 4);
  - on the release check's runners, an upgrade from the previous release's agent to the candidate, including a forced crash rollback and a hub-timeout rollback (step 6).
- **Bench:** S3 gated (median of 3), S4 gated.
- **Playwright:** step 7.
- **Manual on 1 GB VPSes (maintainer, before release):**
  1. From the hub host, run `servers install` to fresh Debian 12 and Ubuntu 24.04 VPSes (one worker, one edge with `--proxy`). Do it once with `--host-key` and once with `known_hosts`, and once with a wrong fingerprint: it must stop before connecting. Also through a jump host with `--host-key`: it must refuse.
  2. Check that no token is left in `/var/lib/serverdock-agent`, `/tmp` or the journal.
  3. Record the worker's RSS against the S3 gate and the edge's against 50 MB.
  4. Upgrade the worker from the panel and see the trial finish.
  5. Stop the hub during the edge's upgrade and see the rollback (or the floor rule) reported.

## Reviews required

| Review | Why |
|---|---|
| `reviewer` | plan approval; every diff |
| `security` | SSH handling, host keys, root-owned staging, the token, the release manifests, the upgrade op, guard and floor rule (steps 3–6) |
| `systems` | swap order and kill points, guard and trial, re-run idempotency, failure stages (steps 4–6) |
| `footprint` | the refactor and S3 measurement, the gate metric, binary sizes, the trial timer (steps 1, 2, 8) |
| `accessibility` | step 7 |

## Questions for the maintainer

None blocks the plan. Defaults:
1. The SSH install runs from a Linux machine with `serverdock`, never from the hub process (ADR 0031).
2. Agent upgrades are a click (session-only) or an on-host command, never automatic.
3. Worker servers get the slim agent; edge servers the full binary (D-F).
4. If S3 misses 20 MB, the budget is re-based with a written reason rather than shipping a gate that fails (pre-approved).

## Review round 1 (2026-12-13)

| # | From | Finding | Resolution |
|---|---|---|---|
| D-F | coordinator | Refactor so the agent packages do not import the proxy; the slim artifact is the worker shape without Caddy; edge runs the full binary; one new artifact; measure S3 three times; define the metric; re-base instead of shipping a failing gate; gzip target from measurement | D1, D2, step 1. Verified that only `internal/agent/local.go` and `internal/agentops` import `internal/agent/proxy` (the item's list also named `policy` and `dockerapi`, which do not: noted, nothing to change there) |
| D-G | coordinator | Measure the binary delta; raise rule | D2, step 8 |
| D-H | coordinator | The upgrade uses the per-server gate; busy is 409 | D5 |
| 1 | reviewer (blocker) | New manifest lines would break old hubs' parsers | D4: a separate signed agent manifest; the main format unchanged; tests against the previous parser (verified `manifest.go:36–41, 176`) |
| 2 | reviewer | `internal/release` already exists | D4: step 3 moves only the download code (verified `ParseManifest`, `Check` at `verify.go:42`, `KeySet`, `CompareVersions`) |
| 3 | reviewer | `AF_NETLINK` in the agent unit | D3 unit lines. The hub's unit already has it (`installtmpl.go:68`); my draft's agent unit had left it out |
| 4 | reviewer | `install.sh --agent` only downloads and verifies, then execs the Go installer | D3 "What runs on the remote host", step 4 |
| 5 | reviewer | An "agent connected" log line in a named step; the check waits for it | Step 3 (`TestAgentLogsConnectedToHub`); D3 item 2 |
| 6 | reviewer | Record the release base URL at install, root-owned, never from the hub | D3 `agent.env`; D5 |
| 7 | reviewer | Dev builds embed an unstamped installer; release reproduction | D3 "Refused before any connection"; step 3 (verified `stamp.go:13–17`) |
| 8 | reviewer | `--host-key` cannot work through ProxyJump | Refused after `ssh -G`; `TestHostKeyRefusedThroughJumpHost` |
| 9 | systems (HIGH) | Swap order per ADR 0018; link `.prev`; trial file first; act only on a matching version; kill points | D5 swap order; `TestUpgradeSwapOrderKillPoints`, `TestPrevIsALinkNeverARename`, `TestFileActedOnOnlyByMatchingVersion` |
| 10 | systems, security | Gate busy → 409; wait for handlers; honest outage text; pick token-reachable or session-only | D5: **session-only**, with the outage text in the summary and dialog; `TestUpgradeRefusedWhileOpsInUse`, `TestUpgradeWaitsForHandlers` |
| 11 | security | Roll back a crash or hang at start from outside the new binary | `ExecStartPre=-….prev upgrade-guard` plus `Type=notify` and `TimeoutStartSec`; tests with a binary that exits and one that hangs before `READY=1`. A hang after `READY=1` is listed out of scope with its manual fix |
| 12 | security | Floor above `.prev`: no timeout rollback; crash rollback reported; every rollback recorded and shown | D5 floor rule; `TestHubTimeoutRollsBackOnlyAtOrAboveFloor` |
| 13 | systems | Trial done means `hello` on an enrolled session | D5; `TestTrialDoneOnHelloNotServerInfo` |
| 14 | systems | Snapshot `proxy-state.json` with the binary | D5 swap step 4 and the rollback; `TestRollbackRestoresProxyStateAfterNewBinarySavedState` (and the versioned file of plan 0031 D7) |
| 15 | security | The installer must not run as root from a user-writable directory | D3 stage B: root-owned copy with a built-in SHA-256 check; `TestStageBChecksHashInRootOwnedDir` |
| 16 | systems | Say where the helper runs (or a POSIX script); `ssh-keygen -lf -`; fewer password prompts | D3: on a Linux machine with `serverdock` (stated in the dialog and the guide); `ssh-keygen -lf -` replaces the parser; stages 1 and 2 merged (two connections in all) |
| 17 | footprint | The refactor in step 1; the gate and target from measurement | Step 1, D2 |

## Review round 2 (2026-12-13)

Verdicts: footprint and systems approved; security and the reviewer asked for changes.

| # | From | Finding | Resolution |
|---|---|---|---|
| F6 | footprint | Step 1 writes exact RssAnon and binary-size fallback thresholds into `docs/research/05` and `bench/report` | D2: the fixed derivation rules (tripwire = 20 MB − median `RssFile`; hard = tripwire + 5 MB; binary cap = measured + 1 MB) and the constants' names; step 1 writes both files |
| X0032-1 | security (medium) | Stage B: fixed `mktemp` template and an exact client regex; a real directory owned by `SUDO_UID`, mode 0700; refuse symlinks when copying; remove the two named files and `rmdir`, never `rm -rf`; an `&&` chain; tests | D3 stages A and B and failure handling; step 5's tests. `SUDO_UID` falls back to 0 when the SSH user is root and `sudo` is skipped |
| X0032-2 | security | `RestartSec=2` and explicit `StartLimitBurst`/`StartLimitIntervalSec`, so the guard rolls back before `start-limit-hit` | D3 unit lines (`RestartSec=2`, `StartLimitIntervalSec=60`, `StartLimitBurst=6`, with the arithmetic). D5 now says the rollback happens at the fourth start. `TestGuardRollbackBeforeStartLimit` |
| R0032-1 | reviewer | Wrap stage A in `sh -c '<CONST>'` | Both stages, and the clean-up command, are `sh -c '<CONST>'`; `TestRemoteConstantsHaveNoSingleQuote`, `TestStagesRunUnderNonPosixLoginShell` |
| R0032-2 | reviewer | The server stays "upgrading" (`For` → `ErrServerBusy`) until a new session has synced or 8 minutes pass (6 in round 2; raised by Y3) | D5 hub side: `upgrading_until` in the bundle; `TestServerBusyUntilNewSessionSyncedOrEightMinutes` |

## Review round 3

Reviewer, security and systems approved Revision 2; footprint approved in round 2. The non-blocking notes are applied in the text: Y1/Z0033-1 (ping after `h.mu.Unlock()`), Y2 (sync cancelled from the drain goroutine, no `context.AfterFunc`), Y3 ("upgrading" window 8 min), Z0032-1 (stage B token content check and `cd -P` removal), Z0033-2 (known gap stated).

## Implementation notes (implementer)

Deviations from this plan:
- D1: `internal/backup/stream` (standard library only) stays in the slim agent; the backup hook is not done.
- Tests: the sshd container tests and the fish/csh login-shell test are deferred (their skip stubs were deleted); they are release blockers (below). The test is named `TestServerBusyUntilNewSessionSyncedOrEightMinutes`.
- `install.sh` limits raised to 500 lines / 28 KiB. `AddOut.server_url` added for the panel. The `remoteServers` JS track was raised to 11,900 B (measured +1.7 KB).
- **Swap step 6 (W6).** The plan says "wait for every other in-flight handler, then exit". As built, the restart cancels the process context; the session close then cancels every in-flight handler and waits for them (`handlers.Wait`, `internal/agent/session.go`): cancelled, then waited. `TestUpgradeWaitsForHandlers` was not written; the plan's test list drops it.
- **Fix pass after review (Q, P, W, A items).**
  - The program reconciles `upgrade.json` when it starts (`agentupgrade.Reconcile`): a live phase whose `from` is its own version is a swap that did not take; it restores `proxy-state.prev.json`, removes the leftovers and writes `rolled_back`. This replaces the inode test as the cure for a stale trial; the guard keeps its inode test for the run before the swap's rename.
  - The guard's rollback restores the proxy state, then renames the program (both repeatable). A swap that fails for real before the rename undoes itself and writes `rolled_back` (no new phase was added).
  - The guard counts only starts within 10 minutes of the last counted one; `kept_below_floor_risk` starts from zero.
  - The install re-run removes `.prev`, `.new` and `.prev.tmp` of both names, the other shape's program, `proxy-state.prev.json` and an `upgrade.json` that still says trial (a finished upgrade's record stays), and runs `systemctl reset-failed` before the start. If the old program also fails to start, the unit can still reach `start-limit-hit`: the guide says to run `systemctl reset-failed` and look at the journal.
  - The agent's own upgrade requires the release's signing key to have a file in `/etc/serverdock-agent/keys/` (written by the installer, root's) and not be on `keys/retired`, for the op and for an upgrade or downgrade by hand. The stored manifest pair in `bin/` was dropped (nothing read it).
  - `servers.upgrade_agent` marks the server upgrading before the op, under the gate; only a definite answer clears it; the call is bounded by the op's own timeout and not by the caller's context; a request that went out and got no answer returns `accepted: false` with a note.
  - By hand, the upgrade must run as the owner of `bin/` and needs `--base-url` (the recorded address is in root's `agent.env`); the guide gives the full `sudo -u serverdock-agent` command.
  - `install.sh --agent` copies the token into its root-owned stage before the installer reads it (an on-host install's token belongs to its author) and removes the original at the hand-over.

Release blockers for M10c: nothing is tagged until each is done and its result is written here.

| Blocker | State | Owner |
|---|---|---|
| `TestGuardRollbackBeforeStartLimit` (privileged systemd container, `SERVERDOCK_CONTAINER_TESTS=1`) | **done**: PASS in [CI](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/51029835412), 2026-12-22 | tester |
| release-check upgrade legs: worker and edge, amd64 and arm64, upgrade from the previous release to this one and the guard rollback | written (`.github/scripts/agent-legs.sh`, the `agent` job of `release-check.yml`; [plan 0034](0034-m10c-release-blocker-tests.md)), green and not skipped for v0.1.1-rc.3, from rc.1 ([run](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/50028089713), 2026-12-17). **Done**: green and not skipped for v0.1.1, from rc.3 ([run](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/51064197839), 2026-12-22) | CI/release maintainer |
| the preflight agent legs (CI) | written (the `agent` job of `release-preflight.yml`; [plan 0034](0034-m10c-release-blocker-tests.md)), green and not skipped for v0.1.1-rc.3, from rc.1 ([run](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/50024018981), 2026-12-17). **Done**: green and not skipped for the v0.1.1 draft, from rc.3 ([run](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/51062497884), 2026-12-22) | CI/release maintainer |
| the `install.sh --agent` container tests (worker, edge, tampered manifest, Docker only with `--install-docker`) | **done**: PASS in [CI](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/51029835412), 2026-12-22 | tester (Docker needed) |
| sshd container tests (`serverdock servers install` against a real `sshd`) and the fish/csh login-shell test | written (`cmd/serverdock/serversinstall_sshd_test.go`, runs in `install-scripts`; [plan 0034](0034-m10c-release-blocker-tests.md)). **Done**: PASS in [CI](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/51029835412), 2026-12-22 | tester |
| real-host check of install and upgrade | **done**: passed, reported by the maintainer, 2026-12-22 | maintainer |
| S3 CI bench (Docker needed) | **done**: median 12.0 MB, idle CPU 0.00 % ([CI](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/51029835412), 2026-12-22) | footprint |
| screenshots refreshed from the CI artifact (`web/src` changed) | **done** (#86) | maintainer |

Known limits:
- A process stuck in D state can keep the `upgrade.lock` flock after systemd has given up on it. The guard and the start-time reconcile then skip (the lock is held), and a skipped start is not counted toward `MaxAttempts`. This is bounded and only possible in pathological cases (a hung disk or mount).
- The installer runs as root and gives `upgrade.lock` to the agent user through the open descriptor (after checking it is a regular file with one link), including a root-owned file left by an earlier build; it holds the lock until after `systemctl restart`.
