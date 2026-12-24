# ServerDock — Roadmap

*Draft 1, 2026-11-20. AI-written; not yet confirmed by the maintainer. No dates yet — each phase ends with an exit check, not a deadline. Feature details in [features.md](features.md).*

![Roadmap phases](diagrams/roadmap-phases.svg)

The chart is a plain hand-written SVG ([diagrams/roadmap-phases.svg](diagrams/roadmap-phases.svg), no scripts or styles, one column so it reads on a phone). Edit it directly and keep it in sync with the phases below, including its "updated" date.

## Phase 0 — Foundations

Goal: decisions locked and a skeleton that proves the footprint.

- [ ] Confirm vision, features, architecture (maintainer review of these docs) — **carried over to Phase 1: due before M3a** ([plan 0002](plans/0002-phase-1-mvp-solo.md), Part D)
- [x] Accept ADRs 0001–0006 (AGPL-3.0, Go, outbound agent, embedded Caddy, SvelteKit, MCP-first AI) — accepted by the maintainer 2026-11-20
- [x] ADR 0007 (no telemetry by default) — accepted by the maintainer 2026-11-20
- [x] ADR 0008 (footprint gates on deployed shapes; slim agent in Phase 2) — accepted by the maintainer 2026-11-20
- [x] Research, feature list, wireframes (13 screens), phase chart
- [x] Repo skeleton (`cmd/`, `internal/`, `web/`), Go module, lint, CI (test, vet, govulncheck, build for amd64/arm64) — ran on GitHub in PR #1 ([run 44715013248](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/44715013248))
- [x] Bench harness (`bench/run.sh`, `measure.sh`, `report`) + CI bench job reporting idle RSS/CPU — implemented as scripts rather than a `serverdock bench` subcommand; CI job ran in PR #1 ([run 44715013248](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/44715013248))
- [x] **Spike 1:** Go binary with embedded Caddy + SQLite + empty SPA → measure idle RSS — implemented and tested; only a local informational measurement so far ([05-phase0-measurements.md](research/05-phase0-measurements.md))
- [x] **Spike 2:** agent dials out over WebSocket with yamux, survives reconnects, streams container logs on demand — implemented and tested (plain `ws://`; TLS/mTLS come in Phase 1/2)
- [x] `docs/security.md` threat model reviewed by the `security` agent — carried over to Phase 1 and done in M1 after step 6 (Draft 2, 2026-11-20); its M1 findings (G1, G3 part, G12, and the review fixes) are built and recorded under "M1 close-out status" in [the security evidence page](security-evidence.md#m1-close-out-status)

**Exit:** both spikes measured under budget (≤ 80 MB single node). If not, revisit ADR 0004 (Caddy container fallback).
**Result (2026-11-20):** met in CI: single node 47.6 MB, remote node 44.1 MB, 0% idle CPU ([research/05](research/05-phase0-measurements.md)). The real 1 GB VPS run is deferred to the Phase 1 exit.

## Phase 1 — MVP: "Solo on one server"

Goal: a solo dev can replace Coolify/Dokploy on one 1 GB VPS.

Milestone order (2026-11-27, maintainer decision; [plan 0002](plans/0002-phase-1-mvp-solo.md) Revision 1): M1, M2, M3a, M3b, M4a, M7a — the **early usable version**, for apps whose data is disposable or backed up elsewhere until M6 adds app-data backups (confirmed by the maintainer 2026-11-27) — then M7b, M5, M6, M4b, M8, M9. The reorder brings first real use forward; it does not make the Phase 1 exit earlier. **Status (2026-12-11):** M1, M2, M3a and M3b are done (**M3b merged by PR #15**; the maintainer's screen-reader pass for its screens is still open, [plan 0005 Revision 11](plans/0005-m3b-service-configuration.md#revision-11-step-15-record-and-close)). **Every other Phase 1 milestone is now built and merged, and none is closed:** M4a (PR #35; its manual real-domain check is blocked and its release numbers are open, [plan 0006 Revision 12](plans/0006-m4a-domains-https.md#revision-12-step-14-record-and-close)), M7a (v0.1.0 published on 2026-12-12), and M7b, M5, M6, M4b, M8 and M9 (Phase 1 completion, PR #63), each with reviews or real-host checks still open, listed on its own line below. The first real-host bench run (amd64, 2026-12-11) passed every gate: S2 60.1 MB of the 80 MB tripwire and S4 48.8 MB of 50 ([research/05](research/05-phase0-measurements.md#real-host-amd64-2026-12-11)); it is not a 1 GB VPS result. **Open items from M3b** (details in plan 0005 Revision 11): a pprof-backed S11 leak loop and committed report-only bench scripts for S7 configured, S10 and S11 (a nightly soak is optional); the RC follow-up on `TestIntegrationTwentyReloadsUnderLoadCauseNoNon2xx`, to be settled before Docker 29.10 reaches stable or before the M3b release tag; and the arm64 bench startup failure (it predates M3b and is on the `main` nightly too), which must be investigated before any Phase 2 arm64 footprint claim, like the `screens-capture` failure.

- [x] Setup token, admin + TOTP with recovery codes, first-run onboarding UI over HTTPS — built in M2 ([plan 0003](plans/0003-m2-auth-first-run-spa.md) steps 5–12; tests: `TestFirstRunOverHTTP` in `internal/api/authflow_test.go`, Playwright `web/e2e/setup.spec.ts`; [security evidence](security-evidence.md#m2-close-out-status))
- [x] Install script with pre-flight checks (M7a) — shipped in v0.1.0 (2026-12-12); the published `install.sh` passed release-check on amd64 and arm64
- [ ] Signed releases (cosign); `serverdock bench` published with each release
- [x] Action registry (typed ops, risk tiers, audit log) — the base for everything else — built in M1 (`internal/actions`, `internal/audit`, `internal/redact`; policy-table, tamper-detection and sentinel tests; no HTTP route yet, those arrive in M2)
- [ ] Deploy from image, Dockerfile (git), and Compose (policy-checked) — **the image part is built in M3a** ([plan 0004](plans/0004-m3a-deploy-from-image.md); public images, one container per service; tests in [security evidence](security-evidence.md#m3a-surface-as-built-with-the-tests-that-pin-it)); **the Dockerfile (git) part is implemented in M5** ([plan 0007](plans/0007-m5-git-builds-push-to-deploy.md), [ADR 0021](decisions/0021-builds.md): rootless BuildKit fetches the repository, a successful build deploys through the M3a engine pinned to the built image; `TestBuildQueuesADeployPinnedToTheImage`); **Compose is implemented in M6** ([plan 0008](plans/0008-m6-compose-databases-backups.md), ADR 0014: inline or uploaded files, the deny list on the resolved model, `compose_test.go` fixtures; git-sourced stacks are not yet wired). Both are in the Phase 1 integration branch, merge pending, so this stays open
- [ ] GitHub push-to-deploy + generic webhook, commit status — **implemented in M5** (Phase 1 integration branch, merge pending; [plan 0007](plans/0007-m5-git-builds-push-to-deploy.md)): a GitHub App created with the manifest flow (push events only, so no fork builds), commit statuses pending → success/failure, and a per-service generic webhook signed with HMAC (5-minute window, replay protection in the database, 2 MiB cap). Tests: `TestPushTurnsIntoBuildsOfMatchingServices`, `TestResolverGeneric`, `TestWebhookActorCannotBuildAnotherService`. **Not yet verified end to end:** push → build → deploy → status on a real repository needs a public HTTPS panel (maintainer item, plan 0007)
- [x] Blue-green handover, health gate, automatic rollback, one-click rollback from deploy snapshots; auto-cancel superseded deploys — built in M3a ([plan 0004](plans/0004-m3a-deploy-from-image.md) steps 4a–10, 13; tests: `TestBlueGreenSwitchWithZeroNon2xx`, `TestUnhealthyCandidateKeepsOldServingWithZeroNon2xx`, `TestRollbackPinsTheImageIdAndRunsThatSnapshot`, `TestSupersedeDuringHealthGateIsUnhealthy`, the kill -9 suite; [security evidence](security-evidence.md#m3a-close-out-status)). A deploy, rollback or redeploy of one app does not reload the proxy: it drops no request on other apps or on the panel, and none on the deployed app that finishes within `drain_s` (at least 10 s); longer requests and open streams end when the old version is stopped. A restart is an outage by design, and the stop-first gap answers 503 (maintenance page); adding, changing or clearing a public port reloads the proxy and can close a connection being opened at that moment (expected never to have been processed, so safe to retry; to be confirmed by the measurements). The release measurements are still pending
- [ ] Domains with automatic HTTPS (embedded Caddy) and actionable diagnostics; TLS problems never take a running app down — **implemented in M4a and merged (PR #35, `28efb70`; [plan 0006](plans/0006-m4a-domains-https.md) steps 1 to 14):** explicit names with every on-demand path denied, Let's Encrypt limits kept by a restart budget with pauses, diagnostics on demand, the panel domain (IP redirect, refused IP sign-in, HSTS, re-secure checklist). **Not yet verified on a real domain: the manual real-domain check is BLOCKED and required for the exit** (maintainer item; checked again 2026-12-10 by the ShieldDock track: nothing else is missing in the code)
- [ ] Bring-your-own certificate per domain (e.g. Cloudflare Origin CA for "Full (strict)"), stored encrypted, with expiry warnings (M4a; pulled forward from Phase 2 by the maintainer 2026-12-01, [plan 0006](plans/0006-m4a-domains-https.md)) — **implemented in M4a and merged (PR #35)**, with the same open real-domain check (maintainer item)
- [ ] Settings home, section pages and stored certificates ([plan 0027](plans/0027-settings-home-and-certificates.md), [ADR 0026](decisions/0026-stored-certificates.md)) — **implemented on branch `settings-certs`**: `/settings` is a home of grouped cards with live status from `settings.summary`, Security and Backups have sub-pages, forms are dialogs, and certificates you upload are stored once (migration 0017, uploads moved at the first start) and chosen by each domain. **Open:** the reviews (reviewer, security, systems, accessibility, footprint, visual), a manual upgrade check on a real install (the same fingerprint served before and after the move) and the Pebble run
- [ ] Passkeys for the panel once it has a domain (WebAuthn), with TOTP and recovery codes as fallback (M4b, after M6) — **implemented on the Phase 1 completion branch** ([plan 0013](plans/0013-m4b-passkeys.md), [ADR 0020](decisions/0020-passkeys.md)): passkey-only and password + passkey sign-in on the panel domain, Settings › Security list/add/remove with fresh 2FA, no new dependency; Go tests with a software authenticator, Playwright with a stubbed browser API. **Open:** a manual sign-in on a real domain, the full S4 run and the reviews (maintainer items)
- [x] Env vars & secrets (encrypted, audited reveal) — **built in M3b (PR #15):** versions sealed under the master key, `env_reveal` with fresh 2FA and an audit row, rollback restores the env version, redaction everywhere, the sentinel suite
- [ ] Postgres / MySQL / Redis one-click + scheduled S3 backups + restore — **implemented in M6 on branch p1-m6, merge pending** ([plan 0008](plans/0008-m6-compose-databases-backups.md), ADR 0015): pinned templates, encrypted and verified S3 backups on the scheduler's one timer, restore with typed confirmation, fresh 2FA and a pre-restore backup. Not yet run against real databases and MinIO (no Docker on the build machine: maintainer item), and the M6 VPS bench re-run is open
- [ ] Metrics (cgroup), live logs, log search, basic alerts; email/webhook/Telegram notifications — **metrics built on the Phase 1 completion branch** ([plan 0011](plans/0011-m8-observability.md)): cgroup collector, 24 h / 30 d tiers, `metrics.service`, Usage card. **Live logs, log search, basic alerts and webhook/Telegram/e-mail notifications built on track `p1-m8`** (plan 0011 steps 2 and 4); reviews and real-channel sends are maintainer items
- [ ] Local builds with cgroup caps — **implemented in M5** (branch `p1-m5`, merge pending): BuildKit runs with memory (no swap), CPU and PID caps from Settings › Builds, and a build over the memory cap fails as "ran out of memory" without affecting the server (`TestOverCapBuildIsReportedAsOutOfMemory`; the real-Docker OOM test and peak RAM on the Hetzner host are maintainer items)
- [x] Private registry credentials; persistent volumes; per-project network with service DNS — **built in M3b (PR #15):** `registries.*` with rule-10 address checks, named volumes and `--bind-root` binds, one internal network per project with service-name DNS
- [ ] Automatic disk cleanup (old images, build cache) + disk alerts; size-capped BuildKit cache; build concurrency setting — **the size-capped cache and the concurrency setting are implemented in M5** (BuildKit GC plus a prune to the cap after each build; concurrency 1 or 2 enforced at the scheduler's pick, `TestPickHonoursTheBuildLimit`); **cleanup (preview, run, daily automatic as a task of the M7b housekeeping job) and disk alerts are implemented in M8** ([plan 0011](plans/0011-m8-observability.md) step 3). All on the Phase 1 integration branch, merge pending
- [x] Per-app CPU/RAM limits; stop-first strategy for stateful apps; connection draining on blue-green — **stop-first (explicit per service) and the blue-green drain are built in M3a** (`TestStopFirstGapThenCommit`, `TestIntegrationStopFirstGapUnderLoad`); CPU/RAM limits and choosing stop-first automatically for a writable volume are **built in M3b (PR #15)**
- [ ] Keep logs of the last N deploys; live build/pull progress; restart and redeploy-without-rebuild; deploy context variables — **built in M3a:** the last 10 deploy logs, live pull progress, restart and redeploy (`TestDeployLogRetentionKeepsTheLastTenPerService`, `TestRestartKeepsTheAddress`, `TestRedeployRecreatesAMissingContainer`); the four deploy context variables are **built in M3b (PR #15)**, with `SD_FQDN` set by M4a (merged, PR #35); **live build progress and logs and `SD_COMMIT` (for builds of a known commit) are implemented in M5** (Phase 1 integration branch, merge pending; `builds.log` streams the redacted output while the build runs); this stays open until M5 merges
- [ ] "Update available" notice for app images — **built on track `p1-m8`** (plan 0011 step 4: a digest check on demand or daily, never an update)
- [ ] IPv6 support; Docker API version negotiation + supported Docker range + Docker RC in CI *(negotiation and the Engine 25+ range are built (M1 step 4); IPv6 ingress and diagnostics are built and merged in M4a (PR #35; `TestListenersAcceptIPv6`, `TestIssuanceOverIPv6Only` in the CI `pebble` job, which makes sure `::1` exists); the `integration-rc` job and the Docker version-change warning are built in M3b (PR #15): first RC runs on Docker 29.10.1, plan 0005 Revision 11). **Checked 2026-12-10, what is still open:** (1) IPv6 for container networks, which plan 0006 D17 left out of M4a (apps are reachable over IPv6 through the proxy; their own networks are IPv4): **IPv6 ingress is implemented in M4a; container-network IPv6 is moved to Phase 2 (maintainer, 2026-12-10)**; (2) the RC follow-up on `TestIntegrationTwentyReloadsUnderLoadCauseNoNon2xx` (`-count=20` on the RC and the stable engine), a maintainer or CI item with a release-gate deadline ([architecture](architecture.md))*
- [x] Token expiry — API tokens require an expiry (default 90 days, at most 365), built in M2 (`TestTokenExpiryDefaultMaximumAndRequired` in `internal/auth/authactions_test.go`; Playwright `web/e2e/security.spec.ts`)
- [ ] `serverdock uninstall`, `start/stop/status`, `doctor --bundle`
- [ ] Docs site with first-deploy guide; in-UI docs links and empty-state hints — **first-deploy guide written** ([docs/guides/first-deploy.md](guides/first-deploy.md)) and linked from the empty states; publishing `docs/guides/` on the site needs a code-owned `site/src/docs.config.ts` change and the docs host (Q6): maintainer items
- [ ] Self-update with candidate + rollback; ServerDock state backup + rehearse restore (M7b: built on branch `p1-m7b` per [plan 0010](plans/0010-m7b-state-backup-self-update.md), not reviewed or released; archives stay on the server until M6; the recorded rollback and restore on a real host are maintainer items)
- [ ] Docker page (plan 0022, ADR 0025) — **implemented on branch `docker-page`, merge pending:** the read-only inventory (`docker.inventory`, four tabs), previews and the foreign-object prune (`docker.prune`, destructive, admin, fresh 2FA, agent re-checks). Open: the real-daemon checks (shared sizes, build-cache `until` filter), a 500+500 object memory run, the bench and binary delta, the `footprint` review of +14.1 KB JS (over the +7 KB cap), and the `accessibility` and visual reviews.
- [ ] ShieldDock, Phase 1 part — **implemented on the Phase 1 integration branch, merge pending** ([plan 0015](plans/0015-abuse-and-host-protection.md) P1-1 to P1-4, [ADR 0019](decisions/0019-abuse-and-host-protection.md); maintainer decisions QSEC-1, 2026-12-08): host checks on the Overview and in `doctor` (`TestSSHPasswordFromConfigAndDropIns`, `TestUnreadableDropInIsUnknownNeverOff`, `TestStatusFileNoFollowCappedStrict`, `TestHostChecksFromServiceAndDoctor`), the panel IP allowlist with a 5-minute trial and a console reset (`TestEnableRequiresRequesterOnList`, `TestPendingPastDeadlineFallsBackPerRequest`, `TestAgentListenerNeverFiltered`, `TestAccessResetFileWhenServerRuns`, `TestTokensCannotWriteAccess`), alerts once per episode (`TestEpisodeOpensOnceClosesAfterHysteresis`, `TestSignInSurgeEpisode`, `TestAllowlistRevertAlerts`), and the screens (`web/e2e/shield.spec.ts`). The episode alerts are now sent through M8's notification channels (email, webhook, Telegram) at integration; real-channel sends are a maintainer item; the maintainer's screen-reader pass and the `footprint` review of the JS growth are open ([plan 0015 Revision (as built)](plans/0015-abuse-and-host-protection.md#revision-as-built-phase-1)) **Revision 2 ([plan 0018](plans/0018-shielddock-revision-2.md), [ADR 0022](decisions/0022-shielddock-classification-and-opt-in-budgets.md)) is also built:** one weakening check with an audit row, loud and quiet alerts with a daily digest, warnings before a change that would lock you out, and a ShieldDock section in `serverdock status`; notification channels now need a fresh-2FA session.
- [ ] Server (Linux) updates from the panel — **implemented on the M10a branch, merge pending** ([plan 0030](plans/0030-host-updates-from-the-panel.md), [ADR 0028](decisions/0028-host-updates-from-the-panel.md)): check, install and restart from Settings › Updates through three fixed root operations behind dormant path units; opt out with `--no-host-updates`; supersedes plan 0023's "never runs apt" for upgrade and reboot
- [x] REST API (OpenAPI) — built in M2: `POST /api/v1/actions/{name}` over the action registry, with a generated OpenAPI 3.1 document ([`docs/api/openapi.json`](api/openapi.json), `make openapi`; `TestOpenAPIGolden`, `TestRESTActionPolicyMatrix` in `internal/api/rest_test.go`)
- [ ] **Read-only MCP endpoint** with scoped `read` tokens and secret redaction (ADR 0006) — **implemented on the Phase 1 completion branch** ([plan 0012](plans/0012-m9-api-mcp-docs.md)): `POST /mcp`, read tokens only, audited, redacted, framed as untrusted ([guide](guides/mcp.md)); trying it from a real client is a maintainer item
- [x] Accessible, phone-usable UI baseline — built in M2 and checked by axe (zero violations in eight Playwright projects: desktop, 390 px, 320 px, 200% zoom, dark, reduced motion, forced colours, WebKit; `web/e2e/`), covering the shell, setup, sign-in, Overview and Settings › Security. **Still to do (plan 0025): the maintainer's VoiceOver pass over the new sign-in, the one-time code cells, the setup stepper and the panel address step.** **Ticked 2026-11-22: the maintainer approved the manual screen-reader item for steps 12 and 13** (recorded in plan 0003) (checklists in [plan 0003](plans/0003-m2-auth-first-run-spa.md#step-12-manual-screen-reader-pass-checklist-for-the-maintainer))
- [ ] UX polish before v0.1.0 ([plan 0020](plans/0020-ux-polish-before-release.md)) — **implemented on the `versions-and-disk` branch:** services list filter and collapsible projects, service Runtime card, theme switch, backup schedule presets, New database page, Dismiss for notices, Getting started, state backups copied to the S3 target. **Open:** the screen-reader pass for these screens, the visual design review, the CI screenshots and the manual restore drill (maintainer items)
- [ ] Accessible, phone-usable UI for all of the above (each later screen repeats the same bar) — M3a screens: axe green in eight projects, manual screen-reader pass approved by the maintainer 2026-11-28 ([checklist](accessibility/m3a-screen-reader-checklist.md)); M3b screens: axe green in eight projects, manual pass pending (plan 0005); M4a screens (plan 0006 steps 12 and 13, merged in PR #35): axe and Playwright specs green, manual pass pending ([checklist](accessibility/m4a-screen-reader-checklist.md)); ShieldDock screens (plan 0015 P1-4: the Overview card and the ShieldDock page): axe green in the eight projects (`web/e2e/shield.spec.ts`), manual pass pending. **Checked 2026-12-10:** every screen built so far has its axe spec in the eight projects; what is open is the maintainer's screen-reader passes (M3b, M4a, ShieldDock, the panel v2 restyle, and each later screen), so this stays open
- [x] Panel tables overflowed the page between 768 and about 860 px wide (up to 98 px on CI at 768) — fixed 2026-12-01 (leftovers-1, PR #30). Cause: the table's minimum content width, which depends on the system font, is wider than the content area just after the 768 px switch from cards to table. Decision: the table scrolls inside its own box (`.table-wrap` in `ResponsiveTable.svelte`) instead of moving the switch point, because a breakpoint would only be a margin that some font or long value breaks. The box is a focusable, named group (arrow keys scroll it; focusing a row link alone does not, and the Settings tables have no link in column 1), with a "Scroll sideways for more columns" cue shown only while it overflows. Evidence: `web/e2e/services.spec.ts` asserts 0 page overflow at 768, 800, 820, 834, 860 and 900 px and, at 768 and 800 px, Tab then ArrowRight scrolls the box and the cue shows; `web/e2e/security.spec.ts` does the same for the Sessions table; desktop and WebKit ([plan 0014](plans/0014-public-website.md))
- [x] Split the public `/docs/security/` page (the threat model) before any further text is added to it (done in M7a step 14: the as-built surface tables and close-out statuses are on `/docs/security-evidence/`, with stubs for the old anchors and a test that each resolves; the budget exception is retired, see below). Before the split: it has an 85 KB named exception in `site/budgets.json` (footprint sign-off 2026-12-02, **the last raise**: M4a took it from 79 KB; measured 78,939 B gzip). The split is the first step of whichever plan next grows `docs/security.md` (M4b or M5). Shape: a model page plus an as-built evidence page, the old anchors kept as stubs, and a test that the old anchors resolve.

**Exit:** full `bench/run.sh` on a fresh 1 GB VPS (deferred from Phase 0); fresh 1 GB VPS → first git app live on HTTPS in < 5 min; idle under the ADR 0011 ceiling (≤ 200 MB; tripwire 80 MB) / < 1% CPU published; security + accessibility reviews passed; dogfooded on our own apps for 2 weeks — the counted window is the last 14 consecutive days before the exit, on builds that include M5, M6 and M8, updated only through self-update (earlier use is a logged pre-dogfood run and doesn't count).

## Phase 2 — Multi-server & builds

- [ ] Remote agent (outbound, enrollment token, mTLS), SSH-assisted one-time install — **M10a done and M10b done** (M10b: deploy, domains and a per-server proxy on enrolled servers, the Servers page at `/servers`, the shared agent token removed; [plan 0031](plans/0031-m10b-remote-operations.md), [ADR 0030](decisions/0030-remote-servers-run-their-own-apps.md)); **M10c** (slim agent, SSH-assisted install, agent upgrade; [plan 0032](plans/0032-m10c-slim-agent-and-ssh-install.md)) and **M10d** (certificate renewal; [plan 0033](plans/0033-m10d-certificate-renewal.md)) — all four shipped in v0.1.1 (2026-12-22); the integration tests, benches and install and upgrade checks are recorded in the plans. Still open: M10d's screen-reader pass. M10a: (enrollment token + per-server mTLS identity, Settings › Servers, `serverdock servers`, `serverdock agent enroll`; [plan 0028](plans/0028-m10a-server-enrollment.md), [ADR 0027](decisions/0027-server-enrollment.md))
- [x] Slim agent build (no SQLite/SPA/control plane); scenario 3 gate ≤ 20 MB, hard fail 25 (ADR 0008) — shipped in v0.1.1; 12.0 MB median in CI
- [ ] Builder servers; CI build mode (generated GitHub Actions)
- [ ] Railpack zero-config builds
- [x] Push to deploy and commit statuses from GitLab, Gitea/Forgejo and Bitbucket Cloud ([plan 0038](plans/0038-operator-tools.md)); tested against their documented deliveries, not against the real services
- [ ] PR previews incl. Compose; Compose diff review
- [x] Environments: standing environments per project, compare, and promote between them ([plan 0039](plans/0039-environments-and-members.md), [ADR 0037](decisions/0037-environments-and-members.md), [guide](guides/environments.md)); previews are not part of it. The screen-reader pass for its screens is open
- [x] Cron jobs, pre/post-deploy commands ([plan 0037](plans/0037-daily-app-features.md))
- [ ] Move/copy app between servers
- [ ] Web terminal (container; host shell behind 2FA + hostname confirmation)
- [ ] Template catalog with CI-tested templates
- [x] Automated restore tests of database backups ([plan 0038](plans/0038-operator-tools.md))
- [ ] Volume backups
- [x] Redirects, basic auth, maintenance mode ([plan 0037](plans/0037-daily-app-features.md))
- [ ] Wildcard domains (DNS-01), Cloudflare awareness (DNS-01 uses the DNS provider token below)
- [ ] IPv6 for container networks (moved from Phase 1 by the maintainer, 2026-12-10; ingress over IPv6 is implemented in M4a)
- [x] ShieldDock app protection: rate limits, IP rules, timed bans, a probe pack, a browser check, CDN-aware (moved from Phase 5 by QSEC-2; [plan 0015](plans/0015-abuse-and-host-protection.md) P2-1 to P2-7; built in [plan 0040](plans/0040-request-logs-and-app-protection.md), [guide](guides/app-protection.md)). Open: a run against a real Cloudflare account, a button in the panel to mark a domain as behind Cloudflare, and the screen-reader pass for its screens
- [x] CLI: `serverdock app` ([plan 0038](plans/0038-operator-tools.md))
- [x] Request-ID tracing: from the request log to the output of the project's containers ([plan 0040](plans/0040-request-logs-and-app-protection.md), [guide](guides/request-logs.md)). Tracing for AI clients is a separate line below
- [x] **MCP write actions**: a client asks → `pending_approval` → a person approves in the panel → it runs as that person; a delete needs the typed name and a fresh code (ADR 0006, [plan 0038](plans/0038-operator-tools.md)). The request shows what would change instead of a dry run
- [x] MCP investigation tools: what is failing, why a deploy failed, what changed ([plan 0038](plans/0038-operator-tools.md))
- [ ] Logs for AI clients (needs its own ADR and a per-token opt-in), trace request; Claude Code skills
- [x] More notification channels: Discord, Slack, ntfy, Gotify, Pushover; alerts of a project to its own channels ([plan 0038](plans/0038-operator-tools.md); passkeys moved to Phase 1, M4b)
- [ ] Docker resources view per server: containers, images, volumes, networks (incl. unmanaged), prune with preview
- [ ] Web + worker processes from one repo; replicas on one server
- [ ] Deploy from a local folder (`serverdock up`)
- [ ] Cloudflare Tunnel for servers with no public IP
- [ ] MongoDB and ClickHouse
- [x] App auto-update policies for registry images (patch or minor, a window, backup first, through the health gate + rollback; [plan 0021](plans/0021-auto-update-policies.md), [ADR 0024](decisions/0024-unattended-app-updates.md)); templates and floating tags (`follow`) are not built
- [x] Minimal multi-user (admin + member): invitations by one-time link, roles, sign-out and removal ([plan 0039](plans/0039-environments-and-members.md), [guide](guides/people.md)). The screen-reader pass for its screens is open
- [x] Import `.env` ([plan 0037](plans/0037-daily-app-features.md))
- [x] Config files: edited in the panel, encrypted, in place before the app starts ([plan 0038](plans/0038-operator-tools.md))
- [ ] Per-repo `serverdock.toml`; adopt existing Compose stacks/containers
- [x] One-off run commands: `serverdock app run` ([plan 0038](plans/0038-operator-tools.md))
- [ ] Release phase semantics for migrations (a command before a deploy is built, plan 0037)
- [ ] Static sites served by Caddy; TCP/UDP exposure; external DB access with TLS + IP allowlist
- [x] Promote a version to another service; clone a project ([plan 0038](plans/0038-operator-tools.md))
- [ ] Preview lifecycle (auto-delete, cap, DB seed, fork approval)
- [ ] DB major-version upgrade; optional PgBouncer; backups to local disk / SFTP
- [ ] Build for target architecture (arm64); templates tested on arm64
- [ ] **M10d (implemented, [plan 0033](plans/0033-m10d-certificate-renewal.md), screen-reader pass open): agent certificate renewal and master key re-key** (`admin rekey-master`); the closing security and systems reviews are done, and renewal and `admin rekey-master --resume` are tested with the real program ([evidence](security-evidence.md)); the internal CA for private names is **deferred** to a later Phase 2 plan (plan 0033 D9). Per-project alert routing is built ([plan 0038](plans/0038-operator-tools.md)) *(BYO TLS certificates per domain moved to Phase 1 M4a, 2026-12-01)*
- [ ] Compose conformance test suite

Big features added by the maintainer on 2026-12-11 ("record all the features for phase 2, the big ones only; the small ones we ship before the first release"). Details in [features.md §14](features.md#14-big-phase-2-features-maintainer-2026-12-11); each needs its own plan. The small items go into v0.1.0 through [plan 0026](plans/0026-small-pre-release-items.md).

- [ ] **DNS provider integration, Cloudflare first:** a zone-scoped, IP-filtered, expiring token, verified before it is stored and sealed; "Create the DNS record for me" on Add domain and **Fix it** on the DNS findings; a proxied toggle; only ServerDock's own A/AAAA records (marked with a record comment), removed with the domain after a confirmation; no general record editor; fresh 2FA for the token and panel-domain changes. Shares the token with DNS-01 wildcards (above)
- [x] **Request logs and Cloudflare lookups** (built, [plan 0040](plans/0040-request-logs-and-app-protection.md), [guide](guides/request-logs.md); open: the lookups have not been run against a real Cloudflare account, and the screen-reader pass): an opt-in, capped, rotated proxy access log per service (Off / errors only / all, sampled; no query strings, never panel hosts), searched on demand through the M8 log search; `Cf-Ray` and `CF-Connecting-IP` recorded only from Cloudflare's ranges; a separate read-only analytics token for Ray ID / IP lookups and "blocked at Cloudflare" (GraphQL Analytics API, clamped and rate-limited, honest "sampled"). Not Logpush, Instant Logs or Workers (Phase 3 at the earliest)
- [x] **Proxy firewall in ShieldDock** (built, [plan 0040](plans/0040-request-logs-and-app-protection.md), [guide](guides/app-protection.md); open: the same as for app protection above): block / rate-limit / log / allow rules, country rules and presets; "Under attack" mode with a browser check; detections for distributed sign-in abuse, range attacks and slow scans; optional auto-ban with expiry (verified search engines never banned); Tor and hosting networks blocked on sensitive paths; "View requests" and "Block…" from rows; weakening changes need passkey or code step-up. Extends the ShieldDock app protection line above
- [ ] **Installable app (PWA) with push notifications**
- [ ] **Database data explorer:** read-only table browser, Redis key browser, optional read-only "Ask AI for SQL" (redaction rules apply; the AI part needs the Phase 3 BYO key)

**Exit:** 3 servers (one behind NAT) managed from one panel; remote node ≤ 100 MB with proxy (tripwire 50 MB, ADR 0011); template CI green.

## Phase 3 — Light built-in AI

Only what MCP can't do (ADR 0006); a small loop over the same action registry.

- [ ] BYO Claude API key (encrypted), per-feature model choice (Haiku/Sonnet/Opus/Fable 5.x), usage/cost display
- [ ] Automatic explanations of alerts and failed deploys
- [ ] "Explain this" button on logs, deploys and alerts
- [ ] In-panel chat for users without an AI client (same approval flow as MCP)
- [ ] Prompt-injection hardening review

Also in Phase 3 (non-AI):

- [ ] Image vulnerability scanning (opt-in, on the builder)
- [ ] Project export/import between ServerDock installs
- [ ] Server security checks: pending updates, restart needed ([plan 0023](plans/0023-host-update-awareness.md)), SSH password login, open ports, firewall — **moved to Phase 1 and implemented as ShieldDock's host checks, merge pending** (QSEC-1; plan 0015 P1-1, see the Phase 1 ShieldDock line)
- [ ] ShieldDock host: firewall (`inet serverdock` table) and SSH hardening, each with a confirm-or-revert deadman; fail2ban and CrowdSec add-ons ([plan 0015](plans/0015-abuse-and-host-protection.md) P3-0 to P3-8)
- [ ] Scale-to-zero for idle apps and previews; usage & cost view
- [ ] Postgres point-in-time recovery; one-click DB password rotation
- [ ] Azure DevOps, Codeberg sources
- [ ] Import Coolify/Dokploy templates; Prometheus/OTLP export; request analytics
- [ ] Volume file browser; registry cache; optional built-in registry (Zot)

**Exit:** red-team review of AI tools by `security` agent; assistant resolves a set of scripted incident scenarios correctly.

## Phase 4 — Teams

- [ ] Organizations, projects, roles, per-project access (free)
- [ ] OIDC/SAML SSO; audit export
- [ ] GitOps platform state file with drift detection
- [ ] External secret managers
- [ ] Required second-person approval for prod deploys; Terraform/Pulumi provider

**Exit:** RBAC route-matrix test covers 100% of routes incl. WebSocket/MCP.

## Phase 5 — Company & scale

- [ ] Optional Postgres backend / HA control plane
- [ ] WireGuard private mesh between servers; registry-less layer push
- [ ] Proxy security (WAF, SSO forward-auth) — rate limits and IP rules moved to Phase 2 (ShieldDock app protection, QSEC-2); country rules moved to Phase 2 with the proxy firewall (maintainer, 2026-12-11)
- [ ] Importers (Coolify, Dokploy, CapRover); cloud provisioning (Hetzner)
- [ ] Uptime checks & status pages; plugins; desktop/laptop control-plane mode
- [ ] Scripted multi-step actions (procedures) on the action registry
- [ ] One app across several servers with load balancing
- [ ] "Deploy to ServerDock" shareable links
- [ ] Rootless Docker / Podman; GPU containers; air-gapped install bundle

## Release & quality gates (every phase)

- Plans in `docs/plans/` approved by `reviewer` before implementation.
- `footprint` check on every release; budget regressions block release.
- `security` review on auth, secrets, agent channel, terminal, AI tools, input handling.
- `accessibility` review on every UI change.
- Changelog with honest "breaking changes" section; upgrades tested N-1 → N **and N-5 → N** in CI; Docker release candidates in the CI matrix.
- Updates never overwrite user config, never report success on failure, and show release notes first. No upsell banners.
