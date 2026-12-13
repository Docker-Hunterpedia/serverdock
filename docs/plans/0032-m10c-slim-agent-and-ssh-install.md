# Plan 0032 — M10c: the slim agent, SSH-assisted one-time install, and agent upgrades

**Status:** DRAFT, revision 0, not yet reviewed. It builds on [plan 0031](0031-m10b-remote-operations.md) (M10b) and ships in the same PR at the maintainer's request (coordinator, 2026-12-13). Steps start only after plan 0031's steps are merged into the branch and this plan is approved.

**Author:** planner (AI) · **Date:** 2026-12-13

**Roadmap:** Phase 2: "Remote agent (outbound, enrollment token, mTLS), SSH-assisted one-time install" (the SSH part) and "Slim agent build (no SQLite/SPA/control plane); scenario 3 gate ≤ 20 MB, hard fail 25 (ADR 0008)". It also covers the architecture's "agents self-update from the control plane, signature-checked" (Failure-handling rules).

**Binding inputs:** `CLAUDE.md`; [ADR 0003](../decisions/0003-outbound-agent.md) (SSH only for an optional one-time install); [ADR 0008](../decisions/0008-footprint-gates.md) decision 3 (S3 returns as a gate at 20 MB, hard fail 25) and [ADR 0011](../decisions/0011-footprint-ceiling.md); [ADR 0016](../decisions/0016-install-shape.md) (install shape, the unit's hardening); [ADR 0017](../decisions/0017-release-signing.md) (manifest, `openssl` verification, floor, no `--no-verify`); [ADR 0018](../decisions/0018-self-update-handover.md) (trial and rollback); [ADR 0027](../decisions/0027-server-enrollment.md) (enrollment); [ADR 0030](../decisions/0030-remote-servers-run-their-own-apps.md) (enrolled ops, capabilities, edge proxy); `docs/security.md` rules 3, 4 ("No stored SSH keys. SSH is used once for install, then discarded") and 10 (signed releases). **This plan proposes [ADR 0031](../decisions/0031-agent-distribution-ssh-install-and-upgrades.md).**

**Code read:** `cmd/serverdock/agent.go` (agent flags, `agentMemLimit` 20 MiB, enroll), `cmd/serverdock/tokenfile.go`, `cmd/serverdock/installtmpl.go` (the server unit: `MemoryMax=384M` …), `installenv.go`, `installplace.go`, `upgrade.go`, `verifymanifest.go`, `selfupdate.go`; `build/install.sh`; `bench/run.sh` (scenarios 1–9; S3 report only) and `bench/report/main.go` (`hardRSS` empty "until the slim agent"); ADR 0017's manifest format.

## Goal

A remote server runs a small, separately signed `serverdock-agent` binary that meets the 20 MB scenario 3 gate in CI. An admin can install and enroll it from their own terminal over SSH with one command. ServerDock never sees an SSH credential, and every host key is checked. The hub can then ask an agent to upgrade to the hub's version. The agent fetches and verifies the signed release itself and rolls back when the new version does not come up.

## Out of scope

| Not in M10c | Where |
|---|---|
| SSH from the hub process or the panel (an SSH client in the server, stored keys, keys pasted into a form) | **Never** for stored keys (security rule 4). A hub-run SSH session is rejected in ADR 0031 decision 2; revisit only with a new ADR |
| Installing Docker on the remote host unasked | The installer's existing `--install-docker` opt-in is reused; nothing more |
| Non-systemd hosts, the RHEL family, containers as the agent's host | Same limits as the hub install (plan 0009) |
| Automatic upgrades without an admin's click (on hub upgrade, on a schedule) | A later plan; M10c has a button and an on-host command |
| Windows or macOS agents | not planned |
| Certificate renewal | [plan 0033](0033-m10d-certificate-renewal.md) |
| The remote features plan 0031 deferred (binds, public ports, probe, cleanup, events) | a later Phase 2 plan |

## Decisions

### D1. The slim agent binary (ADR 0031 decision 1)

- **`cmd/serverdock-agent`**, a separate `main` with the subcommands `run` (the default; the flags of `serverdock agent` from plan 0031: `--server`, `--ca-fingerprint`, `--data`, `--docker-socket`, `--proxy`, `--http-listen`, `--https-listen`, `--app-subnet`), `enroll`, `upgrade` and `version`.
- The agent command code moves from `cmd/serverdock/agent.go` and `tokenfile.go` into **`internal/agentcmd`**, which both mains call. `serverdock agent` stays (development, tests, the hub's own host) and behaves the same.
- **What it links:** `internal/agent/...` (including `proxy` with Caddy, for edge mode), `internal/agentops`, `internal/policy`, `internal/pki`, `internal/limits`, `internal/datadir`, and the release verifier (`internal/release`: manifest parsing, ECDSA verification, the floor, which `upgrade.go` and `verifymanifest.go` use today and which moves to its own package). **What it must not link:** `internal/store`, `internal/deploy`, `internal/actions`, `internal/api`, `internal/servers`, `internal/jobs`, `internal/auth`, `internal/backup`, the SPA embed, `modernc.org/sqlite`. `TestSlimAgentDeps` (`go list -deps ./cmd/serverdock-agent`) pins the forbidden set. Plan 0031's `TestAgentSideImportsNoControlPlane` already keeps the packages ready for this.
- `internal/agentops` imports `internal/backup/stream` today (for the local backup ops, which are local-only). Those handlers move behind a `Deps` hook registered by the server, so the slim agent does not link the backup format. The local-only ops are absent from a remote table anyway.
- **The 20 MB question.** Caddy's packages register modules at initialisation, and the slim binary links them for edge mode. **Step 1 measures S3** (the slim agent without `--proxy`, enrolled, connected, idle) before anything else is built on it. Rule: with a median ≤ 19 MB over three runs, one artifact. Above that, a build tag `noedge` makes a second artifact, `serverdock-agent-lite` (no Caddy; `--proxy` refused with "use serverdock-agent"), and S3 gates that build. The maintainer is told the result in the step's PR note. This is a measured choice, not an open question.
- `GOMEMLIMIT` stays at 20 MiB (`agentMemLimit`), as a soft limit.

### D2. Footprint gates in CI (`bench/run.sh`)

| Scenario | Shape | Gate |
|---|---|---|
| **S3** | slim agent (or `-lite`, per D1), enrolled over `wss`, no `--proxy`, idle 10 min | **target 20 MB, hard fail 25 MB** (`hardRSS[3] = 25`, `tripwireRSS[3] = 20`); idle CPU < 0.3 % |
| **S4** | slim agent with `--proxy` (edge mode), no domains | tripwire 50 MB, ceiling 100 MB (unchanged; moves from the full binary to the slim one) |
| S2 | hub | unchanged |

- The bench image builds `cmd/serverdock-agent` with the release flags (`-trimpath -ldflags "-s -w"`, `CGO_ENABLED=0`) and asserts `serverdock-agent version` prints the same version as the server.
- The enrollment for S3 and S4 uses plan 0031 step 11's sequence (CA, `servers add`, `enroll`).
- **Binary size:** the slim agent's gzip size is reported for each release, with a **target of 14 MB gzip** (report only in M10c). The maintainer sets a ceiling after the first release measurement, as was done for the server binary (ADR 0029). The server binary grows only by `servers install` (D3), about **+25 KB gzip**: `os/exec`, the fingerprint parser and the embedded `install.sh` copy (about 10 KB) are the whole cost, and no SSH library is linked.
- **No idle goroutine or timer** in the agent beyond plan 0031's. The upgrade trial adds one timer **only while a trial runs** (at most 5 minutes; D5); it gets a row in the Background work table.

### D3. SSH-assisted install (ADR 0031 decisions 2–4)

**Where it runs.** On the admin's own computer, or on the hub's host as a normal user: wherever the full `serverdock` binary and OpenSSH are. Never in the server process. The panel's Add server dialog (plan 0031 D12) gains a second tab, "Install over SSH", which shows the command with the one-time token written through a `mktemp` here-document, as in M10a:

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

**Inputs and validation (all before any connection):**
- `--ssh USER@HOST`: user `^[a-z_][a-z0-9_.-]{0,31}$`; host a DNS name (LDH labels, ≤ 253) or an IP literal (IPv6 in brackets). `--port` 1–65535, default 22. Nothing else is accepted. The value never starts with `-`, so it can never be taken for an option of `ssh`.
- `--server` and `--ca-fingerprint`: plan 0028's rules. `--enroll-token-file`: the M10a file rules (regular file, owned by the user, mode 0600, `sde_` + 43 characters). `--version` defaults to this binary's version; it must be a release version string.
- Every value that reaches the remote side is checked against a strict character set and then single-quoted. Validation runs first, so quoting never has to cope with a quote character.

**Host key verification:**
- **With `--host-key SHA256:<base64>`:** run `ssh-keyscan -T 10 -p PORT -t ed25519,ecdsa,rsa HOST`. Parse each line (key type, base64 blob) and compute `SHA256:` + base64 (no padding) of SHA-256 of the blob, the format OpenSSH prints. Keep only the one line whose fingerprint matches, and write it to a temporary 0600 `known_hosts` file. No match: stop with "the host's keys do not match --host-key (it offered: …); check the fingerprint in your provider's console". `ssh-keyscan` is unauthenticated, but the match is decided locally, so a forged answer cannot match.
- **Without `--host-key`:** the admin's own `known_hosts` must already hold the host. Otherwise stop with "this host is not in your known_hosts: connect once with ssh and compare the fingerprint, or pass --host-key".
- **Fixed `ssh` options** (given on the command line, so they win over the user's config): `-o StrictHostKeyChecking=yes`, `-o UserKnownHostsFile=<temp or default>` (with `--host-key` also `-o GlobalKnownHostsFile=/dev/null`), `-o UpdateHostKeys=no`, `-o ForwardAgent=no`, `-o ForwardX11=no`, `-o ClearAllForwardings=yes`, `-o PermitLocalCommand=no`, `-o ControlMaster=no`, `-o ControlPath=none`, `-o ConnectTimeout=15`, `-p PORT`. Never `accept-new` or `no`. The user's `IdentityFile`, `ProxyJump` and agent settings are left to OpenSSH.

**SSH credentials:** ServerDock never asks for, reads, receives, stores or logs a password, key or passphrase. OpenSSH reads them from the user's agent, key files or terminal. In the stage that may prompt for `sudo`, `ssh -t` gets the user's terminal as its standard input and output directly (`cmd.Stdin = os.Stdin`, no pipe through ServerDock), so the prompt and the typed password never pass through ServerDock's memory. Nothing is written to the hub or its database. `TestServersInstallNeverReadsTheTerminal` checks that the stage-3 child gets the real terminal descriptors.

**The three remote stages** (each one `ssh` process; the remote command strings are constants with only validated, quoted values inserted):
1. `ssh … HOST 'umask 077; d=$(mktemp -d) && cat > "$d/token" && printf "%s\n" "$d"'`, with the token on standard input. The answer must be one line matching `^/[A-Za-z0-9._/-]{1,200}$`.
2. `ssh … HOST 'umask 077; cat > '"'$d'"'/install.sh'`, with the `install.sh` **embedded in this binary** on standard input. It is the release's own stamped file, with the same keys; `TestEmbeddedInstallerMatchesBuild` checks the bytes against `build/install.sh` after stamping. The script is never fetched from the network on this path.
3. `ssh -t … HOST sudo sh '<d>/install.sh' --agent --version '<V>' --server '<URL>' --ca-fingerprint '<FP>' --enroll-token-file '<d>/token' [--proxy] [--install-docker] --cleanup '<d>'`. When the user is root, `sudo` is left out.

If a stage fails, the next one does not run. After a failure in stage 1 or 2, a best-effort `ssh … HOST rm -rf '<d>'` runs. Stage 3's script removes the directory itself on every exit path (`trap`), and the token is deleted right after `enroll` reads it. The command prints which stage failed and that the token may still be unused, so `servers.add` can issue a new one.

**What runs on the remote host as root (`install.sh --agent`):**
1. Pre-flight: Linux, systemd, amd64 or arm64, `openssl`, Docker Engine ≥ 25 reachable (or `--install-docker`, the existing opt-in path with the shipped `docker.asc`), free disk. With `--proxy`: ports 80 and 443 are free, otherwise it stops and names the process that holds them.
2. Download `serverdock-release.txt`, its `.sig` and `serverdock-agent-linux-<arch>` for `--version` (capped, HTTPS only, no redirect to `http`). Verify with `openssl` against the script's embedded keys, then the floor, version, arch and hash. Refuse on any mismatch; there is no `--no-verify`.
3. Create the system user `serverdock-agent` (no shell, no home login, in the `docker` group; the group is checked to be Docker's socket group). Create `/var/lib/serverdock-agent` (0700, owned by it) with `bin/` (0755). Place the binary owned by the agent user (so it can upgrade itself, ADR 0016's pattern), and the manifest pair.
4. Write `/etc/serverdock-agent/agent.env` (root, 0600: `SERVERDOCK_AGENT_FLAGS=--server … --ca-fingerprint … [--proxy]`, no secret) and `/etc/systemd/system/serverdock-agent.service`: `User=serverdock-agent`, `SupplementaryGroups=docker`, `NoNewPrivileges=yes`, `ProtectSystem=strict`, `ReadWritePaths=/var/lib/serverdock-agent`, `NoExecPaths=/`, `ExecPaths=/var/lib/serverdock-agent/bin/`, `PrivateTmp=yes`, `ProtectHome=yes`, `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6`, `AmbientCapabilities=CAP_NET_BIND_SERVICE` **only with `--proxy`** (otherwise `CapabilityBoundingSet=` empty), `MemoryHigh=96M`, `MemoryMax=160M`, `Environment=GODEBUG=disablethp=1`, `Restart=always`, `RestartPreventExitStatus=78`.
5. Move the token file into the agent's ownership (0600), run `serverdock-agent enroll --data /var/lib/serverdock-agent --enroll-token-file …` as that user, and delete the token whatever the result.
6. `systemctl daemon-reload`, enable and start, then wait at most 60 s for the unit's first connection line ("agent connected") in the journal. Print the result honestly: "connected", "started but not connected yet (see journalctl -u serverdock-agent)", or the failure.

**Re-running** on an installed host is the repair and upgrade path. It keeps `identity/`, `instance` and `proxy-state.json`, replaces the binary only after verification, and enrolls only with a token given with `--force`. A host that also runs a ServerDock hub is allowed (the instance ids keep them apart) and gets a warning.

**Audit:** the hub records the enrollment as M10a does (`servers.enroll`, with the source address). The SSH install itself happens outside the hub and is not audited there. The guide says so.

### D4. Release artifacts

- The manifest gains `file serverdock-agent-linux-amd64 linux amd64 …` and `-arm64` lines (and `serverdock-agent-lite-*` only if D1's fallback is taken). The format, the signature and the floor are unchanged (ADR 0017: one signature binds every tuple). The agent binary carries the same build-time floor constant, and a test checks it.
- The release workflow, the maintainer's rebuild (`make release-verify`) and the pre-publish check include the new artifacts. The release check installs an agent with `install.sh --agent` on its amd64 and arm64 runners against a hub on the same runner.

### D5. The agent's upgrade path (ADR 0031 decision 5)

- **On the host:** `serverdock-agent upgrade [--version V] [--from DIR]`, run as the agent user (`sudo -u serverdock-agent …`) or by root through `systemctl` (D3's unit). With `--from DIR` it reads the three files from a directory (air-gapped hosts); otherwise it downloads them from the release URL compiled into the binary. Verification is the same in both cases.
- **From the hub:** the enrolled op **`agent_upgrade`** (`EnrolledOK`, capability `upgrade/1`).
  - Arguments: `{version}` (a release version string, ≤ 32 bytes). Result ≤ 1 KiB: `{accepted, from, to}`. Timeout 10 minutes (the download and the self-check). Idempotent: the same version while a trial of it runs answers `accepted` again and does nothing more.
  - **Agent checks:** the version must be newer than its own (a downgrade is refused: by hand only, with `--downgrade-to`, on the host); it must be at or above its floor; there must be no trial running. The manifest, signature and binary come from the fixed release URL with its embedded keys, never from the hub. Downloads are capped (16 KiB, 80 B, the manifest's size) and an HTTPS → HTTP redirect is refused. The binary's hash must match the manifest. `.new version --self-check` must pass, and there must be room for 2.5 times the binary.
  - **Swap:** write `bin/serverdock-agent.new`, keep the current binary as `.prev`, rename `.new` into place, write `DATA/upgrade.json` (`{from, to, phase: "trial", attempts: 0}`, atomic). Answer the result line, then exit 0 after the stream closes. systemd starts the new binary.
  - **Trial:** the new binary counts the attempt first. It runs normally; once its first hub session completes `hello` and `server_info`, it writes `phase: done`. If it crashes three times, or 5 minutes pass without a hub session (one timer, only in the trial), it restores `.prev`, writes `phase: rolled_back` and exits 75 so systemd starts the old binary. A hub that is down during the trial therefore rolls the upgrade back: the honest outcome, because nothing proved the new version works.
  - **Reporting:** `server_info` gains `last_upgrade {from, to, phase, at}`, sent only to hubs that know the field, per plan 0031 D4's capability rule (`upgrade/1`). The server page shows "Upgraded to 0.6.0 at 14:02", "Upgrade to 0.6.0 rolled back (the new version did not reach this hub within 5 minutes)" or "Upgrading…" (while the hub has sent the op and the server is not back).
- **The panel:** the server page (plan 0031 D12) shows "Upgrade agent to <hub version>" when the agent is older than the hub and lists `upgrade/1`. It calls **`servers.upgrade_agent {name}`** (mutate, admin scope, session or token with admin scope, audited; not Sensitive, because the agent accepts only signed, newer releases). The hub always sends its own version and nothing else. With an agent that lacks `upgrade/1` (M10b), the page shows the SSH install command (re-run) and the on-host command instead.
- **Order of upgrades** (guide and changelog): hub first, then agents. Plan 0031's capability rule keeps an older agent working read-only for what it lacks.

### D6. Honest state

- The Add server dialog says the hub does not see the SSH session: once the token is used, the server shows "Enrolled" and then "Connected" (M10a and M10b states). Until then it stays "Waiting for enrollment (token expires …)".
- `servers install` prints only what it saw: stage outcomes, the installer's last line and the connection check. It never claims "installed" while stage 3 is still running or after a failure.
- The upgrade states of D5.

## Footprint budget

| What | Budget |
|---|---|
| S3 (slim, no proxy) | **≤ 20 MB target, 25 MB hard fail**, idle CPU < 0.3 % |
| S4 (slim, edge mode, no domains) | ≤ 50 MB tripwire (expected lower than the full binary's 48 MB) |
| Hub (S2) | unchanged: no new goroutine, timer or cache; one new read action field and one action |
| Server binary | ≤ +25 KB gzip (no SSH library; embedded installer ≈ 10 KB) |
| Slim agent binary | report only, target 14 MB gzip; ceiling set by the maintainer after the first release |
| SPA JS | ≤ +1,200 B gzip on the `servers` track (the SSH tab, the upgrade button and states) |
| Remote idle work | none new; a timer only during an upgrade trial (≤ 5 min) |

## Security notes

- **No stored or handled SSH credentials** (rule 4, ADR 0031 decision 2). The hub process cannot open SSH. The install command passes the terminal straight to `ssh` for prompts.
- **Host keys** are verified by OpenSSH with `StrictHostKeyChecking=yes`, against the admin's `known_hosts` or a fingerprint they supply. There is no trust-on-first-use path.
- **Injection:** the local side uses argument lists only. The remote command strings are constants with strictly validated and single-quoted values. Tokens and scripts travel on standard input, never in `argv` on either host.
- **The enrollment token** follows M10a's rules (file 0600, here-document, `mktemp`). On the remote host it lives in a 0700 temporary directory and then in the agent's 0600 file, and is deleted after `enroll`. It is never in a log: the installer has no `set -x`, and `TestInstallerNeverEchoesToken` runs the script in a container with a sentinel token.
- **Root on the remote host** runs only the signed installer (verified by `openssl`, as for the hub, with the verify-first form documented), and the agent itself runs unprivileged with the hardened unit. The agent's power comes from its Docker group (root-equivalent, as on the hub, documented).
- **Upgrades** accept only newer signed releases fetched by the agent. A compromised hub cannot push code or force a downgrade. A failed upgrade rolls back.
- **New action:** `servers.upgrade_agent` (admin, audited). New op: `agent_upgrade` (enrolled only, pinned in plan 0031's allowlist test by a security review).

## Steps

1. **Slim main and the measurement spike.** `internal/agentcmd` (code moved from `cmd/serverdock`), `cmd/serverdock-agent` (`run`, `enroll`, `version`), the backup-op hook, `TestSlimAgentDeps`; build it and run S3 and S4 locally; record the numbers and take D1's decision (one artifact, or the `-lite` fallback with its tag). Tests: the existing agent tests run against `internal/agentcmd`; `TestServerdockAgentMatchesServerdockAgentRun` (the same flags and behaviour).
2. **CI gates.** `bench/run.sh` builds the slim agent; S3 and S4 use it with enrollment; `bench/report` sets `hardRSS[3]=25` and `tripwireRSS[3]=20`; the CI bench job runs S3. Tests: a report unit test for the new gate, and a dispatched CI bench run recorded in `docs/research/05`.
3. **Release verifier package and artifacts.** `internal/release` (moved from `upgrade.go`/`verifymanifest.go` with no behaviour change), the manifest lines, the floor constant in the agent, the release workflow, `make release-verify` and the release check. Tests: the existing manifest tests pass from the new package; `TestAgentFloorMatchesManifest`.
4. **`install.sh --agent`.** The agent mode of `build/install.sh` (D3's list), the unit template, `--cleanup`, idempotent re-runs. Tests: the script harness (`scripts_install_test.go` style, in a systemd container): fresh install, re-run keeps the identity, a bad signature refuses, ports taken with `--proxy`, the token deleted on success and failure, `TestInstallerNeverEchoesToken`, the unit's lines.
5. **`serverdock servers install`.** Validation, the host-key modes with the fingerprint parser, the fixed `ssh` options, the three stages, clean-up on failure, honest output; the embedded installer. Tests with a fake `ssh` and `ssh-keyscan` on `PATH` that record their `argv` and standard input: `TestServersInstallArgvHasNoSecretAndFixedOptions`, `TestHostKeyMismatchStopsBeforeConnecting`, `TestUnknownHostWithoutHostKeyStops`, `TestRemoteCommandQuoting` (fuzzed values that pass validation), `TestServersInstallNeverReadsTheTerminal`, `TestEmbeddedInstallerMatchesBuild`; and one integration test against a real `sshd` in a container with a pinned host key.
6. **Agent upgrade.** `serverdock-agent upgrade` (`--version`, `--from`), the `agent_upgrade` op with its checks, the trial and rollback, `last_upgrade` in `server_info`, `servers.upgrade_agent`, the allowlist update. Tests: `TestAgentUpgradeRefusesDowngradeOtherVersionAndUnsigned`, `TestAgentUpgradeDownloadsOnlyFromItsOwnURL` (the hub's arguments cannot name a URL), `TestTrialRollsBackAfterFiveMinutesWithoutHub`, `TestTrialRollsBackAfterThreeCrashes`, `TestTrialDoneAfterFirstSession`, `TestUpgradeAgentActionSendsOnlyTheHubVersion`; the trial timer in the Background work table.
7. **Panel.** The SSH tab in Add server, the upgrade button and states on the server page, the version-mismatch hint pointing to the right path. Tests: `web/e2e/servers.spec.ts` additions (tabs and copy buttons, the upgrade states, a disabled upgrade with a visible reason), axe in the eight projects; the size track.
8. **Docs and the real-host check.** `docs/guides/add-a-server.md` (the SSH path first, the manual path second, the verify-first form, upgrade order, air-gapped upgrade), `docs/install.md` (the agent install shape table), `docs/architecture.md` (install shape for agents, the trial timer row, S3 gate in the budget table, repository layout), `docs/security.md` (rule 4 as built, the SSH rows), `docs/security-evidence.md`, ADR 0008 (S3 gate live), `docs/roadmap.md` (both Phase 2 lines), the changelog; ADR 0031 accepted after review.

## Test plan

- **Unit:** listed per step.
- **Integration (CI):** the `sshd` container test (step 5); `install.sh --agent` in a systemd container (step 4); upgrade from the previous release's agent to the candidate on the release check's runners (step 6), including a forced rollback with the hub stopped.
- **Bench:** S3 gated, S4 gated on the slim binary.
- **Playwright:** step 7.
- **Manual on 1 GB VPSes (maintainer, before release):** from a laptop, `servers install` to a fresh Debian 12 and a fresh Ubuntu 24.04 VPS (one with `--proxy`), each once with `--host-key` and once with a `known_hosts` entry, and once with a deliberately wrong fingerprint (it must stop before connecting); check that `/var/lib/serverdock-agent` has no token left and that `journalctl` holds no token; record each agent's RSS against the 20 MB and 50 MB figures; upgrade one agent from the panel and see the trial complete; stop the hub during a second upgrade and see it roll back.

## Reviews required

| Review | Why |
|---|---|
| `reviewer` | plan approval; every diff |
| `security` | SSH handling, host keys, the remote root script, token handling, the upgrade op and trust in releases (required on steps 3–6) |
| `systems` | upgrade trial and rollback, re-run idempotency, failure stages |
| `footprint` | the S3 gate and the D1 decision, slim and server binary sizes, the trial timer |
| `accessibility` | step 7 |

## Questions for the maintainer

None blocks the plan. The defaults chosen:
1. SSH runs from the admin's terminal, never from the hub (ADR 0031). A panel-run SSH install would need a new ADR.
2. Upgrades are by click (`servers.upgrade_agent`) or on the host, not automatic.
3. If Caddy keeps the slim agent above 19 MB idle, a second `-lite` artifact without the proxy is shipped (D1), and you are told in step 1's PR note.
