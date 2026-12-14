# Plan 0034 — M10c release blockers: the agent legs of the release workflows, and the sshd container tests

**Status:** APPROVED by `reviewer` and `security`, 2026-12-14 (approved with changes; all are folded in below, see "Review round 1"). Lighter review: steps batched, one combined review of the diff.

**Author:** planner (AI) · **Date:** 2026-12-14

**Roadmap:** Phase 2, "Remote agent … SSH-assisted one-time install" and "Slim agent build". This plan closes three release blockers of [plan 0032](0032-m10c-slim-agent-and-ssh-install.md) (table "Release blockers for M10c"), so they land in PR #77 (v0.1.1):

| Blocker in plan 0032 | Here |
|---|---|
| release-check upgrade legs (worker and edge, amd64 and arm64, upgrade from the previous release, the guard rollback) | D1, D2, D3; steps 2 and 3 |
| the preflight agent legs | D1, D2, D3; steps 2 and 3 |
| sshd container tests and the fish/csh login-shell test | D4; step 1 |

**Binding inputs:** plan 0032 D3 (the two SSH stages), D4 (the release check installs a worker and an edge agent on both architectures), D5 (swap order, guard, trial, floor rule) and its test plan; [ADR 0031](../decisions/0031-agent-distribution-ssh-install-and-upgrades.md); `RELEASING.md` (the preflight gates publishing); `docs/security.md` (no secret in a log); the existing patterns: `release-preflight.yml` (loopback server, the upgrade leg's "no earlier release" skip), the `install-scripts` job of `ci.yml` and `cmd/serverdock/scripts_harness_test.go` (`SERVERDOCK_CONTAINER_TESTS=1`), `.github/scripts/*.sh` with a `_test.sh` beside each.

**Code read:** the three workflows; `internal/release/workflows_test.go` (`TestReleaseWorkflowsHoldLeastPrivilege`); `build/install.sh` `agent_main` and option parsing (`--base-url` allows http only for loopback); `internal/release/fetch.go` (`ValidateBaseURL`: http only for loopback); `internal/agentcmd/upgrade.go` (`--base-url` needed by hand); `cmd/serverdock/serverscmd.go` (`servers add` needs the hub stopped and a CA from a first start; it prints the token on stdout); `cmd/serverdock/serversinstall.go` and its test; `build/FLOOR` (0.1.0); `docs/guides/add-a-server.md`.

## Goal

Before v0.1.1 is published, real signed release files show, on real systemd and on amd64 and arm64, that a worker and an edge agent install, connect, upgrade, and roll back through the guard. The SSH install is tested against a real `sshd`, including a `sudo` user that needs a password and fish and csh login shells. Each check says plainly what it did not prove.

## Out of scope

| Not here | Why / where |
|---|---|
| `TestGuardRollbackBeforeStartLimit` and the `install.sh --agent` container tests (written, not run) | plan 0032 rows of their own; a tester run with Docker closes them |
| The upgrade from the panel (`servers.upgrade_agent`) in CI | the legs use the documented by-hand upgrade, which runs the same agent code (verify, swap, trial, guard); the hub op is covered by plan 0032's unit tests and the maintainer's real-host check |
| A start that hangs before `READY=1` on the release runners | costs 3 × 120 s per leg; covered by `TestGuardRollsBackAfterThreeFailedStarts` |
| A test hook in a release binary to force a crash | never; the crash is forced from outside (D2) |
| The real-host check and the S3 bench | plan 0032 rows of their own |
| New runtime code, dependencies or Go modules | none; tests, CI and docs only |

## Decisions

### D1. One script, two workflows, runnable by hand

All agent-leg logic lives in **`.github/scripts/agent-legs.sh`** (POSIX `sh`). It is linted by shellcheck and `dash -n` and can be run by hand on a throwaway Debian or Ubuntu VM with Docker (never a production host: it installs and removes services).

```
agent-legs.sh selftest
sudo agent-legs.sh fresh   --shape worker|edge --tag vX.Y.Z[-pre] --base URL --install-sh FILE --work-dir DIR [--summary FILE]
sudo agent-legs.sh upgrade --shape worker|edge --tag vX.Y.Z[-pre] --base URL --install-sh FILE --work-dir DIR [--summary FILE] --repo OWNER/NAME
```

- `--base` is where the **candidate's** files are: `https://github.com/OWNER/NAME/releases` in the release check, `http://127.0.0.1:18999` (the existing loopback server) in the preflight.
- **Validation of every option before use:**
  - the tag: the workflows' SemVer regex;
  - the shape: one of two words;
  - the base: `https://…` or `http://127.0.0.1:PORT`;
  - the repo: `^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`;
  - `--work-dir`: an existing absolute directory (required; `sudo` clears `RUNNER_TEMP`, so the workflow passes it explicitly);
  - `--summary`: the step summary file, passed explicitly for the same reason.
- **Hygiene:**
  - The script starts with `umask 077` and never uses `set -x`.
  - An `EXIT` trap removes the token and `servers add` output files, and the test drop-in (D2), followed by `daemon-reload`.
- **`selftest`** runs the pure parts with no root and no network:
  - version comparison, including pre-releases;
  - the floor expectation;
  - the skip rule against `FIRST_AGENT` (D2);
  - choosing the previous release from a JSON list;
  - extracting the token line.

  `agent-legs_test.sh` calls it and runs in `lint-test` like the other `_test.sh` files.

**The throwaway hub** (both legs):
1. Run the candidate's `install.sh --version X [--base-url B] --yes`. `install.sh` itself is protected by HTTPS and immutable releases; it verifies the binaries with its embedded keys.
2. Run `systemctl disable --now serverdock`.
3. Start the same installed binary as a transient unit: `systemd-run --unit sd-ci-hub … server --data /var/lib/sd-ci-hub --listen 127.0.0.1:18080 --https-listen 127.0.0.1:18443 --agent-listen 127.0.0.1:7443 --agent-san 127.0.0.1`. Ports 80 and 443 stay free for the edge agent.
4. Start it once for the CA, then stop it.
5. Run `servers add ci-<shape> --data … --expires 15m --server wss://127.0.0.1:7443/agent/connect`.
6. Start it again.

If a path shared with the installed hub conflicts, the implementer passes its flag explicitly.

**The token in CI:**
- `servers add`'s stdout goes to a file in the work dir.
- The one `sde_…` line is extracted into a token file and **masked with `::add-mask::` before anything could print it**.
- The output file is deleted at once. The `EXIT` trap removes both.

**On failure** the script prints, for both units, `systemctl status`, the last 200 journal lines, `upgrade.json` and the program's version (none hold the token, per `TestInstallerNeverEchoesToken`). Then it exits non-zero.

**"Connected" checks** always take a journal cursor (`journalctl --show-cursor -n 0`) just before the event. They read only lines after it (`--after-cursor`), so an earlier "connected to hub" line never satisfies a later check.

### D2. The legs

**`fresh`** (candidate only):
- Hub as in D1, then `sh install.sh --agent --version X [--base-url B] --server wss://127.0.0.1:7443/agent/connect --ca-fingerprint FP --enroll-token-file T [--proxy]`.
- **Pass when:**
  - the installer exits 0;
  - a "connected to hub" line appears after the cursor taken before the install;
  - the unit is active and the program reports version X;
  - the token file is gone;
  - for edge, the agent holds TCP 80 and 443.
- **Refusal checks** follow: `upgrade --version X` (not newer) and `upgrade --version 99.0.0` (no such release) both fail. Afterwards the program is unchanged, there is no `.prev` and no `.new`, and `upgrade.json` holds no live trial.

**`upgrade`** (previous release → candidate):
1. **Pick the previous release:** the newest published release, drafts excluded and pre-releases included, whose tag is not the candidate's (`gh release list` with the default token, as the preflight does now).
   - If it is not older than the candidate: fail loudly, as the server upgrade leg does.
   - **If it has no `serverdock-agent-release.txt`** (anonymous `curl -fsIL` of the asset URL):
     - if its version is **lower than the constant `FIRST_AGENT=0.1.1-rc.1`** in the script, print `agent upgrade leg skipped: <prev> is older than the first release with agents (0.1.1-rc.1); nothing to upgrade from.` as a `::notice::` and a summary line, then pass. Nothing else runs in that job.
     - otherwise **fail**: a release from `FIRST_AGENT` on must have agent files.
   - **A skipped run never closes a blocker row** (D3).
2. Hub (candidate) as in D1. Install the previous agent with the **previous release's own published `install.sh`** from GitHub. Pass when it is connected (cursor check) at the previous version.
3. **Forced crash rollback.**
   - **Set-up:**
     - Write a fixed root-owned 0755 script `/run/serverdock-ci/fail-if-candidate`. It exits 1 when the program on disk reports the candidate's version.
     - Write a drop-in `/run/systemd/system/serverdock-agent.service.d/ci-crash.conf` with `ExecStartPre=+/run/serverdock-ci/fail-if-candidate`. The `+` runs it outside the unit's sandbox. The drop-in's line runs after the unit's own guard line, so the guard still counts every start.
     - Run `daemon-reload`, the documented by-hand upgrade as the agent user (`--version X --base-url B`), then `systemctl restart`.
   - **Expect:**
     - the guard rolls back at the fourth start;
     - `upgrade.json` says `rolled_back`;
     - the program reports the previous version;
     - the unit is active with a "connected to hub" line after the cursor;
     - **`NRestarts` is exactly 3**, and there is no `start-limit-hit`.
   - **Clean-up:** remove the drop-in, then `daemon-reload`. The `EXIT` trap does the same on failure.
4. **Hub-timeout rollback.**
   - Stop `sd-ci-hub`, upgrade again by hand and restart. The new program finds no hub for 5 minutes, writes `hub_timeout` and exits 75. At the next start the guard decides.
   - **The expected end state follows the floor rule.** The floor is read from the verified candidate manifest:
     - floor ≤ previous version: expect `rolled_back`, with the previous version running;
     - floor above: expect `kept_below_floor_risk`, with the candidate running.
   - The script asserts that state and prints which one it expected. For v0.1.1 from rc.1, floor 0.1.0 is not above the rc, so it expects `rolled_back`.
   - Start the hub again: expect "connected" after the cursor.
5. **Successful upgrade** (when step 4 rolled back): upgrade with the hub up. Expect:
   - `done` and the candidate version;
   - no `.prev` and no `proxy-state.prev.json`;
   - "connected" after the cursor.

**What the rollback legs prove:**
- the **previous release's** guard, upgrader and unit limits (for v0.1.1, those of **rc.1**), not v0.1.1's own;
- the real swap undo on real systemd with signed binaries.

**What they do not prove:**
- that a crash inside the new Go program is what trips the guard: the drop-in fails the start. `TestGuardRollsBackAfterThreeFailedStarts` covers that.
- the candidate's own upgrade and guard code. Its unit tests cover it, and the next release's legs will run it.

Hence the `RELEASING.md` line in step 4: **if `internal/agentupgrade`, or the agent `upgrade` or `upgrade-guard` commands in `internal/agentcmd`, change after rc.1, cut a new rc before the final.**

Each job runs one shape on one architecture, with `timeout-minutes: 30` (the trial alone is 5 minutes).

### D3. Where each leg runs, and how it is checked before the final tag

| Workflow | New job | Matrix | Files |
|---|---|---|---|
| `release-preflight.yml` | `agent` (`needs: fetch`, `permissions: {}`) | runner {amd64, arm64} × shape {worker, edge} × leg {fresh, upgrade} | the draft's assets from the `fetch` artifact, served on loopback as the `install` job does |
| `release-check.yml` | `agent` (`permissions: {}`) | the same | the published release on GitHub |

**Checkout of the script:**
- `actions/checkout` is pinned to the SHA used in `ci.yml`, with `persist-credentials: false`.
- Preflight: a step validates the tag input with the regex first. The checkout then uses `ref: refs/tags/<tag>`, passed through `env`/outputs, never inline text.
- Release check: the checkout uses `ref: ${{ github.sha }}` (the release event's commit).
- **No other source** for the script.
- If checkout under `permissions: {}` fails on the first run, the `agent` jobs (only those) get `contents: read`, and `workflows_test.go` allows exactly that and nothing more.
- The `fetch` job is unchanged: no checkout, and still the only job with `contents: write`.

**Expressions and tags:** every `${{ }}` reaches a `run:` block only through `env:`, and every job that uses a tag checks it with the regex. There is no new dispatch input: GitHub's "Re-run jobs" covers a repeat of the release check.

**Verification ladder** (the maintainer chose "rc first", 2026-12-14):

| When | What runs | What it proves |
|---|---|---|
| On PR #77 | `agent-legs_test.sh` (selftest) in `lint-test`; shellcheck and `dash -n`; actionlint; the workflow tests of step 3 | the decision logic and the wiring; **not** an install |
| `v0.1.1-rc.1` draft → preflight | 4 fresh legs green; the upgrade legs skip (v0.1.0 < `FIRST_AGENT`) | real fresh installs from the draft's signed files, both shapes and architectures |
| `v0.1.1-rc.1` published as a pre-release → release check | the same from GitHub | the published path |
| `v0.1.1` draft → preflight (gates publishing) | **all 8 legs, upgrading from rc.1**, with both rollbacks | the upgrade and rollback blocker (with rc.1's guard, D2), before publishing |
| `v0.1.1` published → release check | all 8 from GitHub | the published upgrade path |

A row in plan 0032's table is closed only by a green, **non-skipped** run, with its run URL written there.

### D4. sshd container tests (`servers install` against a real `sshd`)

New file `cmd/serverdock/serversinstall_sshd_test.go` and a pseudo-terminal helper, both `//go:build linux`. They are gated like the harness: `containerImages(t)` is off without `SERVERDOCK_CONTAINER_TESTS=1` and runs one subtest per image; `requireTool` finds `ssh`, `ssh-keyscan`, `ssh-keygen` and `ssh-agent`.

**The target host:**
- **Image:** built once per base image, like `testImage`. It holds `openssh-server`, `sudo`, `fish`, `csh` and coreutils, makes `/run/sshd`, and creates host keys with `ssh-keygen -A`.
- **`sshd_config`:**
  - `ListenAddress 127.0.0.1`, `PasswordAuthentication no`, `KbdInteractiveAuthentication no`;
  - `PermitRootLogin prohibit-password`, `AllowUsers admin fishuser cshuser root`;
  - `UsePAM no` (no `pam_loginuid` failure in a container), `LogLevel VERBOSE`.
- **Users:**
  - `admin` (bash): `sudo` with a password;
  - `fishuser` (fish) and `cshuser` (csh): `NOPASSWD` sudo;
  - `root`: key login.
- **The sudo password** is random per run (`crypto/rand`). It is set at container start with `docker exec -i … chpasswd`, reading `admin:<pw>` on standard input. It is never in the image, the source, an argument list or the environment.
- **Container:** a long-lived container (`docker run -d --network host`, `sshd -D -e -p <free port>`, so its log reaches `docker logs`), removed in `t.Cleanup`. It is ready when `ssh-keyscan` answers. The pinned fingerprint comes from `docker exec … ssh-keygen -lf` on the host key.

**The client:**
- `runServersInstall` runs in-process with the real OpenSSH tools.
- **Keys:** OpenSSH ignores `$HOME` (it reads `~/.ssh` from the passwd entry, including `ssh-keygen -F`), and `servers install` has no `-i`. So the throwaway ed25519 client key is offered through a throwaway `ssh-agent` (`SSH_AUTH_SOCK` set for the test, the agent killed in `t.Cleanup`). The public key is mounted as each user's `authorized_keys`. The runner's own `~/.ssh/config` is still read; the CI runner has none that matters.
- **Installer:** `env.Installer` returns a stub installer (the `installerStub` shape) that writes to a mounted `/out`: its arguments, its euid and the SHA-256 of the token it got (never the token). It then exits 0. Stage B hashes whatever installer was sent, so the stub tests the transport, the stages and quoting, not `install.sh`.
- **The pseudo-terminal:** stage B's `env.Terminal` is one opened with `/dev/ptmx`, using `syscall` ioctls (or `golang.org/x/sys/unix` only if it is already in `go.mod`; no new module). The helper writes the password **once**, and only after the exact `[sudo] password for admin` prompt appears on the command's output. A second prompt fails the test.

**Tests:**
- **`TestServersInstallSSHD`** (subtests):
  - `pinned_host_key_password_sudo`: `--ssh admin@127.0.0.1 --port P --host-key <fp>`, with these results:
    - exit 0;
    - the stub ran with euid 0 from `/tmp/serverdock-root.*`, with the expected `--agent …`, `--enroll-token-file` and `--cleanup` words;
    - the token hash matches;
    - no `/tmp/serverdock-install.*` or `/tmp/serverdock-root.*` is left;
    - **positive control:** `docker logs` shows its `Accepted publickey for admin` line.
  - `known_hosts_mode`: with no `--host-key`. **Only in CI** (`SERVERDOCK_SCRIPT_TOOLS` set, throwaway runner): it adds `[127.0.0.1]:<port>` to the real `~/.ssh/known_hosts`, removes it with `ssh-keygen -R` in `t.Cleanup`, and expects exit 0. Elsewhere it skips with a message saying why.
  - `unknown_host_stops`: no `--host-key`, a port that is not in `known_hosts`: exit 1, and no authentication attempt for that run in `docker logs`.
  - `wrong_host_key_stops`: a different fingerprint gives exit 1 with "do not match", nothing created in `/tmp`, and no authentication attempt. (`ssh-keyscan` connects but never authenticates.)
  - `root_user_skips_sudo`: `--ssh root@…`: exit 0, euid 0.
  - `installer_exit_3`: the stub exits 3, and the command exits 1 with the "installed and started, but … not connected" text, never "connected".
- **`TestStagesRunUnderNonPosixLoginShell`**: `fishuser` and `cshuser` each do a full run. Each exits 0, with the same recorded arguments and token hash as the bash user.
- **In every subtest**, neither the token nor the sudo password appears in the command's stdout and stderr.

**CI:** the `install-scripts` job's `-run` regex gains `|ServersInstallSSHD|StagesRunUnderNonPosixLoginShell`, so the tests run on PR #77 on all five images. A missing `fish` or `csh` package fails the image build by name; `tcsh` may stand in for `csh`, with a comment.

## Footprint budget

| What | Impact |
|---|---|
| Idle RAM / CPU (hub, agents) | **none**: no runtime code changes |
| Binary sizes | **none** |
| CI, per PR | `install-scripts`: about +2 minutes per image job; `lint-test`: seconds |
| CI, per release | the preflight and the release check each add 8 jobs: about 80 runner minutes and about 15 minutes of wall time each (estimate; free on a public repository; accepted by the maintainer 2026-12-14). `RELEASING.md` gets the measured figures after rc.1 |

## Security notes

- **Permissions:**
  - every new job is `permissions: {}` (or `contents: read` for the `agent` jobs only, if checkout needs it, D3);
  - `fetch` stays the only `contents: write` job and checks out nothing;
  - no secret is used;
  - every `${{ }}` reaches `run:` through `env:`;
  - checkout uses a validated `refs/tags/<tag>` or `github.sha`, with `persist-credentials: false`.

  Step 3 extends `TestReleaseWorkflowsHoldLeastPrivilege` to check all of this.
- **New inputs:** the previous tag from `gh release list` and every script option, each validated (D1). No new workflow input.
- **Code run as root on the runner:**
  - the script, from the tagged commit;
  - the candidate's `install.sh`;
  - the previous release's published `install.sh`. Each `install.sh` is protected by HTTPS and immutable releases, and verifies its binaries with its embedded keys.

  Runners are ephemeral.
- **The test-only drop-in:**
  - lives under `/run` (lost on reboot);
  - points `+` at a fixed root-owned 0755 script that only compares a version string, not an inline `sh -c`;
  - is removed by the `EXIT` trap. It is never shipped.
- **Secrets in logs and on disk:**
  - The hub tokens are throwaway (15-minute expiry, loopback hub) but handled like real ones: `umask 077`, masked before they could be printed, and removed in the `EXIT` trap.
  - The sshd test's password is random per run and sent once after the exact prompt. The client key is throwaway and lives in an agent.
  - The tests assert that neither the token nor the password reaches the output. The stub installer records a hash, never the token.
- **No change to the product's attack surface.**

## Steps

Batched for one combined review; each step can be tested on its own.

1. **sshd container tests (D4).** The image and `sshd_config`, the long-lived container helper, the random password and `chpasswd`, the `ssh-agent` set-up, the pty helper, the two tests, the `install-scripts` regex.
   - Test: `SERVERDOCK_CONTAINER_TESTS=1 SERVERDOCK_CONTAINER_IMAGES=debian:12 go test -run 'ServersInstallSSHD|StagesRunUnderNonPosixLoginShell' ./cmd/serverdock` locally with Docker (`known_hosts_mode` skips there).
   - Then the PR's `install-scripts` job must be green on all five images.
2. **`agent-legs.sh` and `agent-legs_test.sh` (D1, D2).**
   - The script: `selftest` with `FIRST_AGENT`, the hub, `fresh`, `upgrade` (the skip rule, the crash and timeout rollbacks, the success leg), the journal-cursor checks, the `EXIT` trap, the failure dump.
   - Add the `_test.sh` to `lint-test` and the script to the shellcheck and `dash -n` list.
   - Test: the selftest in CI. No install can run until an rc exists (D3), and the step does not claim one.
3. **Workflow wiring (D3).**
   - The `agent` jobs in both workflows: tag validation, then checkout by `refs/tags/<tag>` or `github.sha`, then the script with explicit `--work-dir` and `--summary`.
   - Extend `internal/release/workflows_test.go`:
     - the new jobs are `permissions: {}` (or exactly `contents: read`);
     - checkout uses `persist-credentials: false` and those refs;
     - each `agent` job calls the script for both shapes and both legs on both runners;
     - the `fetch` job is unchanged;
     - no new `workflow_dispatch` input in `release-check.yml`.
   - Test: `go test ./internal/release`, actionlint.
4. **Docs.**
   - `RELEASING.md`:
     - the preflight and release-check paragraphs name the agent legs and the skip;
     - checklist line: "the first release with agents is preceded by a published rc";
     - checklist line: "if `internal/agentupgrade` or the agent `upgrade`/`upgrade-guard` commands change after rc.1, cut a new rc before the final";
     - "What is checked where";
     - the CI cost table (estimates now; measured figures after rc.1).
   - Plan 0032's blocker table: these three rows point here and close only with a green, non-skipped run URL.
   - This plan: implementation notes.

## Test plan

- **Unit/static (PR):** `agent-legs_test.sh`; shellcheck and `dash -n`; actionlint; `TestReleaseWorkflowsHoldLeastPrivilege` and the new workflow assertions.
- **Integration (PR):** `TestServersInstallSSHD` and `TestStagesRunUnderNonPosixLoginShell` in `install-scripts`, on five images.
- **Release (after merge, before v0.1.1 is published):** the ladder in D3.
- **Manual on a 1 GB VPS:** not required by this plan. The maintainer may run `agent-legs.sh` by hand on a throwaway 1 GB VPS as part of plan 0032's real-host row; that alone does not close the row.

## Reviews required

| Review | Why |
|---|---|
| `reviewer` | the combined diff |
| `security` | workflow permissions and checkout refs, token handling, the drop-in, the sshd test's password, agent and pty handling |
| `systems` | the rollback legs' expected states, timing against the start limits, the skip rule |
| `footprint`, `accessibility` | not required: no runtime or UI change |

## Maintainer decisions (2026-12-14)

1. **rc first:** merge PR #77, then publish `v0.1.1-rc.1` as a pre-release, then `v0.1.1`. The v0.1.1 draft's green, non-skipped preflight gates publishing.
2. **CI minutes:** about 80 runner minutes per preflight and per release check are accepted (free on a public repository, about 15 minutes of wall time). `RELEASING.md` gets the measured numbers after rc.1.

## Review round 1 (2026-12-14): approved with changes, all taken

| # | From | Change | Where |
|---|---|---|---|
| 1 | reviewer | OpenSSH ignores `$HOME`: test key through a throwaway `ssh-agent`; `known_hosts` mode only in CI on the real file, removed with `ssh-keygen -R`; the runner's `~/.ssh/config` is read | D4 |
| 2 | reviewer | `sshd -D -e`; a positive control (`Accepted publickey`); `/run/sshd`, `UsePAM no` | D4 |
| 3 | reviewer | "connected" read only after a journal cursor | D1, D2 |
| 4 | reviewer | `NRestarts` exactly 3 | D2 step 3 |
| 5 | reviewer | The rollback legs prove the previous release's (rc.1's) upgrader and guard; a new rc if that code changes after rc.1 | D2, step 4 |
| 6 | reviewer | No `workflow_dispatch` input on the release check | D3 |
| 7 | reviewer | A skip prints the notice and passes; nothing else runs | D2 step 1 |
| 8 | reviewer | `//go:build linux` | D4 |
| S1 | security | `sshd_config` hardening; random per-run password via `chpasswd`; sent once after the exact prompt; no leak in output | D4 |
| S2 | security | Checkout `refs/tags/<tag>` after validation (preflight) or `github.sha` (release); `persist-credentials: false`; tested | D3, step 3 |
| S3 | security | No raw-file fallback; `contents: read` for the `agent` jobs only, if needed | D3 |
| S4 | security | `umask 077`; explicit `--work-dir` and `--summary`; mask before printing; `EXIT` trap; drop-in under `/run`, `+` on a fixed root-owned script | D1, D2 |
| S5 | security | Skip only below `FIRST_AGENT=0.1.1-rc.1` (selftest), else fail; env-only expressions; the tag regex in every job; `install.sh` wording | D1, D2, D3 |

## Implementation notes: the agent legs (steps 2 to 4, 2026-12-14)

Files: `.github/scripts/agent-legs.sh`, `.github/scripts/agent-legs_test.sh`, the `agent` jobs of `release-preflight.yml` and `release-check.yml`, the `lint-test` line of `ci.yml`, `TestAgentLegJobsAreWiredSafely` in `internal/release/workflows_test.go`, `RELEASING.md`, and the two rows of plan 0032's blocker table. Everything in "Review round 1" for these steps is in. No install has run; the first real run is the `v0.1.1-rc.1` draft's preflight.

Where the code differs from the plan's wording, or fills a gap:

| What | Detail |
|---|---|
| Previous release has no agent files | The check is an anonymous `curl -r 0-0 -w '%{http_code}'` GET of the asset URL, not `-fsIL`: GitHub redirects to a signed storage URL that may refuse HEAD. 200 or 206 is "has them", 404 is "has none" (then the `FIRST_AGENT` rule), anything else fails the leg. |
| No earlier release at all | The leg skips with the same notice and summary (nothing to upgrade from), as the server upgrade leg does. The plan named only the "older than FIRST_AGENT" case. |
| Floor of the expected hub-timeout state | Read from `upgrade.json`'s `floor` after the by-hand upgrade: the upgrader writes it from the manifest it has just verified, so the script does not parse the manifest itself. |
| `gh` under `sudo` | The script lists releases itself (it needs `--repo`), so the workflow runs `sudo --preserve-env=GH_TOKEN`: the default token is kept, nothing else is, and it is never on a command line. |
| Static checks | `agent-legs_test.sh` also runs `shellcheck -s sh` and `dash -n` on both files when the tools exist (a missing tool fails when `SERVERDOCK_SCRIPT_TOOLS` is set). The Go script tests of `cmd/serverdock` are not touched. |
| `permissions` | Both `agent` jobs are `permissions: {}`; the test accepts nothing else yet. If checkout fails under it on the first run, change the job to `contents: read` and the test to allow exactly that line in the `agent` jobs. |


## Implementation notes: the sshd tests (step 1, 2026-12-14)

File: `cmd/serverdock/serversinstall_sshd_test.go` (runs in `install-scripts`). Where it differs from the plan's wording:

| What | Detail |
|---|---|
| Test key | Copied into the container with `docker exec` into the file named by `AuthorizedKeysFile` (`/etc/ssh/authorized_keys_test`), not a bind mount: no host path is shared with the container. |
| sudo prompt | A sudoers `Defaults passprompt` override makes sudo and sudo-rs print the same prompt, so the test types the password only after that exact text. |
| Passwords | `chpasswd` sets them at container start. The NOPASSWD users get random passwords too: an account with no password is locked, and sshd refuses even a key for it. |
| Container names | Random (`sdsshd-<hex>-<n>`), so parallel or repeated runs never collide. |
| Tools | `ssh-add` is in the required-tool list with `ssh`, `ssh-keyscan`, `ssh-keygen` and `ssh-agent`. |

## Review round 2 (2026-12-14): combined review of steps 1 to 4, all taken

| # | Change |
|---|---|
| 1 | The drop-in runs the guard script as `ExecStartPre=+/bin/sh ...` (Ubuntu mounts `/run` noexec) |
| 2 | The legs assert the guard's reason (`failed to start 3 times`, `"attempts":3`, `did not answer within five minutes`, `kept, because`), and the trial lasts at least 300 s |
| 3 | A skip only when the candidate is exactly `FIRST_AGENT`; otherwise the leg fails (`may_skip`, selftested) |
| 4 | "connected" is read from the current unit invocation (`_SYSTEMD_INVOCATION_ID`), after `unit_active`; the journal cursor is gone |
| 5 | `systemctl reset-failed` before the restarts of the crash and timeout legs |
| 6 | After `done`, wait for `.prev` and `proxy-state.prev.json` to be gone |
| 7 | The kept path waits for `done` and the `.prev` check after the hub returns |
| 8 | Edge shape: `edge_ports` after the crash rollback and after the successful upgrade |
| 9 | `GH_TOKEN` is unset at the start of `main`; only `gh release list` gets it |
| 10 | The header says throwaway machines and runners only, and why `DATA/bin/serverdock` runs directly as root |
| 11 | The `known_hosts` subtest runs only with `SERVERDOCK_SCRIPT_TOOLS=1` and `GITHUB_ACTIONS=true` |
| 12 | `runInstall` blanks the token and password in the captured output before returning |
