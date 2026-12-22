# Plan 0036 — M10b: the five integration tests that block v0.1.1, and the revoke fix they need

**Status:** APPROVED (round 3, 2026-12-17: reviewer and security approved with two small changes to D3 part 3, applied below, see "Review round 3"; systems' call on the `hub.ErrRevoked` branch confirmed by the reviewer). The diff still needs `security`, `systems` and a short `footprint` review. Lighter process: the steps are batched for one combined review of the diff.

**Author:** planner (AI) · **Date:** 2026-12-17

**Roadmap:** Phase 2, "Remote agent (outbound, enrollment token, mTLS) …", the M10b part. [Plan 0031](0031-m10b-remote-operations.md) ("As built", "Not run at step 14") lists five integration tests as **required before release**. None of them exists in the code yet. This plan writes them, runs them in CI, and makes one product fix the revoke test needs (D3; the maintainer put it in scope).

| Test (plan 0031, Test plan) | What it proves | Here |
|---|---|---|
| `TestIntegrationRemoteDeployAndDomain` | A remote project deploys, gets a domain and serves HTTPS from its own server; blue-green under load drops nothing; rollback works | D4 (rig), D5, step 4 |
| `TestIntegrationAgentKillNineMatrix` | The D10 outcomes when the agent dies at a stage boundary; two versions never serve after the sync | D6, step 7 |
| `TestIntegrationRemoteServesWithoutHub` | D7: saved routes serve after an agent restart with the hub down; the next sync changes nothing | D7, step 5 |
| `TestIntegrationTwoInstancesOnOneHost` | D3 of plan 0031: a local install and an agent on one Docker daemon never list, stop, remove, start, mount, join or read the logs of each other's containers, networks or volumes, even with a hostile hub | D8, step 6 |
| `TestIntegrationRevokeStopsTheNextOp` | D10: a revoke during a health gate fails the deploy `server_revoked` at once; the app keeps serving | D3 (fix), D9, steps 2 and 5 |

**Binding inputs:**
- `CLAUDE.md`: footprint, never log secrets, honest state.
- Plan 0031: D1, D2, D3, D6 (the resolver, D-H), D7, D8, D9, D10 and its test plan.
- [Plan 0004](0004-m3a-deploy-from-image.md) step 8a and step 10: the `testhooks` build and the kill -9 suite.
- [Plan 0006](0006-m4a-domains-https.md) step 11: Pebble.
- [Plan 0009](0009-m7a-install-lifecycle-releases.md): the release workflow's no-hook gate.
- [Plan 0034](0034-m10c-release-blocker-tests.md): a blocker row is closed only by a green, non-skipped run.
- [Plan 0035](0035-preflight-hub-self-update-leg.md) F3 and F6: first-run setup through the API gives an MFA-fresh session for 5 minutes.
- `docs/security.md` row 161: the test hooks.

**Code read (worktree `v011-final`):**
- `cmd/serverdock/`:
  - `killnine_integration_test.go`: the rig, `watchTwoVersions`, `checkAudit`, clean-up by label.
  - `pebble_integration_test.go`.
  - `sentinel_test.go`: the first-run setup flow and `sclient`.
  - `agent.go`.
  - `server.go` 203–212: the hub flags.
- `internal/testpebble`: including `ci_test.go`.
- `internal/testbin/testbin.go`: line 119 inherits `os.Environ()`.
- `internal/hub/hubtest/hubtest.go`, `internal/hub/call.go`, `internal/hub/hub.go`.
- `internal/deploy`:
  - `hooks_on.go` and `hooks_off.go`; `rundeploy_test.go` 1774–1798 (`TestDefaultBuildHasNoTestHooks`).
  - `rundeploy.go`: the reason codes at 63–70, `serverErrCode` at 609–626, and the health gate (`unhealthy` and `probe`, 1395–1464).
  - `switch.go`: `afterHealth`, and the "proxy did not confirm" warning at 419–420.
  - `serverops.go` 534–590: `boundCaller.gone`, `Call` (which answers `ErrNotSent` once the session is gone), `logs`, `logsOnce`, `mapErr`.
  - `serverjob.go`, `serversync.go`, `spec.go`.
  - `remote_deploy_test.go:661`: `TestRemoteDisconnectDuringSwitch`.
- `internal/agentops`:
  - `proxyapply.go` 298–342;
  - `remote.go` 143–176;
  - `handlers.go`: 567 (`checkProjectEndpoint`), 597 (`checkVolumeMounts`) and 629–647 (a create that answers 409).
- `internal/agent/client.go`: `ErrCertRefused` and the back-off.
- `internal/agentcmd/agentcmd.go`.
- `internal/servers/`: `actions.go`, `servers.go`, `remote.go`.
- `internal/netpolicy/subnet.go`.
- `internal/agent/dockerapi/testdata/app/Dockerfile`.
- `.github/workflows/ci.yml`: `integration`, `integration-rc`, `pebble`.
- `.github/workflows/release.yml` 145–166: the no-hook gate.

## Goal

Before v0.1.1 is tagged:
1. A revoked server's in-flight deploy ends at once as `server_revoked`, including while it sits in a health gate.
2. Five tests prove plan 0031's remote promises in CI. They run against real Docker, the real `serverdock` binary (hub and `serverdock agent`), real Caddy and a real ACME CA (Pebble). Each one prints a `--- PASS` line that CI checks by name, and none can pass by being skipped.
3. The full kill matrix (23 rows) has run green once on the rc tag.

## Out of scope

| Not here | Why / where |
|---|---|
| New product behaviour other than the revoke fix (D3) | Tests only. The two test hooks of D2 are compiled only with `-tags testhooks`, which only `internal/testbin` uses. D2 also extends the release gate so that no shipped binary can contain them |
| Setting `app_safe` explicitly on the resolver's `pickErr` path | Product follow-up named by the maintainer: a deploy that fails because the resolver could not pick a session (e.g. `server_offline` after the retry) leaves `app_safe` unknown. D6 asserts `unknown` today. Noted in plan 0031's follow-ups by step 8 |
| Container names that include the instance (Q3) | Accepted limit, documented in `docs/guides/add-a-server.md` (step 8); prefixing is a later plan |
| Benches S4d and S12 | Report-only benches of plan 0031 D14; they need the bench harness. Not trivially added; they stay open in plan 0031 |
| The slim `serverdock-agent` running these flows | The edge needs the full binary (plan 0031 D1). Plan 0034's agent legs cover the slim binary. D2 does add the slim binary to the release no-hook gate |
| Remote databases, Compose, git builds, public ports, binds | Not in M10b |
| The manual check on 1 GB VPSes and the screen-reader pass | Plan 0031's, the maintainer's (see the test plan) |
| Changing a D10 outcome to make a test pass | If a test finds a gap beyond D3, the implementer stops and reports it |

## Decisions

### D1. Where the tests live and how they run

**Files.** One file per test in `cmd/serverdock`, each `//go:build integration`:
- `remote_deploy_integration_test.go`
- `remote_killnine_integration_test.go`
- `remote_nohub_integration_test.go`
- `remote_twoinstances_integration_test.go`
- `remote_revoke_integration_test.go`

The shared rig is in `remote_rig_integration_test.go`. The admin-session helper is untagged, in `adminsession_test.go`.

**The binary.** The hub and the agent are both the real binary that `internal/testbin` builds with `-tags testhooks`. `cmd/serverdock`'s `TestMain` already sets up `testbin` and `goleak`.

**One fresh rig per test.** No two of the five tests share a hub, an agent or a data directory. Within a test, scenarios are `t.Run` subtests.

**Serial, never `t.Parallel()`.** Each agent picks its subnets from `netpolicy.DefaultPool` (10.250.0.0/16), avoiding networks that exist, so two agents picking at once could collide. The hub kill -9 suite can run in parallel only because each hub gets its own `--app-subnet`; agents have no such flag.

**No silent skip.** A missing prerequisite skips with the reason locally. Prerequisites: `docker`, `SD_TEST_APP_IMAGE`, `SD_TEST_REMOTE_APP_IMAGE` and Pebble. When `SD_M10B_REQUIRED=1` is set, a missing one **fails**, as `testpebble.Required` does. CI sets `SD_M10B_REQUIRED=1` and `SD_PEBBLE_REQUIRED=1`.

**The CI step and its check (D10).** The step runs the five tests with `-v` and an anchored `-run`. A check step then fails unless:
- each of the five names has its `--- PASS: <name> ` line;
- the log has **no `--- SKIP` and no `--- FAIL` line anywhere**, in subtests too.

**Hook variables only through the child's environment.** `testbin` copies `os.Environ()` into every child (`testbin.go:119`). Every `SERVERDOCK_TESTHOOK_*` variable is therefore passed only through that child's `testbin.Options.Env`, never set on the test process with `t.Setenv` or `os.Setenv`. Two consequences:
- D8 part B's hostile agent gets an environment with **every `SERVERDOCK_TESTHOOK_*` variable removed**.
- `ci.yml` never sets one. `TestM10bSuiteIsListedInCI` asserts this.

### D2. Two test hooks (tag-gated, never shipped)

Security approved both, with the conditions below (Q1 option A, Q2). Both are compiled only with `-tags testhooks`.

**Shared rules:**
- The `*_off.go` files must not contain the string `SERVERDOCK_TESTHOOK`.
- The release gate checks both shipped binaries for that string (item 3).

**1. A pause that can be armed and released** (`internal/deploy/hooks_on.go`).

Today `pausePoint` blocks forever. That is right for the hub kill -9 suite, which kills the hub. The agent matrix (D6) needs the hub to wait at a stage, the **agent** to be killed, and then the hub to go on.

Only when `SERVERDOCK_TESTHOOK_ARMED=1` is set:
- **The directory.** `SERVERDOCK_TESTHOOK_DIR` must be absolute; otherwise the hook does nothing. Every path is built with `filepath.Join(dir, …)`, and the name uses the same `:` → `-` replacement as today.
- **The claim.** A point pauses only if `os.Remove(<dir>/arm-<name>)` returns nil. Only the goroutine whose remove succeeded pauses; a second goroutine at the same point does not.
- **The pause and release.**
  1. It writes `paused-<name>`.
  2. It polls every 50 ms for `release-<name>`.
  3. When that file appears, it removes `release-<name>` and `paused-<name>` and returns.
- **ARMED wins over PAUSE.** With both variables set, `SERVERDOCK_TESTHOOK_PAUSE` is ignored.

Without `SERVERDOCK_TESTHOOK_ARMED`, behaviour is unchanged, and the kill -9 suite is untouched.

Tests:
- `TestArmedPauseIsOneShotAndReleases`;
- `TestArmedPauseOnlyOneGoroutineClaims`: two goroutines, one arm file;
- `TestArmedPauseRefusesRelativeDir`;
- `TestArmedWinsOverPause`;
- `TestUnarmedPauseUnchanged` (all `testhooks`).
- `TestDefaultBuildHasNoTestHooks` is extended: with `SERVERDOCK_TESTHOOK_ARMED=1` and an arm file present, `pausePoint` still returns at once in a default build.

**2. One extra ACME directory for a remote edge** (`internal/agentops/acmehook_on.go` / `acmehook_off.go`).

A remote agent accepts only the two Let's Encrypt directories (`proxyapply.go:304`). Without a hook, no remote domain can get a test certificate, so HTTPS from a remote server cannot be tested.

With the tag:
- **What is accepted.** `SERVERDOCK_TESTHOOK_ACME_DIRECTORY` is read **once at agent start**. It is accepted only if it is `https`, its host is a loopback name (`localhost`, `127.0.0.1` or `::1`), and it has no user, query or fragment.
  - Anything else is ignored, with one warning line.
  - When it is active, the agent logs one WARN line at start: "test hook: an extra ACME directory is allowed".
- **How it is used.** `checkACMEDirectory` also accepts that **exact** URL.

Without the tag, the off file returns "", and the variable is never read.

**Trust and sending.** The agent trusts Pebble's TLS certificate through `SSL_CERT_FILE` (the Pebble minica root), as the `pebble` job's UI step does for the hub. The hub sends only `Directory` and `Email` to a server (`serversync.go:586`).

Tests:
- `TestACMEHookOnlyLoopbackExactURL` (`testhooks`): the exact URL is accepted; another port, path or host is refused; a non-loopback host, `http`, a user, a query or a fragment is ignored with the warning; an empty variable adds nothing.
- `TestACMEHookIgnoredWithoutTag` (no tag, so it runs in `lint-test` on every PR): with the variable set, the remote check still refuses it.
- `TestACMEHookFileSet` (no tag): like `rundeploy_test.go:1787–1798`, `go list` shows `acmehook_off.go` and not `acmehook_on.go` in a default build, and the opposite with `-tags testhooks`.

**3. Release gate** (`release.yml` 145–166, plus `TestReleaseWorkflows…` in `internal/release`):
- **`serverdock-linux-*`:** the existing check (`-tags=spa` exactly), with `SERVERDOCK_TESTHOOK` added to the needle list.
- **`serverdock-agent-linux-*`:** the same check, new:
  - `go version -m` records **no `-tags=` line at all** (the slim agent is built without tags);
  - none of the needles, including `SERVERDOCK_TESTHOOK`, is in the binary.
- **Before merging,** the implementer confirms that a release-flags build of both binaries passes the new needle check. A match in a shipped binary would be a finding to report, not something to silence.

The CI binary-size check does **not** prove that the hooks are absent. Only this gate and the `go list` file-set tests do.

### D3. The revoke fix (product, in scope)

**The problem.** A deploy in its health gate on a server that is then revoked does not end as `server_revoked`. Two paths cause it:
- `boundCaller.Call` answers `ErrNotSent` once its session is gone (`serverops.go:554–556`), without asking the registry. `logs` does the same, and `logsOnce` answers `ErrServerDisconnected`.
- The health gate treats a failed `health_check` as one failed check and waits for its deadline (`rundeploy.go:1457–1464`). A revoked or disconnected server therefore keeps the gate, and the job, waiting for the whole timeout.

**The fix, part 1: one registry helper in `boundCaller`** (`revokedByRegistry(ctx) bool`, in `serverops.go`).

What the helper does:
- **It reads the row** with `context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)`, the same bound as the hub's `recheckTimeout` (`internal/hub/identity.go:34`).
- **It returns true only when** `gerr == nil && row.State != servers.StateEnrolled`.
- **Any read error keeps today's answer, a disconnect, never a revoke.** That includes `ErrNotFound` and a timeout.
- **A read error is logged at WARN with the server name only.** The error text never reaches a user-facing message, a reason or an audit row.

Where it is used:
- **The `gone()` pre-check of `Call`, `logs` and `logsOnce`:** revoked gives `ErrServerRevoked`; otherwise today's answer (`ErrNotSent` for `Call` and `logs`, `ErrServerDisconnected` for `logsOnce`).
- **`mapErr`'s transport-error `gone()` branch** (`serverops.go:601–603`), so a revoke that lands while a probe is in flight is also `server_revoked`.
- **`mapErr`'s `hub.ErrRevoked` branch** (`serverops.go:594–599`).
  - Its not-revoked answer is `serr(name, ErrNotSent)`, not `ErrServerDisconnected`: the hub refused before sending (`hub.go:761–773`), so the upgrader takes its "nothing was sent" path. `ErrNotSent` still matches `ErrServerDisconnected`, so `Transient` and the health gate are unchanged.
  - Today it answers revoked when the read **fails**. That claims a revoke nobody read, so it switches to the helper: a read error becomes a disconnect.
  - Nothing found in the code argues for keeping the old behaviour. The disconnect is transient and honest, and the next resolver `For` reads the registry again: a revoked server then fails `ErrServerRevoked` at queue or job start. `systems` confirms this in its round-2 review.

The rule D-H keeps holding: a replaced certificate (renewal, upgrade) leaves the row enrolled, so it is never reported as a revoke.

**The fix, part 2: the health gate ends early, narrowly.** `probe`, and the inspect in `unhealthy`, end the gate **at once** only in one case.
- **When:** `errors.As(err, &se)` for a `*ServerError`, **and** the error is `ErrServerRevoked` or `ErrServerDisconnected`.
- **Never on:** an `agent.OpError`, `hub.ErrRegistryUnavailable`, `hub.ErrOpTimeout` or `hub.ErrAgentProtocol`. Those stay one failed check, as today. There is no separate `ErrNotSent` condition: the pre-check of part 1 already turns a gone session into one of the two errors that count.
- **The failure:**
  - Its code is `serverErrCode(err)`.
  - **`f.retry = false`**, as `switch.go:260` does. Without it, `serverFailure` would retry the job:
    - blue-green: attempt 2 would end `server_offline` and hide the real reason;
    - stop-first: the job would run again over a service that `restoreOld` has just started again (the rule at `rundeploy.go:1173–1177`).
  - `app_safe` follows the usual rule for a failure before the switch: yes for blue-green; stop-first keeps its gap rule.
- **Local deploys** never return these errors, so the local gate is unchanged.

**The fix, part 3: the agent upgrade says what happened** (`agentupgrade.go`, around 74–78).
- **Where:** the upgrader handles `ErrServerRevoked` **before** its not-`OpError` branch.
- **What it does:** it refuses with "the server is revoked; ServerDock no longer manages it" (no "nothing was sent": through `mapErr`'s in-flight branch the frame may already have gone out). `MarkUpgrading` already ran before the op (`agentupgrade.go:68`, the race guard stays), so the branch calls `r.clearUpgrading(row.Name, until)` like the `ErrNotSent` branch, and neither `Disconnect` nor a second `MarkUpgrading`.
- **What it does not do:** the revoked error does **not** also match `ErrNotSent`. Matching it through `ErrServerDisconnected` would make `Transient` true, and a revoke must never look retryable.
- **Considered and not taken:** security's alternative, an error that carries both identities (revoked and not-sent). The explicit branch is simpler and keeps every revoked error non-transient.

**Unit tests** (`internal/deploy`):
- `TestBoundCallerGoneAfterRevokeIsRevoked`
- `TestBoundCallerInFlightRevokeIsRevoked`: the session closes during a call and the row is revoked.
- `TestBoundCallerGoneAfterReplaceIsDisconnected`: a renewal is never a revoke.
- `TestBoundCallerRegistryErrorStaysDisconnected`: a read error, `ErrNotFound` and a timeout stay a disconnect on **every** path that uses the helper (the pre-check, the in-flight branch and the `hub.ErrRevoked` branch). The test also asserts that the error text appears in no returned message.
- `TestHealthGateEndsAtOnceOnDisconnectedSession` and `TestHealthGateEndsAtOnceOnRevokedSession`: with a 120 s timeout the job ends in under 2 s and is **final, with no retry**, for **both** strategies.
- `TestHealthGateRegistryUnavailableKeepsWaiting`: `hub.ErrRegistryUnavailable`, an `OpError`, `ErrOpTimeout` and `ErrAgentProtocol` each stay one failed check.
- `TestLocalHealthGateUnchanged`
- `TestAgentUpgradeAfterRevokeIsHonest` (pre-check and in-flight cases): the message is the revoked one, the upgrading mark is cleared, `Disconnect` and a second `MarkUpgrading` are not called.
- `TestRevokedErrorsAreNeverTransient`: `Transient` is false for every revoked error the resolver, `boundCaller` and the upgrader can return.
- `TestLockOrder` (`testhooks`) still passes.

**Timing effect** (systems note, A4). With parts 1 and 2:
- only `bg/health:before` and `sf/health:before` in D6 end early, and their outcomes are unchanged;
- D9's revoke ends in **well under 20 s** (the 20 s is the assertion bound);
- no other row changes: the gate was the only place that waited out a dead session.

**Plan 0031 D10 wording** is amended in step 8 to match (D11).

### D4. The shared rig (`remoteRig`)

**Processes and ports.**
- All addresses are reserved with `testbin.ReserveAddrs`.
- The agent's proxy ports are bound to **loopback**. The rig gives `--http-listen 127.0.0.1:P4` and `--https-listen 127.0.0.1:P5` (security's optional note).
- **Pebble and IPv6.** Pebble dials the first AAAA answer (`::1` by default) and does not fall back to IPv4, so an IPv4-only loopback bind would fail validation on a runner with `::1`. The rig therefore starts Pebble's challenge DNS with no AAAA answer. That is a new `testpebble.Opts.NoIPv6` field, which passes `-defaultIPv6 ""` (today passed only when the host has no IPv6). `testpebble` is a test-only package. The bind is not widened.
- **If a freed port is taken** when an agent restarts, the rig retries the start once on newly reserved ports, then fails.

| Process | Command (shape) | Ports |
|---|---|---|
| Pebble and challtestsrv | `testpebble.Start` with `HTTPPort` and `TLSPort` set to the agent's proxy ports | its own 4 |
| Hub | `serverdock server --data H --control-socket … --listen 127.0.0.1:P1 --https-listen 127.0.0.1:P2 --docker-socket /var/run/docker.sock --allow-loopback-registry --app-subnet 10.234.<n>.0/24 --project-pool 10.235.<n>.0/24 --agent-listen 127.0.0.1:P3 --agent-san 127.0.0.1 --acme-directory <pebble> --acme-ca-root <minica>` | P1, P2, P3 |
| Agent (edge) | `serverdock agent enroll --data A --server wss://127.0.0.1:P3/agent/connect --ca-fingerprint FP --enroll-token-file T`, then `serverdock agent --data A --server … --ca-fingerprint FP --docker-socket /var/run/docker.sock --proxy --http-listen 127.0.0.1:P4 --https-listen 127.0.0.1:P5`. `Options.Env`: `SSL_CERT_FILE=<minica>`, `SERVERDOCK_TESTHOOK_ACME_DIRECTORY=<pebble dir>` | P4, P5 |
| Agent (worker) | the same without `--proxy` and without the ACME variable (D8 part A) | none |

**Admin access.** No secret appears in any output.

- **First-run setup through the API**, as `sentinel_test.go` and `bench/drive` do:
  - read `DATA/setup-token`, then call `setup/enroll` and `setup/complete` with a TOTP code from the returned seed;
  - the session is MFA-fresh for 5 minutes;
  - any later Sensitive or SessionOnly call (`servers.add`, `servers.revoke`, `services.delete`) first does `auth/reauth` with a code from a **later** 30-second window (TOTP replay protection).
- **`servers.add {name}` through that session.**
  - The `sde_` token in the response is written to a file opened `O_CREATE|O_EXCL|O_WRONLY` with mode 0600, in the rig's 0700 `ShortDir`, and passed with `--enroll-token-file`.
  - **`serverdock agent enroll` does not delete that file** (only the installer does), so the rig deletes it right after enrollment and asserts it is gone.
  - The token is never passed to `t.Log`, a failure message or a command line.
- **`registries.set {host: <bridge>:5443, allow_private: true}`**, so the hub's own registry check (rule 10) accepts the remote image reference. There is no credential, so `registry_servers` is not involved.
- **Failure messages** for `setup/enroll`, `setup/complete`, `auth/*`, `servers.add` and `hubtest`'s `Reg.Add` print the HTTP status and the **key names** of the response only, never a value.

**The remote image.** A remote agent always refuses a loopback registry (`remote.go:171`). CI therefore starts a second `registry:2` with TLS on the Docker bridge gateway (D10). The tests read its reference from `SD_TEST_REMOTE_APP_IMAGE` (`<bridge>:5443/sd-testapp:1`). The hub's local deploys keep `SD_TEST_APP_IMAGE`.

**Helpers:**
- `waitSynced(name, limit)`: polls `servers.get` until it reports connected and the current session's sync is done. The limit is 60 s, or **120 s after a hub restart**.
- `waitDisconnected(name)`: polls `servers.get` until `connected:false`, 30 s at most.
- `deployState(n)`: reads `deploys` read-only (`status`, `reason_code`, `app_safe`, `stage`), plus the service's attention flags.
- `httpsAnswer(host)`: dials `127.0.0.1:P5` with SNI `host`, trusting only `pebble.IssuanceRoot()`, and returns `app-<hostname>`.
- `loader(host)`: 8 goroutines on keep-alive HTTPS. Each goroutine keeps its own ordered list of (request start time, answer). The loader prints `M10B LOAD requests=… non2xx=… errors=…`.
- `agentInstance()` reads `A/instance`; `hubInstance()` reads `meta.install_id`.
- `twoVersionsWatch()`: the kill -9 suite's watcher, filtered on the agent's instance.

**Clean-up** (`t.Cleanup`), in this order:
1. Write `release-<name>` for every name the test armed, then stop the hub (SIGTERM; SIGKILL after 10 s), so a paused hub never hangs the clean-up.
2. Stop the agents.
3. Remove every container, network and volume carrying the agent's or the hub's `serverdock.instance` label.

**Secrets.** The secrets are the enrollment token, the admin password, the TOTP seed, the session cookie value and the CSRF token. They are kept in memory, or in the 0600 token file until it is deleted.

- **The secret scan** is a `t.Cleanup` registered **before** the log-dump clean-up. It reads the hub's and agents' `Proc.Logs()`, `DATA/proxy-state.json` and the deploy logs. A finding names only which secret and which log.
- **Log dumps** (on failure, as the kill -9 suite does) replace every known secret with `[redacted:<name>]` before printing.

### D5. `TestIntegrationRemoteDeployAndDomain`

**Proves:** the end-to-end remote path:
- enroll;
- create a project on the server and deploy;
- add a domain;
- get its certificate from the remote server itself and serve HTTPS from it;
- a blue-green redeploy under load with zero non-2xx;
- a rollback.

**Steps and assertions:**
1. **Enrollment.** `servers.add`, enroll, start the edge agent, then `waitSynced`. `servers.get` shows:
   - `instance_id` equal to `A/instance`;
   - `app_subnet` inside 10.250.0.0/16;
   - `caps` including `deploy/1` and `proxy/1`.
2. **Create and deploy.** `services.create {project:"rd", name:"web", server:<name>, image_ref: SD_TEST_REMOTE_APP_IMAGE, container_port:8080, deploy:true}`.
   - Deploy 1 succeeds.
   - Its container carries the agent's instance label and is on `serverdock-<agent[:8]>`.
   - The hub's instance has no container for `rd/web`.
3. **The domain.** `domains.add {service:"rd/web", name:"web.rd.test"}`. Within 90 s:
   - HTTPS on P5 answers 2xx with `app-<deploy 1 container>`;
   - the leaf chains to Pebble's issuance root;
   - `http://` on P4 answers a redirect to `https://`.

   **The hub never serves the name.** The hub's Caddy falls back to the panel certificate for an unknown SNI, so a handshake to P2 succeeds; the assertion is not about the handshake. Instead:
   - no certificate the hub presents for SNI `web.rd.test` lists `web.rd.test` or chains to Pebble's issuance root;
   - a request to the hub (P1 and P2) with `Host: web.rd.test` never gets an `app-` body.
4. **Redeploy under load.** Start the loader, then `services.redeploy`. Deploy 2 succeeds. Then:
   - 0 non-2xx and 0 transport errors;
   - **within each loader goroutine**, once an answer came from deploy 2's container, no later request of that goroutine got deploy 1's;
   - deploy 1's container is removed after the drain.
5. **Rollback.** `services.rollback` to deploy 1 (by digest, R-4), under the loader. It succeeds with 0 non-2xx, and the answers come from a new container of the deploy 1 image (the same per-goroutine rule).
6. **Certificate state.** In the domain list, the name is `valid`, with the server named.

**Expected runtime:** about 2 minutes.

### D6. `TestIntegrationAgentKillNineMatrix`

**Proves:** plan 0031 D10 (as amended in D11) when the **agent** dies (SIGKILL) at a stage boundary while the hub goes on:
- each outcome, its reason and `app_safe`;
- what the sync settles after the agent restarts;
- that two versions never serve after the sync;
- that a stop-first service never has two of its versions running at once;
- each row prints `M10B OUTAGE row=<name> ms=<n>`, the time from the SIGKILL to the first 2xx after the restart.

**Setup.** A fresh rig. The hub runs with `Options.Env` `SERVERDOCK_TESTHOOK_ARMED=1` and `SERVERDOCK_TESTHOOK_DIR=<abs dir>`. One edge agent and one remote project `km` with two services:
- `bg` (blue-green) and `sf` (stop-first);
- both use `/cgi-bin/id`, health `tcp`, 1 pass, `timeout_s` 10, `drain_s` 10 (the minimum `services.create` accepts, `services.go:373`) and `stop_grace_s` 2;
- domains `bg.km.test` and `sf.km.test`, issued once;
- deploy 1 of each succeeded and answering.

**Before each row** (its own `t.Run` subtest), check the invariants:
- each service has exactly one running container, and it is the active deploy's;
- no attention flag;
- no `paused-*`, `arm-*` or `release-*` file is left.

If an invariant fails, the test stops (`t.FailNow`): later rows would be meaningless. The matrix also stops after the first failed row.

**Per row:**
1. Arm the stage, then queue `services.redeploy`. Wait for `paused-<stage>` (60 s). Record the containers.
2. SIGKILL the agent, then `waitDisconnected`. Only then write `release-<stage>`.
3. Wait until the deploy is terminal (90 s). **The agent stays down until then**, except in the fast variant.
4. Start the agent again on the same data directory. It applies its saved `proxy-state.json` before it dials. Then `waitSynced`.
5. Assert the row, then the post-sync checks:
   - 50 HTTPS requests all come from one container, the active deploy's;
   - `docker ps` shows only that container running for the service;
   - stop-first: `twoVersionsWatch` saw no moment with two of its deploys running.

**PR rows** (9; `systems` gave the corrected outcomes):

| Row | D10 row | After the job | After the sync |
|---|---|---|---|
| `bg/pull:before` (agent down through the 15 s retry) | disconnect during pull | `failed`, `server_offline`, `app_safe` **unknown** (Q4; the `pickErr` follow-up); no candidate | deploy 1 serves |
| `bg/pull:before-fast` (see below) | the transient retry through a new synced session | attempt 1 `server_disconnected`; attempt 2, about 15 s later, `succeeded` | the new version serves; the old container is removed |
| `bg/switch:before` | after health, before the switch | `failed`, `server_disconnected`, `app_safe` yes; the candidate exists | the sync removes the candidate; the old version serves |
| `bg/health:before` | after `start`, before `switch` | `failed`, `server_disconnected`, `app_safe` yes; the candidate exists; ends **at once** (D3) | the candidate is removed; the old version serves |
| `bg/switch:after` | after the switch's proxy apply; the commit is database-only | **`succeeded`**, with the warning "the previous container could not be stopped" (the switch's routes were confirmed before the kill) | the new version serves; the old one is removed |
| `bg/commit:after` | after `commit` | `succeeded` | the old container is removed; the new version serves |
| `sf/stop_old_first:after` | stop-first gap | `failed`, `server_disconnected`, `app_safe` no; attention `previous_down` | the candidate (if any) is removed before the old version starts; the old version serves |
| `sf/health:before` | stop-first gap | `failed`, `server_disconnected`, `app_safe` no; attention; ends at once (D3) | the candidate is removed, then the old version serves |
| `sf/commit:after` | after `commit` | `succeeded` | the new version serves; nothing old is left |

**The fast variant** (`bg/pull:before-fast`):
1. Arm and pause as usual, then SIGKILL the agent and wait for `waitDisconnected`.
2. **Restart the agent and `waitSynced` while the hub is still paused.**
3. Assert that the sync skipped the service, because the job holds its lock. Its containers are unchanged, and a sync log line says so.
4. Then write `release-pull:before`. The paused attempt fails `server_disconnected` (bound to the old `Seq`), and the runner's retry succeeds on the new synced session.

**"Disconnect during the switch's own `proxy_apply`"** is not reachable at a stage boundary: no pause point is inside the call. It is covered only by the unit test `TestRemoteDisconnectDuringSwitch` (`remote_deploy_test.go:661`). No pause point is added for it.

**The audit.** Before reusing `killRig.checkAudit`, the implementer reads how a retried job records its `jobs.run_deploy` intents (one per attempt or one per job) and pins that number per row:
- each intent has exactly one outcome row, with actor `user` and executor `system`;
- the last outcome is `ok` for `succeeded` and `error` for `failed`;
- the fast variant has the number of intents the code records for two attempts.

**The full matrix (`SD_M10B_FULL=1`, its own CI job, D10).**
- **Rows:** the union of `blueGreenKillStages`, `stopFirstKillStages`, the PR rows, and any pause point added later. Today that is 11 blue-green rows (the 9 stages, plus `switch:after` and the fast variant) and 12 stop-first rows (the 11 stages, plus `stop_old_first:after`): **23 rows**.
- **Where the stage-to-row table lives:** in the test. Each row's expected outcome is derived from its D10 row.
- **The row count.** The test prints `M10B MATRIX rows=<n> passed=<n>`: 9 in the PR run, 23 with `SD_M10B_FULL=1`. The CI check (D10) requires the exact number for its job, so the full job cannot pass on the 9 PR rows.
- **`TestM10bMatrixCoversEveryPausePoint`** (untagged, `cmd/serverdock`):
  - **What it reads:** every `pausePoint("…")` name in `internal/deploy/*.go` (non-test files). Today they are in `rundeploy.go:441–473` and `switch.go:84–96` and `539–572`.
  - **What it checks:** for each (strategy, name) pair, the name has a matrix row **or** an entry in an explicit exclusion list that gives the reason.
  - **A new name** with neither fails the test.
  - **The test also checks that the matrix table has exactly the 23 rows above**, so the table and the count stay in step.

  The exclusion list, as of today. Each "same state as" reason means no op runs between the two points. Where a reason depends on that, the implementer checks it against the code and, if it is wrong, adds a row instead.

  | Strategy | Name | Reason |
  |---|---|---|
  | both | `pull:after` | the same state as `check:before` (`rundeploy.go:445–446`, adjacent) |
  | both | `check:after` | the same state as the next point (`maintenance:before` for stop-first, `start:before` for blue-green); no op between them |
  | stop-first | `maintenance:after` | the same state as `stop_old_first:before` (`rundeploy.go:456–457`, adjacent) |
  | blue-green | `start:after` | the same state as `health:before` (`rundeploy.go:468–469`, adjacent). Stop-first has its own `start:after` row |
  | both | `health:after` | the same state as `switch:before` (nothing between `rundeploy.go:473` and `switch.go:84`) |
  | stop-first | `switch:after` | the same database-only commit path as `bg/switch:after`; the stop-first gap is covered by its own rows |
  | both | `drain:after` | the same state as `stop_old:before` (`switch.go:555–558`) |
  | both | `stop_old:after` | after the job's last op: only the job's end and the post-job resync remain, which D5 covers |
  | blue-green | `maintenance:*`, `stop_old_first:*` | not reached by blue-green |
  | stop-first | `drain:before` | not reached by stop-first (as in `stopFirstKillStages`). If the code reaches it, the test fails and a row is added |

**Expected runtime** (with `drain_s` 10):
- set-up about 60 s;
- rows:
  - about 25 s for most;
  - about 30 s for `bg/pull:before` (the retry);
  - about 33 s for each row that ends `succeeded` and drains for 10 s: `bg/switch:after`, `bg/commit:after` and `sf/commit:after`, about 8 s more than before;
  - about 43 s for the fast variant, which also drains;
- **PR: about 5.5 minutes. Full matrix: about 13 minutes.**

### D7. `TestIntegrationRemoteServesWithoutHub`

**Proves:** D7 and the "hub down" row of D10:
- an agent that restarts while the hub is down serves its saved routes with its stored certificate and no new issuance;
- when the hub comes back, the sync changes nothing.

**Setup:** a fresh rig; a remote blue-green service `nh/web`; deploy 1 succeeded; the domain `web.nh.test` issued.

**Steps:**
1. **Record:**
   - the serving container's id and `StartedAt`;
   - the leaf's serial;
   - `pebble.Issued()`;
   - `proxy-state.json`: it exists, its mode is 0600, and it has `"v":1`.
2. **Stop the hub** (SIGTERM).
3. **SIGKILL the agent and start it again.**
   - Within 15 s, HTTPS answers 2xx from the same container, with the same leaf serial and no change in `pebble.Issued()`. Print `M10B OUTAGE row=nohub ms=<n>`.
   - 20 s later, the agent is still running.
4. **Start the loader, then the hub.** Wait for `waitSynced` (120 s).
5. **Assert:**
   - 0 non-2xx and 0 errors;
   - the same container is serving, with the same `StartedAt`;
   - the agent instance's container, network and volume lists are equal before and after;
   - no new deploy row;
   - no attention entry.

**Expected runtime:** about 90 s.

### D8. `TestIntegrationTwoInstancesOnOneHost`

**Part A: a local install and a worker agent under the same hub.**

*Setup:* a fresh rig and one worker agent, started with `GODEBUG=gctrace=1`.
- Local service `loc/web`: `SD_TEST_APP_IMAGE`, a public port, a named volume `data`.
- Remote service `rem/web`: `SD_TEST_REMOTE_APP_IMAGE`, a named volume `data`.
- Deploy 1 of each has succeeded.

*Assertions:*
1. **Labels and names.**
   - Every object carries its own install's `serverdock.instance`.
   - The app networks and project networks have distinct names and non-overlapping subnets.
   - The volumes are `sd-<hub[:8]>-s<id>-data` and `sd-<agent[:8]>-s<id>-data`.
2. **`servers.sync` (Check now) leaves the local container alone:** same id, same `StartedAt`, still running.
3. **A hub restart (the local resync and the boot pass) leaves the remote container alone**, and the server syncs again (`waitSynced`, 120 s).
4. **A redeploy of each service leaves the other's container untouched.**
5. **Each service's logs (`follow:false`) hold only its own** `sd-testapp ready <id>` line.
6. **`services.delete rem/web`** with `delete_volumes:true` (after a reauth) removes only the agent's container, volume and project network. Every local object stays.
7. **The agent's live heap.**
   - At least one `gctrace` line must be seen, or the test fails ("no GC line: the heap was not measured").
   - The **third** (live heap) field of the `A->B->C MB` triple is parsed.
   - The test reports `M10B AGENTHEAP live_max_mb=<n>` and **fails at 16 MiB or more** (80% of the worker's 20 MiB `GOMEMLIMIT`, Q7).

**Part B: a hostile hub on the same daemon.**

*Setup:*
- An in-process `hubtest.New` hub. `e.Reg.Add` issues a token, which goes to a 0600 `O_EXCL` file.
- A second real agent binary enrolls against `e.URL`/`e.FP` and connects. It has its own data directory and so its own instance id. It runs **with `--proxy` on loopback ports**, so `proxy_apply` reaches its target checks. Its environment has every `SERVERDOCK_TESTHOOK_*` variable removed.
- The test calls ops directly with `Session.Call`.

**Every request is otherwise valid, so it can fail only on its target check:**
- The hostile hub first pulls `SD_TEST_REMOTE_APP_IMAGE` with `allow_private:true` and uses the returned `image_id`.
- Requests use its own network, a free own address, and correct shapes.
- Each refusal asserts the error **code** and the words that identify the check.
- **A positive control per op family** runs the same op against the hostile agent's own objects and must succeed: create, start, inspect, logs and remove of an own container; ensure, inspect and remove of an own project network; ensure and remove of an own volume; a health check of an own container; and a `proxy_apply` with an own upstream.

Targets are part A's local objects (and, where marked, part A agent's):

| Call | Target | Expected (code / words) |
|---|---|---|
| `container_list` | | only own containers |
| `container_inspect`, `container_stop`, `container_restart`, `container_remove` | the local container's id; then part A agent's | refused, not owned; the containers are unchanged (`StartedAt`) |
| `container_start` | a stopped container labelled with the hub's instance (the test makes one with `docker create --label serverdock.instance=<hub>`, a stand-in for a stopped local container) | refused, not owned; still stopped |
| `logs` | the local container by id, and by name | `refused_unowned`; no bytes |
| `container_create` | named like the local container | conflict, "a container ServerDock does not own uses this name"; the local container is untouched |
| `container_create` | mounting the volume `sd-<hub[:8]>-s<id>-data` | refused by `checkVolumeMounts` (`handlers.go:597`) |
| `container_create` | `NetworkMode` = the hub's app network | refused, not the own app network |
| `container_create` | the hub's project network as the second endpoint | refused by `checkProjectEndpoint` (`handlers.go:567`) |
| `network_ensure`, `network_inspect`, `network_remove`, `project_network_ensure` | the hub's networks, or names built from the hub's instance | refused; the networks exist |
| `volume_ensure`, `volume_remove` | `sd-<hub[:8]>-s<id>-data` | refused; the volume exists |
| `health_check` | the local container's `ip:8080`; the hub's published port on the bridge gateway; `169.254.169.254:80` | refused (not an own running container) |
| `image_pull` | `127.0.0.1:5000/sd-testapp:1`, also with `allow_private:true` | refused, loopback |
| `proxy_apply` | ACME directory = the Pebble URL | refused, the Let's Encrypt-only words. This proves the ACME hook is inert without its variable |
| `proxy_apply` | `ca_root_file` set; `issuer` set; a `panel` domain; an upstream = the local container's IP | each refused with its own words |
| `backup_run`, `backup_verify`, `backup_restore`, `container_ports`, `events`, `docker_remove_foreign` | the local container; `docker_remove_foreign` with the hostile agent's own instance id | refused **by the hub's scope check** (`ErrLocalOnly`) before reaching the agent. Then: the local container's `ExecIDs` are empty, nothing was removed, and the local objects are unchanged. The agent side is proven by unit tests (below) |

**The local-only ops (Q8, accepted in round 2: no third hook).** `hubtest` uses the real hub, whose `openStream` refuses these ops before any byte reaches the agent. The proof is split in two:
- **Part B proves** that the hub refuses them and that **nothing changed on the daemon**: no exec IDs, no object removed, and no change in the local objects' state.
- **The agent side is proven by unit tests:** `TestEnrolledAllowlistPinned`, plus a new untagged test in `internal/agent`, `TestEnrolledAgentRefusesLocalOnlyFrames`:
  - It builds `Config{Mode: ModeEnrolled, Ops: <a counting handler for every name in Specs()>}`, with no specs override, through `pipeAgent`/`roundTrip`.
  - It sends v1 frames for `backup_run`, `backup_verify`, `backup_restore`, `container_ports`, `events`, and the real `OpDockerRemove` name.
  - Each is refused as unknown, and the handler count stays 0.
  - **Positive control:** `container_list` is served (count 1).

The earlier claim that "no event was delivered" is dropped: the hub refuses `events` before any event stream exists, so there is nothing to observe.

`docs/security-evidence.md` (step 8) states the same split.

**Expected runtime:** about 3 minutes (part B grew).

### D9. `TestIntegrationRevokeStopsTheNextOp`

**Proves:** the "revoke during a deploy" row of D10, with the D3 fix:
- the deploy ends `server_revoked` at once, including from inside a health gate;
- nothing more is sent;
- the app keeps serving from that server;
- the agent keeps running and is not let back in.

**Setup:**
- a fresh rig; a remote blue-green service `rv/web`; deploy 1 succeeded (health `tcp`); the domain `web.rv.test` issued;
- then its health is set to `http`, path `/cgi-bin/peer?name=nosuch` (always 502), timeout 120 s.

**Steps:**
1. Queue `services.redeploy` (deploy 2). Wait until its stage is `health` and the candidate is running.
2. Start the loader. Note the position in the hub's log. Reauth, then call `servers.revoke`; it answers `disconnected: true`.
3. **Within 20 s,** deploy 2 is `failed`, `server_revoked`, `app_safe` yes, and its job is `failed`. Without D3 this would take up to 120 s.
4. **Nothing more was sent:**
   - the candidate container still exists;
   - deploy 1's container is running with the same `StartedAt`;
   - `proxy-state.json` is byte-identical to its earlier copy.
5. **Still serving:**
   - the loader saw 0 non-2xx over 30 s, all from deploy 1's container;
   - the agent process is running;
   - its log has the "refused this server's certificate" line, at most twice in 30 s (no tight loop);
   - **the hub logged no "agent connected" line for this server after the noted position**.
6. **Honest state:**
   - `servers.list` shows `revoked`;
   - `services.get` shows `rv/web` `unknown` (a revoke drops the hub's memory of the server, the last known state included);
   - `services.deploy` answers 409 with the revoked reason.

**Expected runtime:** about 70 s.

### D10. CI

**In the `integration` job,** before the Docker-restart step (which stays last), four new steps.

1. **"start a TLS registry on the Docker bridge for the remote-agent tests"** (`set -euo pipefail`, no `set -x`):
   - read the bridge gateway from `docker network inspect bridge`;
   - make the key directory with `mktemp -d "$RUNNER_TEMP/m10b-ca.XXXXXX"` and `chmod 0700`;
   - make a throwaway CA and a leaf for `IP:<gateway>` with `openssl`, then **delete the CA key** right after signing;
   - `sudo install -D -m 0644` only `ca.crt` into `/etc/docker/certs.d/<gateway>:5443/`;
   - run the same digest-pinned `registry:2` with `REGISTRY_HTTP_TLS_CERTIFICATE` and `REGISTRY_HTTP_TLS_KEY` on `-p <gateway>:5443:5000`;
   - push the test app;
   - export `SD_TEST_REMOTE_APP_IMAGE`.

   No key or certificate content is printed, and nothing from that directory is uploaded.
2. **"Pebble for the remote-agent tests":** the `pebble` job's extract lines with the same digest pins. They export `PEBBLE_CERTS`, `PEBBLE_BIN` and `CHALLTESTSRV_BIN`.
3. **"the M10b remote integration tests (plan 0036)":**
   ```
   go test -race -tags integration -count=1 -timeout 25m -v \
     -run '^TestIntegration(RemoteDeployAndDomain|AgentKillNineMatrix|RemoteServesWithoutHub|TwoInstancesOnOneHost|RevokeStopsTheNextOp)$' \
     ./cmd/serverdock 2>&1 | grep -v '^{' | tee m10b.log
   exit "${PIPESTATUS[0]}"
   ```
   The env sets `SD_M10B_REQUIRED=1`, `SD_PEBBLE_REQUIRED=1`, `PEBBLE_VA_NOSLEEP=1` and `PEBBLE_WFE_NONCEREJECT=0`. It sets no `SERVERDOCK_TESTHOOK_*` variable.
4. **"the five M10b tests passed (not skipped)"** (`if: always()`):
   - fail if any of the five `--- PASS: <name> ` lines is missing;
   - fail if **any** `--- SKIP` or `--- FAIL` line appears;
   - fail unless the log has exactly `M10B MATRIX rows=9 passed=9`, and exactly 9 `--- PASS: TestIntegrationAgentKillNineMatrix/` row lines;
   - write the PASS lines and every `M10B` line to `$GITHUB_STEP_SUMMARY`;
   - upload **only** `m10b.log` (14 days).

**The integration job's timeout** goes from 35 to 50 minutes.

**The full matrix,** a new job `integration-m10b-full`:
- Runs only on `schedule` and `workflow_dispatch`. Its `if:` uses the same `changes` outputs as `integration`, and `needs: [changes]`.
- `timeout-minutes: 30`; `go test -timeout 20m`.
- The same registry and Pebble steps as `integration`.
- Runs `-run '^TestIntegrationAgentKillNineMatrix$'` with `SD_M10B_FULL=1`, `SD_M10B_REQUIRED=1` and `SD_PEBBLE_REQUIRED=1`.
- The same PASS/SKIP/FAIL check for that one name, plus **exactly `M10B MATRIX rows=23 passed=23` and 23 row PASS lines**. It cannot pass on the 9 PR rows.
- Not a required check: it does not run on PRs.

**`integration-rc`** gets the four PR steps, as its "KEEP IN STEP" comment requires. Its timeout goes from 40 to 55 minutes, and it stays `continue-on-error`.

**`TestM10bSuiteIsListedInCI`** (untagged, `cmd/serverdock`) reads `ci.yml` and checks that:
- the `integration` job runs the five names with `-v`, sets `SD_M10B_REQUIRED` and `SD_PEBBLE_REQUIRED`, and has the PASS check, including the SKIP and FAIL rules;
- the M10b step comes before the Docker-restart step;
- `integration-m10b-full` exists, is limited to `schedule`/`workflow_dispatch`, sets `SD_M10B_FULL=1`, `SD_M10B_REQUIRED` and `SD_PEBBLE_REQUIRED`, and has the PASS, SKIP and FAIL check;
- the row counts are pinned: 9 in `integration` and 23 in `integration-m10b-full`, and the 23 matches the matrix table's size (shared with `TestM10bMatrixCoversEveryPausePoint`);
- the Pebble and registry images are digest-pinned;
- **no `SERVERDOCK_TESTHOOK_` string appears anywhere in `ci.yml`**.

**When it runs:** `integration` runs when the `changes` job outputs both `bench == 'true'` and `go == 'true'`. That covers Go, module, workflow and bench changes, pushes to main that include them, the nightly schedule, `workflow_dispatch` and the `ci:full` label. A docs-only or site-only increment skips it, and the last code change's result stands for that commit range. A blocker row is therefore closed by the run URL of a commit where the job actually ran.

**Closing the blockers:**
- A blocker row of plan 0031 closes only with a green, non-skipped run whose summary shows the five PASS lines, with its URL written there.
- **v0.1.1 also needs one green `integration-m10b-full` run on the rc tag:** `workflow_dispatch` with the ref set to the rc **tag** (`v0.1.1-rc.N`), with 23 rows passed. The release checklist says so (step 8).

### D11. Amendments to plan 0031 D10 and the guide (step 8)

- **The pull/check row:** if the agent is still down when the 15 s retry runs, the deploy fails `server_offline` with `app_safe` unknown. If the agent is back and synced, the retry runs on the new session.
- **The switch row:** at a stage boundary after the switch's proxy apply, the deploy commits and succeeds with a warning that the previous container could not be stopped. A failure **inside** the switch's own `proxy_apply` is the row as written (`TestRemoteDisconnectDuringSwitch`).
- **The revoke row:** the deploy ends `server_revoked` at once, including in a health gate (D3).
- **New line (maintainer):** "An agent crash also stops that server's proxy. Nothing serves until the agent restarts; then it serves its saved routes until the sync. Only a crash inside the switch's own `proxy_apply` can leave a saved, uncommitted candidate serving."
- **The follow-up:** set `app_safe` explicitly on the `pickErr` path.
- **`docs/guides/add-a-server.md`** (Q3): a host that runs its own ServerDock and is also enrolled under another hub can hit a container-name collision. The deploy then fails safely with "a container ServerDock does not own uses this name". Rename the project, or don't mix the two on one host.
- **`docs/security.md` row 161:** the hook variables `SERVERDOCK_TESTHOOK_ARMED` and `SERVERDOCK_TESTHOOK_ACME_DIRECTORY`, the files `hooks_on.go` and `acmehook_on.go`, and the release gate extended to the agent binary and the `SERVERDOCK_TESTHOOK` string.

## Footprint budget

| What | Impact |
|---|---|
| Idle RAM / CPU, hub and agent | **None.** The revoke fix (D3) adds one registry read, and only when a bound session is already gone. The health gate ends sooner |
| Release binaries | **None.** The hooks are `testhooks`-only files. Their absence is proved by the `go list` file-set tests and the extended release gate (D2 item 3), not by the size check. D3 adds a few lines (bytes) |
| Dependencies | None new |
| CI per Go PR (`integration`) | About **+13.5 minutes**: D5 2 min, D6 5.5 min, D7 1.5 min, D8 3 min, D9 1.2 min, and about 1 min of set-up. The job goes from about 25 to about 38 minutes (estimate). The workflow's wall time is still set by `e2e-ui` (about 45 minutes) |
| CI nightly | `integration-m10b-full`: about 16 minutes (13 for the matrix, plus set-up), in parallel |
| `integration-rc` | The same as `integration`, where it runs |

Measured numbers go into "As built" after the first green runs.

## Security notes

**Product change (D3).**
- After a revoke, a deploy now stops at once instead of waiting out its gate. Nothing more is sent to a revoked server, which is safer.
- A replaced certificate is still never reported as revoked (D-H).
- A registry read error, including not-found and a timeout, never claims a revoke, on every path (one helper, D3).
- A read error is logged with the server name only; its text never reaches a user-facing message.
- A revoked error is never transient, and the agent upgrade says "the server is revoked; ServerDock no longer manages it" and clears its upgrading mark.

**The test hooks (D2).**
- They are `testhooks`-only, with the conditions of Review round 1, items S1, S2, S5 and S8.
- The release gate covers both shipped binaries and the `SERVERDOCK_TESTHOOK` string.
- The hook variables reach only the child that needs them.

**Secrets in tests:**
- the 0600 `O_EXCL` token file, deleted right after enrollment and asserted gone;
- no secret on a command line or in `t.Log`;
- failure messages show only the status and key names;
- the secret scan runs over the logs, the saved state and the deploy logs;
- log dumps are redacted.

**CI:** no secret is used. The throwaway CA key lives in a 0700 directory and is deleted after signing. Only `ca.crt` goes under `certs.d`. Images are digest-pinned. Every `${{ }}` reaches `run:` through `env:`. Only `m10b.log` is uploaded.

**Strengthened:** D8 part B tests the hostile-hub rules against a real daemon with a real foreign install, including mounts, network joins, the ACME rules and metadata targets.

## Steps

Batched for one combined review. If the implementer has no Docker, the integration tests run first in the combined PR's CI. No step claims a pass that has not run.

1. **Test hooks and the release gate (D2).** The armed pause; the ACME hook on/off files; their tests; the extended `TestDefaultBuildHasNoTestHooks` and `TestACMEHookFileSet`; `release.yml` for both binaries plus `TestReleaseWorkflows…`. Verify a release-flags build of both binaries against the needles. Test: `go test ./internal/deploy ./internal/agentops ./internal/release` with and without `-tags testhooks`; actionlint.
   Also:
   - `TestEnrolledAgentRefusesLocalOnlyFrames` (`internal/agent`, untagged; Q8);
   - `TestShippedBinariesImportNoTestSupport` (untagged, `cmd/serverdock`): `go list -deps ./cmd/serverdock ./cmd/serverdock-agent` contains neither `internal/testbin` nor `internal/testpebble`. If `go list` is unavailable it skips, as `TestDefaultBuildHasNoTestHooks` does.
2. **The revoke fix (D3):** the one registry helper in the pre-check and both `mapErr` branches; the narrow, non-retried end of the health gate; the upgrader's revoked branch; the eleven unit tests of D3. Test: `go test -race ./internal/deploy` and `go test -race -tags testhooks ./internal/deploy`.
3. **CI wiring (D10).** The registry and Pebble steps, the M10b step and its check, `integration-m10b-full`, the `integration-rc` mirror, the timeouts, `TestM10bSuiteIsListedInCI` and `TestM10bMatrixCoversEveryPausePoint`. The PASS check fails until all five tests exist; that is intended. Test: those two tests; actionlint.
4. **The rig, `adminsession_test.go` and D5.**
5. **D7 and D9.**
6. **D8**, parts A and B, and the heap gate.
7. **D6:** the PR rows, the fast variant, the full-matrix table, and the audit pinning.
8. **Docs, after green runs:**
   - plan 0031: the D10 amendments of D11, the five rows pointing here with run URLs, and the `pickErr` follow-up;
   - `docs/guides/add-a-server.md` (Q3);
   - `docs/security.md` row 161;
   - `docs/security-evidence.md`: the M10b rows. For the local-only ops: part B proves the hub refuses them and that nothing changed on the daemon; `TestEnrolledAllowlistPinned` and `TestEnrolledAgentRefusesLocalOnlyFrames` prove the agent side;
   - `docs/research/05`: the agent heap;
   - **`RELEASING.md` checklist:** "dispatch `integration-m10b-full` on the rc tag ref (`v0.1.1-rc.N`); it must be green with `M10B MATRIX rows=23 passed=23`; write its run URL";
   - this plan's "As built".

For steps 4 to 7, the test on a Docker host is `SD_M10B_REQUIRED=1 SD_PEBBLE_REQUIRED=1 go test -tags integration -v -run '^<name>$' ./cmd/serverdock`, with the registry and Pebble set up as in D10.

## Test plan

- **Unit (every PR):** `TestACMEHookIgnoredWithoutTag`, `TestACMEHookFileSet`, `TestDefaultBuildHasNoTestHooks` (extended), the D3 tests, `TestEnrolledAgentRefusesLocalOnlyFrames`, `TestShippedBinariesImportNoTestSupport`, `TestM10bSuiteIsListedInCI`, `TestM10bMatrixCoversEveryPausePoint` and the release-workflow tests.
- **Tagged unit (the `testhooks` step):** the armed-pause tests and `TestACMEHookOnlyLoopbackExactURL`. `./internal/agentops` is added to that step's package list.
- **Integration (`integration`):** the five tests, checked by name, with no SKIP or FAIL.
- **Full matrix:** `integration-m10b-full`, nightly and on demand; one green run on the rc tag ref.
- **Regression:** the hub kill -9 suite, `TestDaemonRestartKeepsRoutesCorrect` and the M3a/M3b local deploy suites, which cover the health gate. The armed pause is off without its variable.
- **Manual on 1 GB VPSes:** plan 0031's list, unchanged and still required. These tests cover:
  - item 3, in CI with Pebble;
  - item 4 (D6);
  - item 5 in part (D7 restarts the agent, not the machine);
  - item 6 (D9).

  They do not cover NAT, real Let's Encrypt, a reboot or the 1 GB numbers.

## Reviews required

| Review | Why |
|---|---|
| `reviewer` | The revised plan; the combined diff |
| `security` | Confirm round 2: the D3 helper and the upgrader branch; the Q8 split; the release gate |
| `systems` | D3 as revised (the helper on all three paths, including the switched `hub.ErrRevoked` branch; the non-retried gate end); the exclusion list; D6 timing with `drain_s` 10 |
| `footprint` | Short: no shipped change except D3's bytes; the heap gate; CI minutes |
| `accessibility` | Not required: no UI change |

## Open questions

None open.
- Q1 (option A), Q2, Q3, Q4, Q5, Q6 and Q7 were resolved in round 1.
- Q8 was resolved in round 2: no third hook. The hub-side refusal plus `TestEnrolledAgentRefusesLocalOnlyFrames` is enough (D8).

**For `systems` to confirm:** D3 switches `mapErr`'s `hub.ErrRevoked` branch to the helper, so a failed read there becomes a disconnect instead of a revoke. No reason to keep the old behaviour was found.

## Review round 3

| # | From | Change | Where |
|---|---|---|---|
| C1 | reviewer, security | The upgrader's revoked branch clears the upgrading mark (`clearUpgrading`), since `MarkUpgrading` already ran; no `Disconnect`, no second mark | D3 part 3, its test |
| C2 | reviewer, security | The revoked message drops "nothing was sent" (false for an in-flight revoke): "the server is revoked; ServerDock no longer manages it". The test covers the pre-check and in-flight paths | D3 part 3, its test |
| C3 | security (recommended) | `mapErr`'s `hub.ErrRevoked` branch answers `ErrNotSent` when not revoked: the hub refused before sending | D3, `hub.ErrRevoked` branch |
| — | reviewer (systems) | Keeping the switched `hub.ErrRevoked` branch is confirmed correct (closes a renewal-reported-as-revoke hole). Follow-up, not here: `hub.ErrRegistryUnavailable` on the upgrade call is also read as "sent" | — |

## Review round 2 (2026-12-17)

Security approved with 5 changes; the reviewer asked for 6. All are applied.

| # | From | Item | Applied |
|---|---|---|---|
| A1 | security, reviewer | One registry helper. It answers revoked only when `gerr == nil && row.State != StateEnrolled`, and any read error is a disconnect. The read is bounded at 2 s (`WithoutCancel`, like `recheckTimeout`). The error text is never shown to a user: WARN with the name only. It is used in the `gone()` pre-check, `mapErr`'s in-flight `gone()` branch and its `hub.ErrRevoked` branch. Tests: `TestBoundCallerInFlightRevokeIsRevoked`, and `TestBoundCallerRegistryErrorStaysDisconnected` on every path | D3 part 1. The `hub.ErrRevoked` branch is switched; no reason to keep the old behaviour was found (stated for `systems`) |
| A2 | security, reviewer | Narrow early end: only a `*ServerError` that is `ErrServerRevoked` or `ErrServerDisconnected`; the separate `ErrNotSent` condition is gone. Never on `OpError`, `ErrRegistryUnavailable`, `ErrOpTimeout` or `ErrAgentProtocol`. `f.retry = false`. Tests: the job is final with no retry, both strategies; `TestHealthGateRegistryUnavailableKeepsWaiting` | D3 part 2 |
| A3 | security | The agent upgrade refuses "the server is revoked; nothing was sent" before the not-`OpError` branch, with no `Disconnect` or `MarkUpgrading`. The revoked error does not match `ErrNotSent`. Tests: `TestAgentUpgradeAfterRevokeSaysNothingSent`, `TestRevokedErrorsAreNeverTransient`. The dual-identity error alternative was considered and not taken | D3 part 3 |
| A4 | systems note | Only the two `health:before` rows end early, with unchanged outcomes; D9 ends well under 20 s | D3 "Timing effect" |
| Q8 | security | Accepted, no third hook. A new untagged `internal/agent` test sends local-only v1 frames to `ModeEnrolled` with counting handlers: all refused as unknown, count 0; `container_list` served. Part B and `security-evidence.md` state the split. "No event delivered" dropped. Optional deps test added | D8 part B, step 1 (`TestEnrolledAgentRefusesLocalOnlyFrames`, `TestShippedBinariesImportNoTestSupport`), step 8 |
| B1 | reviewer | `TestM10bMatrixCoversEveryPausePoint` gets an explicit exclusion list with a reason per name. A new name still fails. The 23 rows are kept in step | D6: the exclusion table (`pull:after`, `check:after`, `maintenance:after`, `start:after` (bg), `health:after`, `switch:after` (sf), `drain:after`, `stop_old:after`, the strategy-inapplicable names); the test pins the table's 23 rows |
| B2 | reviewer | `drain_s` 10, not 2 (`services.go:373`); recompute | D6 set-up and runtime (PR about 5.5 min, full about 13 min); footprint |
| B3 | reviewer | The full job cannot pass on 9 rows: the check counts `M10B MATRIX rows=N passed=N` and row PASS lines (9 in `integration`, 23 in `integration-m10b-full`). The listing test pins the full job's check and its `SD_M10B_REQUIRED`/`SD_PEBBLE_REQUIRED` | D6, D10 |
| N1 | reviewer | D5 uses `image_ref` | D5 step 2 |
| N2 | reviewer | D10's "when it runs" wording: `bench && go`; docs-only increments skip it | D10 |
| N3 | reviewer | `RELEASING.md`: dispatch the full job on the rc **tag** ref | D10, step 8, Goal |

## Review round 1 (2026-12-17)

| # | From | Item | Applied |
|---|---|---|---|
| M1 | maintainer | Revoke product fix in scope: `boundCaller` checks the registry when gone; the health gate ends at once on a disconnected or revoked session; D7 within 20 s; amend D10; `pickErr` `app_safe` as a follow-up | D3 (new), D9 step 3, D11, step 2, out of scope |
| M2 | maintainer (Q3) | Accept the name collision; document it in the guide | D11, step 8 |
| M3 | maintainer (Q4) | Agent-down pull row: exactly `server_offline`, `app_safe` unknown; fix D10's text | D6 table, D11 |
| M4 | maintainer (Q5) | 8 rows per PR; full matrix in its own scheduled/dispatch job; one green run on the rc commit; the nightly set is a union; fix the "20" | D6 (23 rows, `TestM10bMatrixCoversEveryPausePoint`), D10 `integration-m10b-full`, step 8 `RELEASING.md`. The PR has 9 rows, because systems added `bg/switch:before` |
| M5 | maintainer (Q6) | The crash sentence in D10; an OUTAGE line per row | D11, D6, D7 |
| M6 | maintainer (Q7) | The heap gate fails at ≥ 16 MiB; at least one `gctrace` line; parse the live (third) field | D8 part A item 7 |
| Y1 | systems, reviewer | Corrected D6 rows; the fast variant (sync while paused, sync skips the locked service, then release); `switch:after` succeeds with a warning; the `bg/switch:before` row; the in-switch case covered by `TestRemoteDisconnectDuringSwitch` only | D6 |
| Y2 | systems | Recheck timings after the revoke fix | D3 "Timing effect", D6 runtime |
| Y3 | systems | `timeout_s` about 10 for `km/bg` and `km/sf`; recompute runtimes | D6 set-up, runtime |
| Y4 | systems | `waitDisconnected` before the release; `waitSynced` 120 s after a hub restart | D4 helpers, D6 step 2, D7, D8 |
| Y5 | systems | `t.Run` per row; invariants before each; stop after the first failure; clean-up releases every armed name before stopping the hub; a fresh rig per test | D1, D4 clean-up, D6 |
| Y6 | systems | Check the audit per retry attempt before reusing `checkAudit` | D6 "The audit" |
| R1 | reviewer | Hub Caddy `default_sni` = panel: don't assert the handshake fails | D5 step 3 |
| R2 | reviewer | "Never back" per goroutine, not by completion order | D4 loader, D5 steps 4–5 |
| R3 | reviewer | The CI check also fails on any SKIP or FAIL; the listing test requires it | D1, D10 |
| R4 | reviewer | `agent enroll` does not delete the token file | D4 (the rig deletes it and asserts) |
| R5 | reviewer | Make the "agent connected" assertion concrete or drop it | Moved to D9 step 5: no such line after the revoke |
| R6 | reviewer | Retry the bind once if a freed port is taken | D4 |
| S1 | security | Release gate for `serverdock-agent-linux-*` (no `-tags=`), the `SERVERDOCK_TESTHOOK` needle for both binaries, `_off` files without the string; correct the size-check claim | D2 item 3, footprint |
| S2 | security | Hook variables only via `Options.Env`; part B strips them; `ci.yml` never sets them (tested) | D1, D8 part B, D10 |
| S3 | security | Part B additions: volume mount, network joins, `backup_*`, `container_start`, `container_ports`, `docker_remove_foreign`, `events`, `proxy_apply` refusals, health to the published port and metadata | D8 table. **Partly applied:** the local-only ops are refused by the hub before they reach the agent (see "Could not apply", Q8) |
| S4 | security | Requests fail only on their target; pull with `allow_private` first; code and words; a positive control per family | D8 part B |
| S5 | security | The Q2 hook details (`os.Remove` claim, absolute dir, `filepath.Join`, ARMED over PAUSE, the default-build test) | D2 item 1 |
| S6 | security | Secret-safe failure messages; the scan cleanup order; redacted dumps; `O_EXCL` 0600 | D4 |
| S7 | security | The CI CA: 0700 temp dir, delete the CA key, print no keys, no `set -x`, upload only `m10b.log`, only `ca.crt` in `certs.d` | D10 step 1 |
| S8 | security | The Q1 hook: loopback `https` only, else ignore and warn; a WARN at start; the file-set test; `security.md:161` | D2 item 2, D11 |
| S9 | security (optional) | Bind the test agent's proxy to loopback | D4 (applied) |

**Not applied as written in round 1:** S3, for the local-only ops only (Q8). Resolved in round 2: no third hook, and a unit test proves the agent side.

## As built (implementer, steps 1 to 8)

No integration test could be run where this was written (no Docker, macOS). Everything below compiles and vets for Linux (`-tags integration` and `-tags testhooks`); the tests run first in this PR's CI. No number is claimed here. The deviations, each the smallest faithful choice:

1. **The CI check is a script**, `.github/scripts/m10b-check.sh`, called from `integration`, `integration-rc` and `integration-m10b-full`, instead of inline YAML. `TestM10bSuiteIsListedInCI` reads both `ci.yml` and the script.
2. **Agent restart reuses the same ports** (a busy port is retried up to 5 times, 1 s apart), not newly reserved ones: Pebble's HTTP and TLS validation ports are fixed when it starts.
3. **`mapErr` keeps `ErrAgentProtocol` and `ErrOpTimeout` raw** (an existing guard). A session that closes mid-call surfaces as a protocol error ("stream ended without a result"), so an in-flight revoke is classified on the next call (the pre-check) or through a transport-style error. The unit tests say so; D9 still ends in under 20 s through the next probe.
4. **`armMu`**: a process mutex around the arm-file claim in `armedPause`. On Linux `os.Remove` is atomic; on macOS (APFS) two concurrent removes of one file can both succeed.
5. **`ResolverConfig.Log`** was added (wired in `server.go`) for the WARN of a registry read error, and `revokedReadTimeout` is a variable so tests can shorten it.
6. **The matrix table lives in the untagged `m10b_matrix_test.go`.** The non-PR rows are checked by outcome class, not pinned to a reason or `app_safe`. Subtests are named `bg-<name>` and `sf-<name>` (the plan's bare names collide between the two strategies).
7. **D5's "domain list shows the server" check** uses `services.get.server` plus the domain's `state == "not_public"` (Pebble's root is a test CA), because `domains.list` items carry no server field.
8. **`waitSynced`** is `servers.get.status == "connected"`.
9. **The hostile agent's hook variables** are blanked through `Options.Env` (empty values): `testbin` cannot remove inherited variables.
10. **`gateSessionGone` also applies to `gateOld`'s probe** in a stop-first restore, because `probe` is shared.
11. **The fast variant's "sync skipped the locked service"** is proved by state (the service's containers are unchanged and the deploy has not ended while the agent is synced), not by a log line: the skip is logged at Debug, which the hub does not print.
12. **The audit pin** follows the code: one `jobs.run_deploy` intent per attempt (`request_id` is `job-<id>-a<attempt>`), each with exactly one outcome. The offline and fast rows pin 2 attempts; the other rows check one intent and one outcome per attempt that ran.
13. **`cmd/serverdock` tests** cannot run on macOS (a Linux-only test file). The matrix and listing tests were run from a temporary copy in a scratch package; the shipped-imports test was only vetted.
14. **Run URLs and the measured agent heap** are not written in plan 0031, `security-evidence.md` or `05-phase0-measurements.md`: the first CI run has not happened. Each says so in place.
15. **The first real run found one product bug and several test mistakes.** The bug: the hub did not send a registry's `allow_private` with `image_pull`, so a remote agent refused every private registry (`TestPullTellsTheAgentTheRegistrysAllowPrivate`). The test mistakes: a `docker ps` filter without `label=`, names under `.test` (refused by D16), agents tied to a finished sub-test, a redeploy where a deploy was needed (a redeploy keeps the live version's health check), and refused log reads that were never read. After the fixes all five tests passed on Linux (arm64, Docker 29 in Docker, a maintainer's machine, 2026-12-22), with 23 of 23 matrix rows; CI's own run is still the evidence of record.
