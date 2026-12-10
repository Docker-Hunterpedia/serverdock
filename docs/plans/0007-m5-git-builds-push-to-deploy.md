# Plan 0007 — Phase 1 M5: Git builds and push-to-deploy

**Status:** IMPLEMENTED on branch `p1-m5` (Phase 1 parallel track, 2026-12-10). Written and built in one track under the Phase 1 completion rules: the orchestrator merges the branch with the other tracks. Reviews by `security` (required), `systems`, `footprint` and `accessibility` happen on the merged PR. The maintainer items are listed at the end.

**Author:** M5 track agent (AI) · **Date:** 2026-12-10

**Roadmap:** Phase 1, milestone M5 of [plan 0002](0002-phase-1-mvp-solo.md) (run order 8). Items: deploy from a Dockerfile in git; GitHub push-to-deploy and a generic webhook, with a commit status; local builds with cgroup caps; a size-capped BuildKit cache; a build concurrency setting; live build progress. ADR: [0013](../decisions/0021-builds.md).

## Goal

A service can build from a Dockerfile in a git repository. A push to GitHub (through a GitHub App) or a signed call to a generic webhook builds the new commit and deploys it through the M3a engine (blue-green or stop-first, health gate, rollback, snapshots), with live build progress in the panel and a commit status back on GitHub. A build can never take the server down: it runs in a capped container and the cache has a size cap.

## Scope

1. **Git source on a service** (`git_sources` row, store migration 0008): https repository URL, branch, Dockerfile path, context directory, an optional stored git token, auto-deploy on/off, and for GitHub the installation id and `owner/name`.
2. **Build engine** (`internal/build`): an on-demand, pinned, rootless BuildKit container with memory, CPU and PID caps, a GC-capped cache volume, stopped after 5 minutes idle. `buildctl` runs through Docker exec with an argv (no shell); BuildKit fetches git itself; the image goes to `POST /images/load` with its own deadline.
3. **Build jobs** (`jobs` kind `build`): one per build, under the service's lock key, at most N running at once (the build concurrency setting, default 1, enforced in the scheduler's pick). A successful build queues a normal deploy pinned to the built image id, so the M3a engine is reused unchanged.
4. **Live progress and logs:** the build output is redacted (the token, the service's secret values and a pattern pass), size-capped, kept in memory while the build runs and stored for the last 10 builds of a service.
5. **Generic webhook:** one per service, HMAC-SHA256 over `timestamp.body`, a 5-minute window, a replay cache that expires lazily on insert, a 2 MiB body cap. It acts as the `webhook` actor bound to that service.
6. **GitHub App** through the manifest flow (one app per install): push events of the configured branch build and deploy; commit statuses `pending` → `success`/`failure`/`error`. No pull-request builds, so no fork builds.
7. **Outbound-URL policy (rule 10)** for everything ServerDock fetches itself (GitHub's API), and a pre-check of the git host run inside the BuildKit container's network namespace just before each build.
8. **Panel:** service page "Source and builds" (git settings, builds with a live log, the webhook), Settings › Builds (caps, cache, concurrency, GitHub App, git tokens). New screens use the panel v2 components.

## Out of scope (and why)

- **SSH deploy keys.** Git over SSH needs host-key pinning inside BuildKit (`known_hosts` per repository). HTTPS with a token covers GitHub App installation tokens, GitHub fine-grained tokens and GitLab/Gitea deploy tokens. Phase 2 (with GitLab, Gitea, Bitbucket).
- **Pull-request previews and fork builds** (Phase 2). Only `push` events are subscribed.
- **Build-image pruning.** Built images stay until M8's disk clean-up (rollback needs them; a rollback whose image is gone fails with `image_gone`, which says so). The BuildKit cache is capped here.
- **Build secrets and build args** from the service's env (Phase 2 with `serverdock.toml`). Builds see no app secret.
- **Railpack / zero-config builds, builder servers, arm64 cross builds** (Phase 2).
- **The self-update defer test** (plan 0002 M5): self-update is M7b, built in a parallel track and not on `main`. M7b's quiesce check is generic over running jobs, so a running `build` job is covered; the orchestrator adds `TestSelfUpdateDefersWhileABuildRuns` at merge (a maintainer/merge item below).

## Decisions taken

| # | Decision | Why |
|---|---|---|
| D1 | Separate `build` job that, on success, queues a normal `deploy` whose snapshot pins the built image id (the "image present, not pulled" path of M3a). | The M3a engine, its deadlines and its kill -9 rules stay unchanged. Cancel, supersede and rollback keep working. |
| D2 | Built images are tagged `serverdock.invalid/s<service>:b<build>` with a `.invalid` host (RFC 2606). | A tag that can never resolve, so no code path can ever pull a look-alike image from a public registry. |
| D3 | `services.deploy` and image changes are refused on a git service ("use builds.start"). | A plain deploy would try to pull the placeholder tag. |
| D4 | Rootless BuildKit `moby/buildkit:v0.34.2-rootless` pinned by digest, with `seccomp=unconfined`, `apparmor=unconfined` (on a kernel that restricts unprivileged user namespaces, Ubuntu 23.10 and later: the `serverdock-buildkit` AppArmor profile instead, see Revision 2) and unmasked system paths (`MaskedPaths` and `ReadonlyPaths` sent as empty arrays: the Engine API form of the CLI's `systempaths=unconfined`, which the Engine refuses as a security option), keeping BuildKit's process sandbox (Revision 1); never `--privileged`, never `security.insecure` or `network.host` entitlements. | The documented way to run rootless BuildKit in Docker. Better than rootful (which needs `--privileged`). `security` review point. |
| D5 | BuildKit runs on its own bridge network `serverdock-build-<id>` with inter-container traffic off. | Docker isolates bridge networks from each other, so builds cannot reach app or project networks. They can still reach the host and the LAN: the documented gap (ADR 0021). |
| D6 | The build engine calls the local Docker client directly from the control plane, like `ProjectNets`; it is local-only by construction. | No op-protocol work for a local-only feature; Phase 2 builder servers move it behind an op. |
| D7 | Git tokens are stored sealed under the master key (AAD `git_credentials/<id>/token`) and are never returned, like registry passwords (M3b). The webhook secret is returned once, by the sensitive actions `webhooks.create` and `webhooks.rotate` (fresh 2FA). | Same reveal rules as M3b. |
| D8 | The token reaches `buildctl` only through the exec environment (`GIT_AUTH_TOKEN`, read with `--secret id=GIT_AUTH_TOKEN,env=GIT_AUTH_TOKEN`), never in argv or URLs. | argv is visible in `ps` and in exec inspect. |
| D9 | GitHub replay: GitHub sends no timestamp, so the delivery id is remembered for 72 hours in the database (Revision 1: was an hour in memory) with lazy expiry and a quota per source, and a commit already built or queued for the service is ignored. | A restart forgets nothing; one webhook cannot crowd out GitHub. |
| D10 | GitHub JWT is RS256 with the standard library (`crypto/rsa`), 9-minute lifetime, `iat` 60 s in the past. | No new dependency. |
| D11 | Build settings (memory 1024 MB, CPU 1.0, cache 5 GB, concurrency 1, timeout 30 min) live in `meta` keys and are set with `builds.settings_set`. | No new table for five numbers. |
| D12 | The webhook actor is allowed to own a job: `RefreshJobActor` re-checks that the webhook still exists and is still bound to the same service. `jobs.run_build` and the follow-up deploy name the service as their target for a webhook actor. | Plan 0002's webhook actor; the registry's binding check then applies at run time too. |
| D13 | The build concurrency limit is a condition in `jobs.Store.Pick` (no extra goroutine or semaphore wait that would hold a worker). | A waiting build never occupies one of the two workers. |
| D14 | A build job takes the service's lock key, like every job of a service. While a service builds, its restart, delete or another deploy waits for the build to end (a delete cancels a queued build and stops a running one). | One lock rule for every job of a service; the deploy the build queues runs right after it. |
| D15 | `builds.log` is a read with write scope (read tokens and MCP cannot get it) and is **not** audited per call, unlike `deploys.log`. | The panel polls it about once a second during a build; builds receive no app secret, and the output is redacted of the token and credential shapes before it is kept. |
| D16 | A build's commit is recorded in the deploy snapshot and becomes `SD_COMMIT` when it is known (a push or a webhook that names it). A manual build of a branch head leaves it empty (BuildKit does not report the resolved commit to ServerDock). | Honest: never a guessed value. |
| D17 | Built images are not removed by M5, also not when the service is deleted. | Rollback needs them; image clean-up is M8. |

## Revision 1 (security review, 2026-12-10)

`security` reviewed the Go backend on the branch. Fixes applied:
- **High: a build can read its git token** (BuildKit session secrets are mountable by RUN steps). GitHub installation tokens are now limited to the one repository; `services.set_git_source` is Sensitive (fresh 2FA, no API tokens) and `services.create` can no longer attach a stored token; ADR 0021 and the action summary say plainly that the Dockerfile can read the token (gap G18). Fetching outside BuildKit is Phase 2.
- **High: a RUN step could take over buildkitd and tag any image through the load.** `--oci-worker-no-process-sandbox` is dropped (unmasked system paths instead), and the image tar passes a validating relay that refuses any name but the build's tag before the archive ends; the loaded names are checked too (`TestForeignImageNameIsRefused`).
- **Low: replay state only in memory; one webhook could fill the shared cache.** Delivery ids now live in `webhook_deliveries` (migration 0008) with a quota per source (`TestDBReplay`).
- **Low: a secret across the 16 KiB cut of a long line** escaped exact matching; the cut now keeps an overlap (`TestLogBufferSecretAcrossALongLineCut`).

## Revision 2 (CI on Ubuntu 24.04, 2026-12-10)

- **The Engine refuses `systempaths=unconfined`** ("invalid --security-opt"): it is a docker CLI flag. Its API form is `HostConfig.MaskedPaths` and `ReadonlyPaths` sent as empty arrays (`BuilderSpec.UnmaskSystemPaths`); the security-opt allowlist no longer has it.
- **On Ubuntu 23.10 and later rootless BuildKit cannot start with `apparmor=unconfined`.** `kernel.apparmor_restrict_unprivileged_userns=1` restricts user namespaces for unconfined processes, so rootlesskit fails with "fork/exec /proc/self/exe: permission denied". Where that sysctl is 1, the container runs under `apparmor=serverdock-buildkit`: unconfined plus `userns` (`internal/build/apparmor/serverdock-buildkit`), written and loaded by `serverdock install` (step `apparmor`) and removed by uninstall. The isolation is the same as `apparmor=unconfined` on an older kernel, but any local user can enter this profile with aa-exec, as with Ubuntu's own userns profiles. Hosts that need the restriction enforced against local users should set `kernel.apparmor_restrict_unconfined=1`. (`serverdock install` says so when it loads the profile.) Self-update cannot refresh the profile; `doctor` flags a missing or outdated one. The trade-off is recorded in ADR 0021 and G16.
- **A readiness failure says why:** it stops as soon as the container has exited and carries its last output lines (cleaned, at most 600 bytes); the last 30 go to the build log.

## Footprint budget

- **Idle:** nothing new runs. No BuildKit container, no timer. The webhook replay cache is a map that expires lazily on insert. Allocation (plan 0002): S2 ≤ 64 MB, S4 ≤ 46.9 MB; the change adds code only, no dependency.
- **During a build:** one exec stream and one image-load stream (two goroutines and a pipe), the 5-minute idle-stop timer while BuildKit runs (one `time.AfterFunc`, rearmed per build), and a log buffer of at most 256 KiB per running build. BuildKit itself is capped by the build settings (default 1 GiB RAM, no swap, 1 CPU, 1024 PIDs).
- **New dependency:** none.
- **Background work table:** the two rows plan 0002 reserved (BuildKit idle stop; webhook replay-cache expiry, no timer).

## Security notes

- **Webhooks:** the signature is verified before the body is parsed, with `hmac.Equal`; the body is read with a 2 MiB cap first. Generic: `X-ServerDock-Timestamp` within ±5 minutes, `X-ServerDock-Delivery` (8–64 characters) remembered for 10 minutes. Unknown hook ids, bad signatures and replays all answer the same 401 after the same work. GitHub: `X-Hub-Signature-256` with the app's webhook secret, `X-GitHub-Delivery` remembered.
- **Webhook actor:** may only run `builds.start` for its bound service (`WebhookAllowed`, target = `<project>/<service>`). `TestWebhookActorCannotBuildAnotherService`.
- **Git input:** repository URLs must be `https://host[:port]/path` with no user info, query, fragment, `..` or control characters, and the host must not be an IP literal in a refused range; branches and paths have their own allowlists (no leading `-`, no `..`, no `:`/`#`). `buildctl` argv is built from fixed flags plus `key=value` options, so no input is ever an option. No shell anywhere.
- **Pre-check:** before each build the git host is resolved inside the BuildKit container (`getent ahosts`), and every answer must pass `netpolicy` (rule 10, with this host's addresses and the Docker gateways). The remaining gap: BuildKit resolves the name again, so DNS rebinding between the check and the fetch is possible (documented in ADR 0021 and `docs/security.md`).
- **Redaction:** build output passes through the exact token, the service's secret env values and the pattern redactor before it is kept or shown. Build output is untrusted: lines are cut to 1 KiB, control characters removed, total capped.
- **GitHub API calls** use a `netpolicy` dialer (`api.github.com` must be public), a 15 s timeout and capped response bodies. The app's private key, webhook secret and client secret are sealed and never returned.

## Steps (as built)

1. `netpolicy`: `ValidateGitURL`, `CheckAll` (resolved answers). Tests: metadata IP, loopback, a redirect target, rebinding answers.
2. Store migration 0008: `git_sources`, `git_credentials`, `builds`, `build_logs`, `webhooks`, `github_app`; jobs kind `build`; build backstop in `jobs.Store.finish`; boot pass for interrupted builds.
3. `dockerapi`: exec create/start/inspect, image load (streaming body), build network ensure, container create for the builder.
4. `internal/build`: the BuildKit manager (ensure, readiness, idle stop), argv, the pre-check, the build run (exec → demux → load), redaction, the log buffer, cache prune.
5. `internal/deploy`: `builds.*` actions, `jobs.run_build`, the deploy pinned to the image, `services.create` with `git`, refusals on git services, the commit-status hook on deploy end.
6. Webhooks: actions, the HTTP handlers (new route auth kind `Signature`), the replay cache.
7. `internal/sources/github`: manifest flow, JWT, installation tokens, push handler, commit statuses.
8. Panel: service "Source and builds", Settings › Builds; Playwright with axe.
9. Docs: ADR 0021, `docs/security.md`, `docs/architecture.md` background work, roadmap, CHANGELOG.

## Tests

- Unit: URL/branch/path validation, argv (no input becomes an option), HMAC + replay + window, GitHub signature, JWT (verify with the public key), netpolicy cases, log redaction and caps, Pick concurrency limit, build backstop and boot pass, webhook actor binding, RefreshJobActor for webhooks.
- Integration (`-tags integration`, real Docker): build a tiny Dockerfile from a local git server, an over-cap build fails with an out-of-memory reason and the host stays up, cache prune keeps the cap.
- Playwright: service source and builds screen and Settings › Builds, axe in every project.

## Maintainer items

- **End-to-end on a public panel:** create the GitHub App with the manifest flow, push to a test repo, see build → deploy → commit status (needs a public HTTPS panel domain; plan 0002 exit evidence).
- **Peak RAM during a capped build on the Hetzner host** (M6-exit VPS bench re-run) and the OOM-cap integration test on Linux (Docker was not running on the track machine).
- **`TestSelfUpdateDefersWhileABuildRuns`** once M7b is merged.
- `security` review of rootless BuildKit with `seccomp=unconfined` (D4) and the rebinding gap (D5).
