# Plan 0009 — Phase 1 M7a: install script, lifecycle, signed releases

**Status:** **APPROVED (2026-12-06).** `reviewer` and `security` confirmed Revision 2 as a diff (`reviewer` at `df559ca`, `security` at `7655fcb` plus its two clarifications, applied in `df559ca`); `systems` and `footprint` approved round 2 with conditions, all applied. ADRs 0016 and 0017 are Accepted. Step 1 (the real-host gate) is next. Before that: APPROVED WITH CONDITIONS in round 2. All four reviewers (`reviewer`, `security`, `systems`, `footprint`) approved Revision 1 at `032bd57` with conditions. **Revision 2 (2026-12-06)** applies every round 2 condition ([Revision 2](#revision-2-round-2-conditions)); `reviewer` and `security` check it as a diff, with no round 3, and approval is final once they confirm it. Round 1's verdicts and fixes are in [Revision 1](#revision-1-review-fixes). The maintainer answered QM7a-1 to QM7a-15 on 2026-12-06 ([answers](#maintainer-answers-2026-12-06)). ADRs [0016](../decisions/0016-install-shape.md) and [0017](../decisions/0017-release-signing.md) record the accepted decisions and become Accepted when the Revision 2 diff is confirmed. No step may start before then.

**Author:** planner (AI) · **Date:** 2026-12-06, revised 2026-12-06 (Revisions 1, 2 and 3)

**Roadmap:** Phase 1, milestone M7a of [plan 0002](0002-phase-1-mvp-solo.md) (run order 6). With M3a, M3b and M4a it completes the **early usable version** (plan 0002 Revision 1). It serves these roadmap items (plan 0002 Part C numbering):
- **1** "Install script with pre-flight checks": the M7a part (install, pre-flight, server checks).
- **2** "Signed releases; `serverdock bench` published with each release": all of it. The roadmap's "(cosign)" is replaced by ADR 0017.
- **17** "Supported Docker range published; pre-flight": the M7a part.
- **18** "`uninstall`, `start/stop/status`, `doctor --bundle`": all of it.
- **20** "Self-update": the M7a part only: **update with `serverdock upgrade`, which re-installs a verified release in place** (no trial boot, no automatic rollback; those are M7b).
- **23** "Accessible, phone-usable UI": the small Overview addition in step 12.
- The Phase 1 exit row "Full `bench/run.sh` on a 1 GB VPS": the **first** run (on the maintainer's Hetzner test host, plan 0002 Q6), plus the cut-down loaded run.

This plan is AI-written and not confirmed by the maintainer.

**Binding inputs:**
- **Plan 0002:** phase-wide rules 1–11; the M7a section, item by item in [Traceability](#plan-0002-m7a-section--where); Revision 1 (milestone order; the early-use rules: apps with disposable or externally backed-up data until M6, copy `DATA` before each reinstall until M7b, the operating rules; the two accepted risks); the footprint allocation (re-based for S4 by this plan, [Footprint budget](#footprint-budget)); Q4, Q5, Q6, Q7 (Docker Engine 25+); Part C's exit rows for M7a; the M7b section's demands on M7a (`Type=notify`, `EXTEND_TIMEOUT_USEC`, `Restart=always`, the version capability, the hand-off to `serverdock update`).
- **Plan 0006 (M4a), merged on `main` as `28efb70`:** Revision 12 "Still open" and the hand-offs to 0009 ([Carried items](#carried-items-what-joins-m7a-and-what-does-not)).
- **Plan 0005 (M3b), merged as `51fcb00`:** Revision 11's follow-ups, among them the Docker RC item whose deadline is "before the M3b release tag"; M3b had no tag, so **the first tag is M7a's**.
- **`docs/security.md` (Draft 6):** asset 10, threat class A10, rules 10 and 11, gaps G11 and G14, the accepted risks, the M3a hand-offs to 0009 (a `doctor` check of the app subnet; a negative `OOMScoreAdjust`).
- **ADRs:** [0008](../decisions/0008-footprint-gates.md), [0010](../decisions/0010-panel-tls-and-auth.md) (setup token only by path; `admin reset` only as the owner of `DATA`), [0011](../decisions/0011-footprint-ceiling.md).
- **`docs/architecture.md`:** the control-socket section; the `GODEBUG=disablethp=1` sentence for the unit; "downgrades are refused" and the M7b note that **restoring an older database makes the reconciler's orphan rule remove live containers the older database does not know** (Failure-handling rules); Background work.
- **Code at `main` (`28efb70`):** `cmd/serverdock/main.go` (subcommands; `version` from `-ldflags -X main.version`), `server.go` (flags only; `store.Open` runs migrations **before** the proxy starts, so apps are offline during migrations; `SD_AGENT_TOKEN` from the environment), `admin.go` (refuses root on a `DATA` owned by another uid), `internal/store/readonly.go` (`OpenReadOnly`), `internal/store` (`verifyApplied`, the migration checksum and gap checks), `internal/datadir` (`SecretPaths`), `internal/api` (`GET /healthz`), `Makefile`, `.github/workflows/ci.yml` (Docker's apt key fingerprint `9DC858229FC7DD38854AE2D88D81803C0EBFCD88`), `CONTRIBUTING.md` (release checklist; a release workflow builds `web/build` itself), `site/src/data/status.json`.
- **The M4a CI bench** (plan 0006 Revision 12, run 46845642337 at `cafc545`), the M7a baseline: **S2 live watcher 57.1 MB, S4 48.0 MB**, idle CPU 0.01 % / 0.00 %, **binary 20.7 MB gzip**.

## Revision 10 (batch H: steps 11a and 11b)

2026-12-08. Choices made while building the install end-to-end job. The decisions above stay as written except where this section says so. It is listed first because it is the newest. **None of it has run on a real host yet**: the scenarios compile, skip without `SERVERDOCK_E2E_SYSTEMD=1`, and the set builder, the stamped script, the signature, the loopback server, the kill hook's file rules and the workflow's own rules are tested here; the first nightly run is the first real run. Reviewers' round on batch H changed the points below as noted.

- **Where it lives.** `.github/workflows/install-e2e.yml` (nightly 02:43 UTC, `release/**` pushes, pull requests labelled `ci:full`, `workflow_dispatch`); `internal/e2e` (the scenarios, Go tests behind `SERVERDOCK_E2E_SYSTEMD=1`); `internal/e2e/relset` and `internal/e2e/mkrelease` (the set builder and its server; a build tool, not part of the binary). A `build` job per architecture makes the set and the scenario binary and uploads them for one day; each scenario then runs alone on a fresh VM with no checkout and no Go.
- **How a test key is trusted.** The existing mechanism: a binary built with `-tags releasetestkeys`. One addition, compiled out of release builds with the same tag: when `SERVERDOCK_RELEASE_TEST_KEYS` is not set, the build also reads `/etc/serverdock-e2e/test-keys.pem` if that file exists (`internal/release/keys_testkeys.go`). Why: `serverdock upgrade` starts the new program with a fixed environment (`PATH` and `LC_ALL` only), and root reaches the installed program through `sudo` and the wrapper, so the variable cannot get to either. `TestReleaseBuildEmbedsOnlyProductionKeyIDs` now also checks that the normal build holds neither the path nor the second hook; `TestTestKeysFileFallback` covers the file (run with `-tags releasetestkeys`).
- **Older, newer and failing releases.** Six builds of one tree, different `-X main.version` and `-X main.floor`: `0.1.0` (the tree), `0.2.0` (+ one migration, the schema moves up by one), `0.2.1` (+ a migration that waits 150 s), `0.2.2` (+ a migration that never ends), `0.2.3` (+ a migration that fails for good), `0.2.5` (floor `0.2.5`, for the floor scenario). The extra migration files are added with `go build -overlay`, so no file of the tree changes. The waiting migration needs one SQL function, `e2e_sleep`, registered by `internal/store/e2e_sleep_testbuild.go`, which exists only with the `releasetestkeys` tag (`TestE2EMigrationsSlowEndlessAndBad`, tagged). Nothing else in production code changed.
- **Only the native architecture is built** in each job (the manifest needs both names, so the other is a one-line marker file nothing downloads). The set and the signing key live in the job's artifact for one day; they are never committed.
- **Conservative readings.** (a) A reboot cannot be done inside a job, so "a reboot while the unit is `failed`" is `systemctl stop`, `reset-failed` and a `start --no-block`: the state a boot clears. The scenario requires the start to be a new run (another `InvocationID`) that fails the same way. It does not cover boot ORDERING (`After=network-online.target`, `docker.service`); only a real boot would. (b) `doctor` clean means exit 0 and no refusal; warnings and unknown results are listed in the job summary. (c) The Docker cases mask `docker.service` and `docker.socket` for the case "Docker is down when ServerDock starts", because `Wants=docker.service` would start it again. (d) `systemd-analyze security` is compared with `internal/e2e/testdata/analyze-security-baseline.txt` (step 1's 1.8 on ubuntu-24.04 and its arm64 twin); a runner with no line (ubuntu-22.04, systemd 249, until its first value is recorded) is held to a ceiling of 2.5 instead of only recording its value. **Follow-up:** after the first nightly run, add the ubuntu-22.04 value to the baseline file and drop the ceiling. (e) The cap scenario (a little over 10 minutes) and the two interrupted-install scenarios run on ubuntu-24.04 amd64 only.
- **What "scenario" means now (matrix reduction).** One scenario is one `TestE2E*` function and gets one fresh VM; checks that can share one install are subtests of one function (`h.sub`), and every assertion is kept. `TestE2EFreshInstallChecks` holds the fresh install, doctor clean, only ports 80 and 443, the `systemd-analyze security` comparison and the bundle sentinels; `TestE2EInstallRepairAndTamper` holds install.sh on a complete install, the repair of a removed binary, `upgrade --reinstall` and the tampered binary. The workflow's scenario list equals the `TestE2E*` functions (`TestWorkflowListsEveryScenario`). strace is installed only for `TestE2ERootNeverExecsDataBinary`, age and sshd only for the restore scenarios. The job fails when the scenario's own `--- PASS` line is missing, when anything skipped, and on any failing command (`defaults: run: shell: bash` gives `pipefail`).
- **Killed after each step: a deterministic hook.** The first reading (a root watcher that SIGKILLs when a file of the step appears) could not promise where the cut landed. Replaced: a build made with `-tags releasetestkeys` reads `/etc/serverdock-e2e/kill-after` (it must be a regular file owned by root and not writable by group or others; the job writes it as root, as it writes the test-keys file; it is read when the installer starts), and `installEnv.Hook`, which `done(step)` already calls after each step, sends SIGKILL to the whole process group when the step matches (`cmd/serverdock/installhook_testkeys.go`; a release build has a no-op instead, `installhook_off.go`). One step was added, `restart-issued`, reported when systemd has accepted the restart request and before the wait. The step names are in `internal/installsteps` (`Place`, `RestartIssued`, `All()`), which both the installer and the scenarios use, so a reorder or a new step reaches the scenarios by itself. `TestReleaseBuildEmbedsOnlyProductionKeyIDs` requires the kill-hook path, `serverdock-e2e` and `e2e_sleep` to be absent from the normal build and present in the tagged one. Two scenarios, `TestE2EKilledAfterEachStepFresh` and `...Upgrade`, cut after each of the 17 points and require exit 137 at every one. A cut after `restart-issued` needs no repair: the service starts by itself and the same command then reports the install complete.
- **The re-runs are the real commands.** Fresh points run `install.sh` again with the same arguments. Upgrade points run the same `sudo serverdock upgrade --version NEW --yes`, which must succeed; a fall back to `install.sh --reinstall` is a test error unless the wrapper refused with its documented message ("does not match a signed manifest"), and then the message must name `install.sh --reinstall`. Convergence is checked after each: the installed binary's hash is the release's, exactly one manifest pair and no `.serverdock.new.*` in `bin/`, the release keys are in `/etc/serverdock/keys`, the floor is `0.1.0`, `doctor --json` says `ok` for `wrapper`, `unit-overrides`, `binary-hash`, `database` and `data-modes`, the schema is base+1 and `integrity_check` is `ok`; for an upgrade also `keys/`, `pki/` and `server.env` are byte-identical to before the cut. The lifecycle rows are counted and logged (exactly 2 with `to=NEW` after the repair of a removed binary, in a scenario that installs once and repairs once; at least 1 after a cut run, because a cut run may leave an event of its own).
- **App traffic.** `public_port` and a domain are served by the proxy inside the ServerDock process, not by a Docker-published port. So the upgrade scenario probes the container at its own address on the app network (`docker inspect`, port 8080) and expects no failed request (one timed-out probe is tolerated and reported), and requires the same container id and `StartedAt`; the proxy (domain, certificate verified against the CA under `DATA/caddy/pki` or `DATA/pki`, the app's body checked) is the measured outage. The restore scenarios check the orphan by container id with `docker ps -a`; the uninstall scenario checks `State.Running` and the container's own address.
- **Docker cases.** They start ServerDock with `sudo serverdock start`, not `systemctl restart`. New: (a) `docker.service` held in its start (`ExecStartPre=/bin/sleep infinity`), `serverdock start` ends with exit 4 after about 2 minutes saying "has not begun this start yet" and "Unknown", and stopping `docker.service` lets ServerDock start with no second command; (b) an invalid `daemon.json`: `serverdock start` exits 0; (c) a hung socket: `serverdock upgrade --reinstall --yes` refuses before the stop (same `InvocationID`). Exact exit codes are asserted (1 for the cap, a release that never says READY, and a stop during a migration, which also says "ended again before it was ready"). Docker 25 runs on ubuntu-22.04 and Docker 27 on ubuntu-24.04, from Docker's apt repository with its key checked by fingerprint (`9DC858229FC7DD38854AE2D88D81803C0EBFCD88`, exactly one public key in the file); the other runs use the runner's engine, whose version is in each job's summary.
- **Security of the job.** The throwaway private key is deleted before the upload and the build job fails if a key file or a private-key PEM is still in the uploaded directory (L1). `release.yml` fails when a release binary was not built with exactly `-tags=spa` or contains `SERVERDOCK_RELEASE_TEST_KEYS`, `serverdock-e2e`, the kill-hook path or `e2e_sleep` (L4). The `labeled` event starts the jobs only for the label `ci:full`; while that label stays on a pull request, every push (`synchronize`) starts a full run again and cancels the one before, so the label is taken off to stop it (L5). sshd for the restore scenarios listens on 127.0.0.1 and ::1 only (`ssh.socket` is turned off, and the job checks the listeners).
- **Footprint** (reported in the job summary, not a gate): idle RSS 30 s after `READY`, the wrapper's cache size, `Shmem` before, during and after three parallel root commands (five rounds, with a tmpfs mounted on `/tmp` so a copy there would show), and the times of the outage, the slow migration and the cap.
- **For the maintainer (a design point, not changed here).** The unit says `After=docker.service` with `Wants=`. A Docker that never finishes starting therefore keeps ServerDock from starting at boot, and the panel is unreachable until it does; `TestE2EDockerStartWaitsForHungDockerService` shows the behaviour (`serverdock start` says Unknown after 2 minutes, and ServerDock starts on its own once `docker.service` stops). Whether to drop the ordering is a decision for the maintainer (the case "Docker is down at start" already starts ServerDock without Docker, so the service can cope without it); the unit file is untouched.

## Revision 9 (batch G: steps 10a and 10b)

2026-12-08. Choices made while building the release pipeline. The decisions above stay as written except where this section says so. It is listed first because it is the newest.

- **`build/FLOOR` and release candidates (settles Revision 7's open point).** `make release-build`, `make release-manifest` and `release.yml` refuse a floor above the version (`reltool check-version`). `build/FLOOR` stays `0.1.0`; the commit tagged for a `0.1.0-rc.N` sets it to `0.0.0` and the commit for `v0.1.0` sets it back (RELEASING.md).
- **Dry runs do not attest.** The `attest` and `draft` jobs run only for a pushed tag, in the `release` environment (which accepts tags `v*` only), so a `workflow_dispatch` run stops after the build, smoke and SBOM jobs. A dry run therefore shows no attestations. Chosen because an attestation from a branch run would sit beside the real ones.
- **Draft access.** `release-preflight.yml` has `contents: write` in its `fetch` job only: GitHub shows a draft only to people with push access. That job has no checkout and runs only `gh release view` and `gh release download`; the install jobs hold no permission.
- **Build image.** The base is `debian:13-slim` pinned by its linux/amd64 manifest digest; the arm64 binary is cross-compiled, so no arm64 digest is pinned. Go 1.27.4 and Node 24.18.0 (`web/.nvmrc`). The apt packages (`ca-certificates`, `curl`, `git`, `make`) cannot change a binary's bytes.
- **Release notes** are the body of the `## vX.Y.Z` section without its heading line (the title carries the version). `source-commit.txt` (the built commit id) is an asset of the draft; `bench.txt` is added by the maintainer from the step 16 VPS run.
- **Review fixes to batch G (all recorded here).**
  - **Signer pinning (security M1).** `git verify-tag` alone accepts a good signature from any key in the keyring. `make release-verify` now runs `git verify-tag --raw` and requires exactly one `VALIDSIG` whose signing-key or primary-key fingerprint is listed in `docs/release-keys/tag-signers`, read from the tag's own commit. An empty, missing or malformed list refuses (fail closed); the file is committed with a comment header only, and the maintainer adds their fingerprint in a reviewed pull request before the first release. The tag object's own `tag` line must equal the ref name and its `type` must be `commit`. **Conservative reading: gpg only.** SSH and X.509 signed tags are refused with a clear message (they report no `VALIDSIG`); pinning SSH principals would need an allowed-signers file and was not built. RELEASING.md says "sign the tag with gpg".
  - **Untracked files (L2) and main ancestry (L3).** `make release-build` and `release-verify` refuse untracked files that are not ignored, as well as changes to tracked files, because Go records them in the binary (`vcs.modified`) and compiles stray `.go` files. The build image sets `GOWORK=off`. `release-verify` also requires the tag's commit to be an ancestor of the local `refs/heads/main`.
  - **The single-page app build is deterministic (blocker).** SvelteKit 3.4.1 defaults `kit.version.name` to `Date.now()`, which is embedded in `web/build` and so in the binary. `web/vite.config.ts` now sets it from `SD_WEB_VERSION` (fallback `dev`), and `build/release-inner.sh` exports the commit id (`git rev-parse HEAD`): two builds of one commit agree whatever `VERSION` they are given. `pollInterval` is unchanged. No other timestamp or random source reaches `web/build` (checked: two builds with the same `SD_WEB_VERSION` are identical, directory for directory).
  - **Preflight upgrade leg (reviewer C1, D21 item 4).** `serverdock upgrade` exists, so `release-preflight.yml` has a second leg per architecture (`leg: [fresh, upgrade]`, `permissions: {}`): it installs the newest published release (found with `gh release list --exclude-drafts`; reading a public repository needs no permission) with that release's own `install.sh`, then runs `serverdock upgrade --version V --base-url http://127.0.0.1:18999 --yes` against the draft served on loopback, then the same active, version and listener checks. With no earlier release it prints "no earlier release: upgrade leg skipped" and passes. The listener check now requires TCP 80 and 443 and refuses any UDP socket.
  - **Dry runs (reviewer C2).** On `workflow_dispatch` the manifest step is skipped (it needs the real keys), `SHA256SUMS` lists the two binaries only and the log says "dry run: manifest not built (it needs the real keys)", so the smoke, SEC12 and SBOM jobs run on a dry run. A pushed tag still builds the manifest and fails closed. This is how the plan's dry-run test is met; dry runs still do not attest. The SBOM is built with `-mod=readonly -tags=spa` like the binary (with a placeholder `web/build/index.html`, which that tag needs and which does not change the module list), and the three jobs that build or attest set `cache: false` on `setup-go` (L4).
  - **Reproducibility triggers (footprint F1).** A pull request starts `reproducible.yml` only for `build/release.Dockerfile`, `build/release-inner.sh` and the workflow itself; a push to `main` and the weekly run also cover the Makefile, `go.mod`, `go.sum`, the web lockfile and `.nvmrc`, and `web/vite.config.ts`. The stamped version is derived from `build/FLOOR`, which `reltool check-version` always accepts.
  - **Smaller points.** `make release-verify` passes `-R $(RELEASE_REPO)` (default `Docker-Hunterpedia/serverdock`) to `gh` (L5); `release-install-script` checks `VERSION` first; the CI scope script runs `TestReleaseBuildImagePins` when `web/.nvmrc`, `web/package.json` or `web/vite.config.ts` change.
- **Open before step 16 (not done, not claimable yet).** (1) The preflight has not been run against a draft made with test keys; its first real run is the release candidate. (2) CI cost has not been measured; RELEASING.md holds the implementer's estimates, marked as such, to be replaced after the first rc tag and the first `reproducible` run. (3) `bench.txt` from the VPS run is uploaded to the draft by hand (RELEASING.md checklist).

## Revision 8 (batch F fixes)

2026-12-08. Wording and rule changes made in the batch F review-fix commits (steps 8 and 9: `upgrade`, `uninstall`, `doctor --bundle`). The decisions above stay as written except where this section says so. It was listed first when it was added.

- **D4a, `--downgrade-to` names the release.** `--downgrade-to V` now also means `--version V`: the manifest of V is fetched, not the latest. Giving `--version` with a different value is refused with exit 2 and nothing is changed. The floor is the higher of the program's own floor and the floor file, so a floor file alone can refuse a downgrade.
- **D4a, the child killed by a signal.** When the new program's install is ended by a signal, `upgrade` says "The install was cut off by signal N; the service may be stopped", points to `sudo serverdock status`, says a re-run of the same command is safe, and exits 1. It never says the upgrade finished.
- **D4a, free space.** The refusal for too little space also names staging directories `/var/lib/.serverdock-install.*` that are older than one hour, and the `rm -rf` command for them. `upgrade` deletes none of them itself, because it cannot know whether another run still uses one.
- **D16, uninstall and signals.** The questions come first with no signal handler, so Ctrl-C at a prompt aborts with nothing changed. The handler is installed after the last answer. A signal is looked at only before the stop. A signal that arrives during the stop is reported as "not known whether the service stopped", never as "stop failed". From the stop on, every step runs to the end on a context that a signal cannot cancel, as `install` does.
- **D16, SIGPIPE.** For the whole `uninstall` run, for `upgrade` and, from the stop to the end of the run (`install`, `upgrade`), SIGPIPE is caught and a write error on the output is ignored, so a dead `| tee` cannot end the process between the stop and the restart.
- **D16, `--dry-run` does not read the jobs.** Reading them runs the root wrapper, which writes its cache. The dry run says so: "the running jobs are checked on the real run".
- **D16, purge safety.** Mount points are read from `/proc/self/mountinfo`: any mount point under `DATA` (a bind mount on the same file system too) refuses the purge, and the `st_dev` walk stays as a backstop. Any entry that cannot be looked at refuses ("could not be checked for mount points"), and so does an unreadable mount list. The check runs again inside the purge step, right before anything is deleted. When `DATA` itself is a mount point, its contents are removed, and the output says `DATA` stays as an empty mount point.
- **D16, purge always stops the service.** A purge runs `systemctl stop serverdock` first even when the unit file is missing. If that stop fails and the service is not active (it was never loaded), the purge goes on; if it is active, the purge refuses.
- **D16, purge order.** The order is: stop, disable, remove the unit, `daemon-reload`; the entries of `DATA` except `bin`; the entries of `/etc/serverdock` except `keys`; `userdel`; then the group the root wrapper needs (`DATA/bin`, `/etc/serverdock/keys`, the cache, the wrapper); then the empty `DATA` and `/etc/serverdock`. Until the group starts, a cut-off purge can be re-run through the wrapper. A run cut off inside the group cannot be re-run through the wrapper on a real host; a failure there prints the exact remaining paths and the commands that remove them.
- **D15, the bundle fails closed.** The journal is included only when `DATA` was found and read. A missing `DATA` leaves it out ("DATA was not found at X"), and so does a `DATA` with no `serverdock.db`, with or without the unit file (a wrong `--data` must not look like an install with no secrets, and after a purge that kept `DATA` as a mount point the journal can still hold the old install's lines). When the number of known secrets is above 5000 the journal is left out too, and the README says why; the other parts are still cleaned of, and checked against, every known secret.
- **D15, the unit file.** `unit.txt` holds the unit verbatim only when it is byte for byte the unit ServerDock writes. Any other unit is reduced to its section and directive names, like the drop-ins, because an edited unit can carry a secret in an `Environment=` line.
- **D15, known secrets are removed before the cuts.** The journal is cleaned of the exact known secrets first, then the control characters are mapped and the 2 KiB line cut is made, so a secret that straddles a cut is not left in part. The last check for a known secret stays.
- **D15, the README text.** It now says what is true: app values stored encrypted in the database (secret environment variables, registry passwords, uploaded certificate keys) are decrypted in memory only to search for them and remove them, and are never written to the bundle. Not covered: values shorter than 8 bytes, environment variables not marked secret, TOTP seeds, and escaped forms such as JSON-escaped text.
- **D15, writing the file and signals.** If a signal arrives while the parts are read, nothing is written and the command says so. The bundle is written to an exclusive temporary file in the same directory, then linked to the final name (which fails when the name exists, even as a link), then the temporary name is removed; the temporary file is removed on any error. With `--json`, the "bundle written" line goes to stderr so stdout stays valid JSON.

## Revision 7 (batch E review)

2026-12-08. Rule changes made in the batch E review-fix commits (step 7, `build/install.sh` and the root wrapper). The decisions above stay as written except where this section says so. It was listed first when it was added.

- **Docker offer rule (D12).** `serverdock install --check` exits 10 both when Docker is missing and when it is older than 25. `install.sh` offers to install Docker (the question, or `--install-docker`) **only when no Docker is installed** (no `docker` command, no Docker socket, no `docker.io`, `docker-ce` or `docker-engine` package). With an older Docker present it refuses and changes nothing: `apt-get install docker-ce` would replace the distribution's packages. The message gives the manual steps (remove the distribution's packages, then run again with `--install-docker`) and points to `docs/install.md`. When Docker was installed by the run and the second check still refuses, the message says "ServerDock was not installed. Docker Engine was installed from Docker's apt repository" and names its two files. When `apt-get` fails, the two files written (`/etc/apt/keyrings/docker.asc`, `/etc/apt/sources.list.d/docker.sources`) are **left in place** and named (chosen over removing them: they are small, and a re-run uses them).
- **The retired-key file format.** `/etc/serverdock/keys/retired`: one key id per line; spaces, tabs and CRs are removed from every line and empty lines are ignored; a line must equal the id exactly. `install.sh` and the wrapper do this with `tr -d ' \t\r' | grep -qxF`; `readRetired` (Go) and `doctor` do the same. A line with a trailing space therefore now retires the key everywhere (the earlier wrapper test expected the opposite). Documented in `SECURITY.md`.
- **The manifest-count limit.** The wrapper looks at no more than 4 candidate files `DATA/bin/serverdock-release-*.txt`; with more it refuses ("more than 4 manifest files") and points to `install.sh --reinstall`. A normal host has one or two.
- **The complete-install rule (batch D, Revision 6).** Go's `complete()` is stricter than the script's survey: the wrapper bytes must be current, the floor at least the manifest floor, and the key files present. `install.sh` keeps D2's plain rule (our unit, binary accepted by the wrapper, enabled, active, no pending event for this version). The difference is **accepted**: when the script calls a host complete it refuses and names `sudo serverdock upgrade --reinstall`, which repairs what Go finds missing. Aligning the script would need a wrapper hash stamped into it and a second source of the floor, for no safety gain. The refusal now also names `sudo cat DATA/setup-token` (a file test only; the token is never read) when that file exists.
- **`build/FLOOR`.** A `0.1.0-rc.N` release needs `build/FLOOR` at or below `0.0.x`: both `StampInstaller` and `ParseManifest` refuse a floor above the version and a pre-release floor, so a floor of `0.1.0` cannot ship with `0.1.0-rc.1`. Decided in step 10a.
- **Exit status of a usage error.** `install.sh` exits 1 for a usage error (the script's `die`); the Go commands exit 2. Both print the message; callers must not rely on the number.
- **The service user's files.** `install.sh` reads `DATA/lifecycle.json` only when it is a regular file and not a link, at most 64 KiB, within 5 seconds; one that is there but not a regular file counts as a pending event (a repair). The `systemctl is-enabled` and `is-active` calls have a 5 second limit.

## Revision 6 (batch D review)

2026-12-08. Wording and rule changes made in the batch D review-fix commits (steps 6a and 6b, `serverdock install`). The decisions above stay as written except where this section says so. It was listed first when it was added.

- **D7a, the stop limit.** D7a's flat 30 s does not apply to the blocking `systemctl stop`: the unit has `TimeoutStopSec=60s`, so the installer gives the stop 150 s (the same as `serverdock stop`: the 60 s, the kill that follows, a margin). If that runs out, the installer says it is not known whether the service stopped and that it may still be stopping, then points to `sudo serverdock status` and a re-run. Nothing is placed or started after that.
- **D14, exit 78 text.** The text for a refusal start (exit 78) comes from systemd's view (`Result`, `ExecMainStatus`, `NRestarts`) plus the `STATUS=` line the server last sent, and a `journalctl` hint. It does not come from reading the journal.
- **D9, jobs.** Jobs are printed as kind and id ("deploy, job 42"). `status --json` carries no target, so none is printed. With the service not running and no usable program, the line says the service is not running, so no job is running.
- **D5a / D7a, signals.** One mechanism: a signal context. A signal before the stop ends the run with nothing stopped ("Nothing was stopped; the service is still running. Re-run to finish."). From the stop on, the work is deferred: placement finishes, then the run says "stopped and not started again; re-run the same command" (before the restart) or "the start continues in the background" (after it). `systemctl restart --no-block` is issued on a context that a signal does not end, so whether it was issued is always known; the signal ends only the wait. The step order is now: user, directories, keys, cache, server.env, sweep, **stop, lifecycle event**, floor (only when it is lowered), manifest pair, binary, old pair removal, unit, wrapper, floor. The lifecycle event is written right after the stop because its read-modify-write is safe only while the server is stopped (D16).
- **D7a, how a restart is judged.** By a new, non-empty `InvocationID`, or by `start-limit-hit` (the Result moving to it), within the 2-minute idle limit for a start that never begins. A unit that has never run has an empty id; with an empty baseline the start has begun only once a non-empty id appears. The earlier "a systemd that reports no id is judged by state alone" is removed, for the installer and for `serverdock start` (they share one loop).
- **D5, the incomplete-fresh rule.** No database (`serverdock.db` absent) means the server never ran: the run is a fresh install whatever a binary there answers. It skips the update questions and prints the first-run text. The consent guard (a newer usable binary needs `--downgrade-to`) still comes first. **Round 2 (systems N1):** no database is fresh only when both hold: the unit is not active, and DATA holds nothing except what the installer itself writes before the server first runs (`bin/`, `lifecycle.json` and `.serverdock.new.*` temp files; a DATA that cannot be listed counts as not clean). Otherwise the run is refused as an uncovered case, changing nothing: "DATA holds ServerDock files but no serverdock.db. Restore the database from your copy (see docs/install.md), or move DATA away to start over. Nothing was changed." (A host with the server's keys or `pki/` but no database would otherwise come up empty, and the reconciler would remove every app container.)
- **D5, the stronger complete-install rule.** "Complete" now needs all of: our current unit, enabled and active; a usable binary whose version came through the root wrapper (not the unprivileged probe); the wrapper present with exactly the current template; the floor file at least the manifest's floor; this binary's non-retired key files present; and no pending lifecycle event for the installed version. Anything less is a repair. The "complete" message is never printed when the wrapper did not answer. When `DATA/setup-token` exists (a stat, never opened), the message adds how to read it and where the first-run steps are, because a fresh install cut off during its wait is complete before anyone signed in.
- **D5a, the floor's order.** A floor that this run lowers (`--allow-below-floor`) is written before the binary (the old binary is above it, so this is safe); a floor that is raised or left is written last. `--allow-below-floor` is refused, changing nothing, when `lifecycle.json` has a newer format and the override could not be recorded.
- **Also.** The unprivileged version probe runs in a new session with no controlling terminal and its process group is killed at the limit (SEC C4). A manifest signed by a key listed in `/etc/serverdock/keys/retired` is refused. The placement uses only the bytes and the parsed manifest that verification produced. The lifecycle file stays within 4 KiB (the oldest events are dropped and counted, as are events that could not be read). The sweep covers `DATA` itself and works through `os.Root`.

## Revision 5 (batch C review)

2026-12-07. Wording and rule changes made in the batch C review-fix commit (steps 4 and 5). The decisions above stay as written except where this section says so. It was listed first when it was added.

- **D14 and D7a, the timeout loop (honest).** `Result=timeout` is visible only while systemd is in `SubState=auto-restart` (spike evidence `04b-v6c.txt`, lines 5-6 and 39-40). As soon as the next start begins, systemd shows `activating`/`start` with `Result=success` and `NRestarts=N`. So `status` trusts `Result` only when `SubState` starts with `auto-restart` (this covers `auto-restart-queued`). `activating`/`start` with `NRestarts` above 0 prints one message: "starting again after N restarts; if this keeps going, the start is hanging or crashing", with the `journalctl` command and `sudo serverdock stop`. Every earlier line that says `status` shows "`activating`, `NRestarts` above 0 and `Result=timeout`" reads this way now (D7a, D14, step 5's test list: `TestStatusShowsTimeoutRestartLoop` covers both views).
- **D14, "gave up" after automatic restarts.** `04-v6-v7.txt` lines 108 and 139 show that five fast exit-1 failures end as `failed`, `Result=exit-code`, `NRestarts=5`, not `start-limit-hit`. `failed` with `NRestarts` above 0 and `ExecMainStatus` not 78 is therefore the "systemd gave up restarting it" case: `sudo systemctl reset-failed serverdock`, then `sudo serverdock start`. `Result=start-limit-hit` stays for a manual start that systemd refused.
- **D14, stale jobs.** Running jobs are called stale only while the service is stopped, failed, not installed, or `activating` with sub-state `auto-restart*` (no process exists). In `activating`/`start` (a normal start, or a start again after restarts) the server settles interrupted jobs and then runs the Booter before READY, and the scheduler is already running, so jobs may be live. While it is stopping, starting, or its state is unknown, `status` says it is not known whether they are still running. When the database cannot be read because the last run left an unmerged `-wal` (a crash or a kill), `status` says so plainly: "the last run did not close the database; jobs it was running will be marked interrupted at the next start".
- **D14, `start` by invocation.** `start` reads `InvocationID` before the request. `inactive` or `failed` counts as this start's outcome only after `InvocationID` has changed; until then it keeps waiting up to the deadline (a start queued behind `docker.service` reads `inactive` for a while). The poll-count grace is removed. `start` does not run `reset-failed` (D14: `status` advises it).
- **D14, load states.** `LoadState` `masked`, `bad-setting` and `error` are states of their own with their own fix text. `ActiveState=reloading` counts as running.
- **D15, the unit check.** `doctor` compares `SupplementaryGroups=` and `Group=` (a problem when `SupplementaryGroups` holds more than one name, a banned name, or a name other than the Docker socket's group), and also `TimeoutStartUSec`, `TimeoutStopUSec`, `RestartUSec`, `StartLimitBurst`, `StartLimitIntervalUSec`, and that `SystemCallFilter` is a non-empty allow-list. The value formats of `systemctl show` are written from systemd's documented format and are **unverified on a real host** (needs-maintainer: a dump from the next spike host replaces `internal/checks/testdata/systemctl-show-unverified.txt`).
- **D1, the Docker group.** Every group name that has the socket's gid is collected; one banned name refuses. A `DOCKER_HOST` value is never printed, not even its scheme unless it is `[a-z0-9+]{1,10}` followed by `://`. D1's two Docker socket checks cannot be skipped by any caller of `checks.Run`, not only by the command line.
- **D11 / D15, Docker not answering.** Docker installed but not answering (the socket exists, the daemon refuses or times out) is exit 1 with "Docker is installed but not answering". Exit 10 is only for no socket, no engine, or an engine below 25.
- **D15, ports and files.** Port 80 or 443 counts as ServerDock's only when the owner's `exe` is `DATA/bin/serverdock` or the owner is the unit's `MainPID`. `doctor` warns when `/etc/serverdock/floor` is missing on a wrapper install and checks that `/etc/serverdock/keys` is owned by root and not writable by group or other. `doctor` adds "the running program is the installed one" (step 5's check). `store.OpenReadOnly`, when root uses it, requires regular files for the database, `-wal` and the lock (and the `DATA` owner as their owner where the caller names it), opens the lock without following links or blocking, and sets `trusted_schema(0)`.

## Revision 4 (batch B review: steps 2 and 3)

2026-12-07. Wording and rule changes made in the batch B review-fix commit. The decisions above stay as written except where this section says so.

- **D8, the cap message (honest).** Each migration commits in its own transaction, so a cap that hits during migration K leaves migrations 1 to K-1 of that start in place. The text "nothing was changed" is wrong and is replaced: the server logs and exits 78 with "the migration did not finish within 10 minutes: migration K of N (name) was rolled back; K-1 earlier migrations in this start were kept; the database is at schema X; a backup from before this start is at PATH; see docs/install.md". A backup is named only if its file exists. The store returns a typed `*store.MigrationCanceled` for this; whether the cap was hit rests on `errors.Is(err, context.DeadlineExceeded)` from the migration, not on the context alone, and the reader ping after the last migration no longer runs on the cap's context. Every mention above of "nothing was changed" at the cap reads this way now.
- **D8, the heartbeat's end.** When the runner returns, the end moves to now + the window + the health deadline (about 90 s), not cap + 30 s: a start that hangs after the migrations (the panel never comes up) times out near `TimeoutStartSec` instead of at the cap + tail. Cap + 30 s stays the end while the runner runs.
- **D7, exit 78 classes.** A migration whose SQL fails deterministically (a constraint, bad SQL: any SQLite error except busy, locked, out of memory, read-only, interrupted, I/O error, disk full, cannot open, protocol) is a refusal (78), because a restart repeats it and takes another backup each time. Transient SQLite errors and everything that is not a SQLite error stay exit 1. A data directory or the hub token file inside it (`hub.LoadOrCreateToken`) that fails with an I/O error (EIO, ENOSPC, a missing `DATA` whose mount is not up yet) exits 1; only answers about content (owner, mode, not a directory, a bad token) and permission or type errors (EACCES, EPERM, ENOTDIR, EISDIR, ELOOP) exit 78. The `--agent-token-file` named by the operator keeps D20's rule: any bad file exits 78.
- **D14a / step 8.** `store.CheckCompatible` returns an error wrapping `store.ErrCompatibilityUnknown` (`store.IsUnknown`) when it cannot read the database (an unmerged `-wal` after a crash with no server running). Callers print "unknown: start the server once to recover" and never treat it as a refusal or as compatible.
- **D19.** At most 8 events are read from the file (the newest; the rest count as skipped) and the remembered ids hold 16, so a file that is never rewritten (a newer format) cannot make an event recorded twice. The audit rows: a crash between the intent row and the commit can leave a second intent row; the outcome is recorded once. The read-modify-write of `lifecycle.json` is safe only because the installers stop the service first (D16). `system.lifecycle_recorded` is system-only (`ConsoleOnly` with a `System` reason), now pinned by a test.
- **D18, the stamp.** The Makefile strips a leading `v` from `git describe` for `-X main.version` and for the manifest generator (`v0.1.0` becomes `0.1.0`). A build that is not SemVer (a commit hash, `dev`) is stamped as it is and records no lifecycle events; that is correct. **The SemVer check of the release build belongs to step 10a**; it is not added to the Makefile now. `version --json` lists `capabilities` `["lifecycle-v1", "verify-manifest"]` until step 8 adds `"upgrade-v1"` (a capability is listed only when its code is in the binary).
- **Smaller.** `ParsePublicKey` also refuses text before the PEM block. `STATUS=` is cut on a character boundary. The owner-mismatch hint quotes `--data` for the shell when it holds anything outside `[A-Za-z0-9/._-]`. The token-file comment no longer claims the length is never printed (`hub.ValidateToken` prints a too-short token's length, not its text).

## Revision 3 (step 1 findings, Ubuntu 24.04)

2026-12-06. Step 1 ran on the Ubuntu 24.04 amd64 host ([spike/m7a/README.md](../../spike/m7a/README.md)). No STOP item. Review outcomes (`reviewer`, `systems`, `security`, `footprint`) are applied in place; where an older line says otherwise, this revision wins. **Step 2 may start** while V11, V13, the other distros, arm64 and the V5 refusal re-run are pending. V11 has no fallback and can still stop the milestone. Findings from the later runs come back as further revisions.

| ID | Finding and change | Where it landed |
|---|---|---|
| F2 + systems | Deadline = max(`TimeoutStartSec` from the start, last `EXTEND` + its value); an extension never shortens it. The heartbeat is a separate goroutine and proves liveness only, so it must stop on its own at cap + 30 s even if the runner ignores cancellation; systemd then kills within 60 s | D8, step 2 |
| F4 + systems | Start-limit wording corrected: the window is fixed from the first start. Fast failures end in `failed` until `reset-failed`; a start-timeout cycle (about 121 s + 5 s) never trips the limit, so a hang before `READY` restarts for ever and stays `activating` (inferred; a real loop past 10 minutes is a next run) | unit notes, D7a, D14, steps 5, 6b |
| D4a + systems + footprint | Upgrade free-space rule counts the database: 2.5 × binary + `serverdock.db` and `-wal` on `DATA`'s file system; also `/var/lib/serverdock-cli`'s if different. Old backup `.tmp` files from killed starts are swept | D4a, D7, step 8 |
| F1 + security | The service sees `nosuid` on every mount when `NoNewPrivs` is 1, so its `nosuid` warning is blind. The server says "unknown"; `doctor` reads the host's mount table | steps 2, 4, `docs/install.md` |
| F3 + security | On a cache hit the wrapper never reads `DATA/bin/serverdock`; `doctor` and `status` hash it against the signed manifests | D14, D15, steps 4, 5 |
| Wrapper + security | `PATH` fixed; copies are size-capped; `openssl` exit 0 and `Verified OK`; exact key-name match; floor enforced; no `SD_*` overrides | D4b, step 7 |
| F5 | The installer creates the `serverdock` user with home `/var/lib/serverdock` (V4 depended on it) | D5a, step 6a |
| footprint | Unit memory `MemoryHigh=256M` + `MemoryMax=384M` (was 512M): 512M is half of a 1 GB host; measured cgroup peak is 31 MiB (anonymous about 10 MiB); V13 confirms. The tested unit used 512M | unit, notes, SYS-L2 row |
| V5 | Partly run: 11 of 12 refusals were `403 mfa_required` before any bind rule ran. The smoke client now does the step-up; the re-run is open | step 1 |
| V13 and failure cases | The measurement and failure-case lists are added to step 1's open rows (the Docker 25 to 27 ones also to step 11a) | steps 1, 11a |

## Revision 2 (round 2 conditions)

2026-12-06. Round 2 on Revision 1 (`032bd57`): all four APPROVE with conditions. Every condition is applied in place, in the decisions, design, steps and hand-offs, so the text below them is current. Where Revision 1's section says otherwise (notably the wrapper's copy in `/run/serverdock-cli/`), Revision 2 supersedes it. **Maintainer answers** (2026-12-06): **QM7a-15**, no veto on the twelve Revision 1 decisions; **QM7a-14**, a throwaway Hetzner VM, provided Hetzner Cloud still sells a 1 GB plan (checked before step 1; `reviewer` believes CX11 was retired). Without a 1 GB plan, V13 keeps the "guess" label.

| ID | Condition | Where it landed |
|---|---|---|
| WRAPPER (all four) | The wrapper's copy left `/run`, which is tmpfs and `noexec` on Debian/Ubuntu, holds only about 10 % of RAM, cannot be swapped, and would fill up with `upgrade`'s nested `status --json`. It now uses a root-only disk cache, `/var/lib/serverdock-cli/` (root 0700, `Lstat`-checked, created by the installer, outside `DATA`, not writable by the service under `ProtectSystem=strict`). Per command the wrapper: reads every `DATA/bin/serverdock-release-*.txt` and `.sig` **once** with `cat <src >dst` into a root-only temp directory (non-regular files refused; caps 16 KiB and 80 B); verifies the signature on the copy and takes the version and this arch's hash from **the same copy**; runs `cache/<sha256>` if present; otherwise copies the binary into the cache directory, hashes the copy, renames it to `<sha256>` on a match, deletes older entries and runs it. Stale temp files are swept. It accepts future manifest formats it can verify (signature, an arch line, a hash). Floor: `/etc/serverdock/floor`, monotonic. Keys: `/etc/serverdock/keys/` is the only source, with a retired-keys list | D4b, D3, D5a, the overview, Footprint "Disk", ADR 0016 layout, ADR 0017 (the "stamped into the wrapper" line), step 1 (V12 extended, V16), steps 6a, 7 (`TestWrapperUsesNoTmpfs`, `TestParallelRootCommandsLeaveShmemUnchanged`, `TestWrapperVerifiesAndParsesTheSameManifestBytes`, `TestWrapperAcceptsAFutureFormatItCanVerify`, `TestWrapperRefusesBelowFloor`, `TestDowngradeNeverReaddsARetiredKey`), 10b (rotation after a compromise raises the floor) |
| C2-UPGRADE / INTERRUPTS (reviewer C2, systems N2) | (1) "already installed" and `install.sh`'s refusal apply only to a **complete** install: unit ours and current, enabled, active, no pending lifecycle event for that version; otherwise the normal path runs as a repair. (2) **The binary rename is the single commit point:** per-version manifests `serverdock-release-<V>.txt{,.sig}` are written **before** the binary; the wrapper accepts the binary if any signed manifest in `bin/` (at most two) lists its hash; the old pair is removed after the rename. (3) The lifecycle event is written **before** placement. (4) SIGINT, SIGTERM and SIGHUP are deferred during placement and unit writes; a run that dies after the stop prints "service stopped; re-run the same command to finish", and "the start continues" only once the restart was issued. (5) `TestKilledAfterEachStepThenRerunConverges` drives the real re-run commands (`serverdock upgrade` through the wrapper, and `install.sh`), including an interrupted fresh install | D2, D4a, D5, D5a, D7a, steps 6a, 6b, 11a |
| SEC C1 (tag provenance) | The maintainer creates the release tag **locally as a signed tag** (SSH or GPG, ideally on the hardware token), on a commit in their local `main`, after reviewing `git log` and `git diff <previous signed tag>..<commit>`. The rebuild runs from that local clone and commit. `make release-verify` checks that the draft names the same commit and that `git verify-tag` passes | D21, step 10b, ADR 0017 (custody, consequences reworded) |
| SEC C3 + reviewer C4 (trust wording) | Repair of a working install is `sudo serverdock upgrade --reinstall` (same version allowed). `install.sh --reinstall` is only for an install whose wrapper check fails or which has no binary left. `docs/install.md` and every refusal give a **verify-first** form. Reworded: updates and repairs of a working install do not trust a new `install.sh`; every `install.sh` run (fresh, `--reinstall` repair of a broken install, restore form 2) does, unless the operator uses the verify-first form. Added as an accepted risk | D4, D4a, D10, the website table, the Revision 1 SEC-H1 row note, Security notes, step 15, ADR 0017 |
| SEC C4 (one rule) | Every time root or root-owned code runs the installed binary, it goes through the wrapper's verified copy: D5's `version --json`, `install.sh` steps 2 and 4, D4, D9. The only exception is a deliberate version probe run as the `serverdock` uid with no capabilities, whose output is treated as untrusted. `TestRootNeverExecsDataBinDirectly` (a fake binary records its euid) | D4, D4b, D5, D9, the `install.sh` shape, steps 6a, 7 |
| REVIEWER C3 | Restore form 1 removes `serverdock.db`, `-wal` and `-shm` before extracting (a WAL replayed onto an older database corrupts it); a step 11b case with a stray `-wal` | D10, step 11b |
| Reviewer L1 | One more `EXTEND_TIMEOUT_USEC` when the migration runner returns, and the heartbeat continues until `READY`; the 10-minute cap counts migration time only | D8, step 2 |
| Reviewer L2, SEC L3 (floor) | The doer's floor is a build-time constant (`-ldflags`), enforced by the **outer** verifier (the installed binary in `upgrade`, the script in `install.sh`); a test checks that the stamp equals the manifest's `floor` line; `upgrade --downgrade-to` below the installed floor is refused without `--allow-below-floor` | D3, D5, steps 3, 8 |
| Reviewer L3 | Step 6a writes the shared fixtures, the Go half and the wrapper template; step 7 adds the script half | steps 6a, 7 |
| Reviewer L4 | Step 1's host list matches RV-M8 (adds Ubuntu 22.04 and 26.04) and confirms `openssl` on each cloud image | step 1 |
| Reviewer L5 | ADR 0017's "hashed bytes are the renamed bytes" carries the SEC-L1 qualifier | ADR 0017 |
| Reviewer L6, SEC L4 (build image) | Platform-specific digests (`--platform linux/amd64` on both sides), `GOTOOLCHAIN=local`, `-mod=readonly`; Go and Node tarballs fetched by SHA-256 from go.dev and nodejs.org onto a pinned Debian base; digest bumps only as reviewed PRs; a threat-model row | D21, steps 10a, 15 |
| Reviewer L7 | "The start continues" only after the restart was issued | D7a, step 6b |
| Reviewer L8 | The copy command's printout says it stops the service and how to start it again if the operator stops there | D10, the printout |
| Reviewer L10 | `release-preflight.yml` may need `contents: write` to read draft assets; settled in step 10a, with nothing else in that job | D21, step 10a |
| Reviewer L11 | Step 11 split into 11a (install, upgrade, repair, refusals, interrupts) and 11b (restore forms, the cap, lost TOTP, uninstall), both in batch H | steps 11a, 11b, Batching |
| RV-L7 (round 1) | Round 1 RV-L7 was: "the S4 re-base changes an approved budget; keep it as QM7a-13 for the maintainer and `footprint`; do not treat it as settled until it is answered." **Resolved:** the maintainer answered QM7a-13 (2026-12-06, as recommended) and `footprint` accepted it with conditions FP-5 (written re-base reason, median of at least 3 CI runs, tripwire 50 unchanged, S2 judged against 57.1 + 0.5) | Footprint budget; plan 0002 S4 row (step 15) |
| SEC L5 (downloads) | Caps: manifest 16 KiB, signature 80 B, binary ≤ the manifest's size; reads stop at size + 1. The Go client refuses https → http redirects. `install.sh` uses `curl --proto '=https' --proto-redir '=https' --max-filesize`. Plain http only for a loopback `--base-url` | D4a, D22, the `install.sh` shape, steps 7, 8 |
| SEC L6 | A non-default `DOCKER_HOST` is refused in M7a | D1, D11, step 4 |
| Systems N3 | `upgrade` stages under `/var/lib/.serverdock-install.*`, so the sweep covers it; `uninstall` takes `/run/serverdock-install.lock` | D4a, D5a, D16, step 8 |
| Systems N4, SEC L2 (hand-offs) | To plan 0010: a self-update whose manifest is signed by a key not in the root key set is refused and points to `sudo serverdock upgrade`; `/etc/serverdock/keys` and the wrapper are refreshed on the next root command or with `doctor --fix`, verified by the current keys; per-version manifest names keep root working through M7b's swap and rollback | hand-offs |
| FP2-2 | `upgrade` refuses before downloading if free space is below 2.5 × the manifest's binary size on the staging or `DATA` file system (D11's table); a test | D4a, D11, step 8 |
| FP2-3 | V3 records the unit's `memory.peak` over the full smoke (the `MemoryMax=512M` check, children included) | step 1 |
| Threat model (step 15) | Rows: tag provenance, the build image as a trust root, wrapper rollback (floor), refreshing `/etc/serverdock/keys`, `install.sh` trust for repairing a broken install | step 15 |

**Not resolved:** nothing. No new maintainer question; QM7a-14 needs only the pre-step-1 check.

## Revision 1 (review fixes)

2026-12-06. Round 1: `reviewer` REVISE, `security` REVISE, `systems` APPROVE with conditions, `footprint` APPROVE with conditions. The maintainer's answers to QM7a-1 to QM7a-13 are recorded [below](#maintainer-answers-2026-12-06). Where a reviewer offered options, the recommended one is applied and listed under [Decisions taken in Revision 1, for the maintainer to veto](#decisions-taken-in-revision-1-for-the-maintainer-to-veto).

### The biggest changes

1. **Updates go through the installed binary.** `sudo serverdock upgrade [--version V]` downloads the new release, verifies it with the installed binary's embedded keys, and runs the verified new binary's installer. `install.sh` is for fresh installs and repair; on an install that has a usable binary it points to `serverdock upgrade` and refuses without `--reinstall`.
2. **Root never runs a file the service user can change without checking it.** `/usr/local/bin/serverdock` is a root-owned wrapper that copies the installed binary into a root-only directory, checks the copy against the signed manifest kept beside it with a root-held key set (`/etc/serverdock/keys/`), and runs the copy.
3. **One rule for an existing `DATA`.** Downgrade and "reinstall over kept data" are one path guarded only by verification and the server's own compatibility check (`store.CheckCompatible`); `--downgrade-to X` is needed only as consent when a usable installed binary reports a newer version. The `DATA` copy excludes `bin/`, and both restore forms are tested literally.
4. **The maintainer rebuilds before signing.** Builds run in a pinned build image in CI and on the maintainer's machine; the maintainer signs only a manifest generated from their own build, after `make release-verify` shows it equals CI's byte for byte.
5. **Starts that cannot succeed stop.** Every deterministic start refusal exits with code 78, and the unit has `RestartPreventExitStatus=78`; the migration heartbeat is capped at 10 minutes, after which the server aborts the migration cleanly and exits 78.
6. **`--no-verify` is gone**, the mirror is a flag (`--base-url`), and `install.json` and the `.new` machinery are gone (`server.env` is written once and never touched).

### Findings → resolution

| ID | Finding | Resolution | Where |
|---|---|---|---|
| RV-H1 / SYS-H1 | Restore-then-downgrade breaks: the copied `DATA` contains `bin/`, and the binary lives in `DATA` | One "install over existing `DATA`" rule guarded by verification and `store.CheckCompatible` only; `--downgrade-to X` only as consent when a **usable** installed binary reports a newer version; the lifecycle event records what is known (`from: unknown`, `schema N`); the copy command has `--exclude=./bin`; step 11 follows the doc's two restore forms literally (extract over `DATA`; empty then extract); the orphan-removal warning (architecture.md, Failure-handling rules) in D10, `docs/install.md` and step 11; M7b note: state archives exclude `bin/` and `.prev` | D5, D10, steps 6a, 11, 15, hand-offs |
| SEC-H1 / RV-H2 | "Existing installs don't depend on GitHub" was false: re-running `install.sh` trusts the new script | Option (a): `sudo serverdock upgrade` (D4a). The installed binary, run as its own process after the wrapper's check, downloads and verifies with its own keys. `install.sh` on an install with a usable binary refuses and points to it, unless `--reinstall`. D4 says "the previously installed binary at `DATA/bin/serverdock`, run as its own process". `docs/security.md`'s "tampered `install.sh`" row (about line 220) is reworded in step 15. *Revision 2 (SEC C3):* updates and repairs of a working install (`serverdock upgrade`, `upgrade --reinstall`) do not trust a new `install.sh`; every `install.sh` run (fresh, `--reinstall` repair of a broken install, restore form 2) does, unless the operator uses the verify-first form | D4, D4a, D5, steps 8, 15 |
| SEC-H2 | The maintainer would sign whatever CI built | Mandatory local rebuild (D21): the maintainer checks tag → commit, builds in the pinned build image from their own clone, regenerates the manifest including the stamped `install.sh` and wrapper, runs `make release-verify` (byte diff against CI's manifest), signs only their own manifest. V11 is **no-fallback**: the Go binary with the embedded SPA must be bit-identical between CI and the local build | D21, ADR 0017, steps 1, 10b |
| SYS-H2 | `Restart=always` plus a start timeout loops forever with every app offline (migrations run before the proxy) | Exit code **78** for every deterministic start refusal (database newer than the binary, migration checksum or gap, foreign-key violation, no space for the pre-migrate backup, bad flag, bad token file, refused data directory, the migration cap); `RestartPreventExitStatus=78` in the unit; at the cap the server cancels the migration (transaction rolled back, the backup `.tmp` removed), logs why and exits 78; the installer says whether systemd will retry. M7b note: trial and rollback exits never use 78 | D7, D8, the unit, step 2, hand-offs |
| RV-H3 | `admin reset` is refused as root on a systemd install, and `serverdock` has no login shell | Documented form `sudo -u serverdock serverdock admin reset --data /var/lib/serverdock`; the refusal prints that exact command (also `audit verify` and every other command that must run as `DATA`'s owner); the wrapper runs the installed binary directly for a non-root caller; step 11 scenario "lost TOTP → reset → sign in" | D14a, steps 2, 7, 11, 15 |
| SYS-M1 | D8's departure confirmed, but the cap must bound the outage | Heartbeat (60 s windows every 20 s) while the runner's goroutine runs; **cap 10 minutes** (revisit at M8); at the cap self-abort and exit 78; tests: cap reached → no `READY`, exit 78, no restart; `systemctl stop` mid-migration → clean rollback, no backup `.tmp` | D8, step 2 |
| SYS-M2 + RV-M1 | Installer not resumable; incomplete runs undefined | Fixed write order (D5a); "re-running the same command always finishes an interrupted run"; an incomplete fresh install is finished as fresh, reusing what exists; anything the guards do not cover is refused with an explanation; `TestKilledAfterEachStepThenRerunConverges`; `lifecycle.json` events carry `to` and an event id, are recorded only if `to` equals the starting binary's version, and the audit row is idempotent on the event id; leftovers (`bin/.serverdock.new.*`, stale staging directories) swept at install start, with M7b's names reserved; `status` and `doctor` flag "the running binary is not the installed one" | D5a, D19, steps 5, 6a, 6b |
| SYS-M3 | The downgrade guard must be exactly the server's check | `store.CheckCompatible(dir)` exported, read-only, calling `verifyApplied`; the target binary runs it on `DATA`; an installed binary whose `version --json` fails, times out or is missing is "no usable binary" | D5, steps 2, 6a |
| SYS-M4 | No timeouts on external calls; the installer can hang or die with the SSH session | Timeouts on every external call (installed binary 10 s, Docker 10 s, `systemctl show` 5 s); `systemctl restart --no-block`, then a 1 s poll of `ActiveState`, `SubState`, `Result`, `StatusText` that prints each new `STATUS=`, overall limit `TimeoutStartSec` + the cap + 60 s; on Ctrl-C, SIGHUP or a dropped SSH session: "the start continues; check `sudo serverdock status`"; SIGHUP ignored during writes | D7a, step 6b |
| SYS-M5 | `install.json` and the `.new` machinery are code for little value | Removed. `server.env` is written once if missing and never touched; changed defaults are announced in the CHANGELOG. Fresh detection (RV-L2) uses files that exist anyway, so `install.json` is not kept | D6, ADR 0016 |
| SEC-M1 | Root runs a binary the service user can write | The signed manifest and signature are kept beside the binary (`DATA/bin/serverdock-release.txt{,.sig}`); a root-held key set in `/etc/serverdock/keys/` (root, 0644); `/usr/local/bin/serverdock` is a root-owned wrapper that copies the binary into `/run/serverdock-cli/` (root, 0700; *superseded in Revision 2 by `/var/lib/serverdock-cli/`, D4b*), verifies the signature and the copy's hash, and runs the copy; refusal on mismatch; `doctor` reports it; `openssl` required in every non-fresh mode | D4b, steps 6a, 7, 9 |
| SEC-M2 | `SupplementaryGroups=` taken from the socket's group unchecked | Resolve the socket (honour `DOCKER_HOST`; refuse `tcp://` and rootless sockets), `Lstat`, require a socket owned by uid 0 with mode 0660; refuse gid 0 and the groups `root`, `sudo`, `wheel`, `adm`; otherwise require the group to be named `docker` or given with `--docker-group`; a test per refusal | D1, D11, step 4 |
| SEC-M3 | Docker's apt key fetched and parsed on the host | Docker's armoured key ships inside the signed release (`docker.asc`, a manifest entry); its bytes are written to `/etc/apt/keyrings/docker.asc` (0644); a test pins its SHA-256 and confirms the fingerprint; nothing fetched or parsed on the host; `VERSION_CODENAME` and arch allowlisted; only `https://download.docker.com/linux/{debian,ubuntu}`; `apt-get` with `</dev/null`; accepted risk: a permanent root-trusted apt source | D12, step 7 |
| SEC-M4 | `--no-verify`; an environment-variable mirror | `--no-verify` removed (`openssl` comes with `ca-certificates` on every target; the refusal says how to install it); the mirror is `--base-url` (sudo's `env_reset` drops environment variables) | D4, D22 |
| SEC-M5 | `doctor --bundle` could leak through drop-ins and free text | Drop-ins as file names and directive names only, every `Environment=`/`EnvironmentFile=`/`ExecStart=` value redacted; pattern redaction (URL userinfo, `Authorization`/`Bearer`, PEM blocks, ServerDock token prefixes, `token=`, `password=`, `secret=`); output opened `O_CREAT|O_EXCL|O_NOFOLLOW` 0600; `TestBundleSentinels` extended (drop-in secret, userinfo URL, API token) | D15, step 9 |
| RV-M2 | Plan 0002's operating rules not carried | `df -h` before each update, prune old images by hand with care for rollback images, the SSH tunnel or a 443 allowlist, the copy-`DATA` rule: in the update printout, `docs/install.md`, `README.md` and the site wording; a traceability row | D10, the printout, website table, Traceability |
| RV-M3 | Site lists distributions without evidence; no source for Docker on Ubuntu 26.04 | The site, README and CHANGELOG list only distribution/arch pairs with a recorded real install ("Install evidence" table in research 07; a site test checks the list against it). Docker's Ubuntu page lists "Resolute 26.04 (LTS)" ([Docker docs](https://docs.docker.com/engine/install/ubuntu/)), so 26.04 stays if step 16 records an install. M4a flips to done only if gate 3 passed. The flipped wording says there are no ServerDock state backups yet | website table, steps 16, 17 |
| RV-M4 | No check before publishing | `release-preflight.yml` (`workflow_dispatch`): after the `.sig` upload, downloads the draft assets with the job token, serves them on loopback, and installs from them with `--base-url` on fresh amd64 and arm64 runners; `RELEASING.md` makes publishing depend on it; the post-publish `release-check.yml` stays | D21, step 10a |
| RV-M5 | The copy instruction came before the jobs state | The printout and the docs show jobs and "wait for running jobs to finish" **before** the copy instruction | D9, D10, the printout |
| RV-M6 | A failed unit could refuse to start again | The installer runs `systemctl reset-failed serverdock` before the restart | D7a |
| RV-M7 | Steps 6 and 9 too large; step 7 deserves its own review | Step 6 → 6a (detection, guards, refusals, placement) and 6b (prompts, start, printout, lifecycle writer); step 7 alone; step 9 → 10a (workflows) and 10b (`RELEASING.md`, the weekly reproducibility job, SEC12); batch table redone | Steps, Batching |
| RV-M8 | The hosts for steps 1 and 16 were not named | Fresh throwaway VMs created by the maintainer on Hetzner Cloud (Debian 12, Debian 13, Ubuntu 22.04, 24.04, 26.04, and an arm64 instance) for steps 1 and 16; V13 needs a provider with a real 1 GB plan (QM7a-14); without one, the 800 MiB threshold is labelled a guess | steps 1, 16, QM7a-14 |
| FP-1 | Health client details | `DisableKeepAlives`, `CloseIdleConnections` after the check, a time-based deadline of at least 30 s (sized from V14, time to `READY` on the smallest host) | D7, step 2 |
| FP-2 | The D8 ticker must be gone after start | Ticker stopped when the runner returns; `TestGoroutineCountAfterReadyEqualsM4aIdle` | step 2 |
| FP-3 | Docker data root: an unprivileged `statfs` likely fails; thresholds disagreed; one disk counted twice | Docker's data root is **out of the Overview until M8** (root-only in `install --check` and `doctor`); one threshold table for install, `doctor` and the Overview; checks dedupe on `st_dev`; V15 records whether the service user can `statfs` the data root | D11, D16a, step 12 |
| FP-4 | Budget lines missing | `install.sh` ≤ 400 lines and 20 KiB, the wrapper ≤ 80 lines, CI-checked with a POSIX-only test; binary gzip ≤ **21.5 MB** for M7a; the SBOM tool is installed with `go install` outside the module and a CI check proves `go.mod`, `go.sum` and `go mod graph` unchanged | Footprint budget, steps 7, 10a |
| FP-5 | QM7a-13 conditions | Accepted, with the written re-base reason in plan 0002's S4 row and in architecture.md ("S4 measured 48.0 MB on M4a CI; allocation re-based from 46.9 to 48.0 + 0.5; tripwire 50 unchanged"); judged on the median of at least 3 CI runs; a single run in (48.5, 50) is a warning; S2 judged against 57.1 + 0.5; M8's collector needs its own allocation | Footprint budget, step 15 |
| FP-6 | Reproducibility job cost; idle RSS row | One CI rebuild job only: **weekly** (and on changes to the build files), artifact retention ≤ 7 days, nothing kept; the release itself is cross-checked by the maintainer's rebuild (SYS-L8); step 16 records the systemd-installed idle RSS as a required row in research 07; Background work gets the start-up-only rows (D7 health request, D8 heartbeat, `lifecycle.json` read); swap warning below 1.5 GiB RAM; `MemAvailable` shown | Footprint budget, steps 10b, 15, 16 |
| RV-L1 | Onboarding server checks: where | Stated departure: the server checks live on the Overview, not in the first-run screens (they matter after setup too) | D16a |
| RV-L2 | `install.sh`'s fresh rule vs Go's | One conservative rule (fresh = no unit file, no `/var/lib/serverdock`, no `serverdock` user), implemented in both and tested together (`TestScriptAndGoAgreeOnFresh`) | D5, steps 6a, 7 |
| RV-L3 | Format versions | `lifecycle.json` and `status --json` carry `"format": 1`; a binary that finds a higher format reads what it knows, never rewrites the file, and logs it | D14, D19 |
| RV-L4 | Failed upgrade events overwritten | `lifecycle.json` holds up to 8 events (4 KiB cap), oldest dropped with a dropped count | D19 |
| RV-L5 | Flags through a pipe | `curl … \| sudo sh -s -- --flags` documented and tested | D22, step 7 |
| RV-L6 | ADR 0017's minisign and cosign rows | Minisign's SLH-DSA default kept with its source (`security` confirmed it); the cosign row now says keyed and PIV signing exist but need a custom build | ADR 0017 |
| SYS-L1 | StartLimitBurst and M7b | Written down: `StartLimitBurst` must stay ≥ M7b's attempts + 2 (3 + 2 = 5) | the unit notes, hand-offs |
| SYS-L2 | OOMScoreAdjust; MemoryMax | `-500` confirmed; `MemoryMax=512M` added (a leak cannot take the host's memory; far above the 200-name peak of about 90 MiB); checked in V3; *Revision 3:* `MemoryHigh=256M` + `MemoryMax=384M` | the unit |
| SYS-L3 | Drop-ins can override hardening | `install` and `doctor` compare the effective `systemctl show` values with ours and warn on each override | D11, D15, step 4 |
| SYS-L4 | `READY` vs the boot pass | Stated: `deploy.ResolveInterrupted` runs before any listener, so `READY` already comes after interrupted jobs are settled; a test pins the order | D7, step 2 |
| SYS-L5 | `status --json` format | `"format": 1` (with RV-L3) | D14 |
| SYS-L6 | Uninstall and jobs; resumable uninstall | The jobs prompt (D9) before uninstall; each uninstall step is idempotent and a re-run finishes | D16, step 8 |
| SYS-L7 | One code path | One install path with guards; mode names are only for printing | D5 |
| SYS-L8 | Steps 11–13 as small PRs; one rebuild job | The Y4 copy (step 13) and the security split (step 14) land as **separate small PRs** with their own reviews, any time before step 15; the Overview checks (step 12) stay in the milestone because they use `internal/checks`. One rebuild job (FP-6) | Steps, Batching |
| SEC-L1 | The "hashed bytes are renamed bytes" claim | Reworded: it covers the network and the staging directory, not a hostile service uid (root-equivalent anyway); the service is **stopped before placement**; mode and owner set with `fchmod`/`fchown` on the open descriptor | D4, step 6a |
| SEC-L2 | Downloaded names | A downloaded name must equal exactly `serverdock-linux-<arch>`, `install.sh` or `docker.asc`; a leading `.` or `/` is refused | D3, step 3 |
| SEC-L3 | `RELEASING.md` details | Keys generated on the device, PIN and touch for every signature, PIV attestation certificates committed, key ids published outside releases (README, the site, `SECURITY.md`) | step 10b, ADR 0017 |
| SEC-L4 | Security floor | The manifest carries `floor X.Y.Z`; installing or upgrading to a version below the floor of the binary or script doing it is refused unless `--allow-below-floor`, which is recorded in the lifecycle event | D3, D5 |
| SEC-L5 | More unit confinement | `NoExecPaths=/` with `ExecPaths=/var/lib/serverdock/bin/`, `PrivateIPC=yes`, `RemoveIPC=yes`, `ProtectProc=invisible`, each checked in V3 | the unit, step 1 |
| SEC-L6 | Immutable releases and a tag ruleset | Maintainer actions, listed in step 10b and `RELEASING.md`: enable GitHub immutable releases and a ruleset protecting `v*` tags | step 10b |
| SEC-L7 | Staging cleanup; child stdin | The Go side removes the `--stage` directory; every child process runs with `</dev/null` | D4, step 6b |
| SEC-L8 | Purge safety | The service is stopped before purge; removal goes through `os.Root` (openat-based; the toolchain is Go 1.27), so nothing outside `DATA` can be reached | D16, step 8 |
| SEC (threat model) | Step 14 additions | A10 rows: maintainer workstation, GitHub or Action compromise during the draft window, the upgrade path's trust, the mirror, Docker's apt repository, the installed-binary integrity check; accepted risks updated; G11 and G14 close only when their tests exist | step 15 |

### Decisions taken in Revision 1, for the maintainer to veto

1. **`sudo serverdock upgrade`** is the update command (SEC-H1 option a); `install.sh` refuses on an install with a usable binary unless `--reinstall`.
2. **A root-owned wrapper** at `/usr/local/bin/serverdock` that copies, verifies and runs the binary for root (SEC-M1), with keys in `/etc/serverdock/keys/`. This makes `openssl` a requirement for root commands on an installed system.
3. **One "install over existing `DATA`" rule**; `--downgrade-to` only as consent (RV-H1/SYS-H1).
4. **Mandatory local rebuild before signing, in a pinned build image**; signing only the local manifest (SEC-H2). This needs a container runtime on the maintainer's machine.
5. **Exit code 78 with `RestartPreventExitStatus=78`** for deterministic start refusals; **a 10-minute migration cap** (SYS-H2, SYS-M1).
6. **`--no-verify` removed**; the mirror is `--base-url` (SEC-M4).
7. **No `install.json`, no `.new` files**; `server.env` written once (SYS-M5).
8. **Docker's apt key ships in the signed release** (SEC-M3).
9. **One CI rebuild job (weekly)**; each release is cross-checked by the maintainer's rebuild, not by a second CI build (FP-6, SYS-L8).
10. **`MemoryMax=512M`** in the unit (SYS-L2); Revision 3 replaces it with `MemoryHigh=256M` + `MemoryMax=384M`.
11. **The Y4 copy and the security-doc split as separate small PRs** (SYS-L8).
12. **Docker's data-root free space out of the Overview until M8** (FP-3).

### Rejected or narrowed

- **Nothing rejected.**
- **Narrowed:** SEC-M1's "copy" is made per command by the wrapper (a copy into `/run/serverdock-cli/`, checked each time; *superseded in Revision 2 by a root-only disk cache, `/var/lib/serverdock-cli/`, see D4b*), not kept as a second permanent root-owned binary: a permanent copy would go stale after M7b's self-update swaps `DATA/bin/serverdock`.
- **Reconciled:** FP-6 (make the nightly job weekly) and SYS-L8 (keep only one rebuild) are both met by keeping the weekly job and dropping the release-time CI double build, since the maintainer's rebuild now cross-checks every release.

## Maintainer answers (2026-12-06)

Given directly to the coordinator in chat on 2026-12-06:
- **QM7a-1:** install shape as ADR 0016: accepted.
- **QM7a-2:** ECDSA P-256 on two hardware tokens; the maintainer signs locally; CI never signs: accepted.
- **QM7a-3 to QM7a-12:** as recommended: the five distributions on amd64 and arm64; `v0.1.0` and `-rc.N`, a minor per milestone; Docker only after asking, from Docker's repository; the setup token is not printed; the site flips after v0.1.0, stage "Early use (pre-1.0)"; GitHub release URLs only; one stateless app plus one app with a disposable database for the pre-dogfood run (the maintainer names them at step 16); S11 to M8's entry; the Y4 debounce later; the thresholds.
- **QM7a-13:** as recommended, with `footprint`'s conditions (FP-5).
- **QM7a-14:** a throwaway Hetzner VM for V13. **Before step 1, check that Hetzner Cloud still sells a 1 GB plan** (`reviewer` believes CX11 was retired); if it does not, V13 keeps the "guess" label for the 800 MiB threshold until M9's 1 GB run.
- **QM7a-15:** no veto on the twelve Revision 1 decisions.

## Entry gate

1. **M4a is merged** (`28efb70`, PR #35) with its CI bench recorded. Met. Its still-open exit items move into M7a's release gates (step 16).
2. **This plan is approved by `reviewer`,** with sign-off from `security` (required), `systems` (required) and `footprint`.
3. **The maintainer has answered QM7a-1 and QM7a-2.** Met (2026-12-06). QM7a-14 is due before step 1's V13; QM7a-15 before the round 2 review.
4. **Step 1 gate:** step 1 finishes before any other step starts; its findings go into this plan as Revision 2. A finding against a **no-fallback** item stops the milestone until the plan is revised; a **named-fallback** item takes its fallback, reviewed by the step's reviewers.

## Goal

1. **One command installs a verified, signed release** on a fresh Debian or Ubuntu VPS (amd64 or arm64) with Docker Engine 25 or later, as a hardened systemd service, and reports success only once the server has said it is ready.
2. **`sudo serverdock upgrade` updates in place** (or, with consent, installs an older release over a restored `DATA`), keeping `DATA` and the user's configuration, verified by the installed binary's own keys, refusing what is unverifiable, below the security floor or incompatible with the database, and saying honestly what happened. Re-running `install.sh` finishes an interrupted install and, with `--reinstall`, repairs a broken one.
3. **Lifecycle commands that tell the truth:** `status`, `start`, `stop`, `upgrade`, `uninstall` (a dry run first), `doctor`, `doctor --bundle` (redacted, secrets excluded), `bench`, `verify-manifest`, `version --json`.
4. **A release pipeline** that builds reproducible amd64 and arm64 binaries in a pinned build image, publishes checksums, attestations and an SBOM, and is **signed by the maintainer with a hardware key over a manifest from the maintainer's own rebuild**.
5. **v0.1.0 is the early usable version**, released only after its gates (step 16).
6. **The docs and the website say so, honestly,** only once the release is published, listing only what was really installed.
7. **Footprint:** no new timer, goroutine or cache at idle; no new runtime dependency; S2 judged against 57.1 + 0.5 MB, S4 against 48.0 + 0.5 MB; binary ≤ 21.5 MB gzip.

## Out of scope

- **Self-update, the trial boot and automatic rollback** (M7b, ADR 0018). `serverdock upgrade` re-installs; it keeps no `.prev` and does not roll back on its own.
- **ServerDock state backups, the daily housekeeping job, rehearse restore, `state restore`** (M7b). Until M7b the operator copies `DATA` by hand before each update.
- **App-data backups** (M6). Early use stays limited to apps whose data is disposable or backed up elsewhere.
- **Disk alerts, automatic image cleanup, "update available"** (M8). M7a only shows low free space for `DATA` at read time.
- **A container image as a supported install**, other distributions, 32-bit ARM, IPv6-only hosts without a mirror, air-gapped installs (Phase 5), remote-agent installs (Phase 2).
- **Automatic removal of apps on uninstall** (the exact Docker commands are printed).
- **Signing in CI**, keyless signing, any key handled by an agent, and **`--no-verify`**.
- **Installing or upgrading Docker without asking**, the convenience script, changing an existing Docker.
- **A docs site and the first-deploy guide** (M9); M7a writes `docs/install.md`, which the existing site renders.
- **The M4a scaled pause debounce, the renewals-after-a-failed-load measurement, the M3b S10/S11 scripts** (QM7a-10, QM7a-11).

## Decisions

1. **D1. Install shape (ADR 0016, accepted by the maintainer).** A systemd service `serverdock.service` (`Type=notify`, `Restart=always`, `RestartPreventExitStatus=78`), run by a static system user `serverdock`, ports 80 and 443 through the ambient `CAP_NET_BIND_SERVICE`, a hardened unit. `DATA` is `/var/lib/serverdock` (0700); the binary is `/var/lib/serverdock/bin/serverdock`, with its per-version signed manifests `serverdock-release-<V>.txt{,.sig}` beside it (at most two pairs); `/usr/local/bin/serverdock` is a root-owned wrapper (D4b) with a root-only disk cache, `/var/lib/serverdock-cli/`; root's key set is in `/etc/serverdock/keys/` and its floor in `/etc/serverdock/floor`. **Docker access** comes from `SupplementaryGroups=` with a checked group (SEC-M2): the socket is the default `/var/run/docker.sock` (**a non-default `DOCKER_HOST` is refused in M7a**, SEC L6; `tcp://` and rootless sockets too), `Lstat`ed, and must be owned by uid 0 with mode 0660; gid 0 and the groups `root`, `sudo`, `wheel`, `adm` are refused; otherwise the group must be named `docker` or be given with `--docker-group NAME`. The unit file is ours and replaced on install; user changes go in drop-ins or in `/etc/serverdock/server.env`.

2. **D2. `install.sh` bootstraps a fresh install; the verified binary installs.** The script (POSIX `sh`, ≤ 400 lines and 20 KiB, shellcheck-clean) checks root, Linux, systemd, architecture and tools; on a **complete** install (our current unit, enabled and active, a binary that passes the wrapper's check, no pending lifecycle event for its version) it refuses and prints `sudo serverdock upgrade`, or `sudo serverdock upgrade --reinstall` to repair (C2, SEC C3); an incomplete install continues on the normal path as a repair; `--reinstall` is accepted only when the wrapper's check fails or no binary is left; otherwise it downloads the manifest, signature and binary into a root-owned staging directory, verifies them with `openssl`, offers Docker when it is missing or older than 25 (after asking), and runs the **verified** binary: `serverdock install --check`, then `serverdock install`. `install`, `upgrade` and `verify-manifest` are recorded CLI exceptions beside `admin reset` and `state restore`.

3. **D3. Signing (ADR 0017, accepted by the maintainer).** One strict text manifest per release binds the version, the security floor, and the OS, arch, file name, size and SHA-256 of every artifact (the binaries, `install.sh`, `docker.asc`); a file name must be exactly `serverdock-linux-<arch>`, `install.sh` or `docker.asc` (no leading `.` or `/`). A DER ECDSA P-256 signature over it. A key set (current and next) embedded in the binary, stamped into `install.sh`, and written to `/etc/serverdock/keys/`, **the wrapper's only key source** (the wrapper carries no keys of its own). A root-owned `/etc/serverdock/keys/retired` lists retired key ids, and **no install, including a downgrade, ever re-adds a key on that list** (SEC L2). Each binary and `install.sh` also carry their own floor as a **build-time constant** (`-ldflags`); a test asserts it equals the manifest's `floor` line, and the **outer** verifier enforces it (the installed binary in `upgrade`, the script in `install.sh`) (reviewer L2, SEC L3). The maintainer signs locally, with a hardware key, a manifest **generated from their own rebuild of a locally signed tag** (D21). GitHub attestations and an attested CycloneDX SBOM are an extra (closes G14).

4. **D4. Verification rules.**
   - **Fresh install:** `install.sh` verifies the manifest with `openssl dgst -sha256 -verify` against its embedded keys, requiring exit status 0 **and** `Verified OK`; without `openssl` it refuses and says how to install it (`apt-get install openssl`). There is **no `--no-verify`**.
   - **Update (`serverdock upgrade`, D4a):** the **previously installed binary at `DATA/bin/serverdock`, run as its own process** (for root, through the wrapper's check, D4b), verifies the new manifest with **its own** embedded keys before anything else runs.
   - **Repair of a working install** is `sudo serverdock upgrade --reinstall` (same version allowed; verified like an update). **`install.sh --reinstall`** is only for an install whose wrapper check fails or which has no binary left: `openssl` with the script's keys; every verifier that can run must pass. **Trust (SEC C3):** updates and repairs of a working install do not trust a new `install.sh`; every `install.sh` run (fresh, `--reinstall` repair of a broken install, restore form 2) does, unless the operator uses the **verify-first form**: download `install.sh`, `serverdock-release.txt` and its `.sig`; `openssl dgst -sha256 -verify /etc/serverdock/keys/<id>.pem` (or the key published in `SECURITY.md`) `-signature serverdock-release.txt.sig serverdock-release.txt`; check `install.sh`'s SHA-256 against its line; then run it. `docs/install.md` and every refusal message show this form.
   - **One rule for root (SEC C4):** every time root or root-owned code runs the installed binary (D5's `version --json`, `install.sh` steps 2 and 4, D4, D9), it goes through the wrapper's verified copy (D4b). The only exception is a deliberate version probe run as the `serverdock` uid with no capabilities (`setpriv`/`runuser` with an empty capability set, 10 s timeout), whose output is treated as untrusted and used only to pick a printed name and the consent rule. `TestRootNeverExecsDataBinDirectly` (a fake binary records its euid).
   - The manifest's version equals the requested version; its floor is respected (D5); its entry for this OS and arch names the file downloaded.
   - **Placement (the binary rename is the single commit point, C2):** the service is **stopped first**; the target's per-version manifest and signature, `serverdock-release-<V>.txt{,.sig}`, are written into `DATA/bin/` **before** the binary (atomically, through descriptors); the verified binary then copies itself into a temporary file in `DATA/bin/`, sets mode and owner with `fchmod`/`fchown` on the open descriptor, hashes the bytes through that descriptor against the manifest, fsyncs, renames it to `bin/serverdock`, and fsyncs the directory; only then is the previous version's manifest pair removed. At most two pairs exist at any moment, and the wrapper accepts the binary if either signed manifest lists its hash, so root keeps working at every point of an interrupted placement (and through M7b's swap and rollback). Nothing is followed through a symlink. **This protects against the network and the staging directory, not against a hostile service user**, who is root-equivalent through Docker anyway (SEC-L1).
   - The Go side removes the staging directory when it finishes; every child process runs with `</dev/null` (SEC-L7).

5. **D4a. `serverdock upgrade [--version V] [--reinstall] [--downgrade-to V] [--allow-below-floor] [--base-url URL] [--yes]`** (root). It runs from the installed binary (through the wrapper), downloads `serverdock-release.txt` (latest: `…/releases/latest/download/`; else `…/releases/download/vV/`) and its signature into a root-owned staging directory `/var/lib/.serverdock-install.XXXXXX` (so D5a's sweep covers it, systems N3), verifies them with its own keys, enforces **its own build-time floor** (a target below it, or `--downgrade-to` below the installed floor, is refused without `--allow-below-floor`), checks free space (refused before downloading if the staging or `DATA` file system has less than 2.5 × the manifest's binary size **plus the size of `serverdock.db` and its `-wal` on `DATA`'s file system**, FP2-2; Revision 3: the migration backup copies the database; `/var/lib/serverdock-cli`'s file system is checked too when it differs), downloads the binary for this arch, checks its hash, and runs `<new> install --stage …`, which verifies again with **its** keys (a second check) and continues as D5. **Downloads (SEC L5):** the manifest is capped at 16 KiB and the signature at 80 B, the binary at the manifest's size; every read stops at size + 1 and fails; the HTTP client refuses a redirect from https to http; plain http only for a loopback `--base-url`. A release whose version equals the installed one says "already installed" and exits 0 **only when the install is complete** (our current unit, enabled and active, no pending lifecycle event for that version); otherwise, and always with `--reinstall`, it continues as a repair (C2). When the installed binary has the M7b `self-update` capability, `upgrade` hands over to `serverdock update` (M7b defines it).

6. **D4b. The root wrapper** (`/usr/local/bin/serverdock`, root, 0755, POSIX `sh`, ≤ 80 lines), revised in Revision 2 (WRAPPER). The copy lives in a **root-only disk cache, `/var/lib/serverdock-cli/`** (root, 0700, created by the installer, outside `DATA`, not writable by the service under `ProtectSystem=strict`), not in `/run`: on Debian and Ubuntu `/run` is a `noexec` tmpfs of about 10 % of RAM, which would refuse the `exec`, fill up with `upgrade`'s nested `status --json`, and pin unswappable memory. For root, per command:
   0. (Revision 3) Set `PATH=/usr/sbin:/usr/bin:/sbin:/bin` first; no `SD_*` environment override is read.
   1. `Lstat` the cache directory (root-owned, 0700, not a link) and make a root-only temp directory inside it; sweep stale temp entries there.
   2. Copy every `DATA/bin/serverdock-release-*.txt` and its `.sig` **once each** with `cat <src >dst` into the temp directory (a source that is not a regular file is refused; caps 16 KiB and 80 B, larger is refused). **Every copy is size-capped** (`head -c cap+1`) and the copy's size is checked, so a FIFO or `/dev/zero` swapped in between the check and the copy cannot hang it or fill the disk; the binary's cap is 2 × the manifest's stated size (Revision 3).
   3. Verify each signature with `openssl` (**exit status 0 and the output `Verified OK`**, V10) against `/etc/serverdock/keys/*.pem` (minus the ids in `keys/retired`, matched with `grep -qxF`) **on the copy**, and take the version and this arch's SHA-256 from **that same copy** (`TestWrapperVerifiesAndParsesTheSameManifestBytes`). The wrapper needs only the signature, an arch line and a hash, so it **accepts a future manifest format it can verify** this way. A manifest whose version is below `/etc/serverdock/floor` (root 0644; it holds the **security floor**, the highest manifest `floor` line ever installed, **never an installed version**: every root install sets it to max(current value, the installed manifest's `floor` line), so ordinary downgrades and M7b's rollback to the previous release still run; it is lowered only by an explicit, recorded `--allow-below-floor`, SEC L1) does not count.
   4. If **exactly one** manifest verifies and `cache/<sha256>` exists for its hash, `exec` it. When two pairs verify (an interrupted placement, or M7b's swap and rollback window), the cache is never used: the wrapper always copies and hashes `DATA/bin/serverdock`, so root runs the installed binary, not an older cached one (`TestWrapperWithTwoPairsRunsTheInstalledBinary`; security round 2 clarification). Otherwise copy `DATA/bin/serverdock` into the temp directory, hash the copy, and if a verified manifest lists that hash, rename it to `cache/<sha256>` (root, 0700), delete older cache entries, and `exec` it.
   On any mismatch it refuses: "the installed binary does not match a signed manifest; repair with `install.sh --reinstall` (verify it first: docs/install.md)". For a **non-root caller** (for example `sudo -u serverdock serverdock admin reset`) it runs `DATA/bin/serverdock` directly: that user can change the file anyway, so a check adds nothing. `doctor` reports the same check. The first root command after an update pays a 57 MB copy and hash (about 0.2 s); later ones pay only the manifest checks. Tests: `TestWrapperUsesNoTmpfs`, `TestParallelRootCommandsLeaveShmemUnchanged` (three parallel root commands; `Shmem` in `/proc/meminfo` unchanged).

7. **D5. Install modes: one path with guards** (SYS-L7; mode names are only printed). The target binary decides from what it finds: the unit file (with our header), the `serverdock` user, `DATA/serverdock.db`, and the installed binary's `version --json`, run through the wrapper's verified copy or as the capability-less `serverdock` probe (D4, SEC C4; 10 s timeout; a failure, a timeout, a wrapper refusal or no binary means **no usable binary**). **Complete install** (for "already installed" and `install.sh`'s refusal): our current unit, enabled and active, a usable binary, no pending lifecycle event for its version. Guards, in order:

   | Guard | Refused when |
   |---|---|
   | ownership | a `serverdock.service` without our header; `DATA` owned by another uid or not 0700 (the exact `chown`/`chmod` command is printed, never run) |
   | verification | D4 not met |
   | floor | the target is below the build-time floor of the **outer** verifier (the installed binary in `upgrade`, the script in `install.sh`), or a downgrade goes below `/etc/serverdock/floor`, unless `--allow-below-floor` (recorded; `--allow-below-floor` is the only thing that lowers `/etc/serverdock/floor`. A downgrade at or above the floor needs only the consent rule: `--downgrade-to` when a usable newer binary exists, nothing in restore form 2) |
   | compatibility | `DATA` has a database and the **target** binary's `store.CheckCompatible(DATA)` fails (newer schema, checksum or gap): the server's own check, read-only (SYS-M3) |
   | consent | a **usable** installed binary reports a **newer** version and `--downgrade-to` does not name the target |
   | M7b | the installed binary has `self-update` and the target is newer (use `serverdock update`); `DATA/update.json` in `trial` or `rolling_back` (every case) |
   | concurrency | another installer holds `/run/serverdock-install.lock` (flock) |

   Then one path: prompts (D9, D10), write order (D5a), start (D7a). Printed names: **fresh** (no `DATA` database), **repair** (same version), **upgrade** (newer), **downgrade** (older, with consent), **install over existing `DATA`** (no usable binary; `from: unknown`). **Fresh detection** is one conservative rule shared by `install.sh` and Go (RV-L2): fresh = no unit file, no `/var/lib/serverdock`, no `serverdock` user. An incomplete fresh install (some of those exist, no database) is finished as fresh, reusing what exists. **Anything the guards do not cover is refused with an explanation.** Every run says which case it is before changing anything.

8. **D5a. Write order and resumability** (SYS-M2, RV-M1; revised in Revision 2, C2). (1) checks and prompts, nothing written; (2) the `serverdock` user and group (**home `/var/lib/serverdock`**, F5: systemd then sets `HOME` to `DATA`, which V4 depended on), `DATA` (0700), `DATA/bin/`, `/etc/serverdock/`, `keys/` (new keys added, retired ones never re-added), `/var/lib/serverdock-cli/` (root 0700), `server.env` if missing; (3) sweep leftovers: `DATA/bin/.serverdock.new.*` (M7a's temporary name; M7b's names `serverdock.new` and `serverdock.prev` are reserved and never swept by M7a), staging directories `/var/lib/.serverdock-install.*` older than an hour, stale wrapper temp entries; (4) **append the event to `DATA/lifecycle.json`** (D19), **before** placement: only a binary whose version equals `to` ever records it, and `status` shows it as pending until then; (5) stop the service; place the per-version manifest pair, then the binary (the commit point), then remove the old pair (D4); (6) our unit atomically, then the wrapper and `/etc/serverdock/floor` atomically; (7) `daemon-reload`, `enable`, `reset-failed`, `restart --no-block`, wait (D7a). **SIGINT, SIGTERM and SIGHUP are deferred from the stop in (5) to the end of (6)**; if the run dies after the stop and before the restart is issued, the next output (or the re-run) says "the service is stopped; re-run the same command to finish". **Re-running the same command always finishes an interrupted run**: every step checks what is already there and does only what is missing. `TestKilledAfterEachStepThenRerunConverges` kills the run after each step and drives **the real re-run commands** (`sudo serverdock upgrade` through the wrapper, and `install.sh`), including an interrupted fresh install.

9. **D6. Never touch the user's configuration** (SYS-M5). `server.env` is written once, when missing, and never changed; a changed default is announced in the CHANGELOG. Drop-ins are never touched. Our unit file is always replaced and says so in its header.

10. **D7. Success only after `READY=1`.** The server sends `READY=1` (stdlib `sd_notify`) only after: `deploy.ResolveInterrupted` settled interrupted jobs (it already runs before any listener, SYS-L4), migrations finished, the panel is loaded by the proxy, a database ping, and **one health request** through the real path (with the proxy: `GET /healthz` on the loopback HTTPS listener, `Host: 127.0.0.1`, the panel leaf as the only trusted root; without it: the control socket with `Host: 127.0.0.1` and one `X-Forwarded-For`). The health client has `DisableKeepAlives`, closes idle connections after the check, and retries until a **time-based deadline of 30 s** (FP-1; adjusted by V14). Docker being down does not hold back `READY`. If the deadline passes, the server logs why and exits 1 (systemd may retry: a health failure can be transient). `STOPPING=1` at shutdown; `STATUS=` lines through the start (`migrating 2 of 3`, `starting the proxy`, `ready`).
    - **Exit code 78** (`EX_CONFIG`) for every **deterministic** start refusal: a database newer than the binary, a migration checksum mismatch or gap, a foreign-key violation, no space for the pre-migrate backup (the message says "free space, then `sudo serverdock start`"; old backup `.tmp` files from killed starts are swept at start or by D5a), a bad flag, a bad token file, a refused data directory, and the migration cap (D8). The unit's `RestartPreventExitStatus=78` stops the restart loop; `status` and the installer say "ServerDock refused to start and systemd will not retry: <reason from the journal>". M7b's trial and rollback exits never use 78.

11. **D7a. Waiting for the start** (SYS-M4, RV-M6). Every external call has a timeout (installed binary 10 s, Docker 10 s, `systemctl show` 5 s, each other `systemctl` action 30 s). The installer runs `systemctl reset-failed serverdock`, then `systemctl restart --no-block serverdock`, then polls `ActiveState`, `SubState`, `Result`, `StatusText` and `ExecMainStatus` every second, printing each new `STATUS=` line, until active (success), failed (with exit 78: "will not retry"; failed after repeated starts, `Start request repeated too quickly`: "systemd gave up; run `sudo systemctl reset-failed serverdock`, then `sudo serverdock start`"), or `TimeoutStartSec` + the cap + 60 s (13 minutes; then "unknown; check `sudo serverdock status`". For a hang before `READY`, `status` shows `activating`, `NRestarts` growing, and `Result=timeout` only while systemd waits to restart (Revision 5): systemd keeps retrying and the start limit never trips, because each timeout cycle is about 121 s + 5 s, F4). On Ctrl-C, SIGHUP or a dropped session **after the restart was issued** it prints "the start continues in the background; check `sudo serverdock status`"; before that, signals are deferred during placement and unit writes (D5a), and a run that ends after the stop says "the service is stopped; re-run the same command to finish" (reviewer L7). **It never prints "installed" or "upgraded" before the unit is active.**

12. **D8. The migration heartbeat, capped** (SYS-M1). The unit sets `TimeoutStartSec=120`. While the migration runner's goroutine runs (including its pre-migrate backup), a start-up-only goroutine sends `EXTEND_TIMEOUT_USEC=60000000` every 20 s; when the runner returns it sends one more and keeps sending until `READY` (or the 30 s health deadline), then stops (reviewer L1). **The deadline systemd applies is max(`TimeoutStartSec` counted from the start, the last `EXTEND` + its value); an extension never shortens it (step 1, F2).** The heartbeat is a separate goroutine and proves only that the process is alive, so it **stops on its own at the cap + 30 s even if the runner ignores cancellation**, and systemd then kills the start within 60 s (Revision 3). **At 10 minutes of migration time** (the cap counts the runner only) the server cancels the migration (the transaction is rolled back, the backup `.tmp` removed), logs "the migration did not finish within 10 minutes: migration K of N was rolled back; the earlier ones of this start were kept; the database is at schema X; a backup is at PATH; see docs/install.md" (Revision 4: the first draft said "nothing was changed", which is wrong), and exits 78. `systemctl stop` during a migration rolls it back the same way. This departs from plan 0002's "while migrations make progress" (confirmed by `systems`): a single long statement reports no progress. The 10-minute bound is an outage bound for every app (migrations run before the proxy); revisit at M8.

13. **D9. Jobs before anything else** (plan 0002, RV-M5). Before an update, downgrade, repair or uninstall stops the service, the installer reads `status --json` from the installed binary (for root through the wrapper; 10 s timeout). It shows running and queued jobs (kind, target, id) **first**, with "wait for them to finish if you can"; the prompt reads `/dev/tty`, defaults to **no**, and without a TTY refuses unless `--yes`. If `status` fails, the state is "unknown" and it asks the same way. M3a's boot pass settles an interrupted deploy.

14. **D10. Operating rules and the `DATA` copy** (plan 0002 early-use rules until M7b; RV-M2). After the jobs (D9), the update printout and `docs/install.md` show the operating rules: check free space with `df -h`; prune old images by hand with `docker image prune`, keeping the images of deploys you may roll back to; reach the panel over an SSH tunnel or allow 443 only from your addresses until M4b; and **copy `DATA` off the server first**, with one tested command run from the operator's own machine that streams the copy encrypted and never stages plaintext on the server:
    ```sh
    umask 077
    ssh root@SERVER 'systemctl stop serverdock && tar -C /var/lib/serverdock --exclude=./bin -cf - .' \
      | age -r AGE_PUBLIC_KEY > "serverdock-data-$(date +%Y%m%d).tar.age"
    ```
    with a `sudo` form and `age -p` as the alternative. The printout says that this command **stops the service**, and that an operator who stops there (no update) starts it again with `ssh root@SERVER systemctl start serverdock` (reviewer L8). `bin/` is excluded: the copy holds data, not a binary, and an old binary must never come back with a restore. The text says what the copy holds (the database, `keys/master.key`, `pki/`, `caddy/` with unsealed certificate keys, `agent.token`, pre-migrate backups, deploy logs), to keep it like a password, and that old copies stay live secrets until M7b's archives. **Restore, two tested forms:** stop the service, then either (form 1) **remove `serverdock.db`, `serverdock.db-wal` and `serverdock.db-shm`** (a write-ahead log replayed onto an older database corrupts it, reviewer C3) and extract over `DATA`, or (form 2) empty `DATA` (`find /var/lib/serverdock -mindepth 1 -delete`) and extract; then `sudo serverdock upgrade --version OLD --downgrade-to OLD` (form 1: the newer binary is still there, verified by the wrapper, and asks for consent) or `install.sh --version OLD --reinstall` (form 2: no binary; this trusts `install.sh` unless the verify-first form is used). **Warning, printed and documented:** restoring an older database makes the reconciler remove the containers of deploys the older database does not know (architecture.md, Failure-handling rules); apps deployed after the copy are removed and must be deployed again. The update prompt asks "Have you copied DATA off this server? [y/N]" (tty, default no; `--yes` skips).

15. **D11. Pre-flight checks** (`install --check`; the post-install subset in `doctor`). **Refuse** unless `--skip-check NAME` (printed and recorded in the lifecycle event); **warn** never stops. One threshold table serves install, `doctor` and the Overview (FP-3); two paths on one file system (same `st_dev`) are reported once.

    | Check | Refuse | Warn |
    |---|---|---|
    | OS and init | not Linux; PID 1 not systemd | |
    | Architecture | not `x86_64`/`aarch64` | |
    | Distribution | not Debian 12/13, Ubuntu 22.04/24.04/26.04 (`--skip-check os`, untested) | |
    | Kernel | | below 5.12 (non-recursive read-only binds) |
    | cgroup | | v1 |
    | Memory | `MemTotal` below 512 MiB | below 800 MiB (a guess unless V13 measures a 1 GB plan); no swap with `MemTotal` below 1.5 GiB; `MemAvailable` shown |
    | `DATA`'s file system | below 1 GiB free | below 3 GiB free |
    | Docker's data root (root only; not on the Overview until M8) | | below 5 GiB free |
    | Docker | not reachable; engine below 25.0.0 (exit 10); Docker from snap; a `tcp://` or rootless socket; the D1 group refusals | 25 to 27 (N13) |
    | Ports 80, 443 | a listener that is not ServerDock (`/proc/net/tcp{,6}` and `/proc/*/fd`); a container publishing 80 or 443 | an active `ufw` without 80/443 allowed (informational) |
    | Clock | | not synchronised, or unknown |
    | IPv4 route | | no IPv4 default route (GitHub and many registries need IPv4; use `--base-url` with a mirror) |
    | Unit overrides (`doctor`, non-fresh installs) | | an effective `systemctl show` value that differs from our unit (a drop-in overriding hardening, SYS-L3) |

    Plain text, words and symbols, no colour; `--json`. Exit codes: 0 ok, 10 Docker missing or too old, 1 any other refusal.

16. **D12. Docker installation, only after asking** (QM7a-5, SEC-M3). When Docker is missing or below 25 on a supported distribution, `install.sh` offers (tty, default no; unattended only with `--install-docker`) to install Docker Engine from Docker's apt repository as Docker documents it ([Ubuntu](https://docs.docker.com/engine/install/ubuntu/), [Debian](https://docs.docker.com/engine/install/debian/)). **Docker's armoured key ships inside the signed release** (`docker.asc`, a manifest entry); the script writes those exact bytes to `/etc/apt/keyrings/docker.asc` (0644), and nothing is fetched or parsed on the host; a repository test pins the file's SHA-256 and confirms its fingerprint is `9DC858229FC7DD38854AE2D88D81803C0EBFCD88`. `VERSION_CODENAME` must be one of `bookworm`, `trixie`, `jammy`, `noble`, `resolute`, the arch `amd64` or `arm64`, and the source URI exactly `https://download.docker.com/linux/debian` or `…/ubuntu`; `apt-get` runs with `</dev/null`. Never the convenience script; never a change to an existing Docker (25 to 27 only warns). For the record: Debian 12's `docker.io` is 20.10 (refused), Debian 13's is 26.1.5 (accepted with the N13 warning), Ubuntu's `-updates` carry 29.1.3 ([Debian](https://packages.debian.org/search?keywords=docker.io&searchon=names&exact=1&suite=all&section=all), [Launchpad](https://launchpad.net/ubuntu/+source/docker.io-app)).

17. **D13. First-run hand-off.** After a fresh install: the panel URL on this server's own global addresses (no outside "what is my IP" service), "behind NAT, use the public address"; the SSH-tunnel form; the panel certificate's fingerprint; **where the setup token is** (`sudo cat /var/lib/serverdock/setup-token`), that it lasts an hour and a restart writes a new one, **never the token itself**; the early-use and operating rules in short with a link to `docs/install.md`. The panel domain is not set by the installer (it needs a signed-in admin with fresh 2FA); the closing text says how (A/AAAA record, 80 and 443 open, Settings › Panel address) and recommends the SSH tunnel or a 443 allowlist until M4b.

18. **D14. `status`, `start`, `stop`** (root, through the wrapper). `start`/`stop` run `systemctl` (argv) and say what it means. `status` combines `systemctl show` (state, main PID, start time, result, exit status: 78 is shown as "refused to start; systemd will not retry"; `failed` after repeated starts (`NRestarts` above 0, or `start-limit-hit`) as "systemd gave up; `reset-failed`, then `start`"; `activating` in `auto-restart` with `Result=timeout` as "start timing out, systemd keeps retrying", and `activating`/`start` with `NRestarts` above 0 as "starting again after N restarts" (Revision 5)) with `store.OpenReadOnly` (schema, admin set up, running and queued jobs, setup pending, panel domain) and the installed version; it flags **"the running binary is not the installed one"** (the main process's `/proc/<pid>/exe` is deleted or differs from `DATA/bin/serverdock`), and **hashes `DATA/bin/serverdock` against the signed manifests, reporting a mismatch** (F3: on a cache hit the wrapper never reads that file) and pending events in `lifecycle.json`. Stale `running` jobs after a crash are shown as such. Exit codes: 0 running, 3 stopped, 4 unknown. `--json` with `"format": 1`.

19. **D14a. Commands that must run as `DATA`'s owner** (RV-H3). `admin reset`, `audit verify` and any command that opens `DATA` for writing refuse root on a `DATA` owned by `serverdock` (ADR 0010, decision 10) and print the exact command: `sudo -u serverdock serverdock admin reset --data /var/lib/serverdock`. The wrapper runs the binary directly for a non-root caller, so this works although `serverdock` has no login shell. `docs/install.md` has a "Lost password or authenticator" section.

20. **D15. `doctor` and `doctor --bundle`.** `doctor` runs the D11 post-install checks plus: our unit active, drop-ins listed and **effective values compared** with ours; the wrapper's binary check (D4b) and a hash of `DATA/bin/serverdock` against the signed manifests (F3); `DATA` and every `SecretPaths` entry's mode and owner (`DATA/caddy` directories 0700, files 0600, `locks/*.lock` exempt); the panel leaf's expiry, the panel domain, keep-IP; the app subnet against host routes, interfaces and Docker networks; the bind roots' mount flags (`nosuid` and `nodev`, read from the **host's** mount table, not the service's: F1) and group members; system CA roots present; 80/443 owned by ServerDock; "the running binary is not the installed one". It is offline-first (files, read-only database, Docker; never the control socket), so in-memory counters such as the dropped certificate events are not in it (they are on Settings › Panel address); the output says so. `--bundle FILE` opens the file `O_CREAT|O_EXCL|O_NOFOLLOW` with mode 0600 and writes a tar.gz: version JSON, status, the doctor report, our unit, **drop-ins as file names and directive names only, with every `Environment=`, `EnvironmentFile=` and `ExecStart=` value redacted**, `server.env` reduced to its `SERVERDOCK_FLAGS=` line, the last 2,000 journal lines, Docker facts, a listing of `DATA` (names, sizes, modes, owners), database facts. **Excluded:** `DATA/keys`, `pki`, `caddy`, `setup-token`, `agent.token`, `backups/`, `deploy-logs/` contents, `lifecycle.json`, the database file. Every text goes through the exact-value redactor with the install's known secrets **and** a pattern redactor (URL userinfo, `Authorization:` and `Bearer` values, PEM blocks, ServerDock token prefixes such as `sd_`, `token=`, `password=`, `secret=` values); if the known secrets cannot be read, the journal and deploy reasons are left out and the bundle says so.

21. **D16. `uninstall`** (root). It takes `/run/serverdock-install.lock` like the installer (systems N3). The jobs prompt (D9) first; then the plan, and a prompt (tty, default no); `--dry-run` only prints. It stops and disables the service, removes our unit, the binary with its manifests, the wrapper, its cache `/var/lib/serverdock-cli/` and `/etc/serverdock/keys/` (but keeps `keys/retired` and `floor`, so a later install cannot go below them), runs `daemon-reload`, and **keeps `DATA`, `server.env` and the user**. It lists the apps' containers, networks and volumes of this install, still running but offline, with the exact `docker` commands, quoted. **`--purge`** also removes `DATA`, `/etc/serverdock` and the user after the operator types the host name; the service is stopped first and removal goes through `os.Root`, so nothing outside `DATA` is reached (SEC-L8). Each step is idempotent; a re-run finishes an interrupted uninstall (SYS-L6).

22. **D16a. Server checks on the Overview** (step 12). One read action, `system.checks` (`read` scope, lazy, the 30 s answer reuse that `system.exposure` uses), returns `{id, state, title, detail, docs}` for: **not supervised** (no `NOTIFY_SOCKET` and no `INVOCATION_ID`), **low disk on `DATA`'s file system** (the D11 thresholds, `statfs` at read time), **clock** (timesyncd's `/run/systemd/timesync/synchronized`, else unknown; `ProtectClock` denies `adjtimex`). Docker's data root is **not** shown until M8 (an unprivileged `statfs` likely fails, V15). Departure from plan 0002's "onboarding server checks" (RV-L1): the checks live on the Overview, not in the first-run screens.

23. **D17. `serverdock bench`** measures the running service: `MainPID`; after a warm-up (2 min) it samples `/proc/<pid>/status` and `/proc/<pid>/stat` every second for 5 min; it reports medians, the version, kernel, Docker version, `MemTotal`, and the number of services and domains. A job during the window marks the result **"not idle"**. Text and `--json`.

24. **D18. Version reporting.** `-X main.version=X.Y.Z`, SemVer-checked at build. `version --json`: `format`, version, commit and its time (`debug.ReadBuildInfo`), Go version, OS, arch, `ui`, the highest database `schema` it knows, `capabilities` (`["verify-manifest", "lifecycle-v1", "upgrade-v1"]`; M7b adds `"self-update"`). Version scheme: `v0.1.0`, `v0.1.0-rc.N`, a minor per milestone until 1.0.

25. **D19. Lifecycle events in the audit log** (SYS-M2, RV-L3, RV-L4). `DATA/lifecycle.json` (0600, owner `serverdock`, ≤ 4 KiB): `{"format": 1, "events": [...], "dropped": N}`, up to 8 events, oldest dropped; each event has an id (random 128 bits), kind (`install`, `upgrade`, `repair`, `downgrade`, `install-over-data`), `from` (a version or `"unknown"`), `to`, the schema found, the time, the `--skip-check` overrides and `--allow-below-floor`. At its next start, after migrations, the server records **only events whose `to` equals its own version**, one `system` audit row each (`system.lifecycle_recorded`, executor `console`, **idempotent on the event id**), and removes those events; others stay (a failed upgrade's event is kept until a matching binary starts, and `status` shows it). A higher `format` is read as far as known, never rewritten, and logged; a malformed file is renamed `lifecycle.json.bad` and never blocks the start.

26. **D20. The agent token in a file (G11).** `server` and `agent` gain `--agent-token-file PATH` (owner the running user, no group or other permission, else exit 78). The unit never sets `SD_AGENT_TOKEN`; `DATA/agent.token` stays the default; `SD_AGENT_TOKEN` keeps working with a warning.

27. **D21. Release pipeline** (SEC-H2, RV-M4, FP-6).
    0. **Tag provenance (SEC C1).** The maintainer creates the release tag **locally as a signed tag** (SSH or GPG, ideally on the hardware token) on a commit in their local `main`, after reviewing `git log` and `git diff <previous signed tag>..<commit>`, and pushes it. CI builds from the tag; the maintainer's rebuild (item 3) runs from **that local clone and commit**, never from a fresh clone of GitHub.
    1. **Pinned build image** (reviewer L6, SEC L4). `build/release.Dockerfile`: a Debian base pinned by **platform-specific** digest (`--platform linux/amd64` on both sides, CI and the maintainer's machine), with the Go and Node tarballs fetched from go.dev and nodejs.org and checked against SHA-256 values in the Dockerfile (versions from `go.mod`'s `toolchain` and `web/.nvmrc`); builds run with `GOTOOLCHAIN=local` and `-mod=readonly`; a digest or tarball bump is a reviewed PR. The image is a trust root (a threat-model row in step 15). `make release-build VERSION=X.Y.Z` builds both binaries in it: `npm ci --ignore-scripts && npm run build`, then `CGO_ENABLED=0 go build -tags spa -trimpath -ldflags "-s -w -X main.version=$V -X main.floor=$F"` per arch. `make release-manifest` stamps `install.sh` (keys, version, floor) and the wrapper (no keys: it reads `/etc/serverdock/keys/`), and writes the manifest. The same targets run in CI and on the maintainer's machine.
    2. **`release.yml`** on `push: tags: ['v*']` only, in the `release` environment (tags `v*`, the maintainer as required reviewer; "Prevent self-review" off because there is one maintainer): build in the image; smoke `version --json` and a start to `READY` under a transient unit on `ubuntu-24.04` and natively on `ubuntu-24.04-arm`; SBOM (`cyclonedx-gomod` installed with `go install` outside the module, pinned; a step fails if `go.mod`, `go.sum` or `go mod graph` changed); `actions/attest` for every artifact and the SBOM (`id-token: write`, `attestations: write`); a **draft** release (`contents: write` only in that job) with the assets, the commit id, and notes taken verbatim from `CHANGELOG.md` (fails if the section is missing). No signature, no key.
    3. **The maintainer's rebuild** (`RELEASING.md`, required): in the local clone at the signed tag, `make release-build release-manifest`, then `make release-verify`, which checks that `git verify-tag` passes, that the draft names the same commit as the local tag, and diffs CI's manifest byte for byte with the local one (any difference stops the release); sign **the local manifest** with the hardware key, check it with `serverdock verify-manifest`, upload the `.sig`.
    4. **`release-preflight.yml`** (`workflow_dispatch`, after the upload): downloads the draft's assets with the job token (draft assets may need `contents: write`; step 10a settles the minimum, and that job does nothing else, reviewer L10), serves them on loopback, and runs `install.sh --base-url http://127.0.0.1:…` on fresh `ubuntu-24.04` and `ubuntu-24.04-arm` runners (a fresh install, then `serverdock upgrade` from the previous release when one exists). **Publishing depends on it** (`RELEASING.md`).
    5. Publish; **`release-check.yml`** on `release: published` runs the published `install.sh` on fresh runners and fails loudly.
    6. **One CI rebuild job:** `reproducible.yml`, weekly and on changes to the build files, builds twice in the image and compares; artifacts kept ≤ 7 days, nothing published.
    Every Action pinned by SHA; no `pull_request_target`; values reach `run:` through `env:` only (rule 11).

28. **D22. Artifacts and URLs.** `serverdock-linux-amd64`, `serverdock-linux-arm64` (raw, about 57 MB), `install.sh`, `docker.asc`, `serverdock-release.txt`, `.sig`, `SHA256SUMS`, `sbom.cdx.json`, `bench.txt`. Canonical URL `https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh` ([GitHub: linking to releases](https://docs.github.com/en/repositories/releasing-projects-on-github/linking-to-releases)); `latest` skips pre-releases, so RCs use `…/releases/download/v0.1.0-rc.N/install.sh`. `install.sh` installs the release it came from unless `--version`. Flags through a pipe: `curl --proto '=https' --tlsv1.2 -fsSL <url> | sudo sh -s -- --flags` (documented and tested, RV-L5). Inside the script every download uses `curl --proto '=https' --proto-redir '=https' --max-filesize <cap>` (manifest 16 KiB, signature 80 B, binary the manifest's size) and checks the size afterwards (SEC L5). `--base-url URL` (https; http only for a loopback host) points at a mirror; signatures make a mirror safe. The documented **verify-first form** (D4) is the alternative to piping. The script is one `main` called on its last line.

29. **D23. Changelog and release notes.** `## v0.1.0 — <date>`: **What it is** (the early usable version, its limits, **no ServerDock state backups yet**), **Install** (the command, checking the script first, the key ids), **Breaking changes**, **Known limits and accepted risks**, **Footprint** (CI and VPS numbers), **For people who ran development builds**. The release body is that section verbatim.

30. **D24. Research file numbers.** `docs/research/07-phase1-vps-bench.md` (with an "Install evidence" table) and `08-dogfood.md`; step 15 updates plan 0002's references.

## Design

### Overview

```
fresh:   curl … install.sh | sudo sh
           install.sh: root, Linux, systemd, arch, curl, openssl; complete install → "use sudo serverdock upgrade [--reinstall]"
             ├─ manifest + .sig → openssl with the script's keys
             ├─ binary → SHA-256 (staging: root 0700 under /var/lib)
             ├─ serverdock install --check → exit 10 → offer Docker (key from the release) → check again
             └─ exec serverdock install  (verified binary, root)

update:  sudo serverdock upgrade
           wrapper: cat manifests + .sig once → verify the copies (openssl, /etc/serverdock/keys, floor) → cache/<sha256> or copy+hash → exec
             installed binary: floor + free space → manifest + .sig (capped) → verify with its own keys → binary → hash → exec <new> install --stage …

install (target binary, both paths):
   guards (D5) → jobs (D9) → rules + DATA-copy question (D10)
   → user, DATA, /etc, cli cache → sweep → lifecycle.json → stop → manifest pair → binary (commit point) → old pair removed
   → unit, wrapper, floor   (signals deferred from the stop to here)
   → daemon-reload, enable, reset-failed, restart --no-block → poll STATUS until active / failed (78?) / limit
   → honest result + printout
```

### The unit (draft; every line is checked in step 1)

```ini
# Written by `serverdock install`; replaced on every install.
# Put your changes in a drop-in (systemctl edit serverdock) or in /etc/serverdock/server.env.
[Unit]
Description=ServerDock server manager
Documentation=https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/install.md
Wants=network-online.target docker.service
After=network-online.target docker.service
StartLimitIntervalSec=10min
StartLimitBurst=5

[Service]
Type=notify
NotifyAccess=main
User=serverdock
Group=serverdock
SupplementaryGroups=docker
EnvironmentFile=-/etc/serverdock/server.env
Environment=GODEBUG=disablethp=1
ExecStart=/var/lib/serverdock/bin/serverdock server --data /var/lib/serverdock $SERVERDOCK_FLAGS
Restart=always
RestartSec=5s
RestartPreventExitStatus=78
TimeoutStartSec=120s
TimeoutStopSec=60s
MemoryHigh=256M
MemoryMax=384M
OOMScoreAdjust=-500
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=/var/lib/serverdock
ProtectHome=read-only
PrivateTmp=yes
PrivateDevices=yes
PrivateIPC=yes
RemoveIPC=yes
ProtectProc=invisible
NoExecPaths=/
ExecPaths=/var/lib/serverdock/bin/
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectHostname=yes
ProtectClock=yes
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM
UMask=0077

[Install]
WantedBy=multi-user.target
```

Notes:
- **`Wants=docker.service`, not `Requires=`:** a Docker restart must not stop ServerDock.
- **`SupplementaryGroups=`** is the checked group (D1).
- **`$SERVERDOCK_FLAGS`** is split on white space; values cannot contain spaces.
- **`AF_NETLINK`** is needed for the app-subnet check (interfaces and routes).
- **`ProtectClock=yes`** denies `adjtimex`, so the clock check reads timesyncd's file.
- **`OOMScoreAdjust=-500`** (confirmed by `systems`): killed after the apps, not exempt. **`MemoryHigh=256M`, `MemoryMax=384M`** (Revision 3; was `MemoryMax=512M`, which step 1 tested): 512M is half of a 1 GB host; the measured cgroup peak is 31 MiB, anonymous about 10 MiB (step 1, V3), about 90 MiB extrapolated at 200 names; a leak cannot take the host. V13 confirms.
- **`StartLimitBurst=5` in 10 minutes;** M7b must keep it ≥ its attempts + 2 (SYS-L1). The window is fixed from the first start. Fast failures (a cycle under about 120 s) end in `failed` until `reset-failed`; a start-timeout cycle (about 121 s + 5 s `RestartSec`) never trips it, so a hang before `READY` restarts for ever (F4; the slow case is inferred, to confirm with a real loop past 10 minutes).
- **`RestartPreventExitStatus=78`:** deterministic refusals are not retried (D7).
- **`NoExecPaths=/` with `ExecPaths=/var/lib/serverdock/bin/`:** the server executes nothing else (it runs no external program); M7b's `serverdock.new --self-check` is in the same directory.
- **`ProtectProc=invisible`** hides other users' processes; V3 checks that the container detection and anything else that reads `/proc` still work.

### `server.env` (written once, never touched)

```sh
# ServerDock server flags. Edit, then: sudo systemctl restart serverdock
# One line, flags separated by spaces; values cannot contain spaces.
# Examples: --panel-host panel.example.com   --bind-root /srv/serverdock
# Never put secrets here (use --agent-token-file for the agent token).
SERVERDOCK_FLAGS=
```

### Manifest and verification (`internal/release`)

```
serverdock-release-manifest 1
version 0.1.0
floor 0.1.0
file serverdock-linux-amd64 linux amd64 <size> <sha256>
file serverdock-linux-arm64 linux arm64 <size> <sha256>
file install.sh any any <size> <sha256>
file docker.asc any any <size> <sha256>
```

- `ParseManifest` refuses anything else (over 16 KiB, CR, tabs, double spaces, unknown keywords, duplicates, non-hex or upper-case hashes, a version or floor that is not SemVer, a floor above the version, a file name other than the allowed ones, a leading `.` or `/`). `FuzzParseManifest`.
- `Verify(manifest, sig, keys)`: SHA-256, then `ecdsa.VerifyASN1` with each key; a signature over 80 bytes is refused first. Key id: the first 16 hex digits of the SHA-256 of the SPKI DER.
- `KeySet` from `internal/release/keys/current.pem` and `next.pem` (`go:embed`, parsed with `sync.OnceValue`). **Until the maintainer commits real public keys, the files hold a placeholder that fails every verification and fails the release workflow.** Tests embed throwaway keys generated at test time under the `releasetestkeys` tag; a test asserts the release build reports only the production key ids.
- `verify-manifest --manifest F --sig F --version V --os linux --arch A [--file NAME --sha256 H]` prints the key id that verified, or names the failure (exit 1).
- **On an installed system** the manifest and signature of each installed version are kept as `DATA/bin/serverdock-release-<V>.txt{,.sig}` (at most two pairs, D4). The wrapper needs from a manifest only its signature, its `version` line and the `file serverdock-linux-<arch>` line, so a later manifest format that keeps those verifies under an older wrapper; a format that drops them must bump the wrapper first (Revision 2).
- **Floor:** each binary and `install.sh` carry their floor as a build-time constant (`main.floor`, stamped from the manifest's `floor` line; `TestStampedFloorEqualsManifestFloor`).

### `install.sh` (shape)

POSIX `sh`, `set -eu`, every expansion quoted, no `eval`, one `main "$@"` on the last line, ≤ 400 lines and 20 KiB. Flags: `--version V`, `--yes`, `--install-docker`, `--reinstall`, `--downgrade-to V`, `--allow-below-floor`, `--skip-check NAME`, `--docker-group NAME`, `--base-url URL`; unknown flags refused.
1. Root, Linux, `systemctl` and `/run/systemd/system`, `uname -m` → `amd64`/`arm64`, `curl`, `openssl` (refuse without it, with the install hint).
2. The fresh rule. On a **complete** install (D5: our current unit, enabled and active, a binary that passes the wrapper's check, whose `version --json` through the wrapper answers within 10 s, no pending lifecycle event for that version): refuse with "ServerDock X.Y.Z is installed; update with `sudo serverdock upgrade`, repair with `sudo serverdock upgrade --reinstall`", and the verify-first form. `--reinstall` is refused while the wrapper's check passes. An incomplete install continues as a repair. The installed binary is only ever run through the wrapper (SEC C4).
3. Staging: `mktemp -d /var/lib/.serverdock-install.XXXXXX` (root, 0700; `/tmp` is often `noexec`); removed by a trap.
4. Manifest and signature, each with `curl --proto '=https' --proto-redir '=https' --max-filesize` (16 KiB, 80 B) and a size check; `openssl` with the embedded keys (exit 0 and `Verified OK`); if a binary is installed and the wrapper's check passes, also its `verify-manifest`, through the wrapper.
5. Version, and the floor against the script's own stamped floor (refused without `--allow-below-floor`); the line for `linux <arch>`; download with `--max-filesize` set to the manifest's size; `sha256sum`; `chmod 0700`.
6. `install --check`; on exit 10, offer Docker (D12) using `docker.asc` from the same verified manifest; check again.
7. `exec "$stage/serverdock" install --stage "$stage" --manifest … --sig … [flags]`.

### Update printout (example)

```
ServerDock 0.1.0 is installed. This release is 0.2.0: an UPGRADE.

Jobs right now: 1 running (deploy of shop/api, job 42). Wait for it to finish if you can.

  - DATA (/var/lib/serverdock) and /etc/serverdock/server.env are kept.
  - The service stops while it updates: apps' public ports and domains do not answer meanwhile
    (seconds, or up to 10 minutes if the database is migrated).
  - Before updating: check free space (df -h), and prune old images by hand if the disk is filling,
    keeping the images of deploys you may roll back to.
  - There is no automatic way back. To go back, restore your copy of DATA and run
    sudo serverdock upgrade --version 0.1.0 --downgrade-to 0.1.0

Copy DATA off this server first (run on your own machine):
  ssh root@SERVER 'systemctl stop serverdock && tar -C /var/lib/serverdock --exclude=./bin -cf - .' | age -r AGE_PUBLIC_KEY > serverdock-data.tar.age

Have you copied DATA off this server, and do you want to upgrade now? [y/N]
```

### Website and docs

| Where | Now | When it flips | To |
|---|---|---|---|
| `site/src/data/status.json` | `install_script: "not yet"`, M4a and M7a "next" | **step 17, after v0.1.0 is published and `release-check.yml` is green** | `install_script: "available (early use)"`, `release: "v0.1.0"`, M7a "done"; **M4a "done" only if its real-domain check (step 16, gate 3) passed** |
| Home, Features, Roadmap, the styleguide callout | "There is no install script yet …" | step 17 | "Early use (pre-1.0). One command installs it on <the distributions and architectures with a recorded install> with Docker 25+. Only for apps whose data is disposable or backed up elsewhere, until app backups arrive. No self-update and no ServerDock state backups yet: copy its data before each update, and update with `sudo serverdock upgrade`." with links to `/docs/install/` and the release |
| Site tests | assert "not yet" | step 17 | the new invariant: "available (early use)" only if the roadmap box is ticked and `status.json.release` names a `## vX.Y.Z` heading in `CHANGELOG.md`; **the listed distribution/arch pairs equal the "Install evidence" table in research 07**; no "download now" or "production ready" |
| `README.md`, `CONTRIBUTING.md` line 3 | "no install script yet" | step 17 | the command, the early-use and operating rules, the key ids, a link to `docs/install.md` |
| `SECURITY.md` | | step 10b | the release key ids and how to verify (published outside releases, SEC-L3) |
| `docs/install.md` (new; in `site/src/docs.config.ts`) | | step 15, "Not released yet" until step 17 | requirements; the command; **the verify-first form** (D4: download `install.sh`, the manifest and its `.sig`, verify with `openssl` against the key in `SECURITY.md` or `/etc/serverdock/keys/<id>.pem`, check `install.sh`'s hash, then run it) and the trust statement (SEC C3); what the installer does; first run; the panel domain (DNS, firewall, Cloudflare); server checks; the early-use and operating rules; the `DATA` copy (it stops the service), both restore forms (form 1 removes the database and its `-wal`/`-shm` first) and the orphan-removal warning; update (`serverdock upgrade`), repair (`serverdock upgrade --reinstall`; `install.sh --reinstall` only for a broken install), downgrade; lost password or authenticator (D14a); uninstall; `doctor --bundle`; exit code 78; troubleshooting; the supported Docker range |

## Carried items: what joins M7a and what does not

| Item (source) | Decision | Where |
|---|---|---|
| **M4a manual real-domain check** (0006 Rev 12) | **Release gate**, on the RC installed by `install.sh` | step 16 |
| M4a and M3b screen-reader passes | **Release gates** (with M7a's UI) | step 16 |
| Paused-identifier decision (0006 Rev 12 Q1) | **Maintainer decision before v0.1.0** | step 16 |
| Y3: 200-name lag re-run with the data directory kept | **Release gate (measurement)** | step 16 |
| Y4 (copy) | **In**, a separate small PR | step 13 |
| Y4 (scaled debounce) | Out (QM7a-11, answered): accepted-risk line | step 15 |
| Renewals after a failed load with ACME; `acme_contact_default` fixture; the 200-name test | Out | — |
| `/docs/security/` split | **In, before any new text**; a separate small PR | step 14 |
| Docker RC `TwentyReloads` item (deadline: the first tag) | **Release gate** | step 16 |
| arm64 bench start-up failure | **In as far as shipping needs it** (native arm64 smoke and install e2e; arm64 dropped from v0.1.0 if the binary does not start); the bench harness fix and arm64 footprint claims stay out | steps 10a, 11 |
| M3b S11 loop and scripts | Out (QM7a-10, answered): M8 entry | — |
| Registries hint (pull-only token) | **In** | steps 12, 15 |
| G11 | **In** | step 2 |
| G14 | **In** (ADR 0017) | step 10a |
| SEC12 (no TCP debug listener) | **In** | steps 10b, 11 |
| `GODEBUG=disablethp=1` | **In** (unit only) | steps 6a, 15 |
| Negative `OOMScoreAdjust`; app-subnet `doctor` check | **In** | steps 4, 6a |
| M4a `doctor` items; `--bundle` excludes `DATA/caddy` | **In**, except the in-memory dropped-event count | steps 4, 9 |
| DNS, firewall, Cloudflare docs; SSH tunnel; the loaded bench's issuer | **In** | steps 15, 16 |
| Plan 0002 operating rules (RV-M2) | **In** | D10, steps 6b, 15, 17 |
| S4 re-base (QM7a-13, answered with FP-5) | **In** | Footprint budget, step 15 |

## Footprint budget

**Judged against (FP-5, QM7a-13):** S2 57.1 + 0.5 MB; **S4 48.0 + 0.5 MB** (plan 0002's 46.9 is re-based: "S4 measured 48.0 MB on M4a CI; allocation re-based from 46.9 to 48.0 + 0.5; tripwire 50 unchanged", written into plan 0002's S4 row and `docs/architecture.md` in step 15). Judged on the **median of at least 3 CI runs**; a single run between 48.5 and 50 MB is a warning, not a failure. **M8's collector needs its own S4 allocation** (plan 0011). Tripwires 80 / 50, ceilings 200 / 100 (ADR 0011).

| | M4a (CI) | M7a estimate | Limit | Cost |
|---|---|---|---|---|
| **S2 live watcher** | 57.1 MB | +0 to 0.5 MB | 57.6 judged; tripwire 80 | code pages only |
| **S4** | 48.0 MB | +0 to 0.3 MB | 48.5 judged (median of ≥ 3); tripwire 50 | file-backed pages; nothing in agent mode runs the new code |
| Idle CPU | 0.01 % / 0.00 % | unchanged | < 1 % / < 0.5 % | no timer |
| Start-up only | — | D8 heartbeat (≤ 10 min, migrations only); D7 health request (≤ 30 s, no keep-alive); `lifecycle.json` read | not idle | gone before `READY` (`TestGoroutineCountAfterReadyEqualsM4aIdle`) |
| Binary (gzip) | 20.7 MB | +0.3 to 0.8 MB (stdlib only) | **≤ 21.5 MB for M7a**; budget 40 | |
| `install.sh` / wrapper | — | — | **≤ 400 lines and 20 KiB / ≤ 80 lines**, CI-checked | |
| SPA JS | M4a | +1 to 3 KB | ≤ 250 KB first load | |
| Hosts with THP `always` | +1.6 to 4.2 MB | removed by `GODEBUG=disablethp=1` | | lowers RSS |
| Disk | — | the binary (~57 MB) and up to two manifest pairs in `DATA/bin`; staging (~57 MB, removed after the install; `upgrade` refuses below 2.5 × the binary size free, FP2-2); **the wrapper's cache `/var/lib/serverdock-cli/`: one verified copy (~57 MB), plus a second (~57 MB) only while a root command after an update replaces it; nothing in `/run` or any tmpfs** (`TestWrapperUsesNoTmpfs`); peak tmpfs and disk during `upgrade` on a 1 GB host recorded in step 1 (V16) | | |
| Dependencies | — | none; the SBOM tool is CI-only, installed outside the module, and CI proves `go.mod`, `go.sum` and `go mod graph` unchanged | rule 4 | |
| CI | — | one weekly reproducibility job (≤ 7-day artifacts, nothing published) | | |

**Raises idle RAM?** No. No timer, goroutine, cache or subscription in a running server; `system.checks` works inside the request. **Background work gets three start-up-only rows** (the D8 heartbeat, the D7 health request, the `lifecycle.json` read), all gone before `READY`.

**Footprint rules for new Go code:** no package-level work in `internal/install`, `internal/checks`, `internal/release`, `internal/bundle` (`nopkginit`); no new runtime dependency (binary diff; a rule 4 row if anything appears); agent mode registers none of it.

**Measured:** every Go step's PR records the CI S2 and S4 medians against M4a's; step 16 records the release numbers (S2, S4 median of ≥ 3, VmHWM as a watch figure, binary, SPA), the VPS bench (full `bench/run.sh`, the cut-down loaded run with its issuer named) and, **as a required row, the idle RSS of the systemd-installed service** (`serverdock bench`) in `docs/research/07-phase1-vps-bench.md`. Over the tripwires without a convincing reason → reopen ADR 0004/0011 before M7b.

## Security notes

- **New inputs:** the manifest and signature (`FuzzParseManifest`, `FuzzVerify`); the flags of `install.sh`, `install`, `upgrade` and the wrapper; `/etc/os-release`, `/proc/net/tcp{,6}`, `/proc/*/fd`, `/proc/meminfo`, `/proc/<pid>/…`, mountinfo (`FuzzOSRelease`, `FuzzProcNetTCP`); `DATA/lifecycle.json` (4 KiB cap, strict JSON, `FuzzLifecycleEvent`; forgeable by the service user, who can already write its own database); `status --json` as read by the installer (format-checked, size-capped); `server.env` (parsed by systemd).
- **Privileges:** root runs `install.sh`, `install`, `upgrade`, `uninstall`, `start`, `stop`, `status`, `doctor`, `bench`, **always through the wrapper's verified copy** once installed (D4b); no root or root-owned code executes `DATA/bin/serverdock` directly, except the capability-less `serverdock`-uid version probe whose output is untrusted (SEC C4, `TestRootNeverExecsDataBinDirectly`). The wrapper's cache is root-only, outside `DATA`, `Lstat`-checked, and never in a tmpfs. Root writes inside `DATA` refuse symlinks, set modes on descriptors and never chown existing data; purge goes through `os.Root`; the service is stopped before placement and purge. The service user is root-equivalent through Docker, so these rules are defence in depth, not a boundary.
- **Docker group:** checked (D1); no group that grants more than Docker is ever added.
- **Secrets:** the setup token is never printed (path only); `DATA/keys` is never touched; no secret in `Environment=`; `doctor --bundle` excludes the secret paths, redacts by value and by pattern, and fails closed; **the signing key never reaches CI or an agent** (the maintainer generates it on the device; PIN and touch for every signature). Sentinel tests cover the installer's output, the journal lines it prints, `doctor`, `status --json` and the bundle.
- **Supply chain (A10):** a locally signed release tag on a reviewed commit (SEC C1); a signed manifest over the maintainer's own rebuild from that tag; the pinned build image (platform-specific digests, tarballs by SHA-256, `GOTOOLCHAIN=local`, `-mod=readonly`); the installed binary verifies updates; the wrapper verifies the installed binary for root; the security floor (build-time in every verifier, and `/etc/serverdock/floor` for the wrapper); retired keys never re-added; download caps and no https → http redirects; attestations and SBOM; the `release` environment; immutable releases and a `v*` tag ruleset (maintainer actions); SHA-pinned Actions; no `pull_request_target`; `env:`-only values in `run:`. Docker's apt key ships inside the signed release.
- **Attack surface added to a running server:** one read action (`system.checks`; a route matrix row). No new listener; the release binary holds only `:80` and `:443` TCP and no UDP socket (SEC12).
- **Prompts** read `/dev/tty`, default to no, and refuse without a TTY unless `--yes`; `--yes` never implies `--install-docker`, `--downgrade-to`, `--allow-below-floor` or `--purge`.
- **Accepted risks to add** (step 15): **updates and repairs of a working install do not trust a new `install.sh`; every `install.sh` run (fresh, `--reinstall` repair of a broken install, restore form 2) does, over HTTPS from GitHub, unless the operator uses the verify-first form** (SEC C3); an install that never upgrades keeps trusting a retired key; GitHub or an Action compromised during the draft window cannot get a build of an unreviewed commit signed, provided the maintainer signs only a locally verified tag (the rebuild and byte diff catch a changed build); the build image is a trust root (its digests and tarball hashes change only by reviewed PR); a compromised maintainer workstation can sign what it builds; a downgrade or install over `DATA` runs whatever the operator restored, and an older database removes newer apps' containers; the service can rewrite its own binary, which root then refuses to run unless it matches its signed manifest; Docker's apt repository is a permanent root-trusted source once installed; attestations are optional; IPv6-only hosts need a mirror; a name paused before any validation is reported honestly, but Try again can wait up to 70 minutes.

## Steps (each sized for one implementer session; batches in [Batching](#batching))

1. **Spike on real hosts: the unit, notify, openssl, reproducibility. (Gate.)**
   - Hosts: the maintainer's existing Hetzner test host (Ubuntu 24.04, 2 vCPU, 3.8 GiB, Docker 29.7.2 already installed, nothing else running; plan 0002 Q6) covers the Ubuntu 24.04 amd64 rows and the "existing Docker 29" path; it is not fresh and not a 1 GB host, so it does not replace the fresh VMs or V13. Plus **fresh throwaway VMs created by the maintainer** on Hetzner Cloud (Debian 12 with Docker from Docker's repository, Debian 13 with its own `docker.io` 26.1.5, Ubuntu 22.04, 24.04 and 26.04, and an arm64 instance; matching RV-M8, reviewer L4), plus GitHub `ubuntu-24.04` and `ubuntu-24.04-arm` runners; `openssl` confirmed present on each cloud image (V10). V13 on a throwaway Hetzner 1 GB VM (QM7a-14): **before step 1, check that Hetzner Cloud still sells a 1 GB plan** (`reviewer` believes CX11 was retired); if not, V13 is skipped and the 800 MiB threshold keeps its "guess" label.
   - Items:

     | V | Question | Class |
     |---|---|---|
     | V1 | Docker socket access under `ProtectSystem=strict`, `PrivateDevices`, `SupplementaryGroups`: deploy, events, Docker restart | **no fallback** |
     | V2 | `:80`/`:443` with the ambient capability, `NoNewPrivileges`, the bounding set | **no fallback** |
     | V3 | each of `SystemCallFilter`, `MemoryDenyWriteExecute`, `RestrictNamespaces`, `RestrictAddressFamilies`, `PrivateIPC`, `RemoveIPC`, `ProtectProc=invisible`, `NoExecPaths`/`ExecPaths`, `MemoryMax`: the full M3a/M3b/M4a smoke (deploy, volume, bind root, a domain on the internal issuer, the container detection); **the unit's `memory.peak` over the whole smoke is recorded** (children included; the memory-limit check, FP2-3; step 1 ran it under `MemoryMax=512M`) | named fallback: drop the failing line with its reason |
     | V4 | no write outside `DATA` (journal: no EROFS; an `strace` sample) | named fallback: `HOME`/`XDG_*` set to `DATA` |
     | V5 | bind-root checks inside the service's namespace (mountinfo flags, `EvalSymlinks`, roots under `/home` and `/srv`). **Partly run (Revision 3): acceptance shown; the refusals must be re-run with a fresh two-factor step-up** | named fallback: roots under `/home` documented as unsupported |
     | V6 | `READY` and `--no-block` polling; `EXTEND_TIMEOUT_USEC` past `TimeoutStartSec`; a timeout once the messages stop; exit 78 not restarted | **no fallback** |
     | V7 | `Restart=always`, `StartLimitBurst` | informational |
     | V8 | `OOMScoreAdjust`, `GODEBUG` applied | informational |
     | V9 | `systemd-analyze security serverdock` score | informational |
     | V10 | `openssl dgst -sha256 -verify` on Debian 12/13 and Ubuntu 22.04/24.04/26.04: exit status and output for good, bad and malformed signatures; `openssl` present on the cloud images | **no fallback** |
     | V11 | the Go binary with its embedded SPA is **bit-identical** between two CI builds in the pinned image, on both arches, **and** between CI and the same image run on a developer machine (macOS with a container runtime, the maintainer's case) | **no fallback** (SEC-H2) |
     | V12 | `/tmp` and `/run` mount options and sizes on every image (`noexec`, tmpfs size); a root `exec` from staging under `/var/lib` and from `/var/lib/serverdock-cli/` works; free space on those file systems | informational (a failure there stops the WRAPPER design until revised) |
     | V13 | `MemTotal` on a real 1 GB plan. **Also measured (Revision 3):** `MemAvailable` with Docker and the unit idle, and swap; S2 `VmRSS` and `memory.peak`, cold and warm cache; `/run` size and `Shmem`; the wrapper's cache miss on a cold cache; an upgrade under memory pressure; free disk against the D4a rule; whether the 800 MiB threshold is right | informational (without it, 800 MiB is labelled a guess) |
     | V14 | time from `systemctl start` to `READY` on the smallest host (sizes the health deadline) | informational |
     | V15 | whether the service user can `statfs` Docker's data root | informational (FP-3) |
     | V16 | a scratch `serverdock upgrade` (today's binary twice, signed with test keys, through a draft wrapper) on the smallest host: **peak tmpfs use (`Shmem`, `/run` usage) and peak disk use** on `DATA`'s and `/var/lib`'s file systems | informational (sizes the Footprint "Disk" row and FP2-2's 2.5 × rule) |
   - **Open after the Ubuntu 24.04 run (Revision 3):** the V5 refusal re-run; the V3 smoke re-run under the Revision 3 memory lines (`MemoryHigh=256M`, `MemoryMax=384M`), for example on the V13 VM; V11; V13 (above); the other distros and arm64; and these failure cases on other distros and Docker 25 to 27: `systemctl stop docker` with `docker.socket` listening; start with Docker stopped (`READY` must not wait for it); a Docker restart during a deploy; Docker accepting but never answering (the 10 s timeouts); a real start-timeout loop past 10 minutes (F4); `systemctl stop` during a migration; a reboot while the unit is `failed`.
   - Tests: scripts and outputs under `spike/m7a/` with the unit as tested.
   - Footprint: S2 RSS under the unit vs a plain run (THP recorded).
   - Reviewers: `reviewer`, `systems` (required), `security` (required).

2. **The server side: `sd_notify`, `READY`, the heartbeat and its cap, exit 78, `CheckCompatible`, `version --json`, `lifecycle.json`, `--agent-token-file`, the owner-command messages.**
   - Do: `internal/sdnotify`; D7 (the health client per FP-1); D8 with the cancellation and rollback (the deadline rule and the self-stopping heartbeat, Revision 3); **F1:** `bindRootWarnings` (`cmd/serverdock/deploywiring.go`) reports `nosuid` as "unknown from inside the service; see `sudo serverdock doctor`", never as present, when `/proc/self/status` has `NoNewPrivs: 1` (this step owns it); exit 78 for every refusal listed in D7; `store.CheckCompatible(dir)` (read-only, `verifyApplied`); D18; D19's reader; D20; D14a's messages in `admin` and `audit`.
   - Tests: `TestReadyOnlyAfterResolveMigrationsAndHealth` (the order on a fake notify socket); `TestHealthClientNoKeepAliveAndDeadline`; `TestNoReadyWhenHealthFailsExit1`; `TestReadyNotHeldByDockerDown`; `TestHeartbeatWhileMigratingStopsAfter`; `TestHeartbeatStopsAtCapEvenIfRunnerIgnoresCancel` (the heartbeat ends at cap + 30 s; the cap test blocks **inside SQLite**, using modernc's interrupt, not in a Go sleep); `TestDeadlineIsMaxOfStartTimeoutAndLastExtend`; `TestNosuidUnknownWhenNoNewPrivs`; `TestOneMoreExtendAfterRunnerAndUntilReady` (the cap counts migration time only); `TestMigrationCapAbortsRollsBackExit78` (no `READY`, no backup `.tmp`); `TestStopDuringMigrationRollsBack`; `TestEveryDeterministicRefusalExits78` (table: newer database, checksum, gap, FK, no space, bad flag, bad token file, refused `DATA`); `TestCheckCompatibleEqualsServerCheck` (same verdicts as a start on the fixture databases); `TestAbstractNotifySocket`; `TestNoNotifyWithoutSocket`; `TestStoppingSentAtShutdown`; `TestVersionJSONFields`; `TestLifecycleEventsRecordedOnlyForOwnVersion`; `TestLifecycleAuditIdempotentOnEventID`; `TestLifecycleHigherFormatKept`; `TestMalformedLifecycleRenamedStartContinues`; `FuzzLifecycleEvent`; `TestAgentTokenFileRefusals`; `TestAdminResetAsRootPrintsTheSudoCommand`; `TestAuditVerifyAsRootPrintsTheSudoCommand`; `TestGoroutineCountAfterReadyEqualsM4aIdle`; `nopkginit`.
   - Footprint: CI S2 and S4 medians; goroutine dump.
   - Reviewers: `reviewer`, `systems` (required), `security`, `footprint`.

3. **Release manifest and verification.**
   - Do: `internal/release` (manifest with `floor`, the allowed names, `Verify`, `KeySet`, placeholders, `releasetestkeys`), the build-time floor constant (`main.floor`), `verify-manifest`, `make release-manifest`.
   - Tests: `TestManifestStrictFormatTable`; `TestManifestFileNamesExact`; `TestManifestFloorRules`; `TestStampedFloorEqualsManifestFloor`; `FuzzParseManifest`; `TestVerifyAcceptsCurrentAndNextKey`; `TestVerifyRefusesUnknownKey`; `TestVerifyRefusesTamperedAndOversized`; `FuzzVerify`; `TestVerifyManifestCommandChecksVersionOSArchHash`; `TestPlaceholderKeysFailClosed`; `TestReleaseBuildEmbedsOnlyProductionKeyIDs`; `TestOpenSSLSignatureVerifiesInGoAndBack`.
   - Footprint: binary diff; CI S4 median.
   - Reviewers: `reviewer`, `security` (required).

4. **Checks: `internal/checks`, `install --check`, `doctor` (report).**
   - Do: D11 (one threshold table, `st_dev` dedupe), D1's Docker socket and group checks, D15's report items (effective unit values, the wrapper check, the host mount table's `nosuid` and `nodev` for each bind root (F1; `docs/install.md` says so), the hash of `DATA/bin/serverdock` against the signed manifests (F3)), fakeable inputs, text and JSON, exit codes.
   - Tests: a table per check; `TestDockerSocketRefusals` (a non-default `DOCKER_HOST`, `tcp://`, rootless, not uid 0, not 0660, gid 0, `sudo`/`wheel`/`adm`/`root`, an unnamed group without `--docker-group`); `TestPortOwnerFromProcNetAndFd`; `TestPublishedContainerPortRefused`; `TestSnapDockerRefused`; `TestDockerBelow25ExitCode10`; `TestDocker25To27WarnsN13`; `TestMemoryAndSwapThresholds`; `TestDiskThresholdsSharedWithOverview`; `TestSameFilesystemReportedOnce`; `TestUnsupportedOSRefusedUnlessSkipped`; `TestSkipCheckRecorded`; `TestCaddyDirModesWithLocksExempt`; `TestEffectiveUnitOverrideWarns`; `TestDoctorReportsHostNosuidNodevForBindRoots`; `TestDoctorHashesInstalledBinaryAgainstManifests`; `TestDoctorNeverOpensTheControlSocket`; `TestDoctorReadsTheDatabaseReadOnly`; `FuzzOSRelease`; `FuzzProcNetTCP`; `TestCheckOutputHasNoColourAndWordsForEveryState`.
   - Footprint: binary diff; CI S4 median.
   - Reviewers: `reviewer`, `security` (required), `systems`.

5. **`status`, `start`, `stop`, `bench`.**
   - Do: D14, D17.
   - Tests: `TestStatusExitCodes`; `TestStatusShowsExit78AsNoRetry`; `TestStatusShowsTimeoutRestartLoop` (`auto-restart` with `Result=timeout`; `start` with `NRestarts` above 0); `TestStatusShowsStartLimitHit`; `TestStatusHashesInstalledBinary` (F3); `TestStatusListsJobs`; `TestStatusStaleRunningJobsAfterACrash`; `TestStatusRunningBinaryNotInstalled`; `TestStatusShowsPendingLifecycleEvents`; `TestStatusJSONFormat1`; `TestStatusAsRootCreatesNoFile`; `TestStartPrintsSuccessOnlyWhenActive`; `TestBenchMedians`; `TestBenchNotIdleWhenAJobRuns`; `TestBenchRefusesWithoutMainPID`.
   - Footprint: none at idle.
   - Reviewers: `reviewer`, `systems`.

6a. **`install`, part 1: guards, write order, placement.**
   - Do: D5 (the guards, the complete-install rule and the printed names); D5a steps 2 to 6 (the user with home `/var/lib/serverdock` (F5), directories, the CLI cache, sweep, the lifecycle event, stop, the manifest pair, the binary as the commit point, the old pair removed, unit, wrapper, keys with the retired list, floor) with signals deferred; the unit and `server.env` templates (the unit as step 1 left it); **the wrapper template** and **the fresh-rule fixtures shared with step 7** (the Go half; reviewer L3); the install lock; the SEC C4 rule for every run of the installed binary.
   - Tests (a fake root under a temp directory, a fake `systemctl`): `TestGuardTable` (every guard and printed name); `TestUserCreatedWithDataAsHome`; `TestCompleteInstallRule`; `TestRootNeverExecsDataBinDirectly`; `TestManifestPairWrittenBeforeBinaryOldPairAfter`; `TestLifecycleEventWrittenBeforePlacement`; `TestSignalsDeferredDuringPlacementAndUnitWrites`; `TestFloorFileHoldsTheSecurityFloorAndOnlyAllowBelowFloorLowersIt`; `TestDowngradeNeverReaddsARetiredKey`; `TestCLICacheDirRootOnlyOutsideData`; the Go half of `TestScriptAndGoAgreeOnFresh`; `TestIncompleteFreshFinishedAsFresh`; `TestUncoveredStateRefusedWithExplanation`; `TestDowngradeConsentOnlyWithUsableNewerBinary`; `TestInstallOverDataWithoutBinaryNeedsNoConsent`; `TestCompatibilityGuardUsesCheckCompatible`; `TestBelowFloorRefusedUnlessAllowed`; `TestNoUsableBinaryOnVersionTimeout`; `TestForeignUnitRefused`; `TestDataOwnedByAnotherUIDRefusedWithTheCommand`; `TestServiceStoppedBeforePlacement`; `TestModeSetOnDescriptorAndHashedThroughIt`; `TestSymlinkedBinOrTargetRefused`; `TestManifestAndSigPlacedBesideBinary`; `TestServerEnvWrittenOnceNeverTouched`; `TestDropInsUntouched`; `TestSweepRemovesOnlyM7aLeftovers` (M7b names kept); `TestKilledAfterEachStepThenRerunConverges` (here with the fake root; step 11a drives it with the real `serverdock upgrade` through the wrapper and with `install.sh`, including an interrupted fresh install); `TestSecondInstallerRefusedByLock`; `TestSelfUpdateCapabilityRefusesUpgrade`; `TestUpdateJSONTrialOrRollingBackRefusesEveryMode`.
   - Footprint: binary diff.
   - Reviewers: `reviewer`, `security` (required), `systems` (required).

6b. **`install`, part 2: prompts, start, printout, lifecycle writer.**
   - Do: D9, D10 (the printout text, the "this stops the service" line and the question), D5a step 7, D7a (timeouts, `reset-failed`, `--no-block` polling, the signal messages; the text for a start-limit hit mentions `reset-failed`, F4), D13, D19's writer, staging removal, `</dev/null` children.
   - Tests: `TestJobsShownBeforeCopyInstruction`; `TestCopyPrintoutSaysItStopsTheService`; `TestStoppedButNotRestartedSaysRerun` (never "the start continues" before the restart was issued); `TestJobsPromptDefaultsNoAndRefusesWithoutTTY`; `TestStatusFailureIsUnknownAndAsks`; `TestCopyQuestionSkippedOnlyWithYes`; `TestOperatingRulesInUpdatePrintout`; `TestResetFailedBeforeRestart`; `TestPollPrintsEachStatusLine`; `TestSuccessOnlyWhenActive`; `TestExit78ReportedAsNoRetry`; `TestOverallLimitSaysUnknown`; `TestCtrlCAfterRestartSaysStartContinues`; `TestEveryExternalCallHasATimeout`; `TestFirstRunPrintoutHasNoToken`; `TestNoOutsideIPServiceIsCalled`; `TestLifecycleEventAppendedWithIDAndTo`; `TestLifecycleKeepsEightAndCountsDropped`; `TestStagingRemovedByGo`; `TestChildrenGetNullStdin`.
   - Footprint: binary diff.
   - Reviewers: `reviewer`, `security` (required), `systems` (required).

7. **`install.sh` and the root wrapper.** (Reviewed alone.)
   - Do: the script (D2, D4, D12, D22, the shape above) and its half of the shared fresh-rule fixtures; the wrapper's behaviour on top of step 6a's template (D4b: the cache, read-once manifests, floor, retired keys, and from Revision 3 the fixed `PATH`, capped copies, the `Verified OK` rule, exact key-name match, no `SD_*` overrides); the stamping; shellcheck and the POSIX-only and size checks in CI; `docker.asc` in the repository with its pinned SHA-256.
   - Tests (Go-driven; the scripts run in `debian:12`, `debian:13`, `ubuntu:22.04`, `ubuntu:24.04` and `ubuntu:26.04` containers against a local HTTPS release server with test keys, with a stub `systemctl`): `TestWrapperSetsFixedPath`; `TestWrapperRefusesFifoOrDevZeroSwap` (copies capped at cap + 1, size checked); `TestWrapperRefusesOverCap` (manifest and signature small cap; binary 2 × the stated size); `TestWrapperNeedsExitZeroAndVerifiedOK`; `TestWrapperMatchesKeyNamesExactly`; `TestWrapperEnforcesFloor`; `TestWrapperIgnoresSDOverrides`; `TestScriptRefusesWithoutRoot`; `TestScriptRefusesWithoutOpenSSL`; `TestScriptRefusesUnknownFlag`; `TestScriptArchMapping`; `TestScriptRefusesTamperedManifest`, `…WrongArch`, `…Older`, `…WrongHash`, `…UnexpectedFileName`; `TestScriptPointsToUpgradeWhenInstalled` (only for a complete install; an incomplete one continues as a repair); `TestScriptReinstallOnlyWhenWrapperFailsOrNoBinary`; `TestScriptNeverExecsDataBinDirectly`; `TestScriptCurlCapsAndNoRedirectToHTTP`; `TestScriptFloorFromItsOwnStamp`; `TestRefusalsShowVerifyFirstForm`; `TestScriptStagesUnderVarLibAndCleansUp`; `TestScriptCutOffDownloadRunsNothing`; `TestScriptFlagsThroughPipe` (`sh -s --`); `TestScriptDockerOfferDefaultsNo`; `TestScriptWritesShippedDockerKeyBytes`; `TestDockerKeyPinnedAndFingerprint` (`gpg --show-keys` in CI); `TestScriptDockerCodenameAndArchAllowlist`; `TestScriptYesNeedsInstallDocker`; `TestScriptStampedKeysEqualRepositoryKeys`; `TestWrapperRunsVerifiedCopyForRoot`; `TestWrapperRefusesTamperedBinaryOrManifest`; `TestWrapperRunsDirectlyForNonRoot`; `TestWrapperUsesNoTmpfs`; `TestParallelRootCommandsLeaveShmemUnchanged`; `TestWrapperVerifiesAndParsesTheSameManifestBytes`; `TestWrapperRefusesNonRegularOrOversizedManifest`; `TestWrapperAcceptsEitherOfTwoManifestPairs` (an interrupted placement); `TestWrapperAcceptsAFutureFormatItCanVerify`; `TestWrapperRefusesBelowFloor`; `TestWrapperIgnoresRetiredKeys`; `TestWrapperCacheHitAndOldEntriesRemoved`; `TestWrapperSweepsStaleTempFiles`; `TestScriptAndGoAgreeOnFresh`; shellcheck; `TestScriptsArePOSIXAndWithinSize`.
   - Footprint: script sizes.
   - Reviewers: `reviewer`, `security` (required).

8. **`serverdock upgrade` and `uninstall`.**
   - Do: D4a (with `--reinstall`, the complete-install rule, the floor, free space (2.5 × binary + `serverdock.db` and `-wal`, Revision 3), download caps, the redirect refusal, staging under `/var/lib/.serverdock-install.*`); D16 (the install lock, the jobs prompt, idempotent steps, `os.Root` purge, the service stopped first, `keys/retired` and `floor` kept).
   - Tests: `TestUpgradeVerifiesWithInstalledKeysBeforeRunningNew` (a manifest signed by an unknown key never reaches the new binary); `TestUpgradeLatestResolvesFromManifest`; `TestUpgradeSameVersionSaysAlreadyInstalledOnlyWhenComplete`; `TestUpgradeReinstallRepairsSameVersion`; `TestUpgradeBelowFloorRefusedUnlessAllowed` (including `--downgrade-to` below the installed floor); `TestUpgradeRefusesBeforeDownloadWhenSpaceIsShort`; `TestUpgradeSpaceCheckCountsDatabase`; `TestUpgradeDownloadCaps` (each stops at size + 1); `TestUpgradeRefusesHTTPSToHTTPRedirect`; `TestUpgradeStagesUnderVarLib`; `TestUninstallTakesTheInstallLock`; `TestUpgradeBaseURLHTTPSOrLoopbackOnly`; `TestUpgradeHandsOverToUpdateWithSelfUpdate`; `TestUninstallJobsPromptFirst`; `TestUninstallDryRunChangesNothing`; `TestUninstallKeepsDataEnvAndUser`; `TestUninstallListsAppResourcesQuoted`; `TestUninstallRerunFinishes`; `TestPurgeNeedsHostName`; `TestPurgeStopsServiceFirst`; `TestPurgeNeverLeavesDataThroughLinks`.
   - Footprint: binary diff.
   - Reviewers: `reviewer`, `security` (required), `systems` (required).

9. **`doctor --bundle`.**
   - Do: D15's bundle (`internal/bundle`).
   - Tests: `TestBundleExcludesSecretPathsDeployLogsLifecycleAndDB`; `TestBundleDropInsNamesOnly`; `TestBundlePatternRedaction` (a userinfo URL, `Authorization`, `Bearer`, PEM, an `sd_` token, `token=`, `password=`, `secret=`); `TestBundleFailsClosedWithoutSecrets`; **`TestBundleSentinels`** (an env secret, a registry password, an uploaded key, the setup token, the agent token, the master key, an API token, a secret in a drop-in, a userinfo URL: none in the decompressed bytes); `TestBundleOpenExclNoFollow0600`; `TestBundleListsDataWithoutContents`.
   - Footprint: binary diff.
   - Reviewers: `reviewer`, `security` (required).

10a. **Release workflows.**
   - Do: `build/release.Dockerfile` (platform-specific digest, Go and Node tarballs by SHA-256, `GOTOOLCHAIN=local`, `-mod=readonly`), `make release-build`, `release.yml`, `release-preflight.yml` (settle the minimum permission to read draft assets, possibly `contents: write`, in that job only), `release-check.yml` (D21 items 1, 2, 4 and 5); the SBOM step with the `go.mod`/`go.sum`/`go mod graph` check; the arm64 smoke to `READY`.
   - Tests: `workflow_dispatch` dry runs that stop before `gh release create`; `TestChangelogSectionExtraction`; `TestReleaseVersionMustBeSemVer`; `actionlint` (pinned, CI-only) and the SHA-pin check; the dry run shows attestations; the preflight against a test-key draft.
   - Footprint: `bench.txt` for the tag.
   - Reviewers: `reviewer`, `security` (required), `footprint`.

10b. **`RELEASING.md`, `make release-verify`, the reproducibility job, SEC12.**
   - Do: `RELEASING.md` (keys generated on the device, PIN and touch for every signature, PIV attestation certificates committed, key ids in README, the site and `SECURITY.md`; **the release tag created locally as a signed tag (SSH or GPG, ideally on the hardware token) on a commit in local `main` after reviewing `git log` and `git diff <previous signed tag>..<commit>`, and the rebuild from that local clone** (SEC C1); the required rebuild and `make release-verify` (`git verify-tag`, the draft's commit equals the local tag's, the byte diff); **a rotation after a key compromise raises the floor** (SEC L2); signing the local manifest; the preflight before publishing; rotation; marking a broken release; **maintainer actions: create the `release` environment, enable immutable releases, add a `v*` tag ruleset**); `make release-verify`; `reproducible.yml` (weekly and on build-file changes, ≤ 7-day artifacts); the SEC12 release-binary test; `CONTRIBUTING.md`'s release checklist gains step 16's gates. **The maintainer creates keys and settings; no agent does.**
   - Tests: `TestReleaseVerifyDiffsManifests` (a one-byte difference stops it); `TestReleaseVerifyNeedsVerifiedTagAndSameCommit`; the reproducibility job green twice; `TestReleaseBinaryHoldsOnly80And443`.
   - Footprint: CI cost recorded.
   - Reviewers: `reviewer`, `security` (required), `footprint`.

11a. **Install end-to-end on real systemd, part 1: install, update, repair, refusals, interrupts** (reviewer L11).
    - Do: `install-e2e.yml` (nightly, release branches, `ci:full`; a release gate from step 16), one fresh runner VM per scenario on `ubuntu-22.04`, `ubuntu-24.04` and `ubuntu-24.04-arm`, from a local release directory signed with test keys.
    - **Docker 25 to 27 (Revision 3):** the step 1 failure cases (`systemctl stop docker` with `docker.socket` listening; start with Docker stopped; a Docker restart during a deploy; Docker accepting but never answering; `systemctl stop` during a migration; a reboot while the unit is `failed`) run here on the real units.
    - Scenarios: fresh install → `READY`, the printout, the panel on `:443`, the token file present and never printed; **`serverdock upgrade`** with an admin (TOTP), an image app with a domain (internal issuer) and a changed `server.env`: the same TOTP signs in, the app keeps serving (requests counted, outage measured), `DATA/keys` and `DATA/pki` byte-identical, `server.env` byte-identical, a pre-migrate backup after a schema change, no setup token written, one `system.lifecycle_recorded` row; `install.sh` on that complete install points to `upgrade`; `serverdock upgrade --reinstall` repairs a working install; `install.sh --reinstall` repairs an install whose binary was removed; older refused; a newer schema refused; a re-run during a deploy (jobs shown first, no TTY refused, `--yes` settles); a never-`READY` binary reported as failed; a slow migration past `TimeoutStartSec` succeeds; **`TestKilledAfterEachStepThenRerunConverges` with the real re-run commands** (`sudo serverdock upgrade` through the wrapper, and `install.sh`), including an interrupted fresh install; a tampered `DATA/bin/serverdock` → the wrapper refuses and `doctor` reports it; three parallel root commands leave `Shmem` unchanged; root never executes `DATA/bin/serverdock` directly (audit of `execve` with a fake binary that records its euid); `doctor` clean; bundle sentinels on a real install; only `:80` and `:443` held; `systemd-analyze security` not worse than step 1.
    - Footprint: idle RSS after `READY` (report); the wrapper cache size.
    - Reviewers: `reviewer`, `systems` (required), `security`.

11b. **Install end-to-end on real systemd, part 2: restore forms, the cap, lost TOTP, uninstall.**
    - Scenarios: **the copy command exactly as documented** (ssh to localhost, `--exclude=./bin`) leaves no file on the server and its printout says the service stopped; **restore form 1** (remove `serverdock.db`, `-wal`, `-shm`, extract over `DATA`) then `upgrade --downgrade-to`, **including a case with a stray `-wal` left behind on purpose to show it is removed** (reviewer C3); **restore form 2** (empty, extract) then `install.sh --reinstall --version OLD`; each with a tampered artifact refused first, then success, the audit row (`from: unknown` in form 2), the orphan removal of a newer app's container as documented, and `/etc/serverdock/floor` left over from NEW does not block either restore form (OLD is at or above the security floor), and root commands work afterwards; `/etc/serverdock/floor` lowered only by `--allow-below-floor`; **the cap reached → exit 78, no restart, `status` says so**; **lost TOTP → `sudo -u serverdock serverdock admin reset --data /var/lib/serverdock` → a setup token → sign in**; `uninstall` dry run, default, re-run, `--purge` (`keys/retired` and `floor` kept after a plain uninstall).
    - Footprint: none.
    - Reviewers: `reviewer`, `systems` (required), `security`.

12. **UI: server checks on the Overview; the Registries hint.**
    - Do: mockups and a screenshot review first; `system.checks` (D16a); the attention items and the Server-card clock line; the hint string; screenshots through CI.
    - States: none failing; not supervised; low disk on `DATA`; clock not synchronised; clock unknown (card line only).
    - Tests (all 8 projects): zero axe violations; a word and a symbol for each state; the docs link; no new idle request; `TestSystemChecksIsReadScopeAndLazy`; `TestNotSupervisedDetection`; `TestLowDiskUsesSharedThresholds`; `TestNoDockerRootOnOverview`.
    - Reviewers: `reviewer`, `accessibility` (required), `security`.

13. **M4a Y4: honest copy for a name paused before any recorded failure.** (A separate small PR, any time before step 15.)
    - Do: a distinct reason `acme_paused_untried` and the copy "Paused before a check could run: several setting changes in a short time restarted it. It retries by itself at <time>."; no change to the budget.
    - Tests: `TestPausedUntriedHasItsOwnReasonAndCopy`; `TestPausedAfterFailuresKeepsTheOldCopy`; the D10a tests unchanged; Playwright (8 projects).
    - Reviewers: `reviewer`, `systems` (required), `accessibility`.

14. **Split `/docs/security/` before it grows.** (A separate small PR, before step 15.)
    - Do: a model page (`docs/security.md`) and an evidence page (`docs/security-evidence.md`); stubs for moved anchors; `site/src/docs.config.ts`; page budgets; a test that every old anchor resolves.
    - Tests: the anchor test; `npm test`, `npm run gates`; the link checker.
    - Reviewers: `reviewer`, `security` (required), `footprint`, `accessibility`.

15. **Docs: install guide, threat model, architecture, ADRs, plan 0002.**
    - Do: `docs/install.md` ("Not released yet" until step 17; contents in the website table); `docs/security.md` (A10 rows: maintainer workstation, GitHub or Action compromise during the draft window, the upgrade path's trust, the mirror, Docker's apt repository, the installed-binary check, **and from Revision 2: tag provenance (a locally signed tag on a reviewed commit), the build image as a trust root, wrapper rollback (the floor), refreshing `/etc/serverdock/keys`, `install.sh` trust when repairing a broken install**; the "tampered `install.sh`" row reworded (SEC-H1, SEC C3: updates and repairs of a working install do not trust a new `install.sh`; every `install.sh` run does unless verified first); the accepted risks above; the verify-first form in `docs/install.md`; G11 and G14 closed **only with their test names**); the M7a surface on the evidence page; `docs/architecture.md` (layout, unit, modes, `upgrade`, the wrapper, `sd_notify`, exit 78, the three start-up-only Background rows, the `GODEBUG` sentence, the S4 re-base sentence); ADRs 0016 and 0017 Accepted; the roadmap; plan 0002 (research numbers, the S4 row with its reason, the Q4/Q5/Q6 answers, the M7b notes); `README.md` and `CONTRIBUTING.md` text prepared, not flipped.
    - Tests: the link checker; `TestEveryUnattendedDestructiveActionIsListedInTheThreatModel`; every backticked test name exists.
    - Reviewers: `reviewer`, `security` (required), `systems`, `footprint` (the re-base text), `accessibility`.

16. **Release candidate and release gates.** (Mostly the maintainer's and the orchestrator's work.)
    - Do: the maintainer creates `v0.1.0-rc.1` locally as a signed tag (D21 item 0), rebuilds from that clone, verifies and signs; `release-preflight.yml` green; publish as a pre-release; `release-check.yml` green. Then, each recorded:
      1. **fresh installs recorded** on fresh maintainer-created VMs: Hetzner Debian 12 (Docker through the offer), Debian 13 (`docker.io` 26.1.5, N13 warning), Ubuntu 22.04, 24.04 and 26.04, and one arm64 instance; each pair goes into research 07's **"Install evidence"** table (only these are listed on the site);
      2. **an update recorded** (`rc.1` → `rc.2` with `serverdock upgrade`) with an admin, an app and a domain;
      3. **the M4a manual real-domain check** (plan 0006's checklist, including idle VmRSS with 0 and 3 domains);
      4. **the VPS bench**: full `bench/run.sh`, `serverdock bench` on the systemd install (**a required row**), the cut-down loaded run with its issuer named; the host facts and the statement "3.8 GiB host, container capped at 1 GiB";
      5. **release numbers**: S2, S4 (median of ≥ 3), VmHWM as a watch figure, binary (≤ 21.5 MB gzip), SPA;
      6. **Y3**;
      7. **the Docker RC item** and the `CONTRIBUTING.md` RC lines;
      8. **screen-reader passes** for M3b's, M4a's and M7a's screens;
      9. **the paused-identifier decision**;
      10. **the first pre-dogfood run** in `docs/research/08-dogfood.md` (the maintainer names the apps);
      11. `install-e2e.yml` green on the RC commit;
      12. the fixture database from the recorded update kept for M7b (`internal/store/testdata/`).
    - A failed gate blocks v0.1.0; its fix is its own reviewed change and a new RC.
    - Reviewers: `reviewer`, `security` (required), `systems`, `footprint` (required: every release), `accessibility`.

17. **Release v0.1.0, flip the docs and the site, record and close.**
    - Do: the CHANGELOG section (D23); a locally signed tag; rebuild from that clone, verify, sign; preflight; publish; `release-check.yml` green; **then** one PR flips the site and docs (website table), ticks the roadmap boxes ("built in M7a"; "built in M4a" only if gate 3 passed), and closes this plan.
    - Tests: `npm test`, `npm run gates` and Playwright in `site/` (including the evidence-list test); the link checker; CI green.
    - Reviewers: `reviewer`, `security` (required), `footprint`, `accessibility`.

### Batching

| Batch | Steps | Reviewers |
|---|---|---|
| A | 1 (gate, alone) | reviewer, systems, security |
| B | 2, 3 | reviewer, systems, security, footprint |
| C | 4, 5 | reviewer, security, systems |
| D | 6a, 6b | reviewer, security, systems |
| E | 7 (alone) | reviewer, security |
| F | 8, 9 | reviewer, security, systems |
| G | 10a, 10b | reviewer, security, footprint |
| H | 11a, 11b | reviewer, systems, security |
| I | 12 (alone) | reviewer, accessibility, security |
| small PRs | 13 and 14, each its own PR, any time before batch J | 13: reviewer, systems, accessibility · 14: reviewer, security, footprint, accessibility |
| J | 15 | reviewer, security, systems, footprint, accessibility |
| K | 16 | reviewer, security, systems, footprint, accessibility (+ maintainer) |
| L | 17 | reviewer, security, footprint, accessibility |

## Test plan

- **Unit:** every test named in the steps.
- **Shell:** shellcheck, the POSIX-only and size checks, the container matrix of step 7.
- **Integration on real systemd:** steps 11a and 11b on three runner images; a release gate from step 16.
- **Release pipeline:** the dry runs and the preflight of step 10a; the weekly reproducibility job; `make release-verify` at every release; `release-check.yml` after publishing.
- **Sentinel suite (rule 7):** installer output, the journal lines it prints, `doctor`, `status --json`, the bundle (decompressed).
- **Fuzz:** `FuzzParseManifest`, `FuzzVerify`, `FuzzLifecycleEvent`, `FuzzOSRelease`, `FuzzProcNetTCP`; seeds in CI, 5 minutes each locally.
- **Route matrix:** `system.checks`.
- **Playwright + axe:** steps 12 and 13 in all 8 projects; the manual screen-reader pass in step 16.
- **Bench:** CI on every Go step; the VPS bench and the systemd-installed row in step 16.
- **Manual (step 16, on fresh maintainer-created VMs and the Hetzner bench host):** the install evidence for each listed distribution and architecture; the Docker offer accepted on Debian 12, and the refusal paths; an update; the copy and both restore forms exactly as documented; uninstall and install over kept data; lost-TOTP recovery; the M4a real-domain checklist; `serverdock bench`. A true 1 GB VPS run stays an M9 item unless QM7a-14 finds one now.

## Reviews required

- **`reviewer`:** the plan and every step.
- **`security`** (required): the plan; steps 1, 3, 4, 6a, 6b, 7, 8, 9, 10a, 10b, 14, 15, 16, 17.
- **`systems`** (required): the plan; steps 1, 2, 6a, 6b, 8, 11a, 11b, 13 (required), 4, 5, 15, 16.
- **`footprint`:** the plan; steps 2, 10a, 10b, 14, 15, 16 (required, every release), 17.
- **`accessibility`:** steps 12 and 13 (required), 14, 15, 16, 17.

## Risks

| # | Risk | Likelihood | Mitigation |
|---|---|---|---|
| R1 | A hardening line breaks Docker access, Caddy or the bind checks on some host | medium | V1–V5 on four VMs; named fallbacks; step 11 under the real unit |
| R2 | The unit's namespace changes what the bind-root checks see | medium | V5; the warning stays a warning |
| R3 | A hardware key is lost at release time | low | the next key on a second token kept offline; `RELEASING.md` rotation |
| R4 | `openssl` differs between distributions | low | V10; exit status 0 and `Verified OK` both required |
| R5 | The build is not bit-identical between CI and the maintainer's machine | medium | V11 is no-fallback; the pinned build image; work stops until it is reproducible |
| R6 | IPv6-only hosts cannot reach `github.com` ([community discussion](https://github.com/orgs/community/discussions/10539)) | medium | a pre-flight warning; the `--base-url` mirror |
| R7 | A migration takes longer than 10 minutes on a real install | low | the cap aborts cleanly with exit 78 and says so; revisit at M8 |
| R8 | An operator updates without copying `DATA` | medium | the prompt; the printout; the pre-migrate backup; M7b replaces the rule |
| R9 | The real-domain check finds a defect late | medium | it runs on the RC; a fix and a new RC |
| R10 | The wrapper's `openssl` check fails on a host where `openssl` was removed | low | the wrapper says how to install it; `doctor` checks; non-root commands are unaffected |
| R11 | The arm64 binary does not start | low to medium | native smoke and e2e; arm64 dropped rather than shipped untested |
| R12 | A restored older database removes newer apps' containers | medium | the printed and documented warning; tested so the behaviour is known |
| R13 | `RestartPreventExitStatus=78` leaves apps offline after a refusal | low | intended (retrying cannot help); `status` and the installer say why and what to do |
| R14 | The site flips before the release works, or lists an untested platform | low | the flip after publication and green checks; the evidence-list test |

## Traceability

### Roadmap items → steps

| Item | Steps |
|---|---|
| Install script with pre-flight checks | 1, 4, 6a, 6b, 7, 11, 15 |
| Signed releases; `serverdock bench` with each release | 3, 5, 10a, 10b, 16, 17 |
| `uninstall`, `start/stop/status`, `doctor --bundle` | 4, 5, 8, 9 |
| Supported Docker range published; pre-flight | 4, 7, 15 |
| Update until M7b (`serverdock upgrade`) | 2, 6a, 6b, 8, 11 |
| Accessible UI | 12, 13 |
| First VPS bench | 16 |

### Plan 0002 M7a section → where

| Requirement | Where |
|---|---|
| Install shape → ADR 0016 (Q4), each unit setting checked against Docker access | D1, the unit, step 1, ADR 0016 |
| `Type=notify`, `READY=1` after the health check | D7, step 2 |
| `EXTEND_TIMEOUT_USEC` while migrations run | D8 (departure confirmed, cap 10 min), steps 2, 11 |
| Pre-flight enforces Docker 25+, offers Docker after asking | D11, D12, steps 4, 7 |
| Signing → ADR 0017; manifest bindings; key set and rotation; stdlib ECDSA; protected environment | D3, D21, ADR 0017, steps 3, 10a, 10b |
| Refuse when unverifiable; never `--no-verify` in upgrade, repair, downgrade | D4 (`--no-verify` removed entirely), steps 6a, 7, 8, 11 |
| `doctor --bundle` redacted, exclusions, read-only database | D15, step 9 |
| No TCP debug listener in the release binary | steps 10b, 11 |
| Re-run upgrades in place, verification through the installed binary, hashed = renamed bytes, older refused, repair, downgrade with audit row, `DATA` and config untouched, running-jobs prompt, success only after `READY`, pre-migrate backup, proxy down for seconds | D4, D4a, D5, D5a, D6, D7a, D9, D19, steps 6a, 6b, 8, 11a, 11b (updates and repairs of a working install go through `serverdock upgrade [--reinstall]`; `install.sh --reinstall` repairs a broken install) |
| After M7b, one upgrade path; the hop rewrites the unit | D4a, D5 (M7b guard), D18, hand-offs |
| **Operating rules before M7b** (copy `DATA` including the master key; what the copy holds; `df -h`; prune images by hand; SSH tunnel or 443 allowlist; restore and downgrade) | D10, the printout, steps 6b, 11, 15, 17 |
| VPS bench at the M7a exit with the cut-down loaded run | step 16 |
| Footprint | Footprint budget (S4 re-based, FP-5) |
| Plan 0002's test list | steps 3, 6a, 6b, 7, 8, 9, 11 |
| Exit evidence: signed pre-release, fresh install, re-run upgrade, VPS bench, early-use rules published, first pre-dogfood run | steps 16, 17 |

### Notes this plan hands to later plans

- **0010 (M7b):** the `self-update` capability and the `update.json` guard are in `install` (D5); `serverdock upgrade` hands over to `serverdock update`; the unit already has `Restart=always`, `TimeoutStartSec`, `Type=notify`, **`RestartPreventExitStatus=78` (trial and rollback exits must never use 78)** and `StartLimitBurst=5` (**keep it ≥ attempts + 2**); `NoExecPaths`/`ExecPaths` already allow `bin/`; M7b's names `serverdock.new` and `serverdock.prev` are reserved; **state archives exclude `bin/` and `.prev`**; the self-update must write the new version's manifest pair `serverdock-release-<V>.txt{,.sig}` beside the binary **before** swapping it, and remove the old pair only after (the wrapper accepts either of two pairs, so root keeps working through the swap and a rollback); **a self-update whose manifest is signed by a key not in the root key set `/etc/serverdock/keys/` is refused and points to `sudo serverdock upgrade`**; `/etc/serverdock/keys` and the wrapper are refreshed on the next root command or with `doctor --fix`, verified by the current keys, never re-adding a retired key, and `/etc/serverdock/floor` is raised the same way (systems N4, SEC L2); the D8 heartbeat and its cap are reusable; `lifecycle.json` can carry update events; the fixture database from step 16's recorded update is the first M7b test fixture; the restore flow must account for the orphan rule (architecture.md).
- **0011 (M8):** the S11 loop and scripts (QM7a-10); disk alerts replace the read-time item and bring Docker's data root to the Overview; the Y4 debounce (QM7a-11); revisit the 10-minute migration cap; **the collector needs its own S4 allocation** (FP-5).
- **0012 (M9):** the docs site builds on `docs/install.md`; the final bench on a true 1 GB VPS; `system.checks` is a safe MCP read.
- **Phase 2:** remote-agent install reuses `install.sh`, the manifest and the wrapper with an `agent` mode.

## Questions for the maintainer

QM7a-1 to QM7a-13 are answered ([Maintainer answers](#maintainer-answers-2026-12-06)). New in Revision 1:

14. **QM7a-14 — A real 1 GB plan for V13** *(before step 1)*. Which provider and plan can you create a throwaway 1 GB VM on, for an hour? Recommended: any provider whose smallest plan is 1 GB; if none, the 800 MiB warning is labelled a guess in the output and the docs until M9's 1 GB run.
15. **QM7a-15 — The vetoes** *(before the round 2 review)*. Do you veto any of the twelve [decisions taken in Revision 1](#decisions-taken-in-revision-1-for-the-maintainer-to-veto)? Recommended: none. The ones that cost you something are 2 (`openssl` needed for root commands on the server) and 4 (a container runtime on your machine for the rebuild, and about 10 more minutes per release).

## Sources

External facts (fetched or searched 2026-12-06):
- systemd: [sd_notify](https://www.freedesktop.org/software/systemd/man/latest/sd_notify.html), [systemd.service](https://www.freedesktop.org/software/systemd/man/latest/systemd.service.html), [systemd.exec](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html)
- Linux [capabilities(7)](https://man7.org/linux/man-pages/man7/capabilities.7.html)
- Docker: [Install on Ubuntu](https://docs.docker.com/engine/install/ubuntu/) (lists Ubuntu 22.04, 24.04 and 26.04 "Resolute"; the apt repository; the convenience-script warning), [Install on Debian](https://docs.docker.com/engine/install/debian/), [post-install](https://docs.docker.com/engine/install/linux-postinstall/); the apt key fingerprint as pinned in `ci.yml` ([docker/docs PR 11990](https://github.com/docker/docs/pull/11990/files))
- Packages: [Debian `docker.io`](https://packages.debian.org/search?keywords=docker.io&searchon=names&exact=1&suite=all&section=all), [Ubuntu `docker.io-app`](https://launchpad.net/ubuntu/+source/docker.io-app), [Debian `ca-certificates`](https://packages.debian.org/trixie/ca-certificates), [Debian 13 `apt`](https://packages.debian.org/trixie/apt)
- Signing: [cosign verify](https://docs.sigstore.dev/cosign/verifying/verify/), [minisign](https://jedisct1.github.io/minisign/), [openssl-dgst](https://docs.openssl.org/3.0/man1/openssl-dgst/), [YubiKey PIV](https://docs.yubico.com/hardware/yubikey/yk-tech-manual/yk5-apps-piv.html), [YubiKey 5.7](https://docs.yubico.com/hardware/yubikey/yk-tech-manual/5.7-firmware-specifics.html), [AWS KMS key specs](https://docs.aws.amazon.com/kms/latest/developerguide/symm-asymm-choose-key-spec.html)
- GitHub: [artifact attestations](https://docs.github.com/en/actions/security-for-github-actions/using-artifact-attestations/using-artifact-attestations-to-establish-provenance-for-builds), [environments](https://docs.github.com/en/actions/managing-workflow-runs-and-deployments/managing-deployments/managing-environments-for-deployment), [linking to releases](https://docs.github.com/en/repositories/releasing-projects-on-github/linking-to-releases), IPv6 (user reports: [discussion 10539](https://github.com/orgs/community/discussions/10539), [Caddy community](https://caddy.community/t/the-struggle-to-get-caddy-installed-in-an-ipv6-only-machine/8067))
- Go: [reproducible builds](https://go.dev/blog/rebuild)

Not verified and marked as such: the exit status of `openssl dgst -verify` (V10); Docker socket access under `ProtectSystem=strict` (V1); `MemTotal` on a 1 GB plan (V13); bit-identical builds across CI and a developer machine (V11); whether the service user can `statfs` Docker's data root (V15); GitHub's IPv6 status (user reports).
