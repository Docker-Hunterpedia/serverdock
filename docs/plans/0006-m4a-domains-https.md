# Plan 0006 — Phase 1 M4a: domains and automatic HTTPS

**Status:** **APPROVED (2026-12-02). Step 14 (record and close) is in [Revision 12](#revision-12-step-14-record-and-close): M4a is implemented, not merged and not ready to release (the manual real-domain check is BLOCKED; release numbers and CI are open). Steps 12 and 13 (the UI) are implemented in [Revision 11](#revision-11-steps-12-and-13-implemented) (CI results and reviews pending; step 14 is next). Step 1 gate passed; the steps 10 and 11 review fixes are in [Revision 10, review fixes](#revision-10-review-fixes); ADR 0004 addendum B accepted. Steps 10 (panel domain) and 11 (Pebble integration suite) are implemented in [Revision 10](#revision-10-steps-10-and-11-implemented) (CI results and reviews pending; step 12, the first UI step, is next). Steps 8 and 9 are implemented in [Revision 9](#revision-9-steps-8-and-9-implemented) (CI results and reviews pending; step 10 is next). Steps 6 and 7 are implemented in [Revision 8](#revision-8-steps-6-and-7-implemented) (CI results and reviews pending; the Let's Encrypt paused-identifier fixture is synthetic and release stays blocked until step 14 records a real one). Steps 1 to 5 are implemented (steps 2 and 3 in [Revision 6](#revision-6-steps-2-and-3-implemented); steps 4 and 5 in [Revision 7](#revision-7-steps-4-and-5-implemented); CI results and reviews pending); the steps 4 and 5 review fixes are in [Revision 7, review fixes](#revision-7-review-fixes); steps 4 and 5 are approved.** In the Revision 5 re-review, `security` APPROVES and `systems` (also covering footprint) approves once the [final re-review fixes](#revision-5-final-re-review-fixes) land; they are applied in this revision. Before that: APPROVED (2026-12-01) by `reviewer`, `security`, `footprint` and `systems` in round 3, with conditions, all applied in [Revision 3](#revision-3-final-review-fixes). The step 1 spike ([Revision 4](#revision-4-step-1-spike-results)) was reviewed by `systems` (REVISE) and `security` (APPROVE with conditions); neither found a STOP item. Round 1: all four REVISE ([Revision 1](#revision-1-review-fixes)). Round 2: `footprint` APPROVES; the others REVISE ([Revision 2](#revision-2-review-fixes)). The maintainer answered QM4a-1 to QM4a-5 (all as recommended). The maintainer decided on 2026-12-02: the Provision-time event subscription, and acceptance of ADR 0004 addendum B with Revision 5 (the ADR is marked accepted).

**Author:** planner (AI) · **Date:** 2026-12-01, revised on 2026-12-01 (three times) and 2026-12-02 (Revisions 4 and 5)

**Roadmap:** Phase 1, milestone M4a of [plan 0002](0002-phase-1-mvp-solo.md) (run order 5; part of the **early usable version** with M3a, M3b and M7a, plan 0002 Revision 1). It serves these roadmap items:
- "Domains with automatic HTTPS (embedded Caddy) and actionable diagnostics; TLS problems never take a running app down": all of it.
- "Bring-your-own certificate per domain (e.g. Cloudflare Origin CA for Full (strict))": all of it. **The maintainer pulled this forward from Phase 2 on 2026-12-01** (`docs/features.md` and `docs/roadmap.md` are updated in the same change as this plan).
- "IPv6 support": the ingress and diagnostics part (decision D17). IPv6 container networks stay open.
- "Accessible, phone-usable UI": the new screens.
- The `SD_FQDN` context variable that M3b leaves empty.

This plan is AI-written and not confirmed by the maintainer.

**Binding inputs:**
- **Plan 0002:** phase-wide rules 1–11; the M4a section (listed in [Traceability](#traceability)); Revision 1 (milestone order, the two accepted risks); the footprint allocation (S2 ≤ 61 MB, S4 ≤ 46.9 MB, slack S2 +2, S4 +0.5) and the rule 3 written exception for Caddy's 10 s metrics ticker.
- **Plan 0004 (M3a):** the route lock, the `serverdock_app` handler and its table, **"a deploy never reloads the proxy"** (this plan keeps it as an invariant: no route-table apply triggers a Caddy config load), bind isolation, k taken ports cost k + 1 loads.
- **Plan 0005 (M3b), as merged on `phase-1-m3b`:** migration 0005; secretbox split into **`AdminColumns()` and `AppColumns()`**; the start and `admin reset` refusal when app ciphertexts exist and the key is missing, wrong or unusable; `--forget-app-secrets`; `env_lost` in its own column; the `TestGenerateV5Fixture` pattern; the QM3b-11 inside-the-action check (fresh 2FA, tokens denied); the hand-off "0006 sets `SD_FQDN`; domains are service settings, read at run time". M4a does not touch project networks, volumes or env.
- **ADRs:** [0004](../decisions/0004-embedded-caddy.md) with addendum A and addendum B (accepted by the maintainer 2026-12-02); [0008](../decisions/0008-footprint-gates.md); [0010](../decisions/0010-panel-tls-and-auth.md) (decision 2: the panel domain belongs to M4); [0011](../decisions/0011-footprint-ceiling.md); [0012](../decisions/0012-docker-client-and-op-protocol.md).
- **[`docs/security.md`](../security.md) Draft 4:** the A1 row "ACME on-demand abuse"; rules 10 and 12; gaps G5 and G15; SEC6; the accepted risks "public panel domain with phishable sign-in until M4b" and "no out-of-band sign-in notice".
- **Code at `main` (3aff830):** `internal/agent/proxy/proxy.go`, `app.go`, `applier.go`; `internal/api/routes.go` (the auth routes: `POST /api/v1/setup/enroll`, `/api/v1/setup/complete`, `/api/v1/auth/login`, `/api/v1/auth/2fa`, `/api/v1/auth/reauth`, `/api/v1/auth/logout`); `internal/auth/authactions.go` (`auth.password_change`, `auth.totp_reenroll_begin`, `auth.totp_reenroll_confirm`, `auth.recovery_regenerate`, `auth.sessions_revoke`).
- **Pinned sources** (module cache, read by `systems` in rounds 1 and 2): Caddy v2.11.9 and certmagic v0.25.6. Facts taken from them are cited with file and line; step 1 re-checks each one in a run.

## Revision 10, review fixes

2026-12-02. The steps 10 and 11 reviews: `reviewer` CHANGES NEEDED, `security` REVISE, `systems` REVISE, `footprint` APPROVES. One fix round, on branch `m4a`.

| # | Item | Done |
|---|---|---|
| 1 | A later CA error must not erase the D14 failure (reviewer 1, security M1, HIGH) | The last failure of kind unauthorized, dns or connection is kept apart from the row's last error: meta `panel_redirect_failed_at`, written by `RecordCertEvent` only for the panel row (newest wins), deleted by a `cert_obtained` and by any set, change or clear of the panel domain. `EvalPanel` and the agent seed (`PanelSpec.FailedAt`) read it. `TestLaterErrorDoesNotEraseTheRedirectFailure` (an unauthorized, then a rate limit: still not trusted for redirects, the next part still carries the seed) |
| 2 | The panel name goes through the budget (systems 1; **departure 1 reversed**) | `PanelSpec.Paused` / `TLSPart.PanelPaused`: the generator leaves the panel name out of automation, routing, HSTS and the redirect unchanged; it is in the config hash, in `pausedSet` and `mergePaused` (fallback and restore loads keep it). `autoNames` includes the panel name, `setPaused`, `setApplied`, `BootPart` and the boot fallback know it; `PauseEligible` is restricted to `kind = 'app'` (the pause job and the event trigger never touch the panel row); the resume job un-pauses it by name. While it is paused or untrusted nothing redirects and the IP sign-in is not refused, so there is no lockout. `TestPanelDomainIsBudgetedAndPausedLikeAnAppName`, `TestPanelPausedLeavesTheNameOutOfAutomationOnly`, Pebble: `TestFailingPanelDomainStaysWithinTheBudgetAcrossRestarts` (three starts: 2, 4, 4 failed validations) |
| 3 | Let's Encrypt back-dates NotBefore (systems 3, reviewer 4) | The basis is the later of the last `cert_obtained` and **NotBefore + 1 h**, on both sides (`NotBeforeSlack` in the control plane, `notBeforeSlack` in the agent). `TestBackDatedCertificateCountsFromItsIssuance`, `TestBackDatedCertificateDoesNotKeepTheRedirectOff` |
| 4 | Stale atomics (systems 2, reviewer 5, security L4) | `swapHosts` clears `panelObtained` and `panelFailed` when the panel domain changes (set, change either way, clear and set). `TestPanelDomainChangeForgetsTheTimesItSaw` |
| 5 | `TestCertFailureShowsInNeedsAttention` flake (reviewer 2) | Accepts `acme_connection` or `acme_unauthorized` and either copy (Pebble reports a failed TLS-ALPN-01 connect as unauthorized and a failed HTTP-01 connect as connection). Run 20 times in a row: 20 of 20 pass |
| 6 | `TestRestartHealsContactDefault` at process level (reviewer 3) | Now in `cmd/serverdock`: the real binary issues, is killed (SIGKILL), a half-made account (its registration removed, a file left in the folder) makes the next start order as `mailto:default` (refused), it is killed again, a contact e-mail is saved, and the third start on the **same data directory** issues. The in-process test is `TestContactDefaultFromPebbleIsClassified` (the real Pebble text classifies as `acme_contact_default`; a contact e-mail wins over the poisoned default) |
| 7 | F1: copy and the empty folder (F1, open question 2) | `acme_contact_default` now leads with "Set a contact email in Settings > HTTPS. A restart alone may not clear it." (`copy.go` and the table above). At start, before the first load, with no e-mail set, the agent `os.Remove`s (never `RemoveAll`) an empty `acme/*/users/default` folder, so it can never delete an account key (`healEmptyDefaultAccounts`; `TestEmptyDefaultAccountFolderIsRemovedAtStartOnly`; Pebble: `TestEmptyUsersDefaultFolderIsRemovedAtStart`) |
| 8 | `auth.totp_reenrol_dismiss` is Sensitive (security L1, reviewer 9) | Fresh two-factor; tokens, MCP and stale sessions refused. `TestDismissingTheChecklistIsRefusedToTokensAndStaleSessions`; the generic route matrix covers the flags |
| 9 | The checklist counts only an enrolment begun on the panel domain (security L2) | `auth.ActionDeps.OnReenrollBegun` records the normalised Host (meta `totp_pending_host`); `ReenrolledOn` clears the checklist only when begin and confirm were both on the committed, trusted panel domain. `TestChecklistCountsOnlyAnEnrolmentBegunOnThePanelDomain` |
| 10 | Refusal check cost and fail-open (security L3, systems 7, reviewer 8) | The agent's answer about the panel certificate is cached for 5 s, invalidated by every load (`setApplied`) and every certificate event (`recordEvent`); when the agent cannot be asked the last known verdict is kept (no verdict yet: not trusted, as before, documented). `TestPanelVerdictIsCachedAndKeptWhenTheAgentCannotAnswer` |
| 11 | The `pebble` job must not pass when tests skip (reviewer 6) | `SD_PEBBLE_REQUIRED=1` in the job; `testpebble.Need` and `SkipOrFail` fail instead of skipping. The job makes sure `::1` exists (`sysctl` if needed) and fails if not, so `TestIssuanceOverIPv6Only` runs |
| 12 | `TestIPPanelAnswersAgainWhenTheDomainCertExpires` asserts the redirect first (reviewer 7) | It asserts the 308 while the 25 s certificate is trusted, then the IP panel answering again |
| 13 | The CI guard (security I2) | `TestPebbleSuiteIsListedInCI` requires `@sha256:` and 64 hex characters on both image variables, refuses any other image reference in the job, and requires `SD_PEBBLE_REQUIRED` |
| 14 | The lag claim (systems 4) | The 2-name test now has a published-port service (item 15) and its lag is not claimed (0 validations reach the CA when two boot loads follow within milliseconds); the lag that decides W is `TestLagAtFiftyFailingNames` (42 s at 50 names) with the 200-name figure labelled "linear plus 12 %, not measured" (about 190 s). `TestCertmagicACMERateLimiterIsStillTenPerTenSeconds` pins `RateLimitEvents == 10` and the 10 s window. **Step 14 upgrade checklist line:** re-run `TestLagAtFiftyFailingNames` when certmagic's limiter or Caddy's version changes; a one-off 200-name run is made before release, not per push |
| 15 | The two boot loads are exercised (systems 5) | `TestBackToBackLoadsWithTwoFailingNamesStayWithinBudget` seeds a service with a published port: the base load and the port load both restart both names (2 restart rows each), the admin load pauses them; at most 4 validations |
| 16 | Notes for step 14 | **I1:** the Host-based refusal and checklist protect honest browsers on a network that can watch, not an active man in the middle (who controls the Host the client sends); `docs/security.md` says so. **Remaining panel availability risk:** a paused panel domain stays without a certificate until its resume job or "Try again"; the IP panel keeps working meanwhile, which is the safe side |
| 17 | CI: `TestChallengeAnsweredOnTheHTTPSServer` timed out in the `pebble` job (run 46825501720) | **Root cause: the test's redirector listened on `127.0.0.1` only.** challtestsrv answers AAAA `::1` by default, Pebble resolves AAAA before A and dials **only the first address** (`va.go` `fetchHTTP`: `dialer.DialContext(ctx, network, addrs[0]:port)`, no fall-back to IPv4). The harness removes the default AAAA on a host with no `::1`, which is why it passed here and failed on the CI runner (the job step makes sure `::1` exists). Reproduced with the pinned images by `SD_PEBBLE_KEEP_IPV6=1` (keeps the default AAAA on a host with no IPv6): the same 60 s timeout with the Pebble log showing the HTTP-01 attempts for `redir.example.com` ending INVALID. Fix: the redirector listens on the wildcard (`:0`), like every other listener the Pebble tests give Pebble (those passed in the same job). No retry and no longer timeout. The test now logs Pebble's log when it fails; `SD_PEBBLE_KEEP_IPV6=1` stays in `testpebble` as the way to reproduce this class of failure. Not provable here: success with `::1` itself (this kernel has no IPv6), so the proof is the reproduction plus the other tests in the CI job |
| 18 | CI: `TestBlueGreenSwitchWithZeroNon2xx` failed in the `integration` job (run 46825501720) with "the subnet overlaps another network" | **Cause: a test-helper race, not M4a code.** The `dockerapi`, `agentops` and `deploy` integration packages run in parallel in one `go test`. All three picked random subnets in 10.250.100–199 with check-then-create. The check compared /24 strings, so it also missed a /25 that `pickSubnet25` had made. Fix: each package picks from its own third-octet range (`dockerapi` 100–139, `agentops` 140–169, `deploy` 170–219), and the check compares prefixes with `Overlaps`. Test helpers only. |
| 19 | CI (`lint-test`): `TestUploadedCertServedFromTheFirstDomainLoad` served the panel leaf (`served 0, want 5009`), about 1 run in 40 under `-race` | **Not a product bug: the test asked too early; the window is the previous config's answer, known and accepted since Revision 9.** The site boots with an empty part and one `ApplyDesired` adds the name with an upload. In Caddy's `caddyhttp` `app.stop` the old servers are shut down by goroutines the caller only waits to have *started* ("the scheduler might still pause them right before calling Shutdown()"), so for a few milliseconds after `caddy.Load` returns a connection can still be accepted by the old server and handled with the old config, which has no upload policy for the name and answers the panel leaf. **Measured** (1,500 fresh sites each): with an empty old config, 19 first handshakes were not the upload: 3 panel-leaf answers and 16 closed connections (Revision 9's other accepted case), never two in a row, the longest window 9.5 ms; with the old config already holding the same upload policy, **0 panel-leaf answers** (2 closed connections). So the new config never answers wrongly; only the previous one can, for milliseconds, which is also what the control plane sees for any reload. A readiness probe in the product would not close it (a later connection can still land on the old server until its shutdown starts), so none was added. `ApplyDesired` returning means the new config is loaded, not that no connection is still in flight on the old one; that is said here and was in Revision 9. **Test changes, no retry hiding anything:** the first-load test waits (bounded, 10 s) until the new config serves the upload and then asserts it; `uploadedSite` waits for every listed name that has an upload; `TestUploadedCertNeverGetsThePanelLeafWhenTheOldConfigHasThePolicy` asserts the other half (the new config never answers the panel leaf). Also fixed: `newSite` could pick the same port for `:80` and `:443` (`freeAddr` closes its listener; about 1 in 3,000 sites), which failed a 1,500-site run with "the HTTP and HTTPS listen addresses are the same". 200 runs of the three tests and the whole package pass under `-race` |
| 20 | CI `integration` on 1f0709a: `TestKillNineBlueGreen/start-before` failed, "start_failed: … the Docker request failed"; the server log showed `container_start` failing with "HTTP/1.x transport connection broken: http: putIdleConn: too many idle connections" | **Cause: an M3a bug in the Docker client, not M4a code.** `dockerapi.New` set `MaxIdleConns: 1`. That global limit evicts the oldest idle connection, and under concurrent calls Go can hand that same connection to a request at the same moment. A POST is never retried, so the deploy failed. Reproduced by `TestIdleLimitDoesNotBreakConcurrentPosts` (16 × 2000 POSTs: 2 to 4 failures per run with the old setting, 3 of 3 runs failing; none with the fix). Fixed on phase-1-m3b (`374e4d4`) with `MaxIdleConnsPerHost: 1`, which keeps the same bound of one idle connection because the socket is the only host. |
| F1 | footprint 1 | The lock-refresher trigger is idle CPU above 0.5 % with 10 failing names; recorded 0.07 % at 30 s and 0.09 % at 150 s (about 6 times healthy, within budget); the wrapper is not added and stays a possible item for the 0644 lock files and the stale-lock wait |
| F2 | footprint 2 | `TestIdleCPUWithTenFailingNames` ran 4 times in a row here (3 more than the one footprint saw fail): 4 of 4 pass (failing-name idle CPU 0.07 %, 0.07 %, 0.03 %, 0.07 % at 30 s). The failure footprint saw was not reproduced, so the cause is a best guess, and three things that could produce it are fixed: the earlier servers of the same test (no names, healthy names) kept running while the next one was measured, now each is stopped; the wait for "every failing name tried" was 60 s and is 3 min; the window could be set long enough to include certmagic's first retry of the failing names (a minute after the first failure) and the pause load that follows, now capped at 45 s. The measurement step runs nightly and by hand only, so a pull request cannot fail on it |
| F3 | footprint 3 | The tripwire is worded as "50 names measured 61 MB; 200 not measured, about 80 MB extrapolated (about 0.13 MB per name)" in the budget table |
| F4 | footprint 4 | The measurement step of the `pebble` job runs on the nightly schedule and `workflow_dispatch` only (it takes about 10 minutes); the functional suites run on every change |

## Revision 11, re-review fixes

2026-12-02. One round for the re-reviews (`accessibility` APPROVE with should-fix items, `reviewer` REVISE). `m4a` (the M3b step 15 fix round) was merged first.

| Item | What changed |
|---|---|
| 1 | The pacing test reads the page clock inside the page when a `domains.list` request starts (a `fetch` wrapper added with `addInitScript`), counts a request as in flight until its answer was read, and advances the clock (100 ms steps) only when none is. It asserts exactly 24 gaps of 5 s and 32 of 15 s (each within 200 ms), the last poll at 10 minutes, and no poll after it stopped once the page has settled. No real-time sleeps. |
| 2 | A load that works again clears the alert that said the load failed, and only that one (the page remembers its text; an action's alert stays), and says "Status is up to date." once: Domains list, Domain details, Panel address |
| 3 | New `domains-recovery.spec.ts`: a failed poll (no focus move, one alert, "Status unknown", polling stops, Refresh recovers and clears the alert), a failed first load then Try again, an action alert that stays, and a hidden tab that loads when visible, on the Domains list and the Panel address page |
| 4 | Only a load the user started may move focus: `Poller` passes `auto` for timers and the tab becoming visible, on the panel page and in `DomainWatch` |
| 5 | The Domains list speaks poll lines (and "Not checking any more") through its own `speak()`, which does not clear a standing error (`ctx.say` does) |
| 6 | Overview Try again now: the retry and the refresh of the list are separate; a failed refresh is said as "The list could not be refreshed", not as a failed retry |
| 7 | This table, and row U above |
| 8 | `domains.pebble.spec.ts` throws when `SD_PEBBLE_REQUIRED=1` and Pebble is not set up (the `pebble` job sets it) |
| 9 | Console errors in the e2e fixture now name their URL. Not reproduced locally (two runs of the domain specs on desktop, phone-320 and forced-colors with default workers, 126 of 126 each). The only one seen in a full desktop run was `API 502 on deploys.list` in an M3a test (`service-detail.spec.ts:751`, a dialog open at browser Back), which is not a domain page; no console error was ignored |
| CI evidence | The pacing test failed on every CI project (gaps of 15,709 to 15,760 ms against 15,700) and its 6,000 real round trips (about 45 s of Chromium load) are the likely cause of the "setting up 'server'" and "tearing down server" timeouts of neighbouring tests. Both polling tests now answer inside the page in microtasks and take under a second; the gaps are exact (under 50 ms over 5 s and 15 s) |

## Revision 11, review fixes

2026-12-02. One round for the four reviews of steps 12 and 13 (`reviewer` REVISE, `accessibility` REVISE, `security` APPROVE with three lows, `footprint` APPROVE). `m4a` (1f0709a) was merged first. Every departure of Revision 11 was accepted. Letters are the coordinator's list.

| Item | What changed |
|---|---|
| A | Overview: the Needs attention list shows when only the Docker version change is there (`attention.length > 0 \|\| dockerChanged`); the whole `E2E_SET=ui` desktop suite was run |
| B | Panel address: focus to `#f-panel` when the form opens, to Change panel domain on Cancel, to the Panel domain heading after Save and Clear |
| C | Refused sign-in: focus to the notice heading; the repeated sentence is gone (the heading is "The panel's secure address") |
| D | HTTPS: an empty "Domain name to check" gives a field error and a summary link |
| E | A failed poll never moves focus (an alert is set in place, the last state stays, "Status unknown: could not check again…", a Refresh button, polling halts); only a failed first load focuses the alert and offers "Try again" (Domains list, details, Panel address, HTTPS) |
| F | A tab that was hidden during the first load loads when it becomes visible (`Poller`) |
| G | Keep-IP switch: `preventDefault()` when the flag is set or a change is applying |
| H | Test-certificates switch: `aria-disabled` and a click guard while applying (not `disabled`) |
| I | `StepUpDialog.finish()` clears the typed code first |
| J | Upload: the key is wiped on a cancelled step-up (and says so) and before any rethrow |
| K | "Not checking any more. … Use Refresh to check again." is said once in the status region on all three pages; a poll's line on the details page no longer clears a standing error |
| L | Overview Try again now: busy flag with `aria-disabled`, focus to the heading, 401 to Signed-out; the Proxy entry still has no control |
| M | `PemField` `onchosen`: the page says "<box>: file chosen, name, size" once |
| N | Dismiss checklist step-up button is "Dismiss the checklist"; New service routes a server error to Domain only on a `domain:` prefix (so "that domain is already added" is in the summary only); the Overview checklist copy no longer repeats "Your sign-in" |
| O, P | Idle checks use the page clock; the pacing test records the page time of each poll and asserts the 5 s and 15 s gaps and the 10-minute end |
| Q | The Pebble spec calls `expireStepUp` and asserts the dialog every time; the conditional in the refused-upload test is an assertion |
| R | The Pebble spec makes a Node TLS handshake with SNI `shop.example.com` against Pebble's root |
| S | The `.catch` on an assertion is gone |
| T | `TestSPADomainPagesFallBackToIndex` asserts HTML, `Cache-Control: no-store` (what the handler chain sends, not `no-cache`) and a CSP, and that `/api/...` with a dotted name is still the JSON 404 |
| U | `pebble` job: the Go suites and the numbers step run only on `go == 'true'`; the UI step uses the `web-build` artifact when the `web` job ran and builds when it did not; the Playwright browser is cached (`actions/cache`, keyed on the lockfile, the same pinned commit as `site.yml`, added in `3a04c5a`) |
| V | The panel page and `DomainWatch` share one `Poller` (pacing, visibility, stop) |
| W | The size record above |

## Revision 11 (steps 12 and 13 implemented)

2026-12-02. Steps 12 (Service > Domains, Domain details, Upload certificate, New service domain) and 13 (Settings > HTTPS, Settings > Panel address, the re-secure checklist, Overview, Services list, the refused IP sign-in page) were built on branch `m4a-ui` (from `m4a-mockups` at `0958920`), against the "M4a mockups" build spec in `docs/design/README.md`. **No plan decision changed.** `m4a` was merged in three times; the last merge brought in the M3b UI (see departure 1).

### Commits

| Commit | What |
|---|---|
| `73bb6cb` | Domains UI: list, Add domain, details, upload, shared dialog changes (the M3b hunks of `ConfirmDialog`, `Field`, `StepUpDialog`, `app.css`, taken byte for byte so the later merge is clean) |
| `2a5eb7a` | Settings > HTTPS, Settings > Panel address, the checklist, Overview, Services list column, the refused sign-in notice |
| `c302419`, `a45414f` | the specs, the SPA fallback for domain pages (departure 2), fixes |
| `1c22a8f`, `fa53755` | merges of `m4a` (the second one with the M3b UI; conflicts in the service sub-navigation, Settings tabs, Overview and the design README resolved by keeping both) |
| (this commit) | Plan 0006 Revision 11 |

### What was built (per screen)

- **Service > Domains** (`(service)/domains`): ResponsiveTable (table from 768 px, cards below, "Scroll sideways" cue) with Domain, HTTPS (word and symbol, the reason, **Try again now for <domain>** on a paused row, **Upload certificate for <domain>** on an upload that needs one), Certificate, DNS, Details. Empty state, loading, "Status unknown". Polling in `DomainWatch` (`domainwatch.svelte.ts`): one timer, only while a domain is "Setting up" and the page is visible, 5 s for 2 minutes then 15 s, stops 10 minutes after it started and says so with a Refresh button; one announcement per state change in the layout's one status region. The toolbar Refresh of the service layout also reloads the list (`ServiceCtx.extraRefresh`).
- **Add domain** (`domains/new`): name, Certificate radio group, test-certificate checkbox (automatic only), Check DNS (result block linked by `aria-describedby`, said once in the page's one status region, focus stays), confirmation dialog (target, consequence, the DNS-not-ready note and the other-name-failing note only when they apply, Cancel focused). Refusals go to the field and the summary, which takes focus.
- **Domain details** (`domains/[domain]`): HTTPS (state, the server's message, the CA's last text, facts, **Try again now** when paused with the available time when not yet, the test-certificate switch: disabled with visible "Applying…", snaps back to the saved value on a refusal with the page alert linking to it), DNS (stored result, **Check again for <domain>**, every finding), What this server serves, Certificate (Upload/Replace, **Switch to automatic**), Remove (confirmation, then step-up when an upload exists).
- **Upload certificate** (`domains/[domain]/certificate`, `PemField`): two labelled textareas (`autocomplete="off"`, `spellcheck="false"`), **Choose file for <box>** buttons announced through `aria-describedby`, the Cloudflare text and the key sentence of the plan, step-up on submit (button "Upload certificate"). The key and chain live only in the page's memory; the key is emptied on success, on every failed submit and on leaving (`beforeNavigate`, `onDestroy`, `pagehide`); a failed submit moves focus to the summary, empties the key box ("Add the private key again.") and keeps the chain. Success: the form is gone, focus on the heading, the facts and the server's warnings.
- **New service**: the optional Domain field (needs a container port; server answers go to the field).
- **Settings** gets **HTTPS** (contact email with the strict error path, the authority in use, this server's addresses, the no-roots and contact-problem messages) and **Panel address** (current access, domain form with Check DNS and the Cloudflare warning inside the one result, confirmation then step-up named "Use <domain>", states setting up / trusted ("Open the panel at …") / failed, Change and Clear (confirmation then step-up), the keep-IP switch with step-up, disabled with the flag text when set by the flag; polling only while setting up, same pacing). `SettingsNav` now lists Security, Registries, HTTPS, Panel address.
- **Security**: the re-secure checklist (`panel.status`), links in place on the domain, absolute links to the domain with "at <domain>" on an IP host, **Dismiss** with a confirmation (Sensitive since Revision 10's fix, so step-up).
- **Overview**: Needs attention gains Domains (expired, expiring 3 days or less, needs action, paused, expiring 30 days; urgent first, with Open details, Replace certificate and Try again now), Proxy (copy plus "Open Domains" only: **no Try again control**), Panel address (certificate, checklist, keep-IP info), and a "Domains setting up" list that is not an entry. One load, no requests afterwards.
- **Services list**: a Domain column (primary domain with its state, "and N more", "No domain").
- **Refused IP sign-in** (login page): 403 `sign_in_elsewhere` shows a plain notice with the link built from `sign_in_url` (validated to `https://host[:port]`), no form, no alert.

### Departures and choices

1. **The M3b UI was not in `m4a-ui`** when the work began (it lived on `phase-1-m3b`, with backend steps 10 to 14 that `m4a` lacked). The Domains tab, `SettingsNav` and the Overview changes were first written without it; the final merge of `m4a` (which now has it) was resolved by keeping both. The shared `ConfirmDialog`, `Field`, `StepUpDialog` and `app.css` hunks of M3b were applied byte for byte first, so they merged without a conflict.
2. **A server change in `internal/api/spa.go`**: the SPA fallback answered 404 for any path with an extension, so `/services/shop/api/domains/shop.example.com` failed on a reload or a link. `isDomainRoute` lets the two domain page shapes through (`TestSPADomainPagesFallBackToIndex`, including paths that stay 404). `security` to confirm.
3. **The shared step-up dialog keeps its status region** (the M2 security tests assert it, and the countdown steps use it) and says wrong codes in the field and in that region; the build spec said no region. The typed code is kept (the M3b change) and the confirm button is named for the action through a new `ask(why, verb)`. Recorded as the accepted departure the spec allowed for the region.
4. **The Check DNS result is one block next to the button plus one string in the page's one status region** (not a second live region inside the form), so the page has exactly one `role="status"`.
5. **"Last error" while paused**: the API gives one message per domain, so a paused name shows `acme_paused` and, under it, "From the certificate authority: <detail>" (the cleaned CA text), not the separate `acme_connection` heading the mockup showed. Follow-up: a `last_error` message in `domains.list`.
6. **This server's addresses** are in no action except `domains.check`. The hints say "this server's IPv4 address" until a check has returned them (kept in memory for the tab), and Settings > HTTPS has a "Domain name to check" form for them. Follow-up: addresses in `acme.get` or `panel.status`.
7. **The panel domain section shows no issuer or expiry**: `panel.status` has neither. Follow-up.
8. **The Overview "Open Domains" for the proxy entry** links to the first domain's service (or Services).
9. **Pebble in the browser**: the browser reaches `panel.example.com` and the IP through a small CONNECT proxy it is started with (port 443 goes to the test server); the server under test trusts Pebble's root through `SSL_CERT_FILE`; the browser ignores certificate errors as in every other spec (it is not given Pebble's root). The IP redirect is asserted with a request that carries the machine's own IPv4 as Host, because a browser at that address was dropped by the panel's host allowlist; the refused sign-in is asserted as the real 403 with `sign_in_url`, and the page that shows it with a faked 403 (a real browser at a non-loopback address is redirected first).
10. **WebKit was not run locally** (no WebKit build here); the Pebble spec is Chromium only. CI runs the 8 projects.

### Tests

New files: `web/e2e/domains.spec.ts` (list, add, dialogs, Check DNS, every state, Try again now, polling 5 s / 15 s / stop / hidden, idle, keyboard, 44 px), `domain-details.spec.ts` (details states, the switch, Check again, remove, upload by paste and by file, no key text in DOM, history state or storage after success, a failed submit and leaving, step-up needed to upload and to remove an upload), `domains-settings.spec.ts` (HTTPS, Panel address, keep-IP, clear, checklist, Overview with every kind and no requests, Services column, refused sign-in, New service), `domains.pebble.spec.ts` (add a domain and see it Secure; set the panel domain with step-up and land on it; the IP redirects and loopback does not; the refusal body; the checklist clears after re-enrolling on the domain), helpers `domains-helpers.ts`, `pebble.ts`. Existing `security.spec.ts` and the shell tests were updated for the new Settings tabs.

Commands (this machine, `E2E_CHROMIUM=/opt/pw-browsers/chromium_headless_shell`, `--trace off`):
- `npm run check`, `npx tsc --noEmit -p tsconfig.e2e.json`, `npm run build` (size check passes), `make build`;
- `E2E_SET=ui npx playwright test e2e/domains.spec.ts e2e/domain-details.spec.ts e2e/domains-settings.spec.ts e2e/security.spec.ts e2e/services.spec.ts e2e/shell.spec.ts --project=desktop`: see Results;
- the same three new specs on phone-390, phone-320, zoom-200, dark, reduced-motion and forced-colors;
- `PEBBLE_BIN=... CHALLTESTSRV_BIN=... PEBBLE_CERTS=... E2E_SET=ui npx playwright test e2e/domains.pebble.spec.ts --project=desktop` (binaries built from the module cache as in `spike/m4a/README.md`): both tests pass.
- `go test ./internal/api ./internal/testpebble`, `go vet ./internal/api`, `gofmt -l`.

**CI wiring of the Pebble UI test.** The `pebble` job (not a required check) gains a step after the control-plane suite: Node set up, `npm ci`, `npm run build`, the binary built with `-tags spa`, `npx playwright install --with-deps chromium`, then `E2E_SET=ui npx playwright test e2e/domains.pebble.spec.ts --project=desktop --project=phone-390 --project=dark --workers=1`, using the `PEBBLE_BIN`, `CHALLTESTSRV_BIN` and `PEBBLE_CERTS` the job already extracts from the pinned images. The job also runs when only `web/` changed (`web == 'true'`). In the ordinary `e2e-ui` shards the spec is listed and skips (no Pebble variables).

### JS size (gzip, per route node; `npm run build`)

Baseline `m4a` (with the M3b UI, before this work): total 144.1 KB, first load 42.1 KB. After: **total 177.1 KB, first load 42.7 KB** (budget 250 KB), so this diff adds +33.0 KB total (+32.3 KB at the first version of Revision 11) and +0.6 KB first load. (The first measurement compared against a tree without the M3b UI and so counted M3b's share as ours.) Per route, first version: Domains list 2.7 KB, Add domain 3.5, Domain details 5.2, Upload 4.4, Settings HTTPS 3.1, Panel address 5.1; touched routes Overview 6.8, Services list 3.3, Security 8.0, New service 5.9. Go binary (`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -tags spa -trimpath -ldflags='-s -w'`): 56,930,464 B at `m4a` to 57,061,536 B (+131,072 B). No new dependency.

### Follow-ups

- Screenshots: the `screens` check is stale until the orchestrator refreshes them from CI.
- `domains.list` last-error message, server addresses and panel certificate facts in the API (departures 5 to 7).
- Manual screen-reader pass (maintainer), as the plan says.
- The Overview proxy "Try again" needs an action (the mockup note).

### Open questions

1. Departure 2 (the SPA fallback): accept, or serve domain pages under a dot-free path? (`security`, `reviewer`)
2. Departure 3: does `accessibility` accept the status region in the step-up dialog?
3. Departure 6: where should the server addresses come from?

### Reviews required

`reviewer`, `accessibility` (required), `security` (required: the key never leaves the page's memory, step-up on upload and removal, the sign-in link is validated, the SPA fallback).

**CI:** (filled in by the orchestrator, 2026-12-02.) On `65cf067` (run 46837496977) the polling-pacing spec failed on every project (gaps of 15,709 to 15,760 ms against ≤ 15,700); the re-review fix round rewrote it to answer inside the page (Revision 11, re-review fixes). On `efa7ea0` (run 46849460848) `e2e-ui` 1 to 3 and `pebble` (with the UI step) passed; `integration` failed on an M3b reconciler test race (fixed on `phase-1-m3b` as `226ae03`) and `screens-capture` asked for a manifest refresh (inputs hash only, no image changed). **`df72d1b` (run 46853909541) is green:** every check passed except `bench-gate` (draft).

## Revision 10 (steps 10 and 11 implemented)

2026-12-02. Steps 10 (panel domain) and 11 (integration suite with Pebble) were implemented as one batch on branch `m4a-b5` (from `m4a-b4` at `493146d`; `m4a` was merged in three times, last at `4b01095`). **No plan decision changed.** Departures, findings and open questions are listed below.

### Commits

| Commit | What |
|---|---|
| `7e44c0c` | Step 10: `panel.status`, `panel.set_domain`, `panel.set_keep_ip`, `auth.totp_reenrol_dismiss`, `panel.record_keep_ip_flag`, the IP sign-in refusal, the redirect failure rule, the re-secure checklist, `--panel-keep-ip`, OpenAPI, web types, route matrix |
| `1e41dad`, `2f01a41`, `dc54077` | Step 11: `internal/testpebble`, the agent suite, the control-plane suite, the process-level tests and measurements, the `pebble` CI job, the contact classifier's Pebble wording |
| `d05d13f`, `e11ae4a`, `ae21aa5` | merges of `m4a` |
| (this commit) | Plan 0006 Revision 10 |

### What was built

- **Step 10, control plane.** `internal/deploy/panel.go`: `Routes.EvalPanel` (committed domain, `cert_status`, keep-IP, the failure rule from the row), `PanelDomain()` (the domain of the last successfully loaded part, set by `setApplied` and `BootLoaded`), `RefuseSignIn`, `ReenrolledOn`, `DismissChecklist`. `internal/deploy/panelactions.go`: the actions. `internal/domainstore/panel.go`: `GetPanel`, `SetPanelTx`, `ClearPanelTx`. Meta keys `panel_keep_ip`, `panel_keep_ip_flag_last`, `totp_reenrol` (pending, done, dismissed; deleted when the panel domain changes). Any `EvalPanel` that finds a trusted certificate raises the checklist (a `panel.status` read, the sign-in refusal check), keep-IP or not. It clears only in `ReenrolledOn`, called after a successful `auth.totp_reenroll_confirm` with the request's Host: the Host must be the committed panel domain and the certificate trusted at that moment.
- **Step 10, the API layer.** `api.PanelGuard` (`PanelDomain`, `RefuseSignIn`): the Host allowlist accepts the committed panel domain (and so the Origin rule, which is "https://" + Host); `refuseIPSignIn` runs first in `wrap`, before any credential is read, on the matched route pattern (`POST /api/v1/setup/enroll`, `setup/complete`, `auth/login`, `auth/2fa`, `auth/reauth`) and on `POST /api/v1/actions/{name}` with the same `r.PathValue("name")` the action runner uses, for the four account actions. The affected hosts are every host except the panel domain and loopback; the loopback exemption needs a loopback Host **and** a loopback peer (`limits.PeerAddr`, the single `X-Forwarded-For` value on the marked socket, else `RemoteAddr`). The answer is 403 `sign_in_elsewhere`, "Sign in at https://<panel domain>", built from the configured name only. `actions.Actor.WithHost` and `Def.AuditActor` put the Host into the audit row of `auth.totp_reenroll_confirm`; `auth.ActionDeps.OnReenrolled` is the hook.
- **Step 10, the agent.** `trustedForRedirects` now applies the D14 failure rule in the agent too: trusted, keep-IP off, and no `cert_failed` of kind unauthorized, dns or connection newer than the later of the last `cert_obtained` this process saw and the `NotBefore` of the served certificate (`trustedNotBefore`). The failure time is the maximum of a seed from the control plane (`PanelSpec.FailedAt`, a table value that is in no hash) and the events this process saw (`noteRedirectEvent`, called in the event handler before delivery).
- **Step 10, the flag.** `--panel-keep-ip`; `recordKeepIPFlag` runs the system action `panel.record_keep_ip_flag` at start when the value differs from `meta.panel_keep_ip_flag_last`, so a change is one audit row and an unchanged start writes nothing. `DomainConfig.KeepIPFlag` makes `KeepIPState` report source `flag`; the Settings switch cannot turn the flag off (the notice says so).
- **Step 11.** `internal/testpebble` (test-only, like `internal/testbin`): Pebble and challtestsrv as binaries (`PEBBLE_BIN`, `CHALLTESTSRV_BIN`, `PEBBLE_CERTS`) or as the official images on the host network (`PEBBLE_IMAGE`, `CHALLTESTSRV_IMAGE`), with timestamped log lines so the failed validations per name and the lag are counted. `internal/agent/proxy/pebble11_test.go` (real Caddy), `cmd/serverdock/pebble_integration_test.go` (the whole server in process) and `pebble_proc_test.go` (the real binary: kill -9, the measurements, the Docker restart). The `pebble` job in `.github/workflows/ci.yml`.

### Departures and choices

1. **The panel domain was exempt from the restart budget in this revision; REVERSED in the review fixes (item 2): it goes through `RunBudget` like an app name** (see [Revision 10, review fixes](#revision-10-review-fixes)).
2. **`panel.set_domain` and the 200 cap.** The panel row counts in the cap (`checkCaps(tx, 0)`) when it is **new**; a replacement or a clear never adds a row, so it is never refused by the cap (`TestPanelDomainCountsInTheCapButAReplacementIsNeverRefused`).
3. **The agent applies the failure rule too** (the plan's table field): `Desired.PanelFailedAt` / `TLSPart.PanelFailedAt` / `PanelSpec.FailedAt`. The control plane evaluates the same rule from the database for the sign-in refusal. After a restart of the agent only the seed (from the database) and later events count; events are best effort, as D7 says.
4. **`domains.list` and `services.*` leave out the panel row** (`appRowsOnly`); it belongs to `panel.status`.
5. **A refused sign-in is `403 sign_in_elsewhere` with a `sign_in_url` field**; the registry's own errors are unchanged.
6. **`auth.totp_reenrol_dismiss` lives in `internal/deploy`** (it needs `meta` and `Routes`), registered with the panel actions; `panel.record_keep_ip_flag` is ConsoleOnly with a System reason (mutate, so it is not in the "unattended destructive" list; step 14 adds it to the unattended list).
7. **The image tag has no "v"**: the registry tag is `2.10.1` (the Git tag is `v2.10.1`). The digests below are of the multi-arch **index**.
8. **The suite runs Pebble two ways** (images in CI, binaries locally), and the Docker restart test must use binaries (a daemon restart stops containers). The CI step extracts the binaries from the same pinned images.
9. **`TestRestartHealsContactDefault` runs its body in a child process** (certmagic keeps the first contact it used for the life of the process; it poisoned every later test of the package, which then registered `mailto:default`).
10. **`TestPebbleImageIssuesOneCertificate` skips unless the images are named** and fails if they are not digest references.
11. **The real-Caddy `TestBaseConfigFailureFallsBackToPanelOnly` is in `cmd/serverdock`** (the unit-level one with the fake loader keeps its name in `internal/agent/proxy`); it uses the bad e-mail seed.
12. **The cmd tests ignore certmagic's shared ACME rate-limiter loop in goleak** (`RingBufferRateLimiter.loop`, one per process from the first managed name; V10's "+1").

### Findings

- **F1 (E4, a real gap in the plan's copy).** A contact that the CA refuses leaves a `users/default` folder with no registration. certmagic reads the folder's name as the contact (`mostRecentAccountEmail`, then `loadOrCreateAccount`), so **a restart with no e-mail does not heal it** (reproduced against Pebble: the second start registers `mailto:default` again). A contact e-mail set by the admin does heal it (`am.Email` wins). The copy for `acme_contact_default` says "Restart ServerDock, or set a contact email"; it should say "set a contact email" first. The agent also refuses an e-mail like "default" itself (the Revision 9 validation), so the test poisons the way certmagic does, through `certmagic.DefaultACME.Email`. For `reviewer` and the copy owner; an upstream certmagic issue (step 14) should say it too.
- **F2.** Pebble's wording for this contact is `contact email "default" is invalid`, which the classifier did not recognise (`acme_other`). `ClassifyProblem` now also matches `email "default"` (`TestContactDefaultRecognisedInPebblesWording`, and the Pebble test asserts the real text classifies as `acme_contact_default`).
- **F3.** With back-to-back loads the budget can leave a name with fewer validations than the bound (an attempt a later load cancels never validates): 2 or 3, never above 4.

### Tests

Named, step 10: `TestSetPanelDomainIsSensitiveSessionOnly`, `TestAllowlistsFollowTheCommittedConfig` (deploy and API), `TestIPRedirectsOnlyWhileTrustedForRedirects`, `TestRedirectTrustUsesNotBeforeWhenObtainedEventMissed`, `TestReSecureChecklistRaisedWithoutAnEvent`, `TestEveryNonLoopbackLiteralAndPanelHostRedirects`, `TestLoopbackAndAPINeverRedirect`, `TestIPSignInRefusedOnEveryAffectedHost`, `TestIPSignInRefusedEvenWithABearerHeader`, `TestIPSignInRefusalMatchesNormalisedRoutes`, `TestRemoteClientWithLocalhostHostIsNotExempt`, `TestLoopbackPeerAndHostIsExempt`, `TestLogoutAndSessionRevokeStayAllowed`, `TestTokenActionRoutesNotRefused`, `TestIPSignInReopensWhenTheDomainStopsBeingTrusted`, `TestKeepIPSwitchAndFlag`, `TestKeepIPFlagAuditedAtStartWhenItChanges` (cmd), `TestReSecureChecklistRaisedOnTrustedEvenWithKeepIP`, `TestReSecureChecklistClearsOnlyAfterReenrolOnThePanelDomain`, `TestPanelDomainCannotBeAnAppDomainOrAPanelHost`. Extras: `TestRedirectFailureRuleUsesNotBefore`, `TestEventsFeedTheRedirectRule`, `TestPanelHandlerRedirectsOn443Too`, `TestTrustedNotBeforeIsTheNewestTrustedCertificate`, `TestNothingIsTrustedUntilTheDomainIsCommitted`, `TestReSecureChecklistRaisedByTheSignInRefusalCheck`, `TestReSecureChecklistDismissIsAuditedAndSessionOnly`, `TestKeepIPFlagIsRecordedBySystemOnly`, `TestPanelDomainCountsInTheCapButAReplacementIsNeverRefused`, `TestPanelDomainEventsNeverQueueAPause`, `TestPanelStatusShowsTheCertificateStateAndNeverASecret`, `TestSetPanelDomainIsOneLoadAndClearIsOneLoad`, `TestPanelDomainHostIsNeverRefused`, `TestReenrollConfirmAuditRowRecordsTheHostAndTellsTheChecklist`, `TestPanelKeepIPFlagParsesAndIsInTheHelp`, `TestPebbleSuiteIsListedInCI`, the `panel.status` row of the route matrix and the generic matrix rows of the four other actions.

Named, step 11: every name of the step exists: `TestPebbleImageIssuesOneCertificate`, `TestBackToBackLoadsWithTwoFailingNamesStayWithinBudget`, `TestNoEmailWithExistingDefaultAccount`, `TestRestartHealsContactDefault`, `TestPebbleIssuesOverHTTP01`, `TestPebbleIssuesOverTLSALPN01`, `TestIssuanceFailureLeavesAppsAndPanelServing`, `TestDeployDuringIssuanceCausesNoLoad`, `TestDeployWhilePauseRecordedCausesNoLoad`, `TestAddDomainUnderLoadIsOneLoad`, `TestFailingNameAuthorizationsStayUnderTheLimitAcrossReloadsAndBoot`, `TestCertificateSurvivesRestartWithoutReissue`, `TestRemovedAndReaddedDomainReusesTheStoredCert`, `TestTestToProductionServesTheProductionCert`, `TestBootWithAFailingDomainServesTheRest`, `TestPanelDomainServedWithDockerDown`, `TestBaseConfigFailureFallsBackToPanelOnly` (real Caddy), `TestIssuanceOverIPv6Only`, `TestIPPanelAnswersAgainWhenTheDomainCertExpires`, `TestKeepIPFlagKeepsTheIPPanel`, `TestHSTSHeaderOnTheRealPanelDomain`, `TestCertFailureShowsInNeedsAttention`, `TestUploadedCertServedAndReplacedUnderLoad`, `TestKill9DuringIssuanceThenRestart`, `TestKill9WhilePausedStaysPaused`, `TestDockerRestartKeepsDomainsServing` (CI only: it restarts the daemon), `TestConcurrentCertStatusDuringLoadsIsRaceFree`. Measurements: `TestIssuancePeaks`, `TestIdleCPUWithTenFailingNames`, `TestLagAtFiftyFailingNames` (they run with `SD_PEBBLE_MEASURE=1`).

### Mutations (applied by hand, the named tests run, the code restored)

| Mutation | Result |
|---|---|
| refusal keyed on the raw escaped path instead of the matched route (a normalised variant gets through) | killed: `TestIPSignInRefusalMatchesNormalisedRoutes`, `TestIPSignInRefusedEvenWithABearerHeader`, `TestIPSignInRefusedOnEveryAffectedHost` |
| the refusal skipped when an `Authorization` header is present | killed: `TestIPSignInRefusedEvenWithABearerHeader`, `TestIPSignInRefusalMatchesNormalisedRoutes` |
| a loopback Host exempt whatever the peer | killed: `TestRemoteClientWithLocalhostHostIsNotExempt` (a first version that did not compile was redone and is not counted) |
| the checklist cleared without checking the Host is the panel domain | killed: `TestReSecureChecklistClearsOnlyAfterReenrolOnThePanelDomain` |
| keep-IP ignored by trusted-for-redirects | killed: `TestKeepIPSwitchAndFlag`, `TestReSecureChecklistRaisedOnTrustedEvenWithKeepIP` |
| `NotBefore` left out of the failure basis | killed: `TestRedirectTrustUsesNotBeforeWhenObtainedEventMissed` |
| the checklist not raised by a read | killed: five `TestReSecureChecklist...` tests |
| a pause job asked for a panel row | killed: `TestPanelDomainEventsNeverQueueAPause` |

### Local results (linux/amd64, Go 1.27.0)

- Pebble run against the **pinned images** (digests below, host network, `-race`): every agent test listed above passes except the two that skip locally (`TestIssuanceOverIPv6Only`: this machine has no `::1`, the test then skips by design; CI runs it). The control-plane suite and the kill -9 tests pass against the binaries extracted from the same images. `TestDockerRestartKeepsDomainsServing` was **not run** (it restarts the Docker daemon, which is shared here).
- `gofmt -l .` empty; `go vet ./...` clean; `go test -race -count=1 ./...` after the last merge: every package ok (28) except `cmd/serverdock` `TestServerRecordsTheAppSubnetAtFirstStartOnly` (leftover `serverdock-*` Docker networks on this shared machine, as in Revisions 7 to 9). Without the Pebble variables the Pebble tests skip. `TestDummyHashWithin20PercentOfARealOne` failed once under parallel load earlier (a timing test) and passed in the final full run.
- `make openapi` and `make web-types` run; `web/src/lib/api-types.ts` changed, so the `screens` check will report stale until the screenshots are refreshed from the CI artifact.

### Pinned images

| Image | Digest of the multi-arch index (tag `2.10.1`) |
|---|---|
| `ghcr.io/letsencrypt/pebble` | `sha256:ddf230642b1a584f519f32e347de1b05a6e4c1f6c35c1863b33effeab5f78199` |
| `ghcr.io/letsencrypt/pebble-challtestsrv` | `sha256:12ce21884def456bcf9786542113949e1f19dc7738d2c70e156c2d0c38a1405b` |

Verified two ways: the registry's `Docker-Content-Digest` of the `2.10.1` index (linux/amd64, linux/arm64 and windows entries), and `docker pull` of the tag and of the digest, which print the same digest. The job pins both by digest and `TestPebbleSuiteIsListedInCI` fails on a floating tag.

### Measurements (this machine: 4 cores, linux/amd64; the real binary, one process, Pebble `PEBBLE_VA_NOSLEEP=1`)

| What | Result |
|---|---|
| Issuance peak, 1 name | VmHWM 51.1 MB, issued in 2.9 s, 29 goroutines afterwards |
| Issuance peak, 10 names at once | VmHWM 55.0 MB, 4.8 s |
| **Issuance peak, 50 names at once** | **VmHWM 60.0 MB** (idle afterwards 58.4 MB), 44.5 s; **under the S2 tripwire of 80 MB**, so no batching decision is due |
| Idle CPU, 30 s window, no names | 0.01 s (0.03 %) |
| Idle CPU, 10 healthy names | 0.00 s (0.00 %) |
| **Idle CPU, 10 failing names** | **0.02 s (0.07 %)**, 48 goroutines (against 28 with 10 healthy names: the two per failing name), RSS 56 MB. One tick is 0.01 s, so this is 2 ticks against 0 to 1 for the baselines: **not measurable above noise at this resolution, and far below the 0.5 % budget; the `Locker` wrapper is not added.** The CI job prints the same numbers (and `SD_PEBBLE_CPU_WINDOW_S` can lengthen the window) for `footprint` to confirm. |
| Per-load validations, back-to-back loads, 2 failing names | 2 and 3 failed validations per name (boot restart, then a second one cut short by the third load, which paused both); never above the 4 allowed. In the crash-loop test: 2 per name after each of three starts. |
| **Lag that decides W**, 2 names | last validation 16 ms after the load |
| **Lag, 50 names** (first restart's second validation) | **42 s** |
| Lag, 200 names | **169 s (2 min 49 s), extrapolated linearly from 50, not measured**; the limit is 10 min, so **W stays 70 min** (plan estimate was 4 to 7 min) |
| Goroutines | dumps of the 1, 10 and 50-name runs and of the idle runs are in the test logs (`GOROUTINES(...)` lines): no goroutine of ours beyond the known ones; per failing name `doWithRetry` and `keepLockfileFresh` |

### Footprint

`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" ./cmd/serverdock`. `m4a` at `4b01095`: 56,090,784 bytes, gzip -9 20,239,623. This branch: 56,246,432 bytes (+155,648, +0.28 %), gzip 20,277,785 (+38,162, +0.19 %). Test-only code (`internal/testpebble`, the Pebble images) is not in the binary. No new goroutine, timer, cache or dependency; the agent adds two atomics and one time value.

### Follow-ups

- **Step 12 and 13:** the UI reads `panel.status` (`state`, `message`, `checklist`, `keep_ip_source`); the refused sign-in page reads `sign_in_url` from the 403.
- **Step 14, page weight (footprint condition, 2026-12-02):** after the `docs/security.md` additions, rebuild the site and re-measure `/docs/security/`. It must stay under the 79 KB named exception in `site/budgets.json`; if it does not, go back to `footprint` for sign-off. Never raise `html_kb` silently.
- **Step 14:** `docs/security.md` (G15, G5's M4 part, the refusal's routes, the accepted risk of the exempt panel budget, `panel.record_keep_ip_flag` in the unattended list); the `acme_contact_default` copy (F1) and the upstream certmagic report; `TestListenersAcceptIPv6`/`TestIssuanceOverIPv6Only` need a CI host with `::1`.
- **CI:** the new job `pebble` is not a required check; the maintainer decides whether to require it. Screenshots refresh after the CI run.

### Open questions

1. Departure 1 (the panel domain outside the restart budget): **answered: it is budgeted (review fixes, item 2).**
2. F1: change the copy now, and should the control plane remove a leftover `users/default` folder with no registration? (`reviewer`, `systems`)
3. The 200-name lag is extrapolated; is a CI run at 200 failing names worth its 3 to 4 minutes? (`footprint`)

### Reviews required

`reviewer`, `security` (required), `systems` (required for step 11) and `footprint` for steps 10 and 11. `accessibility` not due (no UI; the API shape is in the follow-ups).

**CI:** (filled in by the orchestrator, 2026-12-02.) This revision's code was not run through CI on its own head: the batches went into `m4a` and CI ran on the later heads. On `6fab4f1` (run 46825501720) three real failures came up and were fixed: the Pebble HTTP-01 redirector listened on IPv4 only (Revision 10 review fixes row 17), the integration packages raced for test subnets (row 18), and an uploaded-certificate test caught the previous Caddy config answering for a few milliseconds (row 19). Then the Docker client's idle-connection limit failed a container start in the kill -9 suite (row 20, fixed on `phase-1-m3b` as `374e4d4`). **`645cedc` (run 46833349946) was the first fully green head with steps 2 to 11 and their review fixes:** every check passed except `bench-gate` (it fails on a draft by design), including `integration`, `integration-rc`, `pebble`, `lint-test`, `e2e-ui` 1 to 3 and `e2e-docker`.

## Revision 9, review fixes

2026-12-02. The steps 8 and 9 reviews: `reviewer` CHANGES NEEDED, `systems` REVISE, `security` REVISE. One fix round on `m4a-b4` (`m4a` at `37b7b8c` merged first). **No plan decision changed.**

| # | Item | Done |
|---|---|---|
| 1 | Docker IPv6 subnets (security M1, systems 2) | `dockerapi.NetworkSubnetsAllFamilies` fills `Subnets6`; `NetworkSubnets` stays IPv4-only for `deploy/subnet.go` and `projectnet.go`. `checkEnv` feeds both families into `Policy.Nets`. Tests `TestNetworkSubnetsAllFamiliesAddsIPv6`, an IPv6 case in `TestCheckEnvReadsEveryLocalNetwork` and in `TestProbeRefusesAppSubnetAndDockerNetworks` |
| 2 | On-link prefix of every interface (security OQ2) | `policy.HostInterfacePrefixes` (masked prefixes, public ones included, `/0` skipped) is appended to `Policy.Nets`; unreadable means an incomplete view. `reach_unknown` private text now says "...or one on a network this server is directly connected to...". `TestCheckEnvRefusesTheOnLinkNetworkOfEveryInterface`, `TestProbeRefusesTheOnLinkNetworkOfAnInterface`. **Accepted risk for step 14:** routes (static routes, WireGuard AllowedIPs, other routed ranges) are not read, so an address reached through one can still be probed; reading them needs netlink, later |
| 3 | A hung Docker must not eat the 4 s check (systems 1) | `Env` runs concurrently with the lookups under `EnvDeadline` = 1 s; past it the view is incomplete, nothing is probed and the text says the view was incomplete, not DNS. `TestHungEnvDoesNotEatTheCheck` (an Env that blocks until its context ends: DNS findings right, addresses `not_tested`) |
| 4 | An own non-public address is not "this server" (reviewer 1) | New verdict `private_here` and copy row `dns_private` (▲ "Points to a private address"); only a public interface address is `this_server`. The copy table in this plan has the row. `TestOwnPrivateAddressIsNotThisServer`; the table fixture's own address is now public |
| 5 | `acme_paused` time (reviewer 2) | The message reads `paused_until`; `cert_retry_after` only in `acme_rate_limited`. `TestPausedMessageUsesPausedUntilNotRetryAfter` (4 h back-off, 1 h Retry-After) |
| 6 | A public address that was not tested (reviewer 3) | Third variant of `reach_unknown`: "ServerDock didn't send a test request this time (<reason>)" for an incomplete view, no prober, the two-per-family cap and a failed nonce (which now returns `not_tested`, not `unknown`). `TestReachUnknownVariants` |
| 7 | `syncACMEDirectory` atomic (systems 3) | `domainstore.SyncCA`: read, clear and record in one write transaction; an unreadable record counts as a change |
| 8 | Per-server DNS timeout (systems 4) | 1 s per server (three servers at most) |
| 9 | E-mail in Caddy's logs (security L1) | The redact encoder replaces fields named `email`/`contact`/`contacts` and masks addr-specs and `mailto:` in messages, strings, errors and reflected maps (server mode only). `TestRedactEncoderMasksTheACMEContact`; the sentinel suite registers the e-mail (`SM`, scanned in responses, logs at DEBUG, audit rows and OpenAPI; the database holds it by design). Caddy's own ACME log lines are covered by the encoder test, not by a sentinel run with a domain |
| 10 | Addr-spec in a stored problem (security L2) | `domains.StripTokens` also masks `mailto:` and addr-specs (keeping `mailto:default`); used by the agent, the control plane and `ClassifyProblem`. `TestStripTokensMasksTheContactAndKeepsTheDefaultMarker` |
| 11 | `ValidateACME` uses `CheckEmail` (security L3) | `TestValidateACMERefusesALooseEmail` |
| 12 | `CopyFor` single pass (reviewer 4) | Places in the template are filled or become "(unknown)" in one pass; values are never rescanned. `TestCopyKeepsAngleBracketsInValues` (an HTML 404 body) |
| 13 | `evalCAA` (reviewer 5) | An unknown critical tag gives no verdict, as the comment says; exact-match test (`notletsencrypt.org`, `letsencrypt.org.evil.example`); `TestNXDomainNeedsBothFamilies` kills `&&` to `||` |
| 14 | `acme_contact_default` (security minor) | Only `@default` or `mailto:default`, not the bare word |
| 15 | Plan notes | Test name typo fixed to `TestCAAndDNSTextCleanedAndCut`. **`miekg/dns` caveats:** names only nsswitch knows (mDNS, a local daemon) are not seen; the options of `resolv.conf` (timeout, attempts, rotate) are ignored; at most three servers, one second each. **Rate limit:** the per-credential bucket is a burst of 6, then one every 10 s; 20 a minute per install; 4 in flight. **Open question 3 resolved:** no answer is `reach_unknown`; a TCP reset is not "elsewhere". `dns_elsewhere` now says another server answered and that a load balancer or CDN of yours in front of this server is fine if it passes the name's requests on ports 80 and 443 through |
| 16 | Redact encoder gaps (security L1, second look) | certmagic's `account_contact` (a `zap.Strings`, INFO on every issuance), `zap.ByteString`, any `zap.Strings` and reflected structs were not covered by the named-field rule. After the wrapped encoder encodes, `EncodeEntry` now masks every `mailto:` and addr-spec in the whole encoded line (both patterns stop at a quote or a backslash, so the JSON stays valid; `]` no longer belongs to the `mailto:` match); `isContactKey` matches any key containing `contact` or `email`. `TestRedactEncoderMasksTheACMEContact` gained `account_contact`, a `ByteString`, an unnamed `Strings` and a reflected struct, and parses the line as JSON; mutation "mask named fields only" fails it |
| 17 | `Checker.Env` (systems nit) | The comment says it must honour its context: the check waits for it, up to `EnvDeadline` |
| 18 | `acme_contact_default` wording | It rests on a hand-written fixture (`testdata/problems/contact_default.json`, "Contact emails @default are forbidden"); **step 14's recorded problem document must confirm it** |

**Mutations re-applied (hand, tests run, code restored), all killed:** Docker subnets IPv4-only (`TestCheckEnvReadsEveryLocalNetwork`); interface prefixes not appended (`TestCheckEnvRefusesTheOnLinkNetworkOfEveryInterface`; the first attempt survived because the interface's own address is also refused, so the test was rewritten to use a neighbour); own private address counted as `dns_ok` (`TestOwnPrivateAddressIsNotThisServer`); paused message from Retry-After (`TestPausedMessageUsesPausedUntilNotRetryAfter`); CAA `Contains` (`TestCAAExactMatchAndCriticalTags`); `&&` to `||` (`TestNXDomainNeedsBothFamilies`); Env without its sub-deadline (`TestHungEnvDoesNotEatTheCheck`); values rewritten in `CopyFor`; the bare word `default`; contact not redacted in logs; not-sent text replaced by the routers sentence; `ValidateACME` without `CheckEmail`.

**Local results:** `gofmt -l .` empty, `go vet ./...` clean. `go test -race -count=1` for netpolicy, domaincheck, domains, domainstore, deploy, api, actions, agent/..., auth, policy and cmd/serverdock: all ok except `cmd/serverdock` `TestServerRecordsTheAppSubnetAtFirstStartOnly` (environment, as before). Fuzz: `FuzzNetpolicyClassify` 60 s and `FuzzEmail` 60 s, no crasher. OpenAPI and web types regenerated (`message` and `dns` unchanged; the `domains.check` summary text changed).

**CI:** (filled in by the orchestrator, 2026-12-02.) This revision's code was not run through CI on its own head: the batches went into `m4a` and CI ran on the later heads. On `6fab4f1` (run 46825501720) three real failures came up and were fixed: the Pebble HTTP-01 redirector listened on IPv4 only (Revision 10 review fixes row 17), the integration packages raced for test subnets (row 18), and an uploaded-certificate test caught the previous Caddy config answering for a few milliseconds (row 19). Then the Docker client's idle-connection limit failed a container start in the kill -9 suite (row 20, fixed on `phase-1-m3b` as `374e4d4`). **`645cedc` (run 46833349946) was the first fully green head with steps 2 to 11 and their review fixes:** every check passed except `bench-gate` (it fails on a draft by design), including `integration`, `integration-rc`, `pebble`, `lint-test`, `e2e-ui` 1 to 3 and `e2e-docker`.

## Revision 9 (steps 8 and 9 implemented)

2026-12-02. Steps 8 (ACME settings and flags) and 9 (diagnostics and `internal/netpolicy`) were implemented as one batch on branch `m4a-b4` (from `m4a` at `d215779`; the steps 6 and 7 review fixes, `m4a` at `b1b8cce`, were merged in at `acf8992`). **No plan decision changed.** Departures are listed below.

### Commits

| Commit | What |
|---|---|
| `a22d8e5` | Step 8: `acme.get`/`acme.set`, `domains.CheckEmail`, the flags, `caddy/` in `SecretPaths`, route matrix, OpenAPI, web types |
| `31503b2` | Step 9: `internal/netpolicy`, `internal/domaincheck`, `domains.check`, the copy table, `actions.RateLimited` (429) |
| `b9fe7a7` | `nopkginit` covers both new packages; the check gate is atomic; the storage test names the secret path |
| `acf8992` | merge of `m4a`; `syncACMEDirectory` calls `Store.ClearObtained` on a directory or issuer change (the orchestrator's MUST) |
| (this commit) | Plan 0006 Revision 9 |

### What was built

- **Step 8.** `acme.get` (read; the address only for `admin`, others see `email_set`) and `acme.set` (admin; `{email?}`, empty clears; the field is `sd:"secret"` so no audit row or log holds it; the output never repeats it; one load when the sent part changes; clearing returns the "doesn't remove it from the existing Let's Encrypt account" line). `domains.CheckEmail` is the strict e-mail. Flags `--acme-directory` (https; http only for a loopback host; the HSTS and retry help lines), `--acme-ca-root`, hidden `--tls-issuer internal` (left out of the usage text). They reach `proxy_apply` through `DomainConfig.ACME` together with the e-mail. Braces are refused at start in `--panel-host`, the data directory path, `--acme-directory` and `--acme-ca-root`. `caddy/` is in `datadir.SecretPaths`. At boot `syncACMEDirectory` compares the directory and issuer with the last start (meta `acme_ca_seen`; a start before this check counts as Let's Encrypt production) and clears the obtained marks when they differ.
- **Step 9.** `internal/netpolicy`: unmapping, IANA IPv4 and IPv6 special-purpose tables, NAT64, 6to4, Teredo, metadata addresses, a `Policy` of own addresses and local networks, `Control` for `net.Dialer`. `internal/domaincheck`: `Checker` (A, AAAA and CAA through `miekg/dns`, per-probe nonce from `crypto/rand`, at most 2 + 2 probes, no redirects, no proxy, one 4 s deadline, the embedded dated Cloudflare list, the local served-certificate handshake). `domains.check` (read risk, admin scope, `AuditRead`, 6 a minute per credential, 20 a minute per install, 4 in flight; the name is validated before the limit is spent). `domains.Message` and the whole copy table (`internal/domains/copy.go`); `DomainOut` gained `message` and a short stored `dns` summary; `domainstore.SetDNSCheck` stores the cleaned result on an existing domain. `cmd/serverdock/domaincheckwiring.go` reads the host's addresses, `meta.app_subnet`, project subnets and every Docker network just before each check (Docker not answering means an incomplete view: nothing is probed).

### Departures and choices

1. **`miekg/dns` for A and AAAA as well as CAA** (plan: the host's resolver for A and AAAA). The standard library cannot tell NXDOMAIN from "no data" (`dns_nxdomain` vs `dns_none`) and cannot read CAA. It asks the servers of `/etc/resolv.conf` (up to 3), absolute names, no search domains, no `/etc/hosts`. `go.mod` marks the (already linked, same version) module direct.
2. **netpolicy is stricter than the registries:** IPv6 is public only inside 2000::/3 and outside the table; `2001::/23` and `192.0.0.0/24` are refused whole (they hold a few reachable anycast addresses). `internal/policy.CheckRegistryAddrs` was not changed or imported; `TestNetpolicyIsNoLooserThanTheRegistryCheck` and the fuzz target assert that a netpolicy-public address is accepted there. Host interface subnets are not blocked, only the host's own addresses (plan text), so a neighbour in a public /24 can be probed.
3. **"Elsewhere" needs an answer.** `dns_elsewhere` only when another HTTP server answered with something else; no answer at all (firewall, no hairpin NAT, host down) is `reach_unknown`.
4. **E-mail narrower than RFC 5322:** the local part allows letters, digits and `. _ + -` only; the domain must pass D16 and be ASCII.
5. **Flag rules beyond the plan:** `--acme-ca-root` needs `--acme-directory` and an absolute path; `--tls-issuer` takes only `internal` and excludes the other two; braces in `--acme-ca-root` are refused at start.
6. **`actions.ErrRateLimited` / `actions.RateLimited`** (new, REST 429 with `Retry-After: 15`); nothing in the registry had a per-action limit before.
7. **`domains.check` is not available with `--proxy=false`** (no :80 handler to answer the probe) and answers 503.
8. **The check result is stored only for a domain that exists**; `domains.list` shows the main finding only (`dns`: time, code, message) to keep OpenAPI small; the full result is the output of `domains.check`.
9. **Copy:** markdown bold dropped, "Settings > HTTPS" in ASCII; `acme_connection` names the domain where the table says `<addr>` (no address is known); the problem fixtures in `internal/domains/testdata/problems` are hand-written from RFC 8555 and Boulder wording, not recordings.
10. **`doctor` does not exist yet:** the mode rules of `TestCaddyStorageIsASecretPathWithPrivateModes` (0700 directories, 0600 files, `locks/*.lock` exempt) are the plan's text. The test uses real Caddy with the internal issuer and walks `DATA/caddy` after it stops.
11. **Pre-existing tests count for two names:** `TestInternalIssuerNeverInstallsTrust` (step 4) and, for `TestDomainsListNeverResolvesOrProbes`, step 6's, extended by `TestDomainsListNeverResolvesOrProbesAfterStep9`.

### Tests

Named, step 8: `TestDefaultIssuerIsLetsEncryptOnly`, `TestAcmeEmailChangeIsOneLoad`, `TestACMEDirectoryMustBeHTTPSExceptLoopback` (cmd), `TestCARootTrustedOnlyForTheDirectory`, `TestEmailOptionalAndValidated`, `TestFlagsRefuseBraces`, `TestCaddyStorageIsASecretPathWithPrivateModes`, `TestInternalIssuerNeverInstallsTrust` (existing), `TestNoRedirectForUntrustedPanelCert` (real Caddy, internal issuer). Extras: `FuzzEmail`, `TestCheckEmailAccepts/Refuses`, `TestAcmeEmailIsAdminOnlyAndNeverInAuditOrOutput`, `TestAcmeFlagsReachTheProxyWithTheEmail`, `TestACMEFlagCombinations`, `TestACMEFlagHelp`, `TestACMEDirectoryChangeClearsObtainedMarks`, route matrix rows.
Named, step 9: every name of the step is present (`TestCheckTableWithAFakeResolver`, `TestCheckValidatesTheNameBeforeAnyLookup` in `domaincheck` and `...AndLimit` in `deploy`, `TestNonceIsGeneratedPerProbe`, `TestProbeConfirmsThroughNAT`, `TestProbeRefusesAppSubnetAndDockerNetworks`, `TestProbeNeverDialsNonPublic`, `TestNetpolicyUnmapsAndRefusesNAT64SixToFourTeredo`, `TestNetpolicySpecialPurposeTable`, `TestDialControlRechecksAfterUnmapping`, `TestProbeAddressCountCapped`, `TestPrivateProbeResultIsNotAnOracle`, `TestProbeNoRedirectsNoProxyOneDeadline`, `TestCheckIsAdminAndRateLimitedPerCredentialAndInstall`, `TestCloudflareRangeDetected`, `TestOriginCertNotProxiedIsFlagged`, `TestServedMismatchIsFlagged`, `TestACMEProblemMapping`, `TestCAAndDNSTextCleanedAndCut`, `TestDomainsListNeverResolvesOrProbes`, `FuzzNetpolicyClassify`). Extras: `TestProbeDialerRechecksOnItsOwn`, `TestNetpolicyIsNoLooserThanTheRegistryCheck`, `TestPolicyOwnAddressesAndNetworks`, `TestSystemResolverAgainstALocalServer` (a miekg server: CNAME, NXDOMAIN, SERVFAIL, truncation over TCP), `TestCAAClimbAndEvaluation`, `TestCheckerHasNoBackgroundWork`, `TestCheckInFlightIsBounded`, `TestCheckStoresItsResultOnAnExistingDomainOnly`, `TestEveryCopyRowIsComplete`, `TestCheckEnvReadsEveryLocalNetwork`, `TestServedLeafReturnsThePresentedCertificate`, `t.limited` in the REST error mapping; `nopkginit` covers both new packages.

### Mutations (applied by hand, the named tests run, the code restored)

| Mutation | Result |
|---|---|
| dialer built without `Control` | killed: `TestDialControlRechecksAfterUnmapping`, `TestProbeDialerRechecksOnItsOwn` |
| IPv4-mapped not unmapped | killed: `TestNetpolicyUnmapsAndRefusesNAT64SixToFourTeredo`, `TestPolicyOwnAddressesAndNetworks`, `TestDialControlRechecksAfterUnmapping` |
| NAT64, 6to4, Teredo, 169.254.169.254 each forced public | killed: the table, unmap, registry-alignment tests |
| braces accepted in a flag | killed: `TestFlagsRefuseBraces` |
| e-mail local-part check dropped (CR/LF, braces accepted) | killed: `TestCheckEmailRefuses`, `FuzzEmail` seeds |
| `acme.set` read scope; e-mail shown to everyone; e-mail not redacted in audit | each killed by `TestAcmeEmailIsAdminOnlyAndNeverInAuditOrOutput` |
| `domains.check` read scope; credential limit dropped; install limit dropped | killed: `TestCheckIsAdminAndRateLimitedPerCredentialAndInstall` |
| name validated after the first lookup | killed: `TestCheckValidatesTheNameBeforeAnyLookup` |
| pre-dial public check removed in one place | **not killed** (it is made in two places and by the dialer); removed in both: killed by `TestProbeNeverDialsNonPublic`, `TestProbeRefusesAppSubnetAndDockerNetworks` |
| redirects followed; proxy from the environment | killed: `TestProbeNoRedirectsNoProxyOneDeadline` |
| constant nonce; probe cap 50; Cloudflare probed; local networks or own addresses ignored; incomplete view still probes | killed: `TestNonceIsGeneratedPerProbe`, `TestProbeAddressCountCapped`, `TestCloudflareRangeDetected`/table, `TestProbeRefusesAppSubnetAndDockerNetworks`, `TestPolicyOwnAddressesAndNetworks` |
| http ACME directory accepted; untrusted certificate trusted for redirects; production policy without explicit issuers; CA root leaking to another field; `caddy/` off the secret list | killed: `TestACMEDirectoryMustBeHTTPSExceptLoopback`, `TestNoRedirectForUntrustedPanelCert`, `TestDefaultIssuerIsLetsEncryptOnly`, `TestCARootTrustedOnlyForTheDirectory`, `TestSecretPaths` |

### Local results (linux/amd64, Go 1.27.0)

- `gofmt -l .` empty; `go vet ./...` clean. After the merge: `go test -race -count=1 ./...` passes everywhere except `cmd/serverdock` `TestServerRecordsTheAppSubnetAtFirstStartOnly` (leftover `serverdock-*` Docker networks on this machine, as in Revisions 7 and 8). `go test -race -tags testhooks -count=1 ./internal/deploy` ok (181 s). `TestDummyHashWithin20PercentOfARealOne` (`internal/auth`) failed once while other packages ran in parallel and passed 4 of 4 alone: a load-sensitive timing test, not related.
- Fuzz: `FuzzNetpolicyClassify` 90 s (668 k executions) and `FuzzEmail` 60 s (3.0 M), no crasher, so no new seeds.
- Web: `cd web && npm ci --ignore-scripts && npm run check && npm run check:e2e && npm run build`: 0 errors, 0 warnings, first load 41.7 KB gzip. `make openapi` and `make web-types` run. **The `screens` check will report stale** (`docs/api/openapi.json` and `web/src/lib/api-types.ts` are screenshot inputs); refresh from the CI artifact after the CI run, per CONTRIBUTING.
- **Not run locally:** Pebble tests, `govulncheck`, `-tags integration`, the bench.

### Footprint

`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" ./cmd/serverdock`. Before (`d215779`): 55,832,736 bytes, gzip -9 20,150,546. After (this branch, `m4a` review fixes merged, so not only steps 8 and 9): 56,082,592 bytes (+249,856, +0.45 %), gzip 20,232,569 (+82,023, +0.41 %). Before the merge the steps 8 and 9 code alone was +221,184 raw and +70,866 gzip. No new goroutine that outlives a call, timer, cache or dependency (`miekg/dns` was linked; it is now a direct requirement at the same version). The check starts at most 8 short-lived goroutines and joins them.

### Follow-ups

- **Step 10:** `panel.*` uses `domains.check` for the panel domain (any valid name works); the sign-in refusal and keep-IP.
- **Step 11:** `TestListenersAcceptIPv6` still needs a host with `::1`.
- **Step 12:** the UI reads `message` and `dns` from `domains.list` and the full result from `domains.check`.
- **Step 14:** the paused-identifier fixture (the portal allowlist is now `portal.letsencrypt.org` after the Revision 8 review fixes); real recorded problem documents to replace the hand-written ones.

### Open questions

1. Departure 1 (miekg for A and AAAA): acceptable? (`reviewer`)
2. Departure 2: should host interface subnets that hold public addresses also be refused? (`security`)
3. Departure 3: is "no answer" enough for `reach_unknown`, or should a TCP refusal count as "elsewhere"? (`security`, `systems`)

### Reviews required

`reviewer` and `security` (required) for steps 8 and 9; `systems` for step 9; `footprint` informational. `accessibility` not due (no UI).

**CI:** (filled in by the orchestrator, 2026-12-02.) This revision's code was not run through CI on its own head: the batches went into `m4a` and CI ran on the later heads. On `6fab4f1` (run 46825501720) three real failures came up and were fixed: the Pebble HTTP-01 redirector listened on IPv4 only (Revision 10 review fixes row 17), the integration packages raced for test subnets (row 18), and an uploaded-certificate test caught the previous Caddy config answering for a few milliseconds (row 19). Then the Docker client's idle-connection limit failed a container start in the kill -9 suite (row 20, fixed on `phase-1-m3b` as `374e4d4`). **`645cedc` (run 46833349946) was the first fully green head with steps 2 to 11 and their review fixes:** every check passed except `bench-gate` (it fails on a draft by design), including `integration`, `integration-rc`, `pebble`, `lint-test`, `e2e-ui` 1 to 3 and `e2e-docker`.

## Revision 8, review fixes

2026-12-02. The steps 6 and 7 reviews: `reviewer` CHANGES NEEDED, `systems` REVISE, `security` REVISE. One fix round, on branch `m4a` (from `d215779`). The probe tests of `security` and `systems` are real tests now.

| # | Item | Done |
|---|---|---|
| 1 | A config-error result must not drop an upload the committed part lists (reviewer 1, systems 1, HIGH) | `domainRoutes.committedUploaded` is updated only by an apply whose result has no `config_error` (and by the base part once Start loaded it, `Routes.BootLoaded`). `reconcile` never drops a name it lists, before or after the apply; it drops at the first apply that commits a part without the name. Tests `TestUseAutomaticConfigErrorKeepsUpload`, `TestRemoveAndServiceDeleteWithConfigErrorKeepTheUpload`. In `domains.remove`, after a failed `proxy_apply` (an error, not a result) the entry is dropped (the key is gone from the database and the proxy could not be told, so the retired key must not keep serving): `TestRemoveAfterAFailedApplyDropsTheEntry` |
| 2 | Failed puts fail closed (security M1, systems 6, HIGH) | `putUpload` drops the name's old entry when the put fails, and remembers the failure (`putFailed`, shown in `attention`). `reconcile`: a listed entry whose SHA differs or that is stale is put again; if that fails it is dropped (and shown); a stored upload the agent lacks is put after every apply that sends. The notice says what happens: "ServerDock tries again the next time it updates the proxy, and at start. Until then visitors get this server's own certificate: a browser warning, or Cloudflare error 526". Tests `TestReplacedUploadFailedPutDropsTheOldKey`, `TestFailedFirstPutIsRetriedAtTheNextChange`, `TestReconcileDropsAFailedReplacementAndPutsWhatIsMissing`, `TestUploadDoesNotDropAnotherUploadsStaleEntry` (`putUpload` reconciles with the full set of upload domains) |
| 3 | `cert_status` failing in the pause job (reviewer 3, systems 2, security L4, HIGH) | The job pauses nothing and queues itself again 5 minutes later. `TestPauseJobStatusErrorPausesNothingAndRequeues` |
| 4 | Job rows in the same transaction (systems 3, HIGH) | `jobs.EnqueueSystemTx`; `domainstore.Store.EnqueueSystem` and `Wake` are wired to it (`cmd/serverdock/domainwiring.go`). `pauseTx`, `Retry` and `ResumeDue` enqueue the resume, and `RecordCertEvent` the debounced pause, in their own transaction. `TestPauseAndItsResumeRowAreOneTransaction`, `TestPauseJobSendFailureLeavesAResume`, `TestDomainStoreJobKindsAreTheSchedulersKinds` |
| 5 | Boot presence (systems 4, reviewer 5, HIGH) | Present at boot only if `cert_obtained_at` is set AND later than the name's newest restart row. `cert_obtained_at` is cleared by a test-flag change and both source switches (`ClearObtained` for the ACME directory change of step 8, which must call it). `TestBootBudgetSkipsNameWithStaleObtainedAt`; wiring: `TestBootDomainsRunsTheRestartBudgetAndLeavesThePausedNameOut` (removing `routes.BootBudget` from `bootDomains` fails it) |
| 6 | The fallback and restore loads keep this apply's pauses (reviewer 2, HIGH, agent) | `mergePaused(committed, desired's paused names)` in `applier.go`; the merged part is a new part, so the fallback is a real load when it differs from what runs, and the restore commits it. `TestFallbackAndRestoreKeepTheNamesThePauseTookOut` (also found that a fallback with an unchanged port set was skipped as a table-only swap) |
| 7 | The unpause JWT never reaches an audit row (security M2) | `domains.StripTokens`, applied in the agent's `eventFrom`, in `DomainEventWriter` and kept by `sd:"secret"` on `CertEventIn.Detail`; the stored text never has it. `TestPausedJWTNeverReachesAnAuditRowOrTheRow` |
| 8 | The catch-all stays after the last name (security M3) | **Sticky, not always:** the agent keeps the catch-all policy and the deny permission once a part with names was committed in this process (`Config.KeepAutomation`, set by the `Applier`). "Always" would add the events app, the deny module and a policy to every install with no domain, which breaks the M2 and S2 no-domain shape and the footprint rule (no cost with no domains); a process that never had a name cannot have a leftover. `TestCatchAllStaysAfterTheLastNameIsRemoved`; `TestALeftoverManagedNameIsNeverRenewedOrSentToACA` now also removes every name |
| 9 | Boot error and applied set (reviewer 4, systems 9) | `Routes.BootLoaded(startErr, reason)` after `Applier.Start`: with an error the applied set and the committed uploads are cleared and the reason is shown; `BootPart` no longer sets the applied set. `TestBootLoadedAppliesTheBasePartOnlyOnceStartWorked` |
| 10 | A `BootBudget` failure (systems 5) | The names with no certificate are paused in the base part, in memory only. `TestBootBudgetFailureLeavesCertlessNamesOutOfTheBasePartInMemory` |
| 11 | `RetryFailed` and a standing config error (systems 7) | `RetryFailed = retry && troubled`; `domains.retry` on a name that is not paused, while a config error stands, retries the failed part (`retryConfig`). The notice says "Use Try again". `TestStandingConfigErrorHasARetry` |
| 12 | A transport error or timeout (systems 8) | Two extra restarts (the worst case) are recorded for the names already recorded. `TestRestartRecordedBeforeLoadAndKeptWhenLoadFails` (now 3) |
| 13 | The portal host (security L1) | The allowlisted host is `portal.letsencrypt.org` (path `/sfe/v1/unpause`, from Let's Encrypt community reports); the fixture stays labelled synthetic; step 14 still confirms it against a recorded response. The agent hands over up to 2,048 bytes and the control plane classifies before it cuts to 300, so a long list of names still classifies |
| 14 | The upload gate under the route lock (security L2) | Repeated inside the mutate function; `RemoveTx` and `SwitchToAutomaticTx` refuse a domain with a certificate row unless the caller passes `gated` (`ErrNeedsGate`). `TestStoreRefusesToDeleteAnUploadWithoutTheGate` |
| 15 | `kind = 'app'` (security L3) | In `Remove`, `RemoveTx` and `Retry` (`MoveTx` had it). `TestRemoveAndMoveNeverTouchThePanelDomain` |
| 16 | Honest outputs (reviewer 6) | `domains.retry` is not `applied` while the routes are not ready or the proxy did not answer, and says "Saved, but"; the pause and resume jobs report `not_applied` and `load: false` when nothing was loaded. `TestRetryIsNotAppliedWhileTheRoutesAreNotReady` |
| 17 | Smaller refusals (reviewer 7) | An accepted Try again now resets the streak (`TestRetryResetsTheStreak`); `DomainConfig.ACME` returns an error that stops the send (`TestACMEReadErrorStopsTheSend`); turning test certificates on is refused while trust is unknown (`TestTestCertsOnRefusedWhileTrustIsUnknown`) |
| 18 | Test flakes and dead code | `TestReplaceSwapsForNewHandshakesOnly` waits until the first upload is served before it opens the connection; `TestWaitingUploadNameServesFallbackLeaf` uses the retrying helper (test-only, no product change). The three `var _ = ...` lines are gone. Two plan texts corrected below |
| 19 | `Routes.BootLoaded` had no production caller (reviewer, systems; blocking). The first round's text claimed the wiring, but the call was missing from the `started` callback | `bootLoaded` (`cmd/serverdock/domainwiring.go`) is called from the `started` callback of `agent.RunLocal` in `runServer`, when the proxy is on, before `close(panelUp)`: a clean boot seeds the applied set and the committed uploads from the base part, a fallback clears them and shows the fixed reason. `TestServerTellsTheDomainPartHowStartWent` starts the real server on a seeded data directory, for a clean boot and for a fallback (a bad ACME e-mail that the agent refuses); removing the call fails both halves |
| 20 | The catch-all becomes sticky when a part with names is TRIED (security L6, reviewer Low 2) | `Applier.noteNames` runs in `try()` before `a.load(cfg)` (and in `commit`), so the fallback after a failed first load carries the catch-all and the deny permission. `TestFallbackAfterAFailedFirstLoadCarriesTheCatchAll`; setting it only on commit fails it |

**Plan text corrections.** (a) In Revision 8 (steps 6 and 7 implemented), "the reconcile after every apply" means every apply that **sends** (not every load, and not a deploy whose hash did not change). (b) The boot buffer is drained when `SetEventWriter` is called, which `bootDomains` does before the budget and the base load; events arriving later are written at once.

**Mutations re-applied** (each applied by hand, the named tests run, the code restored; a mutation that did not compile was redone and is not counted):

| Mutation | Result |
|---|---|
| a config-error result updates the committed uploads (drop on config error) | killed: `TestUseAutomaticConfigErrorKeepsUpload`, `TestRemoveAndServiceDeleteWithConfigErrorKeepTheUpload` |
| no re-put of a stored upload the agent lacks | killed: `TestFailedFirstPutIsRetriedAtTheNextChange`, `TestReconcileDropsAFailedReplacementAndPutsWhatIsMissing` |
| the pause job pauses on a `cert_status` error | killed: `TestPauseJobStatusErrorPausesNothingAndRequeues` |
| the resume row not enqueued in the pause transaction | killed: `TestPauseAndItsResumeRowAreOneTransaction`, `TestPauseJobSendFailureLeavesAResume` |
| boot presence by `cert_obtained_at` only | killed: `TestBootBudgetSkipsNameWithStaleObtainedAt` |
| the unpause JWT in the audit row (no secret tag) | killed: `TestPausedJWTNeverReachesAnAuditRowOrTheRow` |
| the pause merge removed (agent) | killed: `TestFallbackAndRestoreKeepTheNamesThePauseTookOut` |
| the catch-all not kept after the last name (agent) | killed: `TestALeftoverManagedNameIsNeverRenewedOrSentToACA` (real Caddy), `TestCatchAllStaysAfterTheLastNameIsRemoved` |
| a failed put keeps the old entry | **survives by design** when only `putUpload`'s drop is removed: the reconcile that runs first drops the entry too, each sufficient; with both removed, `TestReplacedUploadFailedPutDropsTheOldKey` and `TestReconcileDropsAFailedReplacementAndPutsWhatIsMissing` fail |
| the store ignores the gate | killed: `TestStoreRefusesToDeleteAnUploadWithoutTheGate` |
| `bootDomains` without the restart budget | killed: `TestBootDomainsRunsTheRestartBudgetAndLeavesThePausedNameOut` |
| `RetryFailed` only for failed ports | killed: `TestStandingConfigErrorHasARetry` |
| no extra restarts after a transport error | killed: `TestRestartRecordedBeforeLoadAndKeptWhenLoadFails` |
| the portal host matched by suffix | killed: `TestLetsEncryptPausedIdentifierFixture` |

**Local results (linux/amd64, Go 1.27.0).** `gofmt -l .` empty; `go vet ./...` clean. `go test -race -count=1 ./...`: every package ok except `cmd/serverdock` `TestServerRecordsTheAppSubnetAtFirstStartOnly` (leftover `serverdock-*` Docker networks hold the first free /24: environment, as before). `internal/agent/proxy` under load: `GOMAXPROCS=2 go test -race -count=6 ./internal/agent/proxy` passes (286 s), and the two flaky tests passed `-count=10 -race` alone after the test-only fixes. `internal/deploy` passes with `-tags testhooks -race` (199 s). `TestLoadCounterWithTheRealApplier` failed once in one parallel full run with "start: 0 ok, 1 failed" (a real Caddy bind clash with another process on this shared machine) and passed in the next full run and alone; it is not touched by this round. With Pebble (built from the module cache; `PEBBLE_CERTS` is a directory holding `localhost/cert.pem`, `localhost/key.pem` and `pebble.minica.pem` copied flat, which `spike/m4a/README.md` should say): `TestChallengeAnsweredOnTheHTTPSServer`, `TestFailedDomainChangeKeepsWorkingDomainsServing` and `TestEventSubscribedOnceDeliveredOnce` pass under `-race` (40 s). The API did not change (`make openapi` leaves `docs/api/openapi.json` as it was), so the web types and checks were not re-run.

**For step 8:** a change of the ACME directory must call `domainstore.Store.ClearObtained`, so boot counts every name again (review fix 5). **For step 14:** the allowlisted portal host is still unconfirmed against a recorded response (review fix 13).

## Revision 8 (steps 6 and 7 implemented)

2026-12-02. Steps 6 (control plane: domain actions, route generation, boot, `SD_FQDN`, events into the database, read rules) and 7 (uploaded certificates wired; D10a restart budget, pause and resume, back-off, the Let's Encrypt paused-identifier state, retry) were implemented as one batch on branch `m4a-b3` (from `m4a` at `7f18d03`; `m4a` was merged in at `3e32ddd`, the "an upload always wins" fix). **No plan decision changed.** Departures are listed below.

### Commits

| Commit | What |
|---|---|
| `54e32a6` | Agent: `tls_cert_list` reports `stale` entries (security's probe); test |
| `b93a987` | `internal/domains`: read rules (`Derive`), problem classification, the paused-identifier fixture; `internal/domainstore`: restart budget, pause and resume bodies, event recording, retry, source-switch helpers |
| `4dd2c7a` | Control plane: the domain part of `Routes`, upload reconciliation, the domain actions, system jobs, intermediate-certificate warnings, boot wiring |
| `a6b9349` | Tests of steps 6 and 7 and the fixes they found |
| `922a6b8` | merge of `m4a` |
| `6763285` | The catch-all automation policy, the leftover-renewal test, ignored events, classification, state and system-job tests |
| `6f28295` | Route matrix, OpenAPI, web types, the events-to-database test |
| (this commit) | Plan 0006 Revision 8 |

### What was built

- **Domain part of the route code (`internal/deploy/domainroutes.go`).** `Routes.SetDomains` turns it on. Under the route lock, `sendDomains` builds the domain part from the database and the state map (the same override and "own running container" rule as a public port), validates each domain (`domains.CheckAppDomain` against the current `--panel-host` list, `proxy.ValidName`, a container port; a failing one is left out with `route_error`, written only when it changes), and sends one `proxy_apply` with the routes and the domain part. A deploy changes only table entries, so it never changes the TLS key and the agent loads nothing. The **restart budget** runs once before a `proxy_apply` whose port set or TLS key differs from the last one sent (or a retry of something that failed) and records `Loads - 1` extra restarts afterwards (D10a, amended). The budget is committed before the call, never held across it (`TestNoRouteLockPathHoldsAWriteTxAcrossProxyApply`: the fake agent tries a write transaction inside every call).
- **Upload reconciliation (M1(a)).** `tls_cert_list` is compared with the database before a load that may happen and after every apply: an entry for a name with no stored upload is dropped (before the apply only if the running config no longer lists it, so a removal is apply-then-drop); an entry with another SHA-256, or reported `stale`, is put again from the database when the new part lists the name and dropped otherwise; a failed drop is remembered, shown in `domains.list` (`attention`) and retried at the next change; stale entries are dropped before a put, so they cannot fill `MaxUploaded`. `domains.set_certificate` writes the source switch and the sealed certificate in one transaction and then, still under the route lock, puts it into the proxy, immediately before the apply that lists the name (the orchestrator's requirement from the `systems` re-review).
- **Actions (`internal/deploy/domainactions.go`):** `domains.list`, `domains.add`, `domains.remove`, `domains.move`, `domains.set_test_certs`, `domains.set_certificate` (Sensitive), `domains.use_automatic`, `domains.retry`, and the console-only system actions `domains.pause_acme`, `domains.resume_acme`, `domains.record_cert_event`. `services.create` takes an optional `domain` (one transaction, one load); `services.get` and `services.list` carry `domains`. The inside-the-action check (`uploadGate`, QM3b-11's pattern) guards `domains.remove` and `domains.use_automatic` when an upload exists: a user with fresh two-factor, never a token or MCP client. `actions.Def` gained `AuditExtra` so the audit row of `domains.set_certificate` holds the leaf's SHA-256, issuer and names while the chain and the key are `sd:"secret"`.
- **Jobs (`internal/jobs/system.go`).** Two system job kinds, `domains_pause` and `domains_resume`, lock key `install:domains`, queued by `EnqueueSystem` (at most one queued row of a kind; the earlier time wins, which is the 2-minute debounce and "the earliest `paused_until`"). They are ordinary rows of the existing jobs table, found by the scheduler's own "next due" timer: no timer of ours. The server's `Run` function sends them to `domains.pause_acme` and `domains.resume_acme` as the system invoker.
- **Boot (`cmd/serverdock/domainwiring.go`).** In order: the boot put pass (the proxy's own `PutCertificate`, in process), the event callback, the restart budget over the names the base config would include, then the base part from the database (every domain "not running", no Docker call) goes into `proxy.Config.TLS` and the applier is created after it. `Applier.BootError()` goes to `Routes.SetBootError`. A resume job is always scheduled from the database at boot.
- **Read rules (`internal/domains/state.go`).** `Derive` implements D10: a pause is shown only when the applied (last successfully loaded) config has it; "Setting up" becomes "No result yet" after 15 minutes from `acme_started_at`; an error older than the served certificate is hidden; a renewal error shows under a sixth of the lifetime; uploads: waiting, key lost, put refused, expiring (30 and 14 days), expired.
- **Let's Encrypt's pause (`internal/domains/problem.go`).** Classified by problem type plus the exact portal host and path (an allowlist), never by free text; the stored text carries the portal as cleaned text without the JWT.
- **Agent, from the orchestrator's items:** `tls_cert_list` reports `stale`; **a catch-all automation policy** (no subjects, the serverdock manager, an explicit issuer) is the last policy of every config with names; a total failure whose tables landed is returned by `proxy_apply` as a result with the fixed `config_error` sentence, not as an error.

### Departures and choices

1. **Restart budget "present" test.** The control plane does not track presence. At run time it asks the agent (`cert_status`); at boot, before the first load, it counts a name as present when the database says a certificate was obtained (the agent reloads it from `DATA/caddy`). A restore without `DATA/caddy` therefore under-counts at the first boot, which plan 0010 must warn about.
2. **The budget also runs on a retry** (`retryFailed` with a failed port or a `config_error`), not only for a new port set or part: that load happens too, and over-counting is the safe side.
3. **The panel domain is not in the budget.** `proxy_apply` has no per-name pause for it (a `PanelSpec` has only the name). Step 10 decides.
4. **`domains.retry` makes its resume load inline** (the same code as `domains.resume_acme`, under the route lock) instead of queueing a job, so the caller learns the real outcome; the 15-minute rounding and the one-load rule are the same.
5. **`domains.pause_acme` and `domains.resume_acme` are ConsoleOnly with a System reason**, not JobOnly: the registry forbids JobOnly with a System reason, and a job blob can never name the system actor. They are invoked by the server's job `Run` function through the system invoker.
6. **System jobs are a separate enqueue path** (`EnqueueSystem`), not `NewJob`, because every `NewJob` needs a user actor.
7. **The paused-identifier fixture is synthetic** (`internal/domains/testdata/paused_identifier.txt`). Boulder's source (fetched 2026-12-02 from `main`; the commit was not recorded because the GitHub API was unreachable) gives the problem type (`probs/probs.go`: `PausedProblem = rateLimited`), the detail sentence (`wfe2/wfe.go`) and the path (`unpause/unpause.go`: `/sfe/v1/unpause`). The portal **host** is Boulder's configuration, not its source: the allowlisted host is now `portal.letsencrypt.org` (Revision 8, review fixes, item 13; it was `acme-v02.api.letsencrypt.org` first). **Step 14 must replace the fixture with a recorded response (or Let's Encrypt's published text) and confirm the host; release is blocked until then.**
8. **The JWT is stripped** from the stored detail (it would let a `read` token holder unpause the account); the portal address is stored and shown as text only.
9. **`tls_cert_list` and `CertListed` gained `stale`** (agent protocol, additive), and `proxy_apply` returns a total failure with landed tables as a result (orchestrator, item 2).
10. **Audit content.** `actions.Def.AuditExtra` is new: the registry had no way to record "SHA-256, issuer and SANs only" while redacting the PEM.
11. **`domains.list` asks the agent for `cert_status`** (a local in-memory op, 3 s bound); nothing is looked up on the network (`TestDomainsListNeverResolvesOrProbes`). `no_roots` is read from this process's system pool (the local agent shares it).
12. **Intermediates:** `domains.Validate` now warns (never refuses) for an expired or soon-expiring intermediate (`TestIntermediateExpiryIsAWarningNotARefusal`), as step 7 required.
13. **`ErrRoutesNotReady` is not an error to the caller of a domain action**: the change is saved and the notice says so, like `services.set_public_port`.
14. **Events for a name with no domain row** are dropped and counted (`ignored_events` in `domains.list`), per the systems follow-up.
15. **The SNI white-space policy** (security, optional Low) is not built; it is recorded in step 14 as accepted.

### Tests

**Step 6, named:** `TestOneInvalidDomainDoesNotBlockTheOthers`, `TestBootWithAFailingDomainServesTheRest`, `TestBootNeverReadsAConfigFile` (a source scan, as the generator touches no file), `TestPanelDomainServedWithDockerDown`, `TestAppCertificatesManagedWithDockerDown`, `TestPanelHostChangeAtRestartLeavesTheCollidingDomainOut`, `TestDomainNeedsAContainerPort`, `TestDomainUniqueAcrossServicesAndPanel`, `TestMoveDomainIsATableSwap`, `TestCreateWithDomainIsOneTransactionAndOneLoad`, `TestStagingDomainTurnOnRefusedWhileTrusted`, `TestTestToProductionIsTwoLoadsAndEvictsTheStagingCert` (two calls, the first without the name; the eviction itself needs real Caddy, step 11), `TestServiceDeleteRemovesItsDomainsInOneLoad`, `TestSDFQDNIsThePrimaryDomainAtTheCheckStage`, `TestCertEventWritesTheRowAndIsSystemOnly`, `TestEventsBeforeRegistryAreBufferedThenWritten` (in `internal/agent/proxy`, against a real database), `TestEventDuringLoadUnderRouteLockDoesNotDeadlock`, `TestOldErrorHiddenByANewerCertificate`, `TestSettingUpBecomesNoResultAfter15MinutesFromAcmeStartedAt`, `TestNotPubliclyTrustedState`, `TestNoRootsWarning`, `TestAddDomainNeedsAdmin`, and the route matrix rows (`TestServiceActionsRouteMatrix`, `TestRESTActionPolicyMatrix`).

**Step 7, named:** `TestSetCertificateIsSensitiveAndDeniesTokens`, `TestSetCertificateAuditRowsHoldFingerprintNotKeyOrChain`, `TestRemovingAnUploadNeedsFreshTwoFactorAndDeniesTokens` (both actions), `TestSwitchSourceIsOneLoad`, `TestExpiredUploadStillServedAfterRestart`, `TestRefusedPutSetsItsFlag`, `TestCertKeyLostServesFallbackLeafWithItsCopy`, `TestWaitingForCertificateMakesNoACMEOrder`, `TestUseAutomaticKeepsTheUploadUntilTheLoadSucceeds`, `TestDeployAfterPauseRecordedCausesNoLoad`, `TestPauseAppliedByJobAsOneLoad` (as `TestOnePauseJobPausesAllEligibleNamesInOneLoad`, which asserts one call), `TestPausedUntilPassingDoesNotChangeTheConfigHash`, `TestRollingHourCountsAcrossTheBoundary`, `TestRestartBudgetPausesInTheLoadAlreadyHappening` (also `TestPausedNameStaysOutAtBoot` for the boot case), `TestRestartRecordedBeforeLoadAndKeptWhenLoadFails`, `TestRestartBudgetRunsBeforeEachBindIsolationRetry`, `TestFallbackRetryIsCountedAsARestart`, `TestRemoveReaddAndSourceSwitchDoNotResetRestartBudget`, `TestOnePauseJobPausesAllEligibleNamesInOneLoad`, `TestPauseBackoffGrowsAndResets` (and `TestPauseBackoffResetsOnAdminActionAndPresentCertificate`), `TestResumesBatched`, `TestLetsEncryptPausedIdentifierIsNeverAutoResumed`, `TestContactDefaultHasItsOwnState`, `TestRetryRefusedWhileRestartWindowIsFull`, `TestPausedUntilIsTheLatestOfWindowsRetryAfterAndBackoff`, `TestNameWithTrustedCertNeverPaused`, `TestPauseShownOnlyWhenApplied`, `TestPauseNotShownWhenItsLoadFailed`, `TestPauseJobSkipsANameThatGotACertificate`, `TestRateLimitedTrustedNameShowsNeedsActionNotPaused`, `TestResumeJobUsesTheSchedulerTimer`, `TestRetryOnlyOnPausedNamesAndRateLimited`.

**M1(a):** `TestRetiredUploadKeyIsNeverServedAfterASwitch`, `TestAnApplyRacingAnUploadCannotStrandTheNewUpload`, `TestStaleEntriesAreDroppedAndCountAgainstMaxUploaded`, `TestFailedDropIsRetriedAndShown`, `TestStaleListedEntryIsPutAgain`, and in the agent `TestListReportsStaleEntriesAfterAPutThenAnApplyWithoutTheName`.

**Extras:** `TestNoRouteLockPathHoldsAWriteTxAcrossProxyApply`, `TestDomainsListNeverResolvesOrProbes`, `TestEnqueueSystemKeepsOneQueuedRowAndTheEarlierTime`, `TestLetsEncryptPausedIdentifierFixture` (exact host, scheme, port, user info, path), `TestACMEProblemClassification`, `TestUploadStates`, `TestPausedShownOnlyOutOfTheAppliedConfig`, `TestFailureTimesKeepTheLastFive`, `TestBudgetCountsRestartsAndPausesTheThird`, `TestBudgetWritesNothingAfterAFailedTransaction`, `TestProxyApplyTotalFailureWithTablesLandedIsAResult`, `TestIntermediateExpiryIsAWarningNotARefusal`, the catch-all asserts in `TestDomainGoldens`, `TestGeneratorNeverEmitsANameCaddyTreatsAsLocal` and `TestManagerPolicyHasExplicitIssuersAndGlobalDeny` (three goldens regenerated), and the reviewer's follow-up in `TestBootBufferDrainsBeforePublishingAndSharesOneDeadline` (the late event is written last).

### Item C: does a leftover managed certificate keep renewing? (real Caddy)

`TestALeftoverManagedNameIsNeverRenewedOrSentToACA` (internal issuer, 10 s certificates, `renew_interval` 500 ms): one name is removed and one is switched to an upload by a load; then certmagic is asked to manage both names under the new config through the tls app's own `Manage` (what a late issuance does), and twelve renew intervals are watched. **Result: with the catch-all policy neither name gets a single certificate event (no renewal, no order).** The upload name is under the manager policy, which is on-demand, so maintenance skips it: **`systems` was right, a leftover for an upload switch is not renewed** (the Revision 7 review-fix row 16 text is corrected). The removed name is the real gap: **without the catch-all it fell to Caddy's default public policy and certmagic really contacted Let's Encrypt for it** (the mutation run logged the order against `acme-v02.api.letsencrypt.org` and the test failed). With the catch-all it is on-demand, uses the explicit issuer, and the global deny blocks issuance.

### Mutations (each applied by hand, the named tests run, the code restored)

| Mutation | Result |
|---|---|
| the budget not run before a differing apply | killed: `TestRestartBudgetPausesInTheLoadAlreadyHappening`, `TestRestartRecordedBeforeLoadAndKeptWhenLoadFails`, `TestFallbackRetryIsCountedAsARestart` |
| restart rows never inserted | killed: the same first two |
| a deploy runs the budget (`mayLoad` always true) | killed: `TestDeployAfterPauseRecordedCausesNoLoad` |
| a token allowed on `domains.set_certificate` | killed: `TestSetCertificateIsSensitiveAndDeniesTokens` |
| a stale upload not dropped | killed: `TestRetiredUploadKeyIsNeverServedAfterASwitch`, `TestStaleEntriesAreDroppedAndCountAgainstMaxUploaded`, `TestUseAutomaticKeepsTheUploadUntilTheLoadSucceeds` |
| a stale listed entry not put again | killed: `TestStaleListedEntryIsPutAgain` |
| the put dropped from the locked section | killed: `TestRetiredUploadKeyIsNeverServedAfterASwitch` (the race test is probabilistic and is not claimed as a killer) |
| the upload gate removed | killed: `TestRemovingAnUploadNeedsFreshTwoFactorAndDeniesTokens` |
| a Let's Encrypt pause given a timer | killed: `TestLetsEncryptPausedIdentifierIsNeverAutoResumed` |
| a pause shown though its load failed | killed: `TestPauseNotShownWhenItsLoadFailed`, `TestPausedShownOnlyOutOfTheAppliedConfig` |
| extra loads not recorded | killed: `TestRestartBudgetRunsBeforeEachBindIsolationRetry`, `TestFallbackRetryIsCountedAsARestart` |
| removing a domain clears the restart log | killed: `TestRemoveReaddAndSourceSwitchDoNotResetRestartBudget` |
| retry allowed while the restart window is full | killed: `TestRetryRefusedWhileRestartWindowIsFull` |
| the catch-all policy removed | killed: `TestALeftoverManagedNameIsNeverRenewedOrSentToACA`, `TestDomainGoldens` |
| the writer published before the boot buffer drains | killed: `TestBootBufferDrainsBeforePublishingAndSharesOneDeadline` (after the new assertion) |

Two first attempts of mutations (the gate, the retry window) did not compile and were redone; the three that failed to build are not counted as kills. **Not mutation-checked:** the "no write transaction across `proxy_apply`" probe (the code has no such path to break, so the test is a guard).

### Local results (linux/amd64, Go 1.27.0)

- `gofmt -l .` empty; `go vet ./...` clean.
- `go test -race -count=1 ./...`: every package ok except two. `cmd/serverdock` `TestServerRecordsTheAppSubnetAtFirstStartOnly` fails on this machine (leftover `serverdock-*` Docker networks hold the first free /24: environment, as in Revision 7). `internal/agent/proxy` `TestReplaceSwapsForNewHandshakesOnly` failed once while the whole suite ran in parallel ("an open connection changed its certificate") and passed 23 of 23 runs alone under `-race` and in a second full-package `-race` run; a timing flake under load, **not** reproduced, flagged for `reviewer`. A second one, `TestWaitingUploadNameServesFallbackLeaf`, failed once in a seven-package parallel `-race` run (the first handshake right after a load, the Revision 9 case) and passed 30 of 30 alone and in three more full-package runs (38 s each). `internal/deploy` also passes with `-tags testhooks -race` (181 s).
- With the web: `cd web && npm ci --ignore-scripts && npm run check && npm run check:e2e && npm run build`: 0 errors, 0 warnings, first load 41.7 KB gzip. `docs/api/openapi.json` and `web/src/lib/api-types.ts` regenerated (`make openapi`, `make web-types`). No `web/src` change besides the generated types, so no screenshot refresh is due.
- **Not run locally:** Pebble-dependent tests (no `PEBBLE_BIN`), `govulncheck`, the `-tags integration` suites, the bench, 5-minute fuzzers (no fuzz target changed).

### Footprint

- `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o <out> ./cmd/serverdock`.
- **Before** (`7f18d03`, from `git archive`): 55,324,832 bytes; `gzip -9 -c <out> | wc -c` = 20,005,438.
- **After** (this branch, with `m4a` merged): 55,832,736 bytes (+507,904, +0.92 %); gzip -9 = 20,150,783 (**+145,345 bytes, +0.73 %**). The step 6 and 7 code links `internal/domains`, `internal/domainstore` and the domain actions into the server for the first time (the earlier steps only built them), which is most of the delta; the SPA is not embedded in the default build.
- No new goroutine, timer, cache or dependency: the pause and resume jobs are rows of the existing jobs table on the scheduler's one timer; the retry limiter prunes on use; the ignored-event counter is one atomic. The upload reconciliation makes up to two `tls_cert_list` calls per load (local, in memory).

### Follow-ups

- **Step 8:** `acme.get/set` (the e-mail is read from `meta.acme_email`; the flags join `domainConfig`).
- **Step 9:** `domains.check` and `internal/netpolicy`.
- **Step 10:** the panel domain (`panel.*`; the budget does not cover it, departure 3; `KeepIP` is read through `DomainConfig.KeepIP`, nil today).
- **Step 11:** a real-Caddy test of the two-load test-to-production eviction; the 4-per-hour bound with Pebble.
- **Step 14:** the recorded paused-identifier sample (departure 7), `docs/security.md` (unattended list: `domains.record_cert_event`, `domains.pause_acme`, `domains.resume_acme`), the catch-all re-check and the SNI note (added to step 14).

### Open questions

1. **Departure 1** (boot presence from the database): acceptable, or ask the agent for the stored certificates' state after `Start` and correct? (`systems`)
2. **Departure 4** (`domains.retry` loads inline): confirm. (`reviewer`)
3. **The `TestReplaceSwapsForNewHandshakesOnly` flake under load** (above). (`reviewer`)

### Reviews required

`reviewer`, `systems` (required) and `security` for steps 6 and 7; `security` (required) for steps 7's upload paths, the audit content and the paused-identifier handling. `footprint` is informational (+0.73 % gzip, no runtime cost). `accessibility` is not due (no UI change).

**CI:** (filled in by the orchestrator, 2026-12-02.) This revision's code was not run through CI on its own head: the batches went into `m4a` and CI ran on the later heads. On `6fab4f1` (run 46825501720) three real failures came up and were fixed: the Pebble HTTP-01 redirector listened on IPv4 only (Revision 10 review fixes row 17), the integration packages raced for test subnets (row 18), and an uploaded-certificate test caught the previous Caddy config answering for a few milliseconds (row 19). Then the Docker client's idle-connection limit failed a container start in the kill -9 suite (row 20, fixed on `phase-1-m3b` as `374e4d4`). **`645cedc` (run 46833349946) was the first fully green head with steps 2 to 11 and their review fixes:** every check passed except `bench-gate` (it fails on a draft by design), including `integration`, `integration-rc`, `pebble`, `lint-test`, `e2e-ui` 1 to 3 and `e2e-docker`.

## Revision 7, review fixes

2026-12-02. The steps 4 and 5 reviews: `reviewer` CHANGES NEEDED, `systems` REVISE, `security` APPROVE with conditions, `footprint` conditional (no regression found; the CI S4 median was still running). One fix round, on branch `m4a` (the `m4a-b2` commits were fast-forwarded into it). **Departure 4 of Revision 7 ("a failed load with a working fallback needs no further load") is rejected and replaced by item 2.** Departure 2 (the last-attempted rule) now also covers a full failure (item 3).

| # | Item | Done |
|---|---|---|
| 1 | CA-root precheck only when a load is attempted (reviewer 1, systems 1, HIGH) | `validate()` is structural only; the file check (`checkCARoot`, **stat before open**, so a FIFO cannot block under `a.mu`) is made in `BuildConfig` and, in `ApplyDesired`, only for a new part that needs a load (`attempt && h != committedHash`). An unreadable root is a failed try with no Caddy call: `attemptedHash`, `tlsFailed` and the fixed sentence "the CA root file could not be read" are recorded and the committed part carries on. The table-only path never touches the file system. A committed part whose root is unreadable and a port change that needs a load: the error is returned honestly (nothing else would keep the working HTTPS domains), the full key is remembered, deploys do not retry. Tests: `TestDeploySwitchLandsWithTheCARootFileMissing`, `TestPortChangeWithTheCommittedRootMissingIsNotRetriedOnEveryDeploy`, `TestBadACMESettingsAtBootStillServePublicPorts` (rewritten: the control plane keeps sending the root, the file stays missing) |
| 2 | Restore load after a failed load (systems 2, HIGH; departure 4 rejected) | `try` marks a Caddy failure (a refusal before Caddy was called, `notLoadedError`, does not count). When the last Caddy load failed and nothing good came after it, and the committed part has managed names, `restoreIfDue` makes one restore load of the committed config, at most once per failure; `Result.Loads` counts it. If it fails too, `ConfigError` is "certificate renewal is stopped until the proxy configuration loads" (reworded in Revision 12) and deploys do not retry it (the retry path does). **A ports-only config has no managed names, so no restore: M3a's counts are unchanged.** Real-Caddy test `TestCertEventsResumeAfterAFailedLoad` (internal issuer, 10 s certificates, `renew_interval` 500 ms, a load that fails after provisioning: renewals continue; the mutation without the restore fails it); unit tests `TestRestoreLoadAfterAFailedLoad`, `TestRestoreFailureSaysTheConfigCouldNotBeRestored`. Step 14 note (upstream report) added |
| 3 | Fallback also fails (systems 3) | On a non-context error after the fallback, the table is still committed for the ports the running config serves (with the new answers; ports not served count as failed), hosts are swapped, and the full key (port set and part hash, `failedKey`) is remembered. A deploy with the same key loads nothing and reports `ConfigError`; the retry path or a changed key loads. Test `TestFallbackAlsoFailingLoadsNothingOnDeploys` (three deploys, zero loads, tables swap); `TestTableAndConfigNeverDivergeAfterAFailedLoad` updated to the new contract |
| 4 | Host table from the committed part (reviewer 2, systems 4, security L2) | `swapHosts`: names, panel domain and test flag from `a.committed`; upstreams, pages and keep-IP from desired. `Start` validates the base part (`validatePart`) and treats a failure as `BootError` with the panel alone. Tests `TestHostTableFollowsTheCommittedPart`, `TestFailedPanelDomainChangeKeepsTheOldNameServed` (real Caddy: the old name keeps HSTS, the new one gets 421 and none), `TestStartValidatesTheBasePart` |
| 5 | k + 2 loads and the step 7 contract (reviewer 3, systems 5) | An error that names no port under a new part goes straight to the fallback (bind isolation runs inside it): `TestNoPortErrorUnderANewPartGoesStraightToTheFallback`. With managed names the bottom probing path is dropped (`TestProbingStopsAfterOneSuccessfulLoadWithManagedNames`); ports-only configs keep M3a's probing. D10a amended: the budget runs once before a `proxy_apply` whose port set or part differs, then `Loads − 1` extra restarts are recorded |
| 6 | KeepIP at Start (reviewer 4) | `Config.KeepIP` is stored in the host table by `Start`. `TestKeepIPHoldsAtStart` |
| 7 | Events (reviewer 5, systems 6) | `CertEvent.At` is the time Caddy emitted the event; the boot buffer is drained before the writer is published (events arriving meanwhile queue behind), under one shared 2 s deadline, the rest counted as dropped. `TestBootBufferDrainsBeforePublishingAndSharesOneDeadline`, `TestEventPayloadDropsCSRAndPaths` |
| 8 | No busy-timeout requirement (systems 7) | D7 text, step 5 "Do", the step 6 follow-up and the Revision 7 text updated; `TestCertEventWriteGivesUpWithin2s` uses `internal/store`'s single writer held by another transaction |
| 9 | `BootPutPass` clears the flags (reviewer 6) | After a successful put (and a matching SHA-256) `cert_put_refused` and `cert_key_lost` are cleared. `TestBootPutPassClearsFlagsAfterASuccessfulPut` |
| 10 | `:80` redirect (reviewer 7) | `/api/` paths on affected hosts get the plain https redirect on the same host, never the panel domain; `TestIPRedirectsToThePanelDomainOnlyWhileTrusted` now sends GET `/api/`, POST, PUT, DELETE and HEAD on `:80` (dropping `getOrHead` fails it) |
| 11 | Stale uploads (security M1(b); M1(a) as a MUST) | A load that commits a part without a name marks that name's entry stale; `present()`, `CertStatus` and the manager ignore stale entries; only a new put clears the mark. `TestStaleUploadIsNotResurrected` (switch to automatic with no drop, status not present, switching back does not serve the old certificate, a new put does). M1(a) is a step 6 and step 7 MUST (see those steps) |
| 12 | Panel host names (security L1) | `ApplyDesired` and `Start` refuse any domain, uploaded name or panel domain that is a `--panel-host` name; `automated()` and `uploaded()` leave them out. `TestAppDomainEqualToAPanelHostIsRefused` |
| 13 | Canonical chain cap (security L3) | `domains.Validate` caps the re-encoded chain (a 64-column re-encoding can be longer than the upload). `TestCanonicalChainOverTheCapIsRefusedByTheValidator` (fails without the check); `TestWorstCaseCertPutFitsTheRequestLine` unchanged at 50,233 of 65,536 bytes |
| 14 | Result caps (security L4) | `tls_cert_list` 128 KiB, `cert_status` 192 KiB; the issuer is restricted to letters, digits and `space . , - _ ( ) ' /` (`safeIssuer`) so JSON escaping cannot grow it. `TestWorstCaseCertStatusAndListFitTheirCaps`: 200 names of 253 characters take 68,211 and 120,211 bytes; `TestSafeIssuerKeepsASmallCharacterSet` |
| 15 | Nits | D7 departure for `cleanEventText` recorded in D7 and in the code; `redirect()` and `Deny.subscribed` comments; the `SystemCertPool` comment; "pool has subjects" computed once when the pool is read; D2 reworded ("when any domain exists") |
| 16 | CI failure at `7f18d03`: `TestStaleUploadIsNotResurrected` timed out waiting for the new upload (found after the review round) | **Root cause (reproduced with `GOMAXPROCS=2 go test -race -count=20`, 9 of 20 runs failed):** after a switch from automatic to an upload, an issuance of the previous load that is still running finishes 20 to 80 ms after the switching `proxy_apply` returned and caches a managed certificate for a name that no config manages any more. Caddy's `Cleanup` evicts only names the old app managed, and an event from the old app is never delivered (`Emit` skips handlers once the old context is done), so nothing removes it, and certmagic consults its cache **before** any manager: the straggler shadowed the upload until the process restarted. (**Correction, Revision 8:** the first wording said the straggler "was even renewed". It is not: the manager policy is on-demand, so certmagic's maintenance skips it. A real-Caddy test settled the disagreement between `systems` and `security`, see Revision 8, item C. What does get renewed or sent to a CA is a leftover for a name that matches no policy at all, which the catch-all policy of Revision 8 closes.) It is not "for a moment" and not only a test matter (the internal issuer makes it likely; an ACME order that completes while its load is replaced makes it possible). Caddy exports no way to reach the cache. **Fix (all in `internal/agent/proxy`):** with uploaded names the HTTPS server gets a first TLS connection policy matching exactly those names with `certificate_selection: {any_tag: ["serverdock-uploaded"]}`, a tag no cached certificate has, so certmagic finds nothing in its cache for them and asks the manager (D12): the upload always takes precedence, structurally, with no eviction, no timer and no use of Caddy internals. `present()`, `trusted()` and `CertStatus` ignore a managed certificate for a name in the committed uploaded set (otherwise `:80` would redirect to a panel leaf). This also removes the "old managed certificate may win for a moment" caveat of D12. `TestStaleUploadIsNotResurrected` now asserts strictly (no waiting for the put; the waiting-upload answer is checked again 500 ms after the load, where the straggler lands), 60 of 60 runs pass under `GOMAXPROCS=2 -race`; without the policy it fails in 9 of 20. The only wait left is the first handshake after a load (5 s bound, in practice milliseconds): a connection accepted just after `caddy.Load` can still reach the retiring server (Revision 9, accepted), which also showed as 1 failure in 150 runs of the first check on the code before this fix |

**Mutations re-applied (each applied by hand, the named tests run, the code restored):**

| Mutation | Result |
|---|---|
| the CA-root file checked on the table path | killed: `TestDeploySwitchLandsWithTheCARootFileMissing`, `TestBadACMESettingsAtBootStillServePublicPorts` |
| no restore load | killed: `TestCertEventsResumeAfterAFailedLoad`, `TestRestoreLoadAfterAFailedLoad`, `TestRestoreFailureSaysTheConfigCouldNotBeRestored` |
| host table from the desired part | killed: `TestHostTableFollowsTheCommittedPart`, `TestFailedPanelDomainChangeKeepsTheOldNameServed` |
| the deny permission dropped | killed: `TestDenyModulePresentWheneverAutomateIsNonEmpty` |
| the failed key ignored | killed: `TestFallbackAlsoFailingLoadsNothingOnDeploys`, `TestPortChangeWithTheCommittedRootMissingIsNotRetriedOnEveryDeploy` |
| stale uploads not marked | killed: `TestStaleUploadIsNotResurrected` |
| flags not cleared after a put | killed: `TestBootPutPassClearsFlagsAfterASuccessfulPut` |
| `/api/` redirected to the panel domain on `:80` | killed: `TestIPRedirectsToThePanelDomainOnlyWhileTrusted` |
| KeepIP not carried at Start | killed: `TestKeepIPHoldsAtStart` |
| a no-port error under a new part still probes | killed: `TestNoPortErrorUnderANewPartGoesStraightToTheFallback` |
| panel host names allowed as domains | killed: `TestAppDomainEqualToAPanelHostIsRefused` |
| a per-event deadline in the boot drain | killed: `TestBootBufferDrainsBeforePublishingAndSharesOneDeadline` |
| the canonical chain cap removed | killed: `TestCanonicalChainOverTheCapIsRefusedByTheValidator` |

**Local results:** `gofmt -l .` empty; `go vet ./...` clean. `go test -race -count=1 ./...` passes everywhere except `cmd/serverdock` `TestServerRecordsTheAppSubnetAtFirstStartOnly`, which fails on this machine because leftover `serverdock-*` Docker networks hold the first free /24 (environment, not this change; it is the one test that reads the host's Docker networks) and two timing tests in `internal/agent/proxy` that were made robust (`serialServed` retries; the stale-upload test polls, because after a switch to an upload the old managed certificate may win for a moment, D12). With Pebble built from the module cache: `TestChallengeAnsweredOnTheHTTPSServer`, `TestFailedDomainChangeKeepsWorkingDomainsServing` and `TestEventSubscribedOnceDeliveredOnce` pass (14 loads, 14 subscriptions, 13 certificates issued, 13 `cert_obtained` delivered, 8 of them renewals, 0 dropped; `-race`). Fuzzers 60 s each, no crasher: `FuzzGeneratedConfigHasNoBraces` (155 k executions), `FuzzProxyApplyDomains`; `FuzzCertUpload` 40 s.

**CI:** (filled in by the orchestrator, 2026-12-02.) This revision's code was not run through CI on its own head: the batches went into `m4a` and CI ran on the later heads. On `6fab4f1` (run 46825501720) three real failures came up and were fixed: the Pebble HTTP-01 redirector listened on IPv4 only (Revision 10 review fixes row 17), the integration packages raced for test subnets (row 18), and an uploaded-certificate test caught the previous Caddy config answering for a few milliseconds (row 19). Then the Docker client's idle-connection limit failed a container start in the kill -9 suite (row 20, fixed on `phase-1-m3b` as `374e4d4`). **`645cedc` (run 46833349946) was the first fully green head with steps 2 to 11 and their review fixes:** every check passed except `bench-gate` (it fails on a draft by design), including `integration`, `integration-rc`, `pebble`, `lint-test`, `e2e-ui` 1 to 3 and `e2e-docker`.

## Revision 7 (steps 4 and 5 implemented)

2026-12-02. Steps 4 (proxy config, `:80` handler, host table, policies, the deny permission, the applier's last-attempted rule, the ticker amendment) and 5 (certificates in the agent: the manager, the uploaded policy and map, `cert_status`, `tls_cert_*`, the D7 subscription) were implemented as one batch on branch `m4a-b2` (based on `m4a`, with the steps 2-3 review fixes merged). **No plan decision changed.** The step 1 gate is not reopened. This section records what was built, the choices where the plan left room, the tests, the mutation checks, what was and was not run, and what the later steps must do.

### Commits

| Commit | What |
|---|---|
| `cbc924a` | Step 4: `Config.TLS` (domains, panel domain, ACME, uploaded), `BuildConfig` with the tls app, the deny permission, `serverdock_http` on `:80`, route 0/A/B on `:443`, the generator invariants and the brace walk; `Applier.ApplyDesired` with the two hashes and D3's fallback; the trust functions (D6); the goldens |
| `b69a14d` | Step 4: `proxy_apply` carries `domains`, `panel`, `acme`, `uploaded` (D13), with the brace refusals, the name gate and the app-network check for domain upstreams; `config_error` and `loads` in the result |
| `3781911` | Step 4: the real-Caddy tests, the local Pebble harness, plan 0002 rule 3 amendment and the lock-refresher exception, `docs/architecture.md` Background work rows; `certmagic` direct in `go.mod` |
| `7491052` | Step 5: the manager, `PutCertificate` and the map, `CertStatus`, the ops `tls_cert_put`, `tls_cert_drop`, `tls_cert_list`, `cert_status`, the D7 subscription and its writer adapter, the boot put pass (`domainstore.BootPutPass`) |
| `6d41086` | Step 5: the production-shape reload test with the manager; the IP redirect test |
| (this commit) | Plan 0006 Revision 7 |

The merge commits (`de0b50e` for the Origin CA roots, `70dfae1` for the steps 2-3 review fixes) are the orchestrator's requests.

### What was built

**`internal/agent/proxy`**
- `domains.go`: `Domain`, `ACME`, `TLSPart` (`Hash`, `Validate`, the generator gate `automated`), `ValidName` (braces refused, the ASCII form, `certmagic.SubjectQualifiesForPublicCert`, and D16's rules through `domains.ParseName`), `ValidateACME`.
- `tlsgen.go`: the tls app (`automate`, a production and a staging policy with explicit issuers, the manager policy for uploaded names, the global `serverdock_deny` permission, `disable_ocsp_stapling`, `disable_storage_clean`), `alternate_port` from the listen ports, the pki app only with the hidden internal issuer (`install_trust: false`), the CA-root precheck, the brace walk over the marshalled config.
- `httpmods.go`: `serverdock_http` (the probe, M2's redirects, the panel domain and app-domain answers, 421) and `serverdock_panel` (route 0: HSTS on the panel domain only, the IP to domain redirect, the `sd_panel` variable that route A matches). `ProbeAnswer` is exported for step 9.
- `hosttable.go`: the host table (one atomic pointer, swapped beside the port table) and the host mode of the `serverdock_app` handler (`Mode: "host"`; the port mode's config is byte-identical).
- `trust.go`: D6's `present` and `trusted` through `caddytls.AllMatchingCertificates` (the panel leaf excluded by its DER, the trust cache cleared on every successful load, never `HasCertificateForSubject`).
- `applier.go`: `ApplyDesired(ctx, Desired{Routes, TLS, KeepIP}, retry) (Result{Failed, ConfigError, Loads}, error)`; `Apply` is the routes-only wrapper that keeps the last desired domain part. `Start` loads the base config with the domain part from `Config.TLS` and falls back to the panel alone if that fails (`BootError`).
- `deny.go`, `events.go`: the permission and the D7 subscription (`ctx.App("events")` and `On` in `Provision`, once per instance, server mode only), the handler, the writer adapter with the 2 s deadline, the 64-entry boot buffer, the dropped counter.
- `manager.go`, `uploads.go`, `status.go`: the manager module, `PutCertificate` (`domains.CheckStructure`, `tls.X509KeyPair`, `Leaf` set), `DropCertificate`, `ListCertificates`, `CertStatus`.

**Elsewhere:** `internal/agentops` (the four new ops and the domain part of `proxy_apply`, `Client.ProxyApplyArgs`, `CertPut`, `CertDrop`, `CertList`, `CertStatus`), `internal/agent/protocol.go` (the op specs, local-only), `internal/domainstore/bootput.go`, `internal/deploy/routes.go` (one log line for `config_error`; step 6 shows it), `go.mod` (`certmagic` and `acmez` direct, same versions).

### Departures and choices (the plan left room, or the code had to differ)

1. **Two shapes of the `:443` route list.** With no app domain and no panel domain the panel server's routes are the one `reverse_proxy` to the control plane, byte for byte as before M4a; with either, they are route 0 (`serverdock_panel`), route A (`vars: sd_panel = 1`, terminal) and route B (only with an app domain). This keeps the no-domain S2 shape and every M2/M3 test as they were. Without domains an unknown Host still gets 421 from the control plane, not from Caddy. `:80` is always `serverdock_http` in server mode (the probe needs it before the first domain); that changed the `:80` part of two goldens and `TestPanelConfig` (the redirect regexes are Go code now).
2. **The last-attempted rule covers the TLS/domain part.** A failed domain-part hash is never tried again on a deploy; it is tried again when the part changes or on the retry path. A failed port-set load keeps M3a's behaviour (nothing remembered; the control plane clears its own hash and resends). Reason: M3a's tests and the control plane's resend rely on it, and the plan's examples are all domain-part failures. If the fallback also fails, the error is returned and the hash is not recorded as failed.
3. **The fallback can cost no second load.** When the failed part changed only the domain part, the running config is already the last committed one, so D3's fallback has nothing to load: `Loads` is 1. A port change after a failed domain part skips the known-failed part and loads the new ports with the committed part in one load.
4. **`ConfigError` is a fixed sentence** (`the CA root file could not be read`, `a listen address is already in use`, `Caddy refused the configuration`), never Caddy's text, which can name paths.
5. **A failed load with a fallback that worked returns no error.** The table swap goes ahead and `config_error` is set (the plan's "shown in Needs attention"). The control plane only logs it until step 6.
6. **The generator gate leaves a name out silently**, and `Applier`/`proxy_apply` refuse it with an error first; so the gate is a second line. A `route_error` for the name is the control plane's job in step 6.
7. **`present()` and `trusted()` are lookups, not trackers.** `trusted(panel domain)` is what the redirect uses; D14's failure condition (a newer `cert_failed` of kind `unauthorized`, `dns` or `connection`) needs the control plane's events and lands in step 10 as a host-table field.
8. **The `Applier` does not prune the upload map.** The control plane puts before it applies a list naming the upload and drops with `tls_cert_drop`; a domain removal leaves the managed certificate to certmagic's `Cleanup` (tested) and the upload to the explicit drop (tested). Pruning inside the agent would lose uploads when the boot base falls back to the panel alone.
9. **The boot put pass lives in `domainstore.BootPutPass`** (the control plane's side) and takes a put function; it needs the proxy's `tls_cert_put` wired in step 6. Per the steps 2-3 review fixes: an unopenable key sets `cert_key_lost`, an unreadable row or a refused put sets `cert_put_refused`, an unreachable agent changes nothing, and the pass never fails boot.
10. **The `Loads` count in the result** is not in the plan: step 7 needs it to record restarts for bind-isolation retries that happen inside one `proxy_apply`.
11. **Pebble was built from the module cache and run locally** (`spike/m4a/README.md`), as the spike did; there is no Pebble in CI until step 11. The harness (`pebble_test.go`) skips with a message unless `PEBBLE_BIN`, `CHALLTESTSRV_BIN` and `PEBBLE_CERTS` are set. On a host with no `::1` it starts challtestsrv with `-defaultIPv6 ""`; otherwise Pebble dials the default `::1` first and the validation fails.
12. **`zz_secreview_test.go` was not available** in any worktree or branch I could read; `TestEventSubscribedOnceDeliveredOnce` is modelled on the spike's `TestV16ShortValidityRenewal` and `TestEventsSubscribedInProvisionHaveNoRace` (`renew_interval` 500 ms by editing the generated JSON in the test only, 20 s Pebble certificates, 14 reloads without `Stop`, `-race`).
13. **`TestRemoteAgentServesNoNewOp` already exists** (plan 0005, volumes); the certificate version is `TestRemoteAgentServesNoCertificateOp` (it also calls the ops on a remote-mode agent and a remote session).
14. **`present(name)` for a managed certificate** counts only one in date (D6); `CertStatus` shows the one that lasts longest.
15. **Test-only:** `lateTempDir` (Caddy's storage setup is asynchronous, so `t.TempDir` removal failed with "directory not empty" about one run in five), `testPKI`, and package-level replaceable `matchingCerts`, `systemRoots` and `now`.
16. **A real bug found and fixed by a test:** `caddytls.AllMatchingCertificates` panics when the tls app has not been provisioned (its cache is nil before the first load and after `Stop`). `matchingCerts` recovers and answers "none" (`TestCertStatusReturnsPublicDataOnly`).
17. **`go.mod`:** `certmagic` and `acmez` are direct requirements (same versions, `go.sum` unchanged).

### Tests

**Named by the plan, step 4 (all present and passing):** `TestNoDomainGolden`, `TestDomainGoldens` (domains, test domains, an applied pause, the panel domain), `TestDenyModulePresentWheneverAutomateIsNonEmpty`, `TestGeneratorInvariants`, `TestNoBracesInGeneratedConfigExceptOwnPlaceholders` and `FuzzGeneratedConfigHasNoBraces`, `TestGeneratorNeverEmitsANameCaddyTreatsAsLocal`, `TestCARootPrecheck`, `TestProxyApplyRefusesBraces` (`internal/agentops`), `TestProductionShapeReloadsRaceFree`, `TestAgentBuildConfigGolden` (unchanged), `TestNoPKIAppUnlessInternalIssuer`, `TestS4BurstHostIsAPanelHost`, `TestUnknownHostIs421FromCaddy`, `TestAppDomainNeverReachesTheControlPlane`, `TestDeploySwitchUpdatesPortAndDomainsWithoutALoad`, `TestFailedConfigLoadDoesNotBlockDeploySwitch`, `TestFailedConfigHashIsNotRetriedOnDeploy`, `TestBaseConfigFailureFallsBackToPanelOnly`, `TestBadACMESettingsAtBootStillServePublicPorts`, `TestPortChangeAfterFailedDomainLoadStillApplies`, `TestNoTrustedProxiesInAnyServerWithDomains`, `TestForgedXFFOnSocketIgnoredByCaddyOverHTTPS`, `TestAddDomainIsOneLoad`, `TestGeneratorRejectedDomainCostsNoLoad`, `TestHTTPRedirectOnlyWhenPresent`, `TestTrustedNeedsSystemRootsAndTheName`, `TestTrustCacheClearedOnLoad`, `TestNeverReadsTLSManaging`, `TestProbeAnswersOnlyTheNonceShape`, `TestRedirectTargetsIgnoreAbsoluteFormAndDoubleSlash`, `TestHSTSOnlyOnThePanelDomainWithoutIncludeSubDomainsOrPreload`, `TestChallengeAnsweredOnTheHTTPSServer` (Pebble), `TestListenersAcceptIPv6` (**skipped locally: this host has no `::1`**; it fails rather than skips where `::1` exists), `TestAppTickerCountsPerState`, `TestFailedDomainChangeKeepsWorkingDomainsServing` (Pebble), `nopkginit` (`internal/auth`, covers `internal/agent/proxy`), and "the M2 redirect tests" as `TestPlainHTTPRedirectsForPanelHostsAnd421ForTheRest`.

**Named by the plan, step 5 (all present and passing):** `TestUploadedCertServedWithoutALoad`, `TestReplaceSwapsForNewHandshakesOnly`, `TestDenyPermissionNeverIssuesOnDemand`, `TestWaitingUploadNameServesFallbackLeaf`, `TestManagerMatchesExactNamesOnly`, `TestManagerCertHasLeafSet`, `TestNoUploadedNameHandshakesAgainstAnEmptyMapAtBoot`, `TestUploadedCertServedFromTheFirstDomainLoad`, `TestCertPutChecksStructureOnly`, `TestCertPutKeyNeverInLogsOrErrors` (`internal/agentops`, with a debug log and the replies), `TestWorstCaseCertPutFitsTheRequestLine` (50,233 of the 65,536-byte line), `TestCertStatusReturnsPublicDataOnly`, `TestRemovedDomainLeavesCacheAndMap`, `TestManagerNormalisesSNI`, `TestManagerNeverReturnsNil`, `TestManagerPolicyHasExplicitIssuersAndGlobalDeny` (golden `server_uploaded.golden.json`), `TestNoEventSubscriptionInAgentMode`, `TestEventSubscribedOnceDeliveredOnce` (Pebble, `-race`), `TestEventHandlerNeverReturnsAnError`, `TestEventPayloadDropsCSRAndPaths`, `TestCertEventWriteGivesUpWithin2s` (a real SQLite write lock), `TestBootBufferHolds64AndCountsOverflow`, `TestRemoteAgentServesNoCertificateOp` (departure 13), goleak as `TestStopLeavesNoGoroutinesOfOurs`, and `TestBootPutPassSurvivesAnUnreadableRow` (`internal/domainstore`, required by the steps 2-3 review notes).

**Extra tests:** `TestConfigHashIgnoresUpstreamsAndPages`, `TestInternalIssuerNeverInstallsTrust`, `TestApplyWithoutDomainsKeepsTheDesiredDomainPart`, `TestFailedDomainChangeKeepsWorkingDomainsServingInTheLogic`, `TestPanelLeafIsNeverAManagedCertificate`, `TestPutErrorsNeverEchoTheKey`, `TestSecondSubscriptionInOneInstanceIsRefused`, `TestIPRedirectsToThePanelDomainOnlyWhileTrusted`, `TestCertOpsPutListStatusDrop`, `TestProxyApplyConvertsDomains`, `TestProxyApplyDomainRules`, `TestProxyApplyWithAnOldApplierRefusesDomains`, `TestProxyApplyDomainFieldsAreStrict`, `FuzzProxyApplyDomains`.

**Mutations checked by hand** (each applied, the named tests run, the code restored; every mutated run is a `go test -run` of the tests named):

| Mutation | Result |
|---|---|
| the deny permission left out of a config with automate names | killed: `TestDenyModulePresentWheneverAutomateIsNonEmpty` |
| a deploy triggers a load (`force` always, and the "identical config" skip removed) | killed: `TestDeploySwitchUpdatesPortAndDomainsWithoutALoad`, `TestAddDomainIsOneLoad`, `TestFailedConfigHashIsNotRetriedOnDeploy`. **`force` alone survives by design:** the identical-config skip in `tryOrSkip` also prevents the load, so each check alone is sufficient |
| a failed hash is retried on a deploy (`attempt` always) | killed: `TestFailedConfigHashIsNotRetriedOnDeploy`, `TestFailedConfigLoadDoesNotBlockDeploySwitch` |
| the manager returns `(nil, nil)` | killed: `TestManagerNeverReturnsNil`, `TestDenyPermissionNeverIssuesOnDemand`, `TestWaitingUploadNameServesFallbackLeaf` |
| the manager does not normalise SNI | killed: `TestManagerNormalisesSNI` |
| an uploaded name also goes into `automate` | killed: `TestManagerPolicyHasExplicitIssuersAndGlobalDeny` |
| the brace walk disabled | killed: `TestNoBracesInGeneratedConfigExceptOwnPlaceholders` |
| HSTS on every panel host | killed: `TestHSTSOnlyOnThePanelDomainWithoutIncludeSubDomainsOrPreload` |
| an unknown host handed to route A | killed: `TestUnknownHostIs421FromCaddy`, `TestAppDomainNeverReachesTheControlPlane` |
| the CA-root precheck removed | killed: `TestCARootPrecheck` |
| the generator's name gate removed | killed: `TestGeneratorNeverEmitsANameCaddyTreatsAsLocal` |
| braces allowed in the e-mail | killed: `TestProxyApplyRefusesBraces` |
| `PutCertificate` leaves `Leaf` unset | killed: `TestManagerCertHasLeafSet`. (Only because the mutant clears it: Go 1.27's `tls.X509KeyPair` already sets `Leaf`, so the explicit assignment is a second line.) |
| the event subscribed twice | killed: `TestEventSubscribedOnceDeliveredOnce` (20 deliveries for 10 issuances) |
| the trust cache not cleared on load | killed: `TestTrustCacheClearedOnLoad` |
| the handler returns an error | killed: `TestEventHandlerNeverReturnsAnError` |
| `csr_pem` appended to the detail | killed: `TestEventPayloadDropsCSRAndPaths` |
| the writer deadline 30 s instead of 2 s | killed: `TestCertEventWriteGivesUpWithin2s` |
| the boot buffer unbounded | killed: `TestBootBufferHolds64AndCountsOverflow` |

### Local results (linux/amd64, Go 1.27.0)

- `gofmt -l .` empty; `go vet ./...` clean.
- `go test -race -count=1 ./...`: **all 26 packages ok, no failure** (`internal/agent/proxy` 12 s, `internal/agentops` 10 s, `cmd/serverdock` 87 s, `internal/deploy` 143 s); `go test -race -tags testhooks -count=1 ./internal/deploy`: ok (141 s). Run on the code of `6d41086`; the later commit changes only this plan.
- With Pebble (built from the module cache, `PEBBLE_BIN=... CHALLTESTSRV_BIN=... PEBBLE_CERTS=...` as in `spike/m4a/README.md`): `go test -race -count=1 -run 'TestChallengeAnsweredOnTheHTTPSServer|TestFailedDomainChangeKeepsWorkingDomainsServing$|TestEventSubscribedOnceDeliveredOnce' ./internal/agent/proxy` passes: **14 loads, 14 subscriptions, 10 certificates issued by Pebble, 10 `cert_obtained` delivered (5 of them renewals by the maintenance goroutine), 0 dropped**, 0 race reports, in 36 s.
- **Needs Pebble in CI (step 11 adds the harness):** `TestChallengeAnsweredOnTheHTTPSServer`, `TestFailedDomainChangeKeepsWorkingDomainsServing`, `TestEventSubscribedOnceDeliveredOnce`. They skip with "Pebble is not available" in today's CI. **Run on the Linux CI as they are:** `TestListenersAcceptIPv6` (skips here for want of `::1`).
- Fuzz, 20 to 30 s each, no crasher: `go test -run xxx -fuzz FuzzGeneratedConfigHasNoBraces -fuzztime 30s ./internal/agent/proxy` (80 k executions), `-fuzz FuzzProxyApplyDomains -fuzztime 20s ./internal/agentops` (56 k). The plan's five minutes were not run.
- **Not run locally:** `govulncheck`, the `-tags integration` suites, the web tests, the bench (no `web/`, OpenAPI or screenshot change, so no screenshot refresh is due).

### Footprint

- `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o <out> ./cmd/serverdock`.
- **Before** (`c3eef3c`): 54,919,328 bytes; `gzip -9 -c <out> | wc -c` = 19,859,602.
- **After** (this branch): 55,079,072 bytes (+159,744, +0.29 %); gzip -9 = 19,920,373 (**+60,771 bytes, +0.31 %**), inside the plan's +0.2 to 0.4 MB. No new module: `certmagic` and `acmez` were already linked.
- **Informational, one local machine, no Docker (`--docker-socket /nonexistent.sock`), 20 s idle, `VmRSS`:** before 49.6 and 49.2 MB, after 49.9 and 50.7 MB (**+0.3 to +1.4 MB**, two runs each, so noisy; the plan's estimate is +0.3 to 0.6); OS threads 9 to 10. The judged S2 and S4 medians are measured by CI. **Step 5 is the S4 checkpoint: stop before step 6 if the CI full-run S4 median is above 47.4 MB.**
- No goroutine, timer or cache of ours: the event adapter and the manager start nothing (`TestBootBufferHolds64AndCountsOverflow`, `TestStopLeavesNoGoroutinesOfOurs`); the trust cache is bounded (1,024 verdicts) and cleared on every load.
- Docs: plan 0002 rule 3 gets the two written exceptions (the app-domain ticker; certmagic's 5 s lock refresher); `docs/architecture.md` Background work gets the rows (maintenance with real work, `doWithRetry` and `keepLockfileFresh` per failing name, the `pki` timer) and the corrected ticker row.

### Follow-ups for later steps

- **Step 6:** build `Desired` from the database (`Config.TLS` for the base config at `Start`: no Docker call, every domain "not running"); run `BootPutPass` with `Client.CertPut` before `Start` and compare `CertList`; plug `domains.record_cert_event` into `proxy.SetEventWriter` (the writer passes the context it is given to the store; no separate busy timeout, review fix 8); show `Result.ConfigError` and `Applier.BootError()` in "Needs attention"; never hold a write transaction across `proxy_apply`.
- **Step 7:** the restart budget runs before every load; `Result.Loads` says how many loads one `proxy_apply` made, so bind-isolation retries inside it can be recorded. Pauses go into `Domain.Paused`.
- **Step 9:** `proxy.ProbeAnswer(nonce, host)` is the `:80` answer.
- **Step 10:** add D14's `cert_failed` condition to `trustedForRedirects` through the host table (a pushed flag, table-only); the loopback-peer exemption for the sign-in refusal stays in the control plane.
- **Step 11:** the pinned Pebble image; the real-Caddy versions of the D3 fallback tests; the 50-name peak; idle CPU with 10 failing names.
- **Step 14:** the Caddy upgrade checklist (the provisioning order in `tls.go`; the subscription `-race` test is `TestEventSubscribedOnceDeliveredOnce`).

### Open questions

1. **Departure 2** (the last-attempted rule covers the domain part only, not failed port loads): confirm, or extend it to port loads (M3a's tests and the control plane's resend would change). (`reviewer`, `systems`)
2. **Departure 1** (two shapes of the `:443` routes): confirm that no-domain installs may keep the control plane answering 421 for an unknown Host. (`systems`)
3. **Departure 8** (the agent never prunes the upload map): confirm that step 6 and 7 own the drops. (`security`, `systems`)
4. The local S2 RSS delta (+0.3 to +1.4 MB) is above the plan's +0.6 estimate at its top; CI decides. (`footprint`)

### Reviews required

`reviewer`, `security` (required), `systems` and `footprint` (required) for step 4; `reviewer`, `security` (required), `systems` and `footprint` (required) for step 5; `accessibility` is not due (no UI change).

**CI:** at `b8934f0` (run 46789227360) every job passes except `bench-gate` (draft, by design) and `e2e-ui (3)`, cancelled at its 25-minute limit while "install the browsers" stalled for 22+ minutes (no test ran in that shard; the step is now bounded per attempt, `aed946c` on `phase-1-m3b`, merged here). **The step 5 S4 checkpoint passes:** a full CI run with the bench was started by `workflow_dispatch` on `m4a` at `b8934f0` (run 46789243910; ubuntu-latest, median of per-run medians): **S4 46.5 MB** (stop line 47.4, budget 46.9), **S2 56.3 MB** (budget 61), S1 51.0 MB, S3 43.2 MB, idle CPU 0.00–0.01 %; all gates PASS. `footprint` approved on that condition (no new goroutine or timer with no domains; idle VmRSS +0.7 MB from code pages).

## Revision 6 (steps 2 and 3 implemented)

2026-12-02. Steps 2 (schema 0006, domain and Host name rules) and 3 (uploaded-certificate validation and storage, built, not registered) were implemented as one batch on branch `m4a`, from this approved plan. **No plan decision changed.** This section records what was built, the choices where the plan left room, the tests, and what was and was not run.

### Commits

| Commit | What |
|---|---|
| `314a1fb` | Step 2: migration `0006_domains.sql`, `TestGenerateV6Fixture` and `testdata/v6.db`, the schema tests; `domain_certificates.key_ciphertext` added to `secretbox.AppColumns()` |
| `fe93d2f` | Step 2: `internal/domains` name and Host rules (D16, D2); `internal/domainstore` store layer (`Add`, `Get`, `List`, `ListByService`, `Remove`); `golang.org/x/net` direct in `go.mod`; `nopkginit` covers both packages |
| `b5cc755` | Step 3: `domains.Validate` (every D11 check), `domains.CheckStructure` (the agent's re-check), Origin CA recognition and the two embedded roots, `FuzzCertUpload` |
| `bca171c` | Step 3: the sealed store (`PutCertificate`, `LoadCertificate`, `DeleteCertificate`) |
| `db7f22e` | Step 3: `--forget-app-secrets` lists, deletes and flags uploaded keys; the start and `admin reset` refusal tests |
| (this commit) | Plan 0006 Revision 6 |

### What was built

- **Migration 0006.** `domains`, `domain_certificates` and `acme_restart_log` exactly as in [Data model](#data-model-migration-0006_domainssql), including the Revision 5 columns `acme_pause_streak` and `acme_le_paused` and the restart log keyed by name with no foreign key. `TestFreshDatabaseHasTheDomainsSchema` compares the column lists with the plan's step 2 list.
- **`internal/domains` (pure: standard library plus `golang.org/x/net/idna`; no database, no Caddy, no `internal/agent`).** `ParseName` and `CheckAppDomain` (D16), `NormaliseHost` (D2), `Validate` and `CheckStructure` (D11), `EmbeddedOriginRoots`. Nothing runs at load; the two Origin roots are parsed on first use (`sync.OnceValue`).
- **`internal/domainstore` (control plane).** Typed rows, the 10-per-service and 200-row caps, the sealed certificate store. Built, not registered: nothing outside tests imports it, so the server binary is unchanged apart from the `admin reset` text.
- **`admin reset --forget-app-secrets`.** The list names every domain with an uploaded certificate; the confirmed reset deletes the `domain_certificates` rows and sets `cert_key_lost = 1` (the domain stays an upload domain). The start refusal needed no code change: it already reads `secretbox.Columns()`.

### Departures and choices (where the plan left room, or the code had to differ)

1. **The `AppColumns()` entry landed in the step 2 commit, not step 3.** The existing guard test `TestSecretLookingColumnsAreListedInSecretboxColumns` fails the build for any new ciphertext column that is not listed, so the migration could not merge without it. The forget handling follows in the step 3 commit. Between the two commits a lost key would have refused a reset with uploaded keys but offered no way to forget them; no domain can have a certificate before step 7, so this is a window inside the branch only.
2. **Two packages, not one.** The plan names `internal/domains`. `internal/agent` imports `internal/agent/proxy`, which steps 4 and 5 will make import the Host normaliser, so `internal/domains` must not import the database layer or `internal/agent` (an import cycle, and agent mode would link the control plane's store). The pure rules stay in `internal/domains`; the database layer is `internal/domainstore`. `internal/domains` also holds no copy of `agent.CleanText`: it has a 12-line local `cleanText` with the same rules, for the issuer name only.
3. **The 200-row cap counts every `domains` row, the panel domain included** (D16 says "200 in total"; D13's `proxy_apply` takes at most 200 domains). The safer reading: the list sent to the agent can never exceed 200.
4. **Weak signatures: every certificate that is not self-issued is refused if SHA-1 or MD5 signed, not only the leaf.** Go's `CheckSignatureFrom` rejects SHA-1 links anyway, so the same chains were already refused as "not one chain"; this gives them their own message. A self-issued root may keep an old signature (nothing trusts it); a self-signed leaf may not. The accepted algorithms are an allow-list (SHA-256/384/512 with RSA, RSA-PSS or ECDSA, and Ed25519), so an unknown algorithm is refused.
5. **EKU:** the leaf must list server authentication or have no EKU at all. A certificate whose only usage is `anyExtendedKeyUsage`, or only unknown usages, is refused (the plan's literal reading; the safe one).
6. **Stricter PEM than `encoding/pem`.** `pem.Decode` ignores text before a `BEGIN` line and text after an `END` marker on its line. `strictPEM` refuses both: a block must start the input or follow white space, and what `Decode` consumed must equal the block it re-encodes (white space aside). Any header on a certificate, and any header other than the encryption markers on a key, is refused. Each of the two checks alone catches text before a block; the mutation check below removed both.
7. **Canonical storage.** The stored chain is the certificates re-encoded leaf first, with no other text; the stored key is re-encoded as one PKCS#8 `PRIVATE KEY` block whatever form was uploaded (PKCS#1 and SEC1 are accepted as input). Ed25519, P-521 and RSA outside 2048 to 8192 are refused.
8. **`CheckStructure` (the agent's re-check, D11) was built in step 3.** The plan lists the agent's `tls_cert_put` tests in step 5, but `FuzzCertUpload` is "both processes" and shares the parsing. It checks sizes, PEM shape, certificates only (at most five), one accepted key, and that the key matches the **first** certificate; it ignores dates, names, usage and signatures and never reorders. Step 5 wires it into `tls_cert_put` and sets `cert_put_refused`.
9. **`NormaliseHost` key forms.** A name is lowercase LDH with no port and no trailing dot; an IPv4 literal is its canonical dotted form; an IPv6 literal is canonical **and bracketed** (`[2001:db8::1]`), so the key is itself valid input and the function is stable. A bare IPv6 literal, an IPv6 zone, a port above 65535 or non-numeric, a last label of digits that is not a canonical IPv4 literal (`01.2.3.4`, `0x7f.0.0.1`, `1.2.3`), and any byte outside printable ASCII are `!ok`. `[::ffff:1.2.3.4]` is **not** unmapped to `1.2.3.4`; step 10's affected-host and loopback classification must unmap before it classifies.
10. **`ParseName` follows UTS 46**, so a zero-width space is dropped and the name is accepted in its clean form (`example.com\u200b` becomes `example.com`); the ASCII form is what is stored and shown back.
11. **`domainstore.Add` sets `acme_started_at = now` for an automatic domain** (D10's "Setting up" clock starts at add). `PutCertificate` refuses a domain that is not an app domain with `cert_source = 'upload'` (`ErrNotUploadDomain`); switching the source is step 7's, in one transaction with the load.
12. **`golang.org/x/net` moved from indirect to direct in `go.mod`** because `internal/domains` imports `idna`. `go mod tidy` would also have moved `certmagic` and `acmez` (the step 1 spike imports them under a build tag); only the `x/net` line was changed, by hand. No version changed, `go.sum` is untouched, and V14 holds (the binary already links `idna`).
13. **Two existing upgrade tests no longer pin the newest version number** (`TestUpgradeFromV4AddsTheServiceConfigSchema` globs `v0004-v*`; `TestAppCiphertextColumnsAreListed` lists the third column). Both only assert the older behaviour.
14. **Cloudflare's Origin CA roots were fetched on 2026-12-02** over HTTPS from `developers.cloudflare.com/ssl/static/` (the links on Cloudflare's Origin CA page) and are in `internal/domains/originroots/` with their source, date and SHA-256 fingerprints. Nothing here could check them by a second route (see open question 1). `TestEmbeddedOriginRootsAreTheCloudflareOnes` pins the fingerprints.

15. **The hostname refusal names what the certificate covers** ("The certificate doesn't cover x.example.com. It covers: *.example.com."): at most five DNS names from the uploaded certificate, each kept only if it is letters, digits, dots, hyphens, underscores or `*`. These are public names from the certificate, never PEM or key text; `TestWildcardCoversOneLabelOnly` checks the text and `TestRefusalsNeverEchoPEM` and `FuzzCertUpload` check that no refusal repeats a run of the input's base64.

### Tests

**Named by the plan (all present and passing):**
- Step 2: `TestOnePanelDomainAtMost`, `TestPanelKindHasNoServiceUsesProductionACME`, `TestTestCertsOnlyForAutomaticAppDomains`, `TestUploadedDomainsAreNeverPaused`, `TestRestartAndStreakColumnsDefault`, `TestRestartLogSurvivesDomainDelete`, `TestDomainsCascadeWithTheService`, `TestNameRulesTable`, `TestAppDomainCannotBeAPanelHost`, `TestHostNormalisationTable`, `TestUnicodeAndASCIIFormsShownWhenTheyDiffer`, `FuzzDomainName`, `FuzzHostNormalise`, `TestGenerateV6Fixture`, and migrations fresh (`TestFreshDatabaseHasTheDomainsSchema`) and from `v5.db` (`TestUpgradeFromV5AddsTheDomainsSchema`, which checks the one verified backup).
- Step 3: `TestUploadRefusesKeyThatDoesNotMatch`, `TestWildcardCoversOneLabelOnly`, `TestUploadRefusesExpiredAndNotYetValid`, `TestUploadWarnsUnder14Days`, `TestChainReorderedWhenLeafIsNotFirst`, `TestChainRefusedWhenALinkIsNotSigned`, `TestWeakKeysAndSHA1Refused`, `TestEncryptedKeyRefusedWithAPlainMessage`, `TestJunkBetweenPEMBlocksRefused`, `TestSizeCapsCheckedBeforeParsing`, `TestCloudflareOriginRecognisedOnlyBySignature`, `TestRefusalsNeverEchoPEM`, `TestUploadedKeyOpensOnlyForItsDomain`, `TestUploadedKeysCountForTheWrongKeyRefusalAtStart`, `TestAdminResetRefusesWithUploadedKeysAndAWrongKey`, `TestForgetAppSecretsDeletesUploadedKeysAndFlagsDomains`, `FuzzCertUpload`.

**Extra tests:**
- `TestV6FixtureOpensAndKeepsItsRows` (the frozen fixture; the key opens under its own AAD only).
- `TestNameRefusalsNeverEchoTheInput`; `TestValidUploadIsAcceptedAndStoredCanonically`; `TestAcceptedKeyTypesAndForms` (PKCS#8, PKCS#1, SEC1; P-256, P-384, RSA 2048); `TestLeafMustNotBeACAAndMustAllowServerAuth`; `TestBadDomainIsRefusedNotMatched`; `TestRSASizeBounds`; `TestEmbeddedOriginRootsAreTheCloudflareOnes`; `TestCheckStructureIsStructureOnly`.
- `domainstore`: `TestAddNormalisesValidatesAndStamps`, `TestAddRefusesBadNamesAndPanelHosts`, `TestAddDuplicateAndMissingService`, `TestDomainCaps`, `TestRemoveCascadesToTheCertificateAndKeepsTheRestartLog`, `TestPutAndLoadCertificateRoundTrip`, `TestPutCertificateNeedsAnUploadDomainAndAnActor`, `TestPutCertificateClearsTheFlagsOfTheOldOne`, `TestUploadedKeyIsNeverInTheDatabaseInTheClear` (the key PEM, its DER and the string `PRIVATE KEY` are not in the database file or its WAL), `TestUploadedKeyIsAnAppColumn`.
- `cmd/serverdock`: `TestWrongKeyIsDetectedFromAnUploadedKeyAlone`, `TestAdminResetWithTheKeyKeepsUploadedKeys`. **Both start and reset tests leave the uploaded key as the only ciphertext** (`dropAdminCiphertexts` clears the admin's TOTP seeds and the recorded key id first). My first version of the start test did not: the admin's own seed refused the start by itself, so the test passed with the uploaded key dropped from the check. The mutation run found it.
- The `secretbox`, `store` and `auth` tests that list `AppColumns()` or the packages checked by `nopkginit` were extended.

**Mutations checked by hand** (each applied to the code, the named tests run, the code restored):

| Mutation | Result |
|---|---|
| a key that does not match is let through (both the public-key comparison and `tls.X509KeyPair` disabled) | killed: `TestUploadRefusesKeyThatDoesNotMatch`, `TestRefusalsNeverEchoPEM`, `TestCheckStructureIsStructureOnly` |
| only `tls.X509KeyPair` disabled | **survives by design**: the public-key comparison refuses the same keys; each check alone is sufficient |
| the encrypted-key check removed | killed: `TestEncryptedKeyRefusedWithAPlainMessage` and two more |
| both "text before a block" checks removed | killed: `TestJunkBetweenPEMBlocksRefused` (either one alone survives: they overlap) |
| "text after the END marker" check removed | killed: `TestJunkBetweenPEMBlocksRefused` |
| size caps moved after parsing | killed: `TestSizeCapsCheckedBeforeParsing` |
| Origin recognition also by issuer name | killed: `TestCloudflareOriginRecognisedOnlyBySignature` |
| expired accepted; hostname not verified; leaf may be a CA; SHA-1 accepted; no reordering | each killed by its named test |
| the refusal repeats the junk text | killed: `TestRefusalsNeverEchoPEM`, `FuzzCertUpload` seeds |
| the key AAD made constant | killed: `TestUploadedKeyOpensOnlyForItsDomain` |
| uploaded keys dropped from `secretbox.AppColumns()` | killed by six tests (schema guard, `TestUploadedKeyIsAnAppColumn`, start refusal, reset refusal and more) |
| start refusal reads `Columns()[:5]` (uploaded keys not counted) | killed: `TestUploadedKeysCountForTheWrongKeyRefusalAtStart` (after the fix above; a hang before, now a 15 s deadline) |
| `SQLMeta.CiphertextKeyID` skips the uploaded key | killed: `TestWrongKeyIsDetectedFromAnUploadedKeyAlone` |
| `AppSecrets` ignores the uploaded key | killed: `TestAdminResetRefusesWithUploadedKeysAndAWrongKey` |
| forget does not delete the rows; forget does not set `cert_key_lost` | each killed: `TestForgetAppSecretsDeletesUploadedKeysAndFlagsDomains` |

### Local results (linux/amd64, Go 1.27.0)

- `gofmt -l .` empty; `go vet ./...` clean.
- `go test -race ./...`: **all 26 packages ok, no failure** (`internal/domains` 3.1 s, `internal/domainstore` 3.6 s, `cmd/serverdock` 70.6 s, `internal/deploy` 138.6 s).
- `go test -race -tags testhooks -count=1 ./internal/deploy`: ok (140.5 s).
- **Fuzzers, 70 s each on the final code, no crasher, no seed added:** `go test -run xxx -fuzz '^FuzzDomainName$' -fuzztime 70s ./internal/domains/` (4.3 M executions), `FuzzHostNormalise` (5.0 M), `FuzzCertUpload` (0.30 M; each execution builds and verifies certificates, and the run reported 0 executions a second while it minimised new inputs). The first runs (75 s, 75 s, 90 s) on earlier code were clean too. Five minutes each, as the Test plan asks, were **not** run.
- Parsing cost: a real 8192-bit RSA key parses in 8 ms and a 16384-bit key (12.6 KB of PEM, under the cap) in 11 ms, then is refused, so the size caps bound the work.
- **Not run locally:** `govulncheck` (the tool built by `go run` needs Go 1.27 and was built with 1.26; CI runs it), the `-tags integration` suites (Docker; steps 2 and 3 touch no code they exercise), the web tests and Playwright (no `web/` or OpenAPI change), the bench. **Nothing here changes `docs/api/openapi.json`, `web/src/` or the screenshots.**

### Footprint

- Built with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o <out> ./cmd/serverdock`.
- **Before** (HEAD of `m4a` at `b1e3da0`): 54,919,328 bytes; `gzip -9 -c <out> | wc -c` = 19,856,179.
- **After** (`db7f22e`): 54,919,328 bytes (identical to the byte); gzip -9 = 19,859,728 (**+3,549 bytes, +0.018 %**). The new packages are imported only by tests, so the server links none of them; the delta is the `admin reset` strings and the migration text.
- `go list -deps ./cmd/serverdock` already contained `golang.org/x/net/idna` (V14): no new dependency, no new package in the binary.
- No goroutine, timer, cache or background work was added; no package-level work (`TestNoPackageLevelWorkInNewPackages` now covers `internal/domains` and `internal/domainstore`).
- **The plan's CI S4 and S2 medians are measured by CI** (full bench) and are not available locally; the entry "CI:" below is filled in by the orchestrator.

### Follow-ups for later steps

- Step 4 and 5: use `domains.NormaliseHost` for the host table, the manager's SNI lookup and the `--panel-host` list; unmap IPv4-mapped IPv6 before classifying a literal (departure 9).
- Step 5: `tls_cert_put` calls `domains.CheckStructure` and a refusal sets `cert_put_refused`; the boot pass reads `domainstore.LoadCertificate`.
- Step 7: the actions add the audit row (SHA-256, issuer, SANs only), the inside-the-action check, and the source switch in one transaction with `PutCertificate`. `PutCertificate` opens its own transaction today; step 7 may need an exported `...Tx` variant.
- Step 14: `docs/security.md` (row 93, new inputs, the three new fuzzers, accepted risks) and the `CHANGELOG` entry for `--forget-app-secrets` listing uploaded keys.

### Open questions

1. **The two embedded Cloudflare Origin CA roots** came from one HTTPS fetch of Cloudflare's documentation files. Their fingerprints (`d3c7e85c...7620` for RSA, `aa63697a...d80d` for ECC) should be checked against Cloudflare's page or another source by a person before release (`security`).
2. **Intermediate certificates' dates are not checked** (D11 names the leaf's dates only). A chain with an expired intermediate is accepted and browsers will refuse it. Add a warning, or a refusal, in step 7? (`security`, `reviewer`)
3. **Note, not a question: a non-leaf certificate that is not a CA** (an intermediate without `CA:TRUE`) is not a link: `CheckSignatureFrom` refuses it, so the chain is refused as "not one chain". Fine as it is, noted so a reviewer is not surprised.

### Reviews required

`reviewer` and `security` (required) for steps 2 and 3, as the plan says; `systems` for step 2 (the schema and the `domains` / `domainstore` split). No `footprint` or `accessibility` review is due (nothing user-facing or linked into the binary).

**CI:** green at `60a13ff` on draft PR #35 (run 46785410590): `lint-test`, `integration`, `e2e-docker`, `e2e-ui` 1–3, `e2e`, `web`, `build` amd64/arm64 and `screens` pass; `bench-gate` fails on a draft by design. The first push (`c3eef3c`) failed `lint-test` because the repo-wide `*.pem` ignore rule had kept the Origin CA roots out of git (fixed in `de0b50e`). The `site` workflow fails in `npm audit (deploy lockfile)` on GHSA-37g9-w4hg-h9qr (`ws`, pinned by `wrangler`), which this PR does not touch.

## Revision 6, review fixes

`reviewer`, `security` and `systems` approved steps 2 and 3 with low items, fixed in one round on `m4a` (the orchestrator's `de0b50e` first committed the two Origin CA PEM files, which the repo-wide `*.pem` ignore rule had kept out of git).

| # | Item | Done |
|---|---|---|
| S1 (systems 1) | A certificate row only for an upload domain. | 0006 (not merged anywhere, edited in place; `v6.db` regenerated) adds `CHECK (cert_source = 'upload' OR (cert_key_lost = 0 AND cert_put_refused = 0))` and two triggers: no certificate row for a domain that is not an app domain with `cert_source = 'upload'`, and no switch to automatic while a row exists. `LoadCertificate` joins on `kind = 'app' AND cert_source = 'upload'`; the forget flow flags only `cert_source = 'upload'` domains and deletes every row. Step 7 must-do (same-transaction delete, `tls_cert_drop` after the load) is written into step 7. Tests: `TestKeyLostAndPutRefusedOnlyForUploadDomains`, `TestCertificateRowsOnlyForUploadAppDomains`, `TestSwitchToAutomaticDeletesTheRowInTheSameTransaction`. |
| S2 (systems 2) | The key AAD depends on `name`. | `domains_name_immutable`, `BEFORE UPDATE OF name` with `RAISE(ABORT)`. `TestDomainNameIsNeverEdited`. |
| S3 (systems 3) | Tx-taking helpers are the real code. | `addTx`, `putTx(ctx, tx, ...)` and `deleteCertTx` hold the logic; `Add`, `PutCertificate` and `DeleteCertificate` are thin `WriteTx` wrappers; `checkCaps(ctx, tx, serviceID)` is the one cap check (`serviceID` 0 checks the total only, for a later panel-domain set). `TestCheckCapsIsTheOneCapCheck` (also a rolled-back `addTx`). |
| S4 (systems 4) | Database lookups must not strip ports or reject Unicode. | `Get`, `Remove`, `PutCertificate`, `LoadCertificate` and `DeleteCertificate` key on `domains.ParseName(...).ASCII`; `NormaliseHost` stays for Host headers and SNI. `TestLookupsUseTheASCIINameNotTheHostFunction`: `Remove("a.example.com:8080")` is not found, a Unicode name added is got and removed by either form. |
| R1 / SEC3 | A `Validated` knows its domain. | An unexported `domain`, set by `Validate`, read by `Domain()`; `putTx` returns `ErrWrongDomain` when it differs from the name's ASCII form (and for a `Validated` not made by `Validate`). `TestPutCertificateRefusesAMismatchedDomain`, `TestValidatedRecordsItsDomain`. |
| SEC2 | `StoredCert` must never print or serialise the key. | The key is unexported behind `KeyPEM()`; `String`, `GoString` and `Format` show the fingerprint. `TestStoredCertNeverPrintsOrSerialisesTheKey` (`%v`, `%+v`, `%#v`, `%s`, and `json.Marshal` of the value and the pointer). |
| SEC4 | Retired sealed keys stay in free pages. | `secure_delete(ON)` is in the store's shared pragma list (one line in `internal/store/store.go`, so every connection has it, covering the upsert, the delete and the forget delete). The cost is a zero-fill of the freed bytes on writes that free pages; the database is a few MB, and the hot paths (route applies, jobs) free little. `TestRetiredSealedKeysAreOverwritten` (after a replace, a delete and a `wal_checkpoint(TRUNCATE)`, neither ciphertext is in any database file). The WAL-until-checkpoint remainder is a step 14 accepted-risk note. |
| SEC5 | A Unicode `--panel-host` must match. | `CheckAppDomain` also compares `ParseName(h).ASCII` for each panel host. `TestAppDomainCannotBeAPanelHost` has `Büro.Example.de` against `büro.example.de` and its Punycode form. |
| SEC6 | `*.com`. | A wildcard SAN with fewer than two labels after `*.` is refused with `wildcard_too_broad`, for any SAN of the certificate. `TestWildcardOverAWholeSuffixRefused`. "Warn on an expired intermediate" is a step 7 item (see S1). |
| N1 | README and the roots directory. | `originroots/README.md` names `cert_test.go` and the right test. `TestOriginRootsDirectoryHoldsOnlyTheTwoRoots` expects exactly the README and the two `.pem` files. |
| S5 (systems 5) | The boot put pass never fails the boot. | Step 5 test list: `TestBootPutPassSurvivesAnUnreadableRow`. |
| F1 | `panel.set_domain` against the 200 cap. | Step 10 "Decide here" note. |

**Results.** `go vet ./...` clean; `go test -race` ok for `internal/domains`, `internal/domainstore`, `internal/store`, `internal/secretbox`, `internal/auth` and `cmd/serverdock`; each fuzzer 60 s with no crasher (below). **Mutations re-checked and killed:** the new `CHECK` dropped; the name trigger dropped; the switch trigger dropped; `PutCertificate` taking a mismatched domain; `secure_delete` off; the wildcard rule dropped; the Unicode panel-host comparison dropped; lookups through `NormaliseHost`; a constant key AAD; `StoredCert.String` printing the key; and the earlier "key match skipped".

## Revision 5 (step 1 spike reviews)

2026-12-02. This revision applies the reviews of the step 1 spike ([Revision 4](#revision-4-step-1-spike-results)): `systems` (which also covered footprint) asked for changes, and `security` approved with conditions. Both accepted the Provision-time event subscription over the no-events fallback, and both agreed that the step 1 gate passes with no STOP item. The changes are written into the decisions, the budget and the steps themselves. This section summarises them and maps each review item to where it landed.

### Maintainer decisions (2026-12-02, given by the maintainer directly in the session)

1. **Use the Provision-time event subscription (D7).** The no-events fallback is dropped. It remains only as an escape hatch in case a Caddy upgrade breaks the provisioning order D7 relies on (D7, "Upgrade escape hatch"). So `domains.check_acme` and the accepted risk "if D7's events fallback is taken" are removed.
2. **ADR 0004 addendum B is accepted with this revision.** The maintainer answered this directly in the session on 2026-12-02; the coordinator set the ADR status in the Revision 5 commit. Entry gate item 4's last bullet is met.

Both decisions were given by the maintainer directly in the session.

### What changed and why

- **Failed validations are now bounded by a per-name restart budget (D10a), and no longer depend on events.** The spike showed that Caddy drops the events of an attempt that a later load cancelled: in `security`'s run, 16 loads 0.7 s apart gave 8 failed validations at the CA and 0 `cert_failed` events. It also showed that every load restarts every failing name. So the Revision 2–4 claim "worst case ≤ 4 per hour counting the two boot loads" was false once two names fail or loads come close together. It is replaced by the derivation below. Events now only make a pause happen sooner.
- **The event subscription moves into the deny permission's `Provision` (D7).** `apps.events` leaves the config and the D3 hash. Agent mode subscribes to nothing. The callback has a real 2 s deadline that also bounds the database wait.
- **Placeholders are a boundary (E2).** Caddy expands `{file.*}` and `{env.*}` in many string fields. So no generated string may contain `{` or `}` except the generator's own placeholders. This is enforced in `acme.set`, in the agent's strict decode, at start for three flags, and by a golden test that walks the whole config.
- **Generator invariants are golden-tested (E3)**, and the manager normalises SNI (D12).
- **Pausing is install-wide and batched, with back-off.** A name that stays broken can no longer reach Let's Encrypt's consecutive-failure pause in about 24 days. Let's Encrypt's own "paused identifier" is now a separate state that is never resumed automatically.
- **"Trusted for redirects" (D14) also uses the served certificate's `NotBefore`.** A lost `cert_obtained` event can no longer keep the redirect and the IP sign-in refusal off for about 60 days. The re-secure checklist is raised by any control-plane read, so it no longer waits for an event either.
- **Footprint:** a written exception for certmagic's 5 s lock refresher; a corrected goroutine row; a 50-name issuance-peak measurement; the re-issue cost of restoring without `DATA/caddy`.
- **Accuracy:** D3's fallback example, D9's retry text, D17's IPv6 test and the E1 evidence line are corrected.

### The bound, re-derived

**Rule (D10a).** Each time a config is loaded, every automatic name in it that has no present certificate is *restarted*: certmagic starts a fresh attempt for it. Each restart costs at most **2 failed validations** at the configured CA (V19: TLS-ALPN-01, then HTTP-01, each in its own order). Before any load, under the route lock and in one write transaction committed just before `proxy_apply`, the applier does two things for each such name:
1. If the name already has **2 or more restarts recorded in the last W minutes**, it sets `acme_paused = 1` and leaves the name out of the config.
2. Otherwise it records the load time in `acme_restart_log` (keyed by ASCII name; final re-review item 5).

Boot follows the same rule before the base load, and so do the pause load and every admin load. No other path loads a config (D3). The budget runs before **every load attempt**, including M3a's bind-isolation retries and D3's fallback retry (final re-review item 1).

**The window, W = 70 minutes (changed from the brief's 60; see "Pushed back or changed").** Let's Encrypt's limit is 5 failed validations per identifier per account in a sliding hour of validation times. Our window counts load times. A restart's validations happen after its load: at once for a few names, and possibly several minutes later at the 200-name cap, queued behind certmagic's ACME rate limiter. That is the planner's estimate, not a measurement; step 11 measures it. (Final re-review item 4: both reviewers confirm W = 70 min; certmagic's limiter of 10 events per 10 s puts the lag at the cap at about 4 to 7 minutes, and the bound holds while the lag is at most W − 60.) A 60-minute window on load times could let a third restart's validations land inside the same Let's Encrypt hour as the first restart's. Adding a 10-minute margin covers that lag.

**Result.** In any 60-minute window of Let's Encrypt validation times, a name gets at most 2 restarts, so **at most 2 × 2 = 4 failed validations, below the limit of 5**. This holds for any number of failing names, for loads less than a second apart, and whether or not events arrive. The budget is per name, and so is Let's Encrypt's limit, so other names make no difference. Validations that are not restarts:
- **Let's Encrypt production:** Caddy's own retries go to staging (V9), which costs 0 production validations. One exception: when a staging attempt succeeds, certmagic tries production straight away (`acmeissuer.go` L398). If that production attempt fails, it costs up to 2 more. That failure emits `cert_failed`, and the event trigger then pauses the name. This case is outside the hard bound and is **accepted** (final re-review item 2): worst case when production fails right after a staging success: 4 from restarts plus 2 retries × 2 = 8 in one hour. Let's Encrypt then refuses that name for the rest of the hour. No other name is affected, and the back-off streak still applies. It is not counted in the budget, because the staging and production attempts share one `Issue` call and one `cert_failed` whose `issuers` field names the configured issuer, not the endpoint used.
- **A custom `--acme-directory`:** every retry (1, 2, 2, 5, 10 … min) reaches that CA. Only the event trigger bounds these (V9; D9's help text).

**1 failing name, A (the worst case: two boot loads and then back-to-back loads):**

| Load | When | A's restarts in W before the load | Action | A's failed validations in the hour |
|---|---|---|---|---|
| L1 boot base | t = 0 | 0 | included, restart recorded | 2 |
| L2 boot ports (M3a shape) | t = 0.5 s | 1 | included, restart recorded | 4 |
| L3 admin change, or a crash and reboot | t = 1 s | 2 | **paused in this load**, left out | 4 |
| L4 `domains.pause_acme` (the event from L2's attempt, if delivered) | ≈ t + 3 min | already paused | the re-check finds nothing new to pause. If the config hash is unchanged there is no load; if another name changes it, A stays out | 4 |

Total: **4**. If L1's event is dropped because L2 cancelled its attempt, nothing changes, because no step above waits for an event.

**2 failing names, A and B:**

| Load | A before → after | B before → after | A / B validations |
|---|---|---|---|
| L1 boot base | 0 → 1 | 0 → 1 | 2 / 2 |
| L2 boot ports | 1 → 2 | 1 → 2 | 4 / 4 |
| L3 admin change at t + 30 s (before any event) | 2 → paused | 2 → paused | 4 / 4 |
| L4 install-wide pause job | both already paused: no load if the hash is unchanged | | 4 / 4 |

Total: **4 each**. Under Revision 4's per-name pause jobs, L3 and the pause load for A would each have restarted B, taking it to 6 and then 8.

**3 failing names, A, B and C (staggered additions plus a pause load):**

| Load | A | B | C | A / B / C validations |
|---|---|---|---|---|
| L1, L2 boot (only A exists) | 0 → 1 → 2 | — | — | 4 / – / – |
| L3 admin adds C, t = 10 min | 2 → **paused** | — | 0 → 1 | 4 / – / 2 |
| L4 admin adds B, t = 12 min | paused | 0 → 1 | 1 → 2 | 4 / 2 / 4 |
| L5 install-wide pause job (C's trigger), t = 14 min | paused | 1 → 2 (not eligible yet, so restarted and recorded) | 2 → **paused** by the budget itself (2 restarts within W), whether or not its event trigger fired | 4 / 4 / 4 |
| L6 any later load within W | paused | 2 → **paused** | paused | 4 / 4 / 4 |

Total: **4 each**. Under Revision 4's design, L3 to L5 would have restarted A three more times, taking it to 10.

**Over the long run (back-off, item 3).** Each pause cycle allows at most 2 restarts, so at most 4 failed validations. Cycles last 1 h, 4 h, 24 h, then 24 h each. So from the second day a broken name costs at most 4 failed validations a day. With no admin activity it costs about 2, because a resume restarts it once and the event trigger pauses it again a few minutes later. Let's Encrypt's 1,152 consecutive failures therefore take at least about 288 days to reach, and about 576 days without admin activity. Revision 4's two loads an hour forever reached it in about 24 days. Let's Encrypt says it may lower 1,152 ([rate limits](https://letsencrypt.org/docs/rate-limits/); [zombie clients](https://letsencrypt.org/2025/06/04/how-we-reduced-the-impact-of-zombie-clients/)), and the paused-identifier state handles it if that happens.

### Brief item → where it landed

| # | Item (source) | Where |
|---|---|---|
| 1 | Restart budget (both) | D10a "Restart budget"; D3 (note under the table); D4 boot order; D9 (`P` sentence); [the bound above](#the-bound-re-derived); migration `acme_restart_log` (was `acme_restarts`; final re-review item 5); step 7 tests; step 11 back-to-back test |
| 2 | One install-wide pause job (both) | D10a "Applying"; actions table (`domains.pause_acme`, `domains.resume_acme`); step 7 `TestOnePauseJobPausesAllEligibleNamesInOneLoad`, `TestResumesBatched` |
| 3 | Pause back-off; Let's Encrypt paused identifier (both) | D10a "`paused_until`" and "Let's Encrypt's own pause"; D10 states; copy table `acme_identifier_paused`; migration `acme_pause_streak`, `acme_le_paused`; step 7 tests |
| 4 | D14 trusted for redirects uses `NotBefore`; the checklist (both) | D14 "Trusted for redirects" and "Re-secure checklist"; step 10 `TestRedirectTrustUsesNotBeforeWhenObtainedEventMissed` |
| 5 | D7 rewrite (both) | D7 (whole text); D3 TLS/domain part list; D4 boot order; Design overview; addendum B; step 4 (the deny module and its golden); step 5 tests; step 14 (the upstream report, the upgrade checklist) |
| 6 | E4 `mailto:default` (both) | D9 "Contact e-mail"; copy table `acme_contact_default`; accepted risks; step 8 settings copy; step 11 tests; step 14 (the upstream issue) |
| 7 | E2 placeholders (security) | D9 "No placeholders"; D13 `proxy_apply` rules; security notes; step 4 brace walk and `TestProxyApplyRefusesBraces`; step 8 `TestEmailOptionalAndValidated`, `TestFlagsRefuseBraces` |
| 8 | E3 generator invariants (security) | D4 "Generator invariants"; step 4 `TestGeneratorInvariants` |
| 9 | D12 SNI normalisation in the manager (security) | D12; step 5 `TestManagerNormalisesSNI`, `TestManagerNeverReturnsNil`, `TestManagerPolicyHasExplicitIssuersAndGlobalDeny` |
| 10 | V13 lock files (security) | D19; step 8 `TestCaddyStorageIsASecretPathWithPrivateModes`; hand-off to 0009 |
| 11 | Addendum B edits (security) | `docs/decisions/0004-embedded-caddy.md` addendum B (Events bullet, Consequences) |
| 12 | D3 example; `TestCARootPrecheck` (systems) | D3 "One-level fallback"; step 4 `TestCARootPrecheck` and the fallback tests |
| 13 | D9 retries and `P` (systems) | D9 "Rate limits" and the `--acme-directory` help text; D10a "`P`" |
| 14 | Lock refresher (systems/footprint) | Footprint rules "Background work" (written exception); budget rows; step 11 idle-CPU measurement with its trigger; D19 |
| 15 | Mass first issuance (systems/footprint) | Budget row "Peak, 50 new names"; D19; hand-off to 0010; step 11 |
| 16 | D17 IPv6 on Linux (systems) | D17; step 4 `TestListenersAcceptIPv6` |
| 17 | Step 1: the Pebble image and one certificate move to step 11 (systems) | Step 1; step 11 |
| 18 | E1 evidence line (systems) | Revision 4 E1 row |
| — | Test additions | Steps 2, 4, 5, 7, 10 and 11 as listed |

### Pushed back or changed

- **W = 70 minutes, not 60 (item 1).** As written, the brief's 60-minute window on load times is unsound. Let's Encrypt counts validation times, which may lag the load by several minutes at the cap. So a restart at t = 0 and a third restart at t = 60 min 1 s could both put validations into one Let's Encrypt hour, making 6. The safer value is used. **Open question 1.**
- **"In the same transaction as the load" means committed just before the load (item 1).** Taken literally, it conflicts with D7's no-deadlock rule that no route-lock path holds a write transaction across `proxy_apply`: certificate callbacks write to the database from certmagic goroutines during a load. So the restart records and pauses are committed in one transaction under the route lock immediately before `proxy_apply`. If the load then fails, a restart is over-counted. That errs towards pausing early, which is the safe side (`TestRestartRecordedBeforeLoadAndKeptWhenLoadFails`).
- **"Try again now" while the budget is full (items 1 and 3).** When a paused name already has 2 restarts within W, a resume load would pause it again at once. That is a wasted load that also restarts every other failing name. So "Try again now" is refused until the window has room, and the refusal shows the absolute UTC time it becomes available (accepted by `security`, final re-review item 7). The window's end is never later than `paused_until`. The streak still resets on the press that is accepted. **Open question 2.**
- **The deny permission module moves from step 5 to step 4 (item 5 and the step 4 test list).** Step 4's golden `TestDenyModulePresentWheneverAutomateIsNonEmpty` needs the module to exist. Step 4 builds the permission; step 5 adds the subscription in its `Provision`, as the step 5 tests expect.
- **`TestCertEventWriteGivesUpWithin2s` stays in step 5 (as the brief places it).** It tests the server-mode callback adapter (the deadline) with a stub writer that does a real SQLite write. Step 6 plugs `domains.record_cert_event` into that adapter.
- **A stop trigger for the 50-name peak (item 15).** The brief asks only for a measurement. The planner adds a trigger for a `footprint` decision before step 12 on batched first issuance. **Open question 3.** *(Superseded by final re-review item 3: the trigger is the S2 tripwire, peak RSS under 80 MB.)*
- **`domains.check_acme` is dropped** (maintainer decision 1). The restart budget does not need events, so it keeps the Let's Encrypt production bound even in the upgrade escape hatch.

### Open questions for the re-review

1. **W = 70 min** (`systems`, `security`): is a 10-minute margin enough at the 200-name cap? Step 11 measures the lag between a load and its validations. If the lag exceeds 10 minutes, W grows to 60 + the measured lag + 5.
2. **"Try again now" refused while the restart window is full** (`reviewer`, `security`): is it acceptable that an admin who just fixed the firewall may have to wait up to 70 minutes? The alternative is to allow a third restart: 6 failed validations, so Let's Encrypt refuses for the rest of the hour, which is harmless but counts towards the 1,152.
3. **The 50-name peak trigger at 30 MiB** (`footprint`): is the threshold right? Should batching be planned now rather than kept as a fallback?
4. **Staging success followed by a production failure** (`systems`): this adds up to 2 production failures per retry outside the hard bound, and only the event trigger bounds it. Accept it as is, or also count each `cert_failed` with a production issuer against the restart budget?
5. **Over-counting on a failed load** (`systems`): is committing the restart records before `proxy_apply`, and keeping them when the load fails, acceptable? The cost is an earlier pause after repeated failed loads, which are already shown as `proxy_config_failed`.
6. **Let's Encrypt's paused-identifier problem shape** (`security`): the classifier matches the problem type plus the portal URL host in the detail, from a recorded problem document. Step 7 needs a real or published sample; until one is recorded, the fixture is the planner's reading of the documentation.

### Revision 5, final re-review fixes

2026-12-02. **`security` APPROVES Revision 5. `systems` (also covering footprint) approves once the changes below land; they are applied in this revision.** The open questions above are resolved as follows.

| # | From | Change | Where |
|---|---|---|---|
| 1 | `systems` | **The budget runs before every load attempt**, including M3a's bind-isolation retries and D3's fallback retry. The fallback uses the last committed TLS/domain part **minus the names the budget pauses in that attempt**, rebuilt from the database. A pass with a failed first load and a successful fallback records 2 restarts, so the name pauses at the next load. | D10a "Restart budget"; D3 "One-level fallback"; [the bound](#the-bound-re-derived); step 7 `TestRestartBudgetRunsBeforeEachBindIsolationRetry`, `TestFallbackRetryIsCountedAsARestart` |
| 2 | `systems` | **Open question 4: accepted, not counted in the budget.** Worst case when production fails right after a staging success: 4 from restarts plus 2 retries × 2 = 8 in one hour. Let's Encrypt then refuses that name for the rest of the hour. No other name is affected, and the back-off streak still applies. It is not counted in the budget, because the staging and production attempts share one `Issue` call and one `cert_failed` whose `issuers` field names the configured issuer, not the endpoint used. In the 3-name table, C is paused at L5 by the budget itself (2 restarts within W), whether or not its event trigger fired. | [the bound](#the-bound-re-derived) (production bullet; 3-name table); D10a |
| 3 | `systems` | **Open question 3: the 30 MiB trigger is replaced by the existing S2 tripwire.** The peak RSS during the 50-name issuance must stay under 80 MB (about 25 MB of headroom above the ≈ 55 MB baseline). Batching stays a fallback only. If the tripwire is crossed, the decision before step 12 must account for two facts: each batch load restarts every unfinished name, so it goes through the restart budget; and a batch is added only by a job, never by an event. | Footprint budget row "Peak, 50 new names"; step 11 Footprint |
| 4 | both | **Open question 1: W = 70 min confirmed by both reviewers.** certmagic's ACME limiter is 10 events per 10 s (`acmeclient.go` L406-410), so the lag at the 200-name cap is about 4 to 7 minutes. The bound holds while the lag is at most W − 60. Step 11 measures the lag from the load to each name's **last** validation. | D10a; step 11 `TestBackToBackLoadsWithTwoFailingNamesStayWithinBudget` |
| 5 | `security` | **The restart budget is keyed by ASCII name**, in a small `acme_restart_log(name, at)` table pruned to W, which replaces the `acme_restarts` column on the `domains` row. Neither removing a domain nor switching its source clears it, so remove-and-re-add or a source round trip cannot reset the budget. Every statement that a switch to an upload clears `acme_restarts` is corrected. | Data model; D10a; step 2 migration 0006; step 7 `TestRemoveReaddAndSourceSwitchDoNotResetRestartBudget` |
| 6 | `security` | **`TestEventSubscribedOnceDeliveredOnce` (`-race`) exercises renewals driven by the maintenance goroutine during reloads**: short-validity Pebble certificates with `renew_interval` under 1 s; the deny plus manager config; reloads without `Stop`. Reference: `security`'s `spike/m4a/zz_secreview_test.go` from the spike review. | step 5 |
| 7 | `security` | **Open question 2: refusing "Try again now" for up to 70 min is accepted.** The refusal shows the absolute UTC time it becomes available. It is sound only because of item 5 (the budget cannot be reset by removing and re-adding the name). | D10; copy table `acme_paused`; actions table `domains.retry` |
| 8 | `security` | **Open question 6: a citable paused-identifier sample is required before release, in step 14**, not only by step 7. Boulder's source or Let's Encrypt's published error text is acceptable. The portal host is matched exactly against an allowlist and always shown as cleaned text, never as a link. | D10a "Let's Encrypt's own pause"; step 7; step 14 |

No change was asked for open question 5 (over-counting on a failed load); it stands as written.

## Revision 1 (review fixes)

Round 1. Where reviewers disagreed, the choice and the reason are in the "Resolution" column. `security` and `accessibility` win ties on their own topics. Some resolutions here were changed again in Revision 2 (marked "→ R2").

### `reviewer`

| # | Finding | Resolution |
|---|---|---|
| R1 | Domain load isolation has no mechanism | **Dropped** (agrees with systems S7). The generator alone decides which domains go in (D4). `TestKBadNewDomainsCostAtMostKPlusOneLoads` replaced by `TestGeneratorRejectedDomainCostsNoLoad`. → R2: a failed load now also leaves deploy switches working (D3, Revision 2 Y-S4). |
| R2 | Every reload restarts ACME for failing names | New D10a: failing names are paused before Let's Encrypt's limit. → R2: the pause is applied by a job, never by a deploy. |
| R3 | Staging and internal certificates count as "valid" | D6 "trusted" = in date **and** verifies against the system roots. Staging per domain (D9). |
| R4 | Uploads missing from D6; the "nothing uploaded" handshake | D6 reads the cache **or** the upload map; the manager returns the panel leaf for listed names with no upload. |
| R5 | App domain equal to a `--panel-host` name | Refused at add and left out with `route_error` at boot. |
| R6 | M3b reconciliation changes D11 | `AppColumns()`; uploaded keys count for the start and `admin reset` refusal; `TestGenerateV6Fixture`; separate flag columns. |
| R7 | ADR 0004 change accepted only at the end; D1 vs D12 | The maintainer accepts ADR 0004 addendum B at the step 1 gate; D1 reworded (global deny permission). |
| R8 | HTTP-01 on `:443` behind Cloudflare | Every Caddy HTTP server answers HTTP-01 before its handlers (`caddyhttp/server.go` L709). |
| R9 | Boot order for uploads | Uploads are in the map before the first load that lists them. |
| R10 | Stop rule | Split into named-fallback and no-fallback items. → R2: every V-item is now classified. |
| R11 | V11/V12 scope | Covered. |
| R12 | D12 fallback | A custom `tls.certificates` loader reading the same map. |
| R13 | Step boundary | The uploaded policy moves to step 5. |
| R14 | Missing named tests | Added. |
| R15 | "Try again now" cost and limits | Made a no-reload `Manage` call. → **R2: dropped** (Y-S2); "Try again now" is now the resume path. |
| R16 | Accuracy | IPv6 listener note; Let's Encrypt wording. |

### `security`

| # | Finding | Resolution |
|---|---|---|
| S-1 | "Valid" checks dates, not trust | D6 trusted; staging per domain; never on the panel domain; S-11 condition. |
| S-2 | Agent re-check refuses expired uploads at boot | The agent re-checks structure and safety only; a refused put sets `cert_put_refused`. |
| S-3 | The probe reaches containers and scans the LAN | Private and special addresses are never probed; at most 2 + 2 addresses; `admin` only; fixed nonce shape; new minimal `internal/netpolicy`. → R2: netpolicy's address list widened (X6). |
| S-4 | Open redirect and header injection | Targets from the configured name plus escaped path and query; one Host normaliser. |
| S-5 | Secretbox column class | `AppColumns()`. |
| S-6 | G5 prompt only resets TOTP | A four-item re-secure checklist. → R2: it clears only after re-enrolment on the panel domain (X5). |
| S-7 | Origin detection trusts uploader strings | Recognition by signature against the embedded Origin CA roots. |
| S-8 | Origin copy over-promises | Copy and accepted risk added. |
| S-9 | App domain = `--panel-host` | Refused. |
| S-10 | Plaintext keys in `DATA/caddy` | Inside the encrypted state archive (plan 0010); modes tested. |
| S-11 | Redirect follows a domain that changes hands | No IP redirect after a recent `unauthorized`, `dns` or `connection` failure. |
| S-12 | Sign-in stays open on the IP | Put to the maintainer as QM4a-5 (answered yes). → R2: route list, host set and loopback test made exact (X1–X4). |
| S-13 | "Public IP literals" undefined | Every non-loopback literal. |
| Nits | CAA/DNS text; directory scheme; audit rows; SPA key; exact names; check writes | All adopted. |

### `systems`

| # | Finding | Resolution |
|---|---|---|
| Y1 | Deny permission is global | Global `automation.on_demand.permission` = `serverdock_deny`. |
| Y2 | Waiting names fail the handshake | The manager returns the panel leaf for listed names with no upload. |
| Y3 | Boot order | Decrypt → put → list → first load. |
| Y4 | Manager certificates are never cached | D6 reads the cache or the map. |
| Y5 | "Valid" must be trusted; global staging | Trusted; staging per domain. → R2: D9's eviction reason corrected (Y-S3). |
| Y6 | Reloads reset back-off | D10a; "Try again" changed. → R2: reworked. |
| Y7 | Domain load isolation unreachable | Dropped. |
| Y8 | Panel domain depends on Docker at boot | Base config at `Start` from the database. |
| Y9 | Event path | Injected callback; no deadlock test. |
| Y10 | Heal state on read | Read rules. → R2: `acme_started_at` column (R6). |
| Y11 | Failing names hold goroutines | Measured; Background row. |
| Y12 | V3 answered; non-standard ports | `alternate_port`s. |
| Y13 | V12 answered | Recorded. |
| Y14 | Manager handshake cost | `Leaf` set. |
| Y15 | Allowlist timing | From the committed config. |
| Y16 | Upgrades; doc corrections | Recorded. |

### `footprint`

| # | Finding | Resolution |
|---|---|---|
| F1 | Second ticker | Per-state counts, test, rejected alternative, V15 drop rule, amendment in step 4. |
| F2 | `pki` timer | Golden; Background row; S12 from Pebble. |
| F3 | ARI | Background row. |
| F4 | No-domain estimate unguarded | No-domain golden; S2 at step 4. |
| F5 | S12 method | Specified. |
| F6 | Peak for one name only | N = 10; V20; cap stated. |
| F7 | S4 checkpoints | CI median on every Go step; step 5 stop rule. |
| F8 | S4 burst | `TestS4BurstHostIsAPanelHost`. |
| F9 | Binary method; lazy tables | Specified. |
| F10 | SPA poll | Specified. |
| F11 | Minor | Adopted except deleting stored files (pushed back, see below). |

### Pushed back in Revision 1

- **Deleting a removed domain's stored certificate files** (footprint F11): kept. `footprint` accepted this in round 2.
- **Security S-3(c)**: went further (no private probes at all). `security` agreed in round 2.

## Revision 2 (review fixes)

Round 2 (2026-12-01). **The invariant both `reviewer` and `systems` rely on is now stated in D3: no route-table apply (deploy, switch, rollback, restart, resync) ever triggers a Caddy config load; only admin changes and the pause/resume jobs do.**

### `systems`

| # | Finding | Resolution |
|---|---|---|
| Y-S1 (blocking) | `caddytls.TLS.managing` is an unlocked map; `HasCertificateForSubject` races with `Manage`/`Cleanup` | D6 never calls `HasCertificateForSubject` or reads `TLS.managing`. It uses the package-level `caddytls.AllMatchingCertificates` (takes `certCacheMu`, `tls.go` L925) and decides managed versus uploaded itself (uploaded = the manager map; the file-loaded panel leaf is excluded by its SHA-256). V7 runs `-race` with concurrent reads during loads. |
| Y-S2 (blocking) | `Manage` on a failing name starts a new retry loop each time | **Runtime `Manage`, the `cert_manage` op and V18 are dropped.** "Try again now" is offered only on a Paused name (or one whose rate-limit window has passed) and runs the same path as `domains.resume_acme`: one load, rate-limited. A failing name that is not paused is already being retried; its copy says so. |
| Y-S3 (blocking) | ACME staging and production both get issuer key `""`, so `Cleanup` evicts nothing on a switch | **Staging → production is two loads**: first without the name (so `Cleanup` removes it from the cache), then with the production policy. D3, D9 and tests updated. D9's reason for refusing production → staging is corrected: it does **not** evict either; the refusal stays as a product rule (the production certificate would keep being served until renewal, then be replaced by an untrusted one). |
| Y-S4 (blocking) | A failed config load makes the database and the proxy disagree | (a) The applier **always swaps the table** against the running config, and attempts a config load only when the config hash differs from the **last attempted** hash, so a failed config is not retried on every deploy; the failure is shown in "Needs attention" until a new config loads or the admin presses "Try again" (M3a's retry). (b) If the base config fails at `Start` (for example a deleted `--acme-ca-root` file), the server falls back to the M3b-shaped panel-only base and reports it. `TestFailedConfigLoadDoesNotBlockDeploySwitch`, `TestBaseConfigFailureFallsBackToPanelOnly`. |
| D10a (with reviewer) | Define `paused_until`; rolling hour; boot; ⏸ only when applied; undercount; boot loads | Adopted: `paused_until` defined; **rolling hour** over stored failure times; the applied pause flag is read from the database at boot, so crash-loop restarts stay paused; ⏸ only when the name is out of the applied config; event writes are best effort, so `P = 2` against Let's Encrypt's 5 leaves margin, dropped events are counted, and events before the registry is wired at boot are dropped and logged. **Systems' "evaluate the pause in the generator at every apply" is not adopted**, because it would let a deploy trigger a load; the reviewer's applied-flag design is used instead. A boot with public ports does two loads; **V19 measures with both** (the M3a boot shape is kept, see Pushed back). |
| Trusted names | A trusted name that keeps failing renewal is never paused, and reloads reset its attempts | Stated honestly as an accepted risk (renewal starts with about a third of the lifetime left; no outage while the certificate is valid). The false "bounded by D10a" wording is removed. |
| 7 / R6 | No column for the 15-minute rule | `acme_started_at`, set on add, resume, source switch and test → production switch. |
| R7 part | Present-but-not-publicly-trusted state; trust cache | New state **◇ Not publicly trusted** (non-test domain whose certificate is present but not trusted, for example a private directory); the trust cache is cleared on every load instead of swept. |

### `reviewer`

| # | Finding | Resolution |
|---|---|---|
| D10a (blocking) | The callback must only record counts; the pause must be its own load by a job | The callback records failure times and, when the threshold or a rate limit is reached, enqueues **`domains.pause_acme`** (JobOnly, system invoker, existing scheduler). That job sets the **applied pause flag** through the route lock as one load and schedules `domains.resume_acme`. The generator reads only the flag, never `paused_until` against the clock. `TestDeployAfterPauseRecordedCausesNoLoad`, `TestPauseAppliedByJobAsOneLoad`, `TestPausedUntilPassingDoesNotChangeTheConfigHash`. Added to D3, the actions table and the unattended list. |
| R2 | D7's events fallback silently removes D10a and S-11 | Named replacements: rate limits → a `domains.check_acme` job 15 minutes after `acme_started_at` pauses a name with no present certificate for an hour; S-11 → the redirect needs only `trusted`, recorded as an accepted risk that **`security` decides at the step 1 gate** if the fallback is taken. |
| R4 | Classify V-items | Every V-item has a class in step 1: no fallback (V2, V5, **V6**, V7), named fallback (V4, V8, V11, V14, V15, V16, V19), informational (V1, V3, V9, V10, V12, V13, V17, V20). V4's fallback (HTTP-01 only) and V19's outcome when one restart already exceeds 4 failed validations are written. |
| R5 | Re-secure trigger | Triggered on `trusted(panel domain)`, not "trusted for redirects". |
| R6 | 15-minute rule column | `acme_started_at` (above). |
| R7 | Wording and edge cases | QM4a-5 is answered everywhere; "turning on is refused while trusted"; a waiting name has no map entry, so `present()` is false and `:80` returns the 503 page; a host with no system CA roots makes `trusted()` always false, so `panel.status` says "this server has no system CA certificates" and plan 0009's `doctor` checks roots. |

### `security`

| # | Finding | Resolution |
|---|---|---|
| X1 (must) | Refuse sign-in whatever headers the request carries | The refused routes answer 403 on affected hosts regardless of `Authorization` or cookies; the note now says token-authenticated **action** routes are simply not in the refused set. `TestIPSignInRefusedEvenWithABearerHeader`. |
| X2 (must) | List the routes exactly; enforce in the control plane | Refused: `POST /api/v1/setup/enroll`, `/api/v1/setup/complete`, `/api/v1/auth/login`, `/api/v1/auth/2fa` (recovery codes go through it), **`/api/v1/auth/reauth`**, and the actions `auth.password_change`, `auth.totp_reenroll_begin`, `auth.totp_reenroll_confirm`, `auth.recovery_regenerate`. So existing IP sessions keep read access and non-Sensitive actions only. Logout and `auth.sessions_revoke` stay allowed (removing access always works). Enforced in the control plane on the **matched route** after its own path normalisation, not by a Caddy prefix match. `TestIPSignInRefusalMatchesNormalisedRoutes` (`//`, trailing slash, `%2F`). |
| X3 (must) | Same host set as the redirect | Every panel host except loopback and the panel domain: non-loopback IP literals **and `--panel-host` names**. Test extended. |
| X4 (must) | "Loopback" means the TCP peer | The sign-in exemption needs the TCP peer to be loopback **and** a loopback Host. The control plane already receives the peer from Caddy in the single `X-Forwarded-For` value that Caddy always overwrites (M2, G2), so no new header is needed. The GET redirect exemption stays Host-based. `TestRemoteClientWithLocalhostHostIsNotExempt`. |
| X5 | Checklist clears only after re-enrolment on the panel domain | The audit row of `auth.totp_reenroll_confirm` records the request Host; the checklist clears only when it is the panel domain. Copy: "do this at https://<panel domain>". (X2 already refuses re-enrolment on IP hosts.) |
| X6 | netpolicy gaps | IPv4-mapped IPv6 is unmapped before classifying; refused: everything in the IANA IPv4 and IPv6 Special-Purpose Address Registries that is not globally reachable, NAT64 (`64:ff9b::/96`, `64:ff9b:1::/48`), 6to4 (`2002::/16`), Teredo (`2001::/32`); `Dialer.Control` re-checks after unmapping. Test cases added. |
| X7 | Removing an upload needs more than `admin` | When an upload exists, `domains.use_automatic` and `domains.remove` run an inside-the-action check (QM3b-11 mechanism): fresh 2FA, tokens denied, audited denials. |
| X8 nits | Nonce, name validation, `Verify` inputs, directory change | The nonce is crypto-random per probe, generated by the control plane, never caller-supplied; `domains.check` validates `name` with D16 before any lookup; `trusted()` calls `Verify` with `DNSName` = the name, intermediates from the cached chain and the current time, cached by (SHA-256, name); the `--acme-directory` help and docs say changing it after the panel domain is HSTS-pinned replaces the panel's certificate. `acme.set` stays `admin` and **must become Sensitive if it ever gains a directory or issuer field**. |

### `footprint` (APPROVE; nits)

| # | Finding | Resolution |
|---|---|---|
| F1 | Rate-limit wording; removal drops in-memory state | "5 certificates per exact set of identifiers per 7 days" (with Caddy's one name per certificate, that set is the one name). Removing a domain drops it from the managed cache (`Cleanup` → `RemoveManaged`) and from the upload map; only the files on disk stay. |
| F2 | "Up to two" ticker goroutines | Fixed in "Raises idle RAM?". |
| F3 | Cap consistency | The 200-domain cap appears in D16, the budget table and R11 together. |

### Pushed back in Revision 2

- **Building public ports into the base config so boot is one load** (systems, offered as an option). Not done: M3a's boot loads the panel alone first so a taken port can never stop the panel from starting, and its bind isolation runs in the route apply. Moving ports into `Start` would put bind failures on the path whose fallback is "panel only", dropping every domain because one port is taken. V19 measures the two boot loads instead, as systems allowed.
- **An install-wide minimum interval between loads** (reviewer and systems, offered as an option for trusted names). Not done: it would delay an admin's deliberate change with no outage to prevent (a trusted certificate keeps serving). Recorded as an accepted risk instead.

## Revision 3 (final review fixes)

Round 3 (2026-12-01): `reviewer` and `security` APPROVE with conditions, `footprint` approved in round 2, `systems` REVISE on two items. All applied.

| From | # | Finding | Resolution |
|---|---|---|---|
| `systems` | 1 | The panel-only boot fallback doesn't survive the next load; after one failed domain-set load, later port changes fail too | **General one-level fallback (D3):** when a load that includes the TLS/domain part fails, the applier tries once more with the same config **minus the TLS/domain part** (M3a's panel-plus-ports shape, keeping the current table). If that works it is committed and the TLS/domain part shows `proxy_config_failed`. One extra load, only on failure. The boot fallback (D4) is the same rule. `TestBadACMESettingsAtBootStillServePublicPorts`, `TestPortChangeAfterFailedDomainLoadStillApplies`. |
| `systems`, `reviewer` | 2 | `domains.pause_acme` must re-check when it runs | Under the route lock the job does nothing unless the domain still exists, is still `cert_source = 'acme'`, is neither `trusted` nor `present`, and has no `cert_obtained` newer than the failure that queued it. `domains.resume_acme` does nothing for a removed or uploaded domain (D10a). `TestPauseJobSkipsANameThatGotACertificate`. |
| `reviewer` | 3 | A pause load that fails | ⏸ is read from the **last successful config** (the applier's committed state), not from `acme_paused` (D10). `TestPauseNotShownWhenItsLoadFailed`. |
| `reviewer` | 4 | `acme_rate_limited` always shows ⏸ | ⏸ only for a paused name; a trusted name whose renewal is rate-limited shows ▲ with the same text. |
| `security` | C1 | `trusted_proxies` must never be set | D2 and the security notes: the HTTPS server (and every server) never sets `trusted_proxies`; Phase 2 must handle app client IPs per route, never server-wide. Step 4: a golden assertion with domains configured, and `TestForgedXFFOnSocketIgnoredByCaddyOverHTTPS` with an app domain present. Hand-off note for the Phase 2 Cloudflare work. |
| `security` | 6 | Events-fallback risk | **Accepted by `security`**; written into the accepted risks with the lapsed or transferred domain named. If V8 fails, step 1's notes say so; step 1 may also evaluate the middle option (stop the redirect while the panel certificate is in its renewal window and no newer certificate shows). |

## Revision 4 (step 1 spike results)

Run on 2026-12-02 against Caddy v2.11.9, certmagic v0.25.6 and Pebble v2.10.1 (built from the module-cache source that `go.sum` already pins; no image or binary was downloaded). Code, results and goroutine dumps: `spike/m4a/` (build tag `m4aspike`, one test per process, `spike/m4a/run.sh`; `results.txt` is one full run, `-race` everywhere except V20's memory figure). **No product code changed.**

**Gate outcome.** No STOP: V2, V5, V6 and V7 held. Named fallbacks taken: none. **V8's assumption failed as written** (the config-driven event subscription has a data race in Caddy) and has a **verified workaround that is not the D7 fallback**: it needs a decision (see "Decisions for the maintainer and reviewers"). V15 resolves to "keep the amendment". Five findings outside the V-list matter for later steps (E1 to E5 below).

### V1 to V20

| V | Class | Held? | Finding | Evidence |
|---|---|---|---|---|
| V1 | info | yes | The ACME issuer, `pki`, `caddyevents` and certmagic are linked today: a build of `./cmd/serverdock` contains `caddytls.(*ACMEIssuer)` (15 symbols), `caddypki.(*PKI)` (15), `caddyevents.(*App)` (10), `caddytls.AllMatchingCertificates` (2), `certmagic.(*ACMEIssuer)` (43). No rule 4 row. | `go list -deps ./cmd/serverdock`; `go tool nm` counts |
| V2 | **no fallback** | **yes** | `automate` names are managed and issued with `automatic_https: {disable: true}` on every server. | `TestV2V5V8V13`: `good.example.com` gets a Pebble certificate |
| V3 | info | yes | HTTP-01 is answered on a TLS server whose `automatic_https` is disabled: a plain listener 308-redirected Pebble's HTTP-01 request to the HTTPS server, which answered it, and the certificate was issued with TLS-ALPN-01 off. Source: `server.go` L709 runs `HandleHTTPChallenge` before the routes. The policy used is the one for the request `Host` (`tls.go` L810-L840). | `TestV3HTTP01AnsweredOnHTTPSServer` |
| V4 | fallback: HTTP-01 only | **yes** | TLS-ALPN-01 works through our connection policy (`tls1.2` minimum, `default_sni`/`fallback_sni` = `localhost`, h1+h2): certificate issued with HTTP-01 disabled, 0 HTTP-01 fetches at Pebble. The fallback is not needed. | `TestV4TLSALPN` |
| V5 | **no fallback** | **yes** | `caddy.Load` with one good and one failing name returns in 4 to 13 ms with no error, in every one of 6 loads; issuance is asynchronous. **Only a missing `trusted_roots_pem_files` file fails a load.** A dead directory, an `http://` directory, an e-mail without `@`, an e-mail with a newline and an uppercase name all load and fail later at the CA (`invalidContact`, connection). So D3's example "an ACME email Caddy rejects" is wrong: Caddy does not reject it (E2). | `TestV2V5V8V13`, `TestV6V19...`, `TestV5BadInputsAtLoad` |
| V6 | **no fallback** | **yes** | Over 6 loads (two "boot" loads, two unrelated name additions, an e-mail change, a removal) with one failing name: the good name's certificate was never dropped or re-issued (1 Pebble validation, 1 issuance for it in total), and 2,235 concurrent handshakes during the loads saw 0 failures and 0 panel-leaf answers. Unrelated names issue once each. **Failing name: 2 failed validations and 2 orders per load restart, 12 over the 6 loads** (see V19). | `TestV6V19ReloadsWithAFailingName` (`-race`) |
| V7 | **no fallback** | **yes** | 13,932 `caddytls.AllMatchingCertificates` calls (8,361 matches) from 8 goroutines while 40 loads changed names and issuer settings: no race reported. Cost: about 2.7 µs, 448 B and 5 allocations per call (2.4 µs, 96 B and 4 allocations with no match), because the lookup is a map read per label with a wildcard probe. A single uncached `x509.Verify` against the system pool costs about 210 to 320 µs (failed-verify path), so D6's cache by (SHA-256, name) is needed. **The race detector did find a different race** (E1), unrelated to this call. | `TestV7AllMatchingCertificatesRace` (`-race`) |
| V8 | fallback: D7 | **partly (see E1)** | Names and payloads: `cert_obtained` data = `renewal`, `identifier`, `issuer`, `storage_path`, `private_key_path`, `certificate_path`, `metadata_path`, `csr_pem` (and `remaining` on renewal); `cert_failed` data = `renewal`, `identifier`, `issuers` (list), `error`. **`error` is a Go `error`**: `errors.As(err, &acme.Problem{})` works (types seen: `urn:ietf:params:acme:error:connection` status 400 and `...:unauthorized` status 403), so rate limits can be classified without string matching. `Emit` is **synchronous in certmagic's goroutine, and `cert_obtained` fires before the certificate is cached**: a handler that sleeps 1.5 s delayed the first served certificate by 1.55 to 1.58 s. The 2 s bound in D7 therefore also bounds that delay. **`Emit` skips its handlers once the load's context is cancelled** (`app.go`, the `ctx.Done()` check before each handler), so an event from an issuance that a later load cancelled is not delivered (the logs show `job failed ... context canceled`). **The assumption that a config subscription is usable failed: E1.** | `TestV2V5V8V13`, `TestV8EmitIsSynchronousAndErrorsClassify`; `tls.go` L1087-L1090; certmagic `config.go` L771-L806, L1097-L1133 |
| V9 | info | yes (copy) | **Let's Encrypt:** attempt 0 of each issuance cycle goes to production, **every retry goes to staging first** (`acmeissuer.go` L448 `useTestCA := attempts > 0`, `acmeclient.go` L178), and a staging success is followed at once by a production attempt (L398). certmagic fills `TestCA` only when the CA is Let's Encrypt production (L194-L199) and Caddy passes `TestCA` through unchanged (`caddytls/acmeissuer.go` L258). **A custom `--acme-directory` has no test CA, so each retry hits the same directory** (retry intervals 1, 2, 2, 5, 10, 10, 10, 20 min..., `async.go` L260). So only the first attempt per load reaches Let's Encrypt production; for a custom directory every attempt counts. | source lines above |
| V10 | info | yes | Goroutines in the test process (9 at baseline: 2 listeners, `maintainAssets`, harness): +2 for the first managed name (the shared ACME rate-limiter loop and a connection of the ACME client), +3 for two; **per failing name +1 `doWithRetry` (waiting on its 60 s to 30 min timer) and +1 `keepLockfileFresh` (5 s loop)**; both together: 15 (0/1), 19 (0/2), 17 (1/1), 20 (2/2). The `pki` app (internal issuer) adds +1 (`maintenanceForCA`, a ticker loop). The always-on `maintainAssets` goroutine carries a 10-minute renewal ticker and a 1-hour OCSP ticker (stapling is disabled but the ticker stays); **ARI is refreshed from that renewal tick** (`maintain.go` L169-L173, only when the stored `RetryAfter` has passed), with no goroutine of its own. After `caddy.Stop` 4 more than baseline remain (harness goroutines; not examined further). Dumps: `spike/m4a/testdata/`. | `TestV10Goroutines` |
| V11 | fallback: the loader (D12) | **yes** | The manager with the global deny works with our `default_sni`/`fallback_sni`: an uploaded name gets the upload; a listed name with no entry, an unlisted name, a subdomain of an uploaded name, no SNI and SNI `localhost` all get the panel leaf; **0 Pebble orders**, 0 deny calls. A map swap changes the next handshake with no load; removing the entry returns the panel leaf at once. **A nil answer from the manager makes the handshake fail** (the deny runs once, `tls: internal error`), which confirms why D12 returns the panel leaf. The fallback is not needed. | `TestV11ManagerWithDeny` |
| V12 | info | yes | Automatic to uploaded: the upload is served from the first handshake after the load (no moment where the old managed certificate wins was seen) and stays. Uploaded to automatic: the previously stored managed certificate is served at once with no new order; a name that never had one gets the panel leaf until issuance succeeds. | `TestV12SourceSwitch` |
| V13 | info | yes, with one exception | Storage root and every directory 0700; account key, certificate, key and metadata files 0600 (`filestorage.go` L82-L86). **Lock files `locks/*.lock` are 0644** (`filestorage.go` L411) inside a 0700 directory. The step 8 test should assert 0700 directories and 0600 for files other than `locks/`. | `TestV2V5V8V13` listing |
| V14 | fallback: no CAA / rule 4 row | **yes** | `golang.org/x/net/idna` (90 symbols) and `github.com/miekg/dns` (4) are in today's binary. No fallback, no rule 4 row. | `go tool nm` |
| V15 | both acceptable | **keep the amendment** | One server cannot hold plain-HTTP public ports and TLS domains: Caddy loads it, but the connection policy wraps **every** listener (the plain port answers "Client sent an HTTP request to an HTTPS server"). So the ports server stays separate and the plan 0002 rule 3 amendment lands in step 4 as written. (Sharing the panel's `reverse_proxy` with route B does work technically, one handler with `dial {http.vars.sd_upstream}` serving a unix socket and a TCP upstream, and stays rejected for the reasons already given.) | `TestV15OneServerOneReverseProxy` |
| V16 | fallback: clock hook | **yes** | Pebble's profile `validityPeriod` is honoured (44 s certificate). With `automation.renew_interval: 2s` (**test config only**) certmagic renewed it 4 to 33 s after issuance (ARI-dependent) with `cert_obtained renewal=true`, so the expiry test needs **no clock hook**. challtestsrv's default AAAA `::1` is dialed first by Pebble (`va.go` `resolveIP`; a failing name mapped to `::2` fails with "Failed to connect to [::2]:28443"). Both challenge ports work through `alternate_port`. | `TestV16ShortValidityRenewal`, V3, V4, V6 |
| V17 | info | yes | A wildcard `tcp` listener has `IPV6_V6ONLY=0` and answers on `127.0.0.1` and `[::1]` (measured on darwin/arm64; Go's `ipsock_posix.go` sets it the same way for Linux). `TestListenersAcceptIPv6` should also run on the Linux CI. | `TestV17WildcardListenerDualStack` |
| V19 | fallback: one challenge type | **yes: no fallback** | **A failing name costs 2 failed validations per load restart**: TLS-ALPN-01 first, then HTTP-01, each in its own order (acmez retries with the other challenge type on `connection`, `dns`, `unauthorized`, `tls` and `serverInternal` problems, `client.go` L124 and L584; at most 3 orders). **One `cert_failed` event per restart.** The two boot loads therefore use **4 failed validations**, exactly the 4 the plan allows; the pause load (a third load) takes the name out of the config. **One restart does not exceed 4, so the fallback is not taken.** Retries after the first attempt go to staging for Let's Encrypt (V9). **There is no headroom**: if the boot-time event is dropped (D7: events before the registry is wired) and an admin changes anything before the second event, a third restart reaches 6, above Let's Encrypt's 5, and the rate-limit branch of D10a handles it. *(Revision 5: the reviews showed this is worse once two names fail or loads come close together; D10a's restart budget now bounds it without events. See [the bound, re-derived](#the-bound-re-derived).)* | `TestV6V19ReloadsWithAFailingName`: per load "bad validations=2 INVALID=4 (2 authz + 2 order lines) orders=2" |
| V20 | info | yes | certmagic runs up to 1,000 issuance jobs at once (`async.go` L14). Ten names issued together in 3.4 to 5.2 s; goroutines 4 to 37 at the peak; Go heap in use +4.7 MiB at the peak (no `-race`). Matches the plan's "at most 5 MB for one; report for 10" budget row. | `TestV20IssuanceConcurrency` |

### Findings outside the V-list

| # | Finding | Evidence | Consequence |
|---|---|---|---|
| **E1** | **Caddy's events app has a data race.** Caddy starts apps in map-iteration order (`caddy.go` L446); the events app applies `subscriptions` in its `Start` (`caddyevents/app.go` L148 to L185), while certmagic goroutines started by the tls app's `Start` call `Emit`/`ShouldEmit`, which read the same map without a lock (L208, L230). With a config subscription the race detector reported it in about one run in three (5 of about 15 runs with `-race`; 5 reports in `TestEventsViaConfigControl`). In a production build the same accesses can overlap in the first milliseconds after a load and would be a "concurrent map read and map write" crash of the whole process. **Workaround verified:** subscribe from a module's `Provision` (`ctx.App("events")` then `app.On("cert_obtained", h)`), which runs before any app starts: 25 loads with managed and failing names under `-race`, 0 reports, all events delivered (systems re-run: 30 of 30 with a 20 s window, latest 2.58 s after the load). **Security's production-shape run** (deny plus manager, reloads without `Stop`, renewals during reloads, `-race`): 0 races; 1 handshake dropped at a reload instant, which is the known Revision 9 behaviour. | `results.txt` (`TestEventsViaConfigControl` fails, `TestEventsSubscribedInProvisionHaveNoRace` passes); `modules_test.go` `Deny.Provision` | D7 and step 4 and 5: subscribe in `Provision`; no `apps.events.subscriptions` in the config; a `-race` test of the subscription. If the maintainer does not want a Provision-time subscription, the D7 fallback (no events) is the only other safe path. |
| **E2** | **Caddy expands `{env.NAME}` and `{file.PATH}` placeholders in the ACME issuer's e-mail, CA and test CA** (`caddytls/acmeissuer.go` L136 to L160), and in `automate` and policy subjects (`tls.go` L241, `automation.go` L187). `{env.SPIKE_PROBE}` as the e-mail reached the CA as `probe-value`. | `TestEmailPlaceholderIsExpanded` | A boundary rule, not a risk if kept: e-mail, directory URL and domain names must never contain `{` or `}`. `TestEmailOptionalAndValidated` and `TestACMEDirectoryMustBeHTTPSExceptLoopback` must include braces; add a golden test that no generated issuer or subject value contains `{`. |
| **E3** | **Names Caddy treats as local (an IP literal, a name with a space, a wildcard, an empty name) made the `pki` app try to install its local CA root into the host trust store with `sudo`** (`pki.ca.local ... installing root certificate`; it failed here only because no terminal was available). This happened in the first run of `TestV5BadInputsAtLoad` and in V10's internal-issuer scenario. The committed tests no longer use such names, and the internal-issuer scenario sets `install_trust: false`. | first-run logs (not kept); `v5b_test.go`, `v10_test.go` | D16 must keep those names out of `automate` (it does), the generator must be unit-tested to refuse them, and `--tls-issuer internal` must set `install_trust: false` (D9 says so; `TestInternalIssuerNeverInstallsTrust` covers it). `TestNoPKIAppUnlessInternalIssuer` stays. |
| **E4** | certmagic picks the account e-mail of a **second** account-less name from the most recent folder under `users/`; during a concurrent first registration that folder is `default` and the account can be registered as `mailto:default`, which the CA rejects, after which certmagic remembers `default` for the process (`account.go` L229-L262, L345, L474). **Seen once** in a long V10 run (two failing names, then every later fresh-storage issuance in that process failed with `invalidContact`); **not reproduced** in 32 targeted runs (20 with two good names, 12 with two failing names, fresh storage each). | one occurrence in the earlier full run (not kept); `TestNoEmailTwoNamesFreshStorage`, `TestNoEmailTwoFailingNamesFreshStorage` | Low likelihood (first start with two or more domains and no e-mail). Mitigations for the plan owner to choose: a recorded e-mail is optional by QM; the first start with several names and no account could issue the first name before the others; or set `account_key`. A `cert_failed` with `invalidContact` should show a clear message and "Try again" must work after a restart. |
| E5 | The spike used Pebble v2.10.1 **built from the pinned module source**; the official `ghcr.io/letsencrypt/pebble` image was not pulled, so the CI image itself is untested by the spike (same version). The `-mod=mod` build added an indirect `go.mod` line, which was reverted. | `spike/m4a/README.md` | Step 11's CI harness should pin the image to v2.10.1 by digest and run the same tests once. |

### Decisions for the maintainer and reviewers

*(Revision 5: the maintainer accepted decision 1 conditional on Revision 5 (ADR 0004 addendum B is marked accepted) and took decision 2 as the Provision-time subscription. Every item in lists 3 and 4 is applied. See [Revision 5](#revision-5-step-1-spike-reviews).)*

1. **ADR 0004 addendum B** (D1, D2, D3, D12 and the event subscription) is drafted in `docs/decisions/0004-embedded-caddy.md` with status **proposed**. **The maintainer must accept it before step 2 starts.** Nothing in the spike contradicts D1, D2, D3 or D12.
2. **V8 and E1:** accept the **Provision-time event subscription** (recommended; D7 stays otherwise) or take the **D7 fallback** (no events; `security` already accepted its risk in round 3). Needs `reviewer` and `systems` sign-off on the changed D7 text.
3. **Decision text that must change** (for the planner to edit in a Revision 5 after the gate; not edited here):
   - **D3**: the example "an ACME email Caddy rejects" (V5); only a missing CA-root file fails a load.
   - **D7**: the subscription mechanism (E1); the note that a slow callback delays the first served certificate by its own duration (V8); classify `error` with `errors.As(acme.Problem)`.
   - **D9, D10a**: the 2 failed validations per restart and the staging-first retries (V9, V19); `P = 2` stays but has no headroom, so keep the "pause load is a third load" order and the rate-limit branch; for a custom directory every retry counts.
   - **D9 and the settings text**: e-mail and directory refuse `{` and `}` (E2).
   - **D16 and step 4**: a unit test that the generator never emits a name Caddy treats as local (E3).
   - **D19 and step 8**: lock files are 0644 in a 0700 directory (V13).
   - **Entry gate item 4 and step 1**: the findings are Revision 4, not Revision 3 (only these two references were edited).
4. The step 11 and 4 test lists gain: the subscription `-race` test (E1), the placeholder and brace refusals (E2), the generator refusal (E3).

## Revision 12 (step 14 record and close)

2026-12-02. Step 14 ("Record and close") on branch `m4a-close`, created from local `m4a` at `dd0012b`. **No plan decision changed.** This revision does not include the UI branch's re-review fixes (Revision 11, `m4a-ui`); it touches no file under `web/` or `.github/`. M4a is **implemented and not merged** (PR #35); it is not "built" until it merges, and **it is not ready to release** (see "Still open").

### Commits

| Commit | What |
|---|---|
| `ba6c175` | the paused-identifier fixture and its tests, the `SD_PEBBLE_LAG_NAMES` test parameter, the `tlsgen.go` and `problem.go` comments |
| `249b8eb` | `docs/security.md` (Draft 6), `docs/architecture.md`, ADR 0004 status, plan 0002, roadmap, research 05, the M4a screen-reader checklist, CHANGELOG |
| `838f149` | the site: M3b done, the features page, `home.spec.ts` |
| `189b6f3` | Plan 0006 Revision 12 and the Status line |
| (fix round, one or more commits after the merge of `m4a`) | the fix round below |

### Fix round (the five reviews of step 14)

`m4a` was merged first. Done: the page-weight ceiling and text (F1); the 200-name wording, VmHWM and release-number placeholders (F2, F3); the Poller and bound text in `docs/architecture.md` (F4, Y6, Y7); the failed-load findings, the renamed tests and the reworded `msgRenewalStopped` (Y1); the restore now always happens in the same call as the failure, with `TestRestoreHappensInTheSameCallEvenWithACancelledContext` (Y2); the lag and paused-untried follow-ups and the "Still open" section (Y3 to Y5); the README (Y8); the asset table, the sibling-subdomain risk and the Panel address hint (S1, S2); `TestM4aSystemOnlyActionsAreConsoleOnlyAndListed` (S3); the Features copy (S4); the window wording (S5); the upstream drafts without project details (S6, R9); the close-out, squash message and the two paused-identifier standards (R3 to R5); stale `:80` and Locker wording, the lag test comment, the CHANGELOG and the security intro (R7, R10 to R12); the screen-reader checklist rewritten in the M3a form (A1 to A7). `domains.pebble.spec.ts` now picks authenticator codes from strictly rising windows (the CI failure of run 46845633194); it passes locally on desktop against Pebble built from the module cache. R8 and R1 and R2 were reviewer text points covered above.

**Second fix round (the `systems` re-review of Y2):** the cancelled-context branch now records a failed domain-part attempt (`attemptedHash`, `tlsFailed`, `cfgErr`) as the fallback path does (recording `failedKey` broke M3a's resend of a cancelled ports-only sequence, `TestTableAndConfigNeverDivergeAfterAFailedLoad`), so the next apply of the same rejected state loads nothing (`TestRestoreHappensInTheSameCallEvenWithACancelledContext` re-applies the same bad state and expects 0 loads and a non-empty ConfigError; removing the recording fails it); the comment says the restore takes no context and is bounded by Caddy's grace period (10 s), so shutdown can wait about 10 s longer; the accepted edge that a cancelled call can make 3 loads (attempt, bind-isolation retry, restore) while the control plane records a worst case of 2 restarts is in `docs/architecture.md` and `docs/security.md`; the doubled bullet is fixed; the Revision 8 recovery-load row in D3 is marked superseded; the source-reading caveat and "reworded" notes are in place.

### What was done

| Step 14 item | Where | Done |
|---|---|---|
| `docs/security.md` | header (Draft 6), trust-boundary rows for `:80` and `:443`, row 93, the A2 row, rule 12, G5 and G15, a new "M4a surface" section, "Added by M4a" accepted risks, the unattended list, a new "M4a close-out status" | Row 93 is **Built** with its tests; rule 12 is rewritten per D1 (explicit names, global deny; the old "gated by our DB" wording is retired); G15 is **closed** and G5's M4 part is **built**, both with test names; the accepted risks are below; the unattended list now holds `domains.record_cert_event`, `domains.pause_acme`, `domains.resume_acme` and `panel.record_keep_ip_flag` (all four are system-only mutates, so the destructive count stays three; `TestEveryUnattendedDestructiveActionIsListedInTheThreatModel` still passes) |
| Accepted risks (every "accepted risk" and "for step 14" note in this plan) | `docs/security.md` "Added by M4a" | secure_delete and the write-ahead log (Revision 6 review fixes, item 7); the SNI white-space matcher gap; a paused panel domain (availability); routes not read by the on-link checks (Revision 9 review fixes, item 2; the brief said Revision 6, it is Revision 9); **I1** (Revision 10 review fixes, item 16); the ~10 ms window of the previous config (Revision 10 review fixes, item 19, worded as the brief gave it); the restart budget committed before a load and "Try again now" refused up to 70 minutes; production tried straight after a staging success (outside the hard bound, 8 in an hour); trusted names restarted by every load and no minimum interval between loads; E4 `mailto:default`; best-effort events; an expired upload served; an Origin certificate does not hide the origin; Cloudflare addresses as client IPs; the plain-HTTP "being set up" page; no view of a cloud firewall; an IP session keeps read access; `DATA/caddy` unsealed and stored certificates of removed names; a restore without `DATA/caddy`; the diagnostics' resolver limits. **Superseded, written as such:** "the old managed certificate may be served for a moment" (Revision 7 review fixes, item 16) and "the panel domain is exempt from the budget" (reversed by Revision 10 review fixes, item 2) |
| ADR 0004 addendum B status | `docs/decisions/0004-embedded-caddy.md` | It was already accepted; an "Implementation status" paragraph records what the build confirmed and the three things it added (the catch-all policy, the restore load, the upload-wins policy) and the 10 ms window |
| `docs/architecture.md` | the Proxy row (the "on-demand" wording), the control-socket section, new "Domains and HTTPS (M4a)" with "The proxy shape", "What reloads the proxy" (the invariant and the table), "Storage and backup" and "Caddy upgrade checklist"; the scheduler row and the SPA timers in Background work | The four checklist items are as the plan lists them: the provisioning order with the subscription `-race` test (`TestEventSubscribedOnceDeliveredOnce`); the catch-all policy with `TestALeftoverManagedNameIsNeverRenewedOrSentToACA`; whether the restore load is still needed; `TestLagAtFiftyFailingNames` when certmagic's limiter changes |
| The `disable_storage_clean` comment | `internal/agent/proxy/tlsgen.go` (comment only) | **The comment is in `tlsgen.go`, not `proxy.go`** (it moved when step 4 split the tls app out). The old "manages no certificates" reasoning is gone; it says why storage is kept on purpose |
| Plan 0002, the roadmap, research 05, the screen-reader checklist, the `SD_FQDN` release note | `docs/plans/0002-phase-1-mvp-solo.md`, `docs/roadmap.md`, `docs/research/05-phase0-measurements.md`, `docs/accessibility/m4a-screen-reader-checklist.md` (new), `CHANGELOG.md` | The `SD_FQDN` note is the first bullet of a new "Upgrade notes (M4a)" with the other user-visible changes. The checklist is new (the M3a file is for M3a) and its result is PENDING |
| M3b done flip | `site/src/data/status.json`, `docs/roadmap.md`, plan 0002, `site/src/pages/features/index.astro`, `site/e2e/home.spec.ts` | M3b is "done"; the roadmap says "built in M3b" and "merged by PR #15"; the M3b boxes that are fully M3b's are ticked; M4a stays "next" and is worded "implemented in M4a (PR #35, merge pending)", never "built in M4a". The features page says private images work with saved registry credentials stored encrypted and that Docker Hub private images are not verified with real credentials; the M3b "Planned" line moved into "Works today" as a "Service settings" paragraph; `Works today (M1 to M3b)` and "What's next" starts with M4a |
| Page weight | `site/budgets.json` | `/docs/security/` first measured 80,173 B gzip with the full text (over the then 79 KB exception), was cut, and after the fix round (more text, S1/S2/R6 and others) measures **79,342 B** with `node site/scripts/page-weight.mjs site/dist`. The coordinator's number after the site redesign was 78,939 B. **Footprint sign-off: the ceiling is raised to 85 KB, the last raise** (`site/budgets.json`, roadmap, plan 0014); the split is the first step of whichever plan next grows `docs/security.md` (a model page plus an as-built evidence page, the old anchors kept as stubs, with a test that they resolve) |
| The Let's Encrypt sample | `internal/domains/testdata/paused_identifier.txt` and `paused_identifier_staging.txt` | See "The paused-identifier sample" |
| The 200-name lag | `cmd/serverdock/pebble_proc_test.go` (a test parameter) | See "The 200-name lag" |
| Upstream reports | this revision | Three drafts below; **nothing was posted** |
| The manual real-domain check | this revision | **BLOCKED**, checklist below |
| Squash-merge message | this revision | Below |

### The paused-identifier sample

**Result: a citable sample was found; the production host `portal.letsencrypt.org` is supported by user reports of real error texts (not by Boulder's source). Staging uses another host, which is not on the allowlist.** Retrieved 2026-12-02.

- **Boulder** (`letsencrypt/boulder`, `main` at `9459cb5d6f37a296c13ccc5e778ebdcfe49699d3` by `git ls-remote`; `probs/probs.go`, `wfe2/wfe.go` and `unpause/unpause.go` were fetched from that commit and compared with the first fetch: identical): the problem type is `rateLimited` (HTTP 429), the detail is "Your account is temporarily prevented from requesting certificates for %s and possibly others. Please visit: %s%s?jwt=%s" with the names joined by ", ", and the path is `/sfe/v1/unpause`. The host is Boulder's configuration, not its source.
- **Real error texts in the Let's Encrypt community forum** (user-pasted logs, so not our own capture): production `https://portal.letsencrypt.org/sfe/v1/unpause?jwt=...` in topics 252008 (certbot, 2026-10-09), 245721, 245487, 242105 (from a capture of the HTTP 429) and 235381; the type with the first sentence on production in topic 244505 (lego, 2026-01-12); several names in one message in topic 252369; **staging** `https://portal-staging.letsencrypt.org/sfe/v1/unpause?jwt=...` with the full line and the type in topic 243245 (2025-11-22). Let's Encrypt's own description is at `https://letsencrypt.org/docs/rate-limits/` ("an error containing a link to our Self-Service Portal"; it does not print the host).
- **What changed:** `paused_identifier.txt` now carries this text (domains and token replaced; it keeps the multi-name form) with every source and the Boulder commit in its header; the test no longer demands the word "synthetic" and now demands the sources, the commit and the date. A second fixture, `paused_identifier_staging.txt`, and `TestLetsEncryptStagingPauseIsAnOrdinaryRateLimitToday` pin that a staging pause is an ordinary rate limit today. The comment on `pausedPortalHosts` in `internal/domains/problem.go` was updated (comment only). Tests run: `go test ./internal/domains` and the `internal/deploy` tests that name the paused identifier.
- **What it does not prove:** the JSON bytes of a response were not seen (the shape is Boulder's source); the posts are users' pastes. Several 2026 posts report "Invalid unpause URL" for a truncated or expired link, which is why the portal address is shown as text only.
- **Release gate:** two standards apply. The plan's own (Boulder's source or Let's Encrypt's published text) is met for the type, the sentence and the path. The host rests on **user reports**, which `reviewer` finds enough to lift the production block. **The decision stays with the maintainer** (open question 1), who also decides about the staging host.
- **`acme_contact_default` (Revision 9, review fix 18)** still rests on the hand-written fixture `testdata/problems/contact_default.json`; Pebble's real text for it is recorded (`contact email "default" is invalid`), Let's Encrypt's is not. Not confirmed; the classifier matches `@default` and `mailto:default` besides Pebble's wording.

### The 200-name lag

One run on 2026-12-02: `SD_PEBBLE_MEASURE=1 SD_PEBBLE_LAG_NAMES=200 go test -count=1 -v -timeout 40m -run '^TestLagAtFiftyFailingNames$' ./cmd/serverdock`, with Pebble and challtestsrv built from the module cache (`spike/m4a/README.md`) and no `-race` (as the CI measurement step). The only change needed was a test parameter (deviation 3); no product code changed.

**The run did not complete: 191 of 200 names were measured, and the test's own number does not exist.** VmHWM at 200 names was not measured (the 80 MB figure in the budget table is an extrapolation at the S2 tripwire, never a result). It waits until every name has two failed validations, and 9 of the 200 names never logged a failed attempt (lag051, lag110, lag135, lag140, lag166, lag179, lag184, lag186, lag196). I stopped the run at 20 minutes (SIGTERM; its own wait would have ended at 25). The figures below come from the test's own log: certmagic's `will retry` line is one name's first failed attempt (its TLS-ALPN-01 and then its HTTP-01 validation), measured from the first log line, which is within about a second of the start.

| 191 of 200 names, first failed attempt after the start | Time |
|---|---|
| 25 % | 43 s |
| median | 93 s |
| 75 % | 142 s |
| 90 % | 163 s |
| **last** | **223 s (3 min 43 s)** |

- That is 0.86 names a second, against 1.19 a second at 50 names (42 s): **about 1.4 times slower per name than the linear estimate**, and 223 s for 191 names where Revision 10's estimate for 200 was 169 s (linear) or about 190 s (plus 12 %). Extending the rate to the last 9 names gives about 233 s. **W = 70 minutes holds for the 191 measured names** (3 min 43 s against the 10-minute limit); the lag after the loads at about 3 and 5 minutes was **not measured**.
- **A finding the 50-name run could not show.** Two loads cancelled in-flight attempts: one at about 3 minutes (200 attempts ended with `job failed ... context canceled`) and one at about 5 minutes (79 more). The first is most likely the install-wide pause job (debounced 2 minutes after the first qualifying failure, then the route lock and the scheduler). At 200 names the first restart's queue behind certmagic's limiter (about 4 minutes) outlasts that debounce, so the pause load restarts names that were still waiting, and the restart budget (it counts restarts, not validations; Revision 10 F3) can pause a name before it was ever tried. The nine names are probably that case (**an inference, rows not inspected**: the test's data directory is removed at the end). That the bound of 4 validations is never exceeded is **unverified** (fewer validations are expected, not more). **Pre-release follow-up:** re-run with the data directory kept, or log the paused set at each load, to confirm the 9 had `acme_paused = 1`. Open question 5.
- The default (50 names) and the CI measurement step are unchanged. A 200-name run can only pass if the test tolerates names that were paused untried; that change is not made.

### The manual real-domain check: BLOCKED (for the maintainer)

Not run: the build environment has no real domain, no public IP and no 1 GB VPS. **It is required for the exit** (plan 0002, M4a). The exact checklist from this plan's test plan (on the maintainer's Hetzner test host or a 1 GB VPS):

- a real name with test certificates, then production (two loads); ● Secure;
- an AAAA record pointing elsewhere: `dns_aaaa_elsewhere`;
- a name behind Cloudflare's proxy with automatic HTTPS and Full (strict), with "Always Use HTTPS" on and off; a name with an uploaded Origin certificate; proxy off: `byo_origin_not_proxied`; record which Cloudflare settings changed the outcome;
- the panel domain: IP redirect, refused IP sign-in, SSH-tunnel sign-in still working, HSTS, the checklist; `--panel-keep-ip` and restart;
- firewall 80 and 443 at the provider: `acme_connection`, then ⏸ Paused, then Try again now after opening them;
- idle VmRSS with 0 and 3 domains in research 05.

Besides the checklist, three things only a real host can show: IPv6 ingress and issuance (`TestListenersAcceptIPv6` and `TestIssuanceOverIPv6Only` run only where `::1` exists; this kernel has none), the Docker daemon restart test, and what Cloudflare really does to HTTP-01 (plan D18 is community anecdote until then).

### Upstream reports (drafts; nothing is posted)

For the maintainer to decide whether, where and in what words. They name no project, path or person. The reproductions were run here against Caddy v2.11.9 and certmagic v0.25.6 (Go 1.27.0, linux/amd64) inside a module that pins those versions; a standalone module needs `go mod tidy`.

**Report 1: Caddy, a data race between the events app's `Start` and certmagic's `Emit`**

- **Title:** `caddyevents`: `App.Start` applies subscriptions while the tls app's goroutines already call `Emit` and `ShouldEmit` (data race, "concurrent map read and map write" possible).
- **Versions:** Caddy v2.11.9, certmagic v0.25.6, Go 1.27.0, linux/amd64 (the first sighting was darwin/arm64, Go 1.27.4).
- **What happens:** `caddy.go` `run` starts apps in map-iteration order (L446 to L447). `caddyevents.(*App).Start` (`app.go` L146 to L150) calls `Subscribe`, which writes `app.subscriptions` (L168 to L185). The tls app's `Start` (`tls.go` L432, `t.Manage`) starts certmagic jobs, and those goroutines call `Emit` (`app.go` L230, L240) and `ShouldEmit` (L208), which read the same map and the module info with no lock. The race is the tls app's `Start` running before the events app's `Start`: the jobs it starts read the map while the events app has not yet written it. In a production build the same accesses can overlap in the first milliseconds after a load and end in `fatal error: concurrent map read and map write`.
- **Reproduction (no CA, no network):** one file, `go test -race -count=1`, in a module that requires Caddy v2.11.9. It loads a config with an events subscription (config-driven, as the docs describe), the tls app with two `automate` names and an ACME issuer whose directory is closed (`https://127.0.0.1:9/directory`), sleeps 100 ms and stops, 60 times. Result here: **2 of 25 runs** (each run is 60 loads) printed `WARNING: DATA RACE`. Run 2 printed two reports: a read in `caddyevents.(*App).ShouldEmit` (`app.go:208`) and in `(*App).Emit` (`app.go:230`), reached from `caddytls.(*TLS).onEvent` (`tls.go` L1088) and certmagic's `obtainCert`, against `Previous write ... (*App).Subscribe app.go:182`, from `(*App).Start app.go:148` and `caddy.go:447`. Run 4 printed one related report: `Emit` (`app.go:240`) copies the `*TLS` value (`CaddyModule`) while `TLS.Start` (`tls.go:498`) writes `storageCleanTicker` (`tls.go:964`). With the `internal` issuer instead of ACME it did not report in 60 loads, so the ACME failure path (an event soon after start) is what exposes it. With a local Pebble CA as the ACME server it appeared in about 1 of 3 runs (5 of about 15).
- **Workaround that held (25 loads, `-race`, 0 reports):** subscribe from a module's `Provision` (`ctx.App("events")`, then `app.On(...)`), which runs before any app starts.
- **Before posting (maintainer):** this can crash the process (a concurrent map write), so read Caddy's security policy first and send it privately if unsure whether it is a vulnerability.
- **Suggestion:** build the subscription map during `Provision` (the subscriptions are known from config), or guard `subscriptions` with an `RWMutex`, or start the events app before the others.

```go
package repro

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	_ "github.com/caddyserver/caddy/v2/modules/caddyevents"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp"
	_ "github.com/caddyserver/caddy/v2/modules/caddypki"
	_ "github.com/caddyserver/caddy/v2/modules/caddytls"
	_ "github.com/caddyserver/caddy/v2/modules/filestorage"
)

func init() { caddy.RegisterModule(handler{}) }

type handler struct{}

func (handler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "events.handlers.repro", New: func() caddy.Module { return new(handler) }}
}

var delivered atomic.Int64
var obtained atomic.Int64

func (handler) Handle(_ context.Context, e caddy.Event) error {
	delivered.Add(1)
	if e.Name() == "cert_obtained" {
		obtained.Add(1)
	}
	return nil
}

func TestSubscriptionRacesWithTheTLSApp(t *testing.T) {
	for i := 0; i < 60; i++ {
		cfg := fmt.Sprintf(`{
		  "admin": {"disabled": true},
		  "storage": {"module": "file_system", "root": %q},
		  "apps": {
		    "events": {"subscriptions": [{"events": ["cert_obtaining", "cert_failed"], "handlers": [{"handler": "repro"}]}]},
		    "pki": {"certificate_authorities": {"local": {"install_trust": false}}},
		    "tls": {
		      "certificates": {"automate": ["a%d.example.com", "b%d.example.com"]},
		      "automation": {"policies": [{"issuers": [{"module": "acme", "ca": "https://127.0.0.1:9/directory"}]}]}
		    }
		  }
		}`, filepath.Join(t.TempDir(), "s"), i, i)
		if err := caddy.Load([]byte(cfg), true); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		if err := caddy.Stop(); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("events delivered: %d", delivered.Load())
}
```

**Report 2: certmagic, the `default` account folder is read back as a contact e-mail**

- **Title:** `mostRecentAccountEmail` returns the pseudo-name `default` (`emptyEmail`), so an account with no e-mail is later registered as `mailto:default`, which CAs reject, and a restart does not heal it.
- **Versions:** certmagic v0.25.6 (Caddy v2.11.9 uses it unchanged), Pebble v2.10.1.
- **What happens:** with no e-mail configured, `storageKeyUserPrefix` stores the account under `users/default` (`account.go` L343 to L347, `const emptyEmail = "default"` at L474). `setEmail` (L229 to L262) then asks `mostRecentAccountEmail` (L385 to L430) for the newest folder under `users/`; it takes `path.Base` of it as an e-mail, and `getPrimaryContact(account)` becomes the contact. For a second account-less name on a fresh start, or after a registration that the CA refused, the newest folder is `default`, so the next registration asks for the contact `mailto:default` (Let's Encrypt: `Contact emails @default are forbidden`; Pebble: `contact email "default" is invalid`). certmagic keeps the poisoned e-mail for the life of the process, and a restart with no e-mail repeats it, because the refused registration leaves a `users/default` folder behind.
- **Reproduction:** not a minimal standalone test (the path needs an ACME server). Reproduced against a local Pebble CA in a process-level test: the CA refuses a contact (so a `users/default` folder is left with no registration), the process is killed, a start with no e-mail registers `mailto:default` again, and a start with a real e-mail (`am.Email` wins) heals it. A second sighting, once in a long run with two failing names on fresh storage, was not reproduced in 32 targeted runs.
- **Suggestion:** treat the `emptyEmail` folder as "no e-mail" in `mostRecentAccountEmail` (skip it, or return `"", false` for it) and never put `emptyEmail` into a `mailto:` contact.

**Report 3: Caddy, a failed `caddy.Load` leaves certmagic's shared cache options bound to the discarded tls app**

- **Title:** after a `caddy.Load` that fails after provisioning, the shared certificate cache keeps options (`GetConfigForCert`) that point at the discarded tls app, so certificate events are dropped until the next good load.
- **Versions:** Caddy v2.11.9, certmagic v0.25.6, Go 1.27.0.
- **What happens:** `caddytls.(*TLS).Provision` calls `certCache.SetOptions(cacheOpts)` on the process-wide `certCache` (`tls.go` L218 to L224); the options carry closures over the new app. `caddy.go` undoes only `certmagic.Default.Storage` when a load fails (L435 and L505 to L513). The discarded app's `Cleanup` (`tls.go` L531) never makes the cache point back to the running app, and the running app's own configs are not restored. Afterwards, maintenance still renews (the certificate file is rewritten) but, **reading the source (not measured)**, under the discarded app's configuration, and `Emit` skips handlers because that app's context is cancelled, so `cert_obtained` and `cert_failed` never arrive until a later good load.
- **Reproduction:** one file next to the one above (same handler, `go test -count=1`, about 50 s). A config with an `internal` issuer (`lifetime` 10 s, `renew_interval` 500 ms) and one name is loaded. Then a config that adds a second HTTP server bound to an address already in use, so `caddy.Load` fails after provisioning. Result here (internal issuer only): **good config: certificate file rewritten 2 times in 15 s, `cert_obtained` events 2; after the failed load: file rewritten 2 times, events 0; after the next good load: file rewritten 2 times, events 2.** (A reading of the source suggested renewals stop; this measurement, with the `internal` issuer, is that renewals continue and events stop. Behaviour with an ACME issuer is not measured.)
- **Workaround used downstream:** after a failed load, one restore load of the last good config.
- **Suggestion:** on a failed load, restore the cache options of the running app (or make `SetOptions` happen only after the load can no longer fail).

```go
package repro

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
)

// After a failed caddy.Load, certificate events stop. The certificate file's modification
// time shows renewals; the handler of the first file counts cert_obtained events.
// With a 10 s lifetime and a 500 ms renew interval renewals come every few seconds.
func TestEventsStopAfterAFailedLoad(t *testing.T) {
	root := filepath.Join(t.TempDir(), "s")
	crt := filepath.Join(root, "certificates", "local", "a.example.com", "a.example.com.crt")
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	cfg := func(extra string) []byte {
		return []byte(fmt.Sprintf(`{
		  "admin": {"disabled": true},
		  "storage": {"module": "file_system", "root": %q},
		  "apps": {
		    "events": {"subscriptions": [{"events": ["cert_obtained"], "handlers": [{"handler": "repro"}]}]},
		    "pki": {"certificate_authorities": {"local": {"install_trust": false}}},
		    "http": {"servers": {"a": {"listen": ["127.0.0.1:0"]}%s}},
		    "tls": {
		      "certificates": {"automate": ["a.example.com"]},
		      "automation": {"renew_interval": "500ms", "policies": [{"issuers": [{"module": "internal", "lifetime": "10s"}]}]}
		    }
		  }
		}`, root, extra))
	}
	mtime := func() time.Time {
		fi, err := os.Stat(crt)
		if err != nil {
			return time.Time{}
		}
		return fi.ModTime()
	}
	changes := func(d time.Duration) (files, events int64) {
		n, last, ev := int64(0), mtime(), obtained.Load()
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			if m := mtime(); !m.Equal(last) {
				n++
				last = m
			}
		}
		return n, obtained.Load() - ev
	}
	if err := caddy.Load(cfg(""), true); err != nil {
		t.Fatal(err)
	}
	defer caddy.Stop()
	time.Sleep(3 * time.Second)
	f, e := changes(15 * time.Second)
	t.Logf("15 s with the good config:             certificate file rewritten %d times, cert_obtained events %d", f, e)
	bad := fmt.Sprintf(`, "b": {"listen": [%q]}`, held.Addr().String()) // cannot bind: the load fails after provisioning
	if err := caddy.Load(cfg(bad), true); err == nil {
		t.Fatal("the load was expected to fail")
	}
	f, e = changes(15 * time.Second)
	t.Logf("15 s after the failed load:           certificate file rewritten %d times, cert_obtained events %d", f, e)
	if err := caddy.Load(cfg(""), true); err != nil {
		t.Fatal(err)
	}
	f, e = changes(15 * time.Second)
	t.Logf("15 s after the next good load:        certificate file rewritten %d times, cert_obtained events %d", f, e)
}
```

(The second file uses the `handler`, `delivered` and `obtained` declarations of the first.)

### Tests run

- `gofmt -l .` empty; `go vet ./...` clean.
- `go test -count=1 ./internal/domains ./internal/actions ./internal/agent/proxy`: ok (the proxy package 41 s); `go test -race -count=1 ./internal/domains`: ok; `TestAdminResetIsListedAsAnUnattendedDestructiveAction` (`cmd/serverdock`), `TestReconcilerActionsAreSystemOnlyAndListed` (`internal/deploy`), `internal/testpebble` (`TestPebbleSuiteIsListedInCI`): ok. **The full `go test -race ./...` was not re-run:** this branch changes comments, test data and one test parameter; the last full run is Revision 10's.
- `TestLagAtFiftyFailingNames` skips without the Pebble variables; with them and `SD_PEBBLE_LAG_NAMES=5` it passes (4.5 s); with 200 names see "The 200-name lag".
- **Site:** `cd site && npm ci --ignore-scripts && npm run build && npm test`: 194 of 194 pass (this includes the `status.json` against `roadmap.md` checks: "built in M3b" is present and "built in M4a" is absent); `npm run gates`: every gate ok. Playwright on desktop with a temporary config that spreads the real one and sets `use.launchOptions.executablePath` to `/opt/pw-browsers/chromium_headless_shell` (deleted afterwards): `home.spec.ts` and `docs.spec.ts` 69 passed, 2 skipped (the 400 % zoom and forced-colours tests that skip on this project); `axe.spec.ts`, `structure.spec.ts` and `design.spec.ts` 201 passed, 59 skipped (project-specific).
- **Links:** a scratch checker (not committed) over the changed docs: every relative link and anchor resolves, and every `Test...` and `Fuzz...` name written in backticks exists in the code, except two names in `docs/security.md` that were already there at `dd0012b` (deviation 7). The link to this revision resolves because this section exists.
- **The upstream reproductions** were run in a temporary package of this module (removed, not committed): the events race printed `DATA RACE` in 2 of 25 runs of 60 loads; the failed-load check printed 2, 2 and 2 certificate rewrites and 2, 0 and 2 `cert_obtained` events.
- **Not run here:** Pebble tests other than the lag one, `govulncheck`, the `-tags integration` suites, the full S4 bench, WebKit and the other seven Playwright projects (CI runs them), the manual real-domain check.

### Deviations

1. **The `disable_storage_clean` comment is in `tlsgen.go`, not `proxy.go`.** The brief named `proxy.go`; it has no such comment (step 4 moved it).
2. **Two comments and two fixtures outside the brief's file list:** the comment on `pausedPortalHosts` in `internal/domains/problem.go` (it still said "step 14 must confirm"), the new staging fixture and its test, and the test parameter below. All are comments, test data or test code.
3. **`TestLagAtFiftyFailingNames` gained `SD_PEBBLE_LAG_NAMES`** (default 50, at most 200; the services follow the count, the wait grows with it; with 200 it logs `measured_at_200=yes` and does not extrapolate). Nothing else in the test changed, and the `extrapolated_to_200=` log line is as before for any other count.
4. **A new file, `docs/accessibility/m4a-screen-reader-checklist.md`.** The brief says "the screen-reader checklist (docs/accessibility/)"; the existing file is M3a's, so M4a gets its own. It does not copy the live-region strings (they are pinned by `web/e2e/*.spec.ts`, and `m4a-ui` is still changing them).
5. **Revision 12 is placed before "Entry gate", not at the top of the plan,** so a merge with the UI branch's new section stays clean; the Status line is the one shared edit.
6. **`FuzzCertPut`**, named in step 5, does not exist: `FuzzCertUpload` feeds both the validator and `CheckStructure`, which is what `tls_cert_put` calls. The security text names the seven fuzz targets that do exist.
7. **Two test names in `docs/security.md` are not in the code** (`TestContainerListAndPortsResultCaps`, `TestSecretPathsCoverEverySecretFile`): they are in the file at `dd0012b`, from M3a and M3b, not from this change. Not touched.
8. **The M3b roadmap boxes:** the box "Keep logs of the last N deploys ... deploy context variables" stays open (build progress is M5, `SD_COMMIT` is M5), and "IPv6 support ... Docker RC in CI" stays open (IPv6 is M4a). The three boxes that are entirely M3a plus M3b are ticked.
9. **The CHANGELOG "Upgrade notes (M4a)" describes the change as pending merge** and says the real-domain check has not been run.
10. **The 200-name run did not complete** (the test waits for something that cannot happen at 200 names); the number is from its log, and the test was not changed beyond the parameter.
11. **"Renewals stop after a failed load" is not what I measured.** The plan's step 14 text and Revision 7 (review fix 2) say renewals stop; a standalone Caddy with the **internal issuer** shows the certificate still being rewritten while `cert_obtained` events stop (report 3). Behaviour with an ACME issuer is not measured, and "renewals run under the discarded app's configuration" is a reading of the source. `docs/architecture.md` and the ADR say so. **Fix round:** the product sentence was reworded to `the proxy configuration could not be restored; certificate renewals and status updates may not work until it loads`, and `TestRenewalsContinueAfterAFailedLoad` and `TestRestoreFailureSaysRenewalIsStopped` were renamed `TestCertEventsResumeAfterAFailedLoad` and `TestRestoreFailureSaysTheConfigCouldNotBeRestored`.
12. **`docs/security.md` was cut to fit its page budget** after the first full text came to 80,173 B (see Page weight); the closing hand-offs now point at this plan instead of repeating it.

### Open questions

1. **For the maintainer, the paused-identifier sample:** is "Boulder's source plus many real production error texts" enough to lift the release block that Revision 8 set? And should `portal-staging.letsencrypt.org` join the allowlist? Today a staging pause (which certmagic's staging-first retries can meet) shows as an ordinary rate limit with the cleaned text, which is safe but less specific.
2. **For `security`:** departure 2 of Revision 11 (the SPA fallback `isDomainRoute`) and this revision's security text.
3. **For the maintainer:** which of the three upstream drafts to post, and under what account.
4. **For the maintainer:** Revision 11's open questions (the status region in the step-up dialog; where the server addresses come from) are for the UI branch and are not answered here.
5. **For `systems`:** a name can be paused untried, and not only at about 100 failing names: three quick `domains.add` calls, or boot plus one change, can pause a name that was never validated, because the budget counts restarts and not validations. The copy then falsely says "Several attempts failed recently", and Try again is refused for up to 70 minutes. At 200 names the first restart's queue (about 4 minutes) also outlasts the pause job's 2-minute debounce. Pre-release follow-ups, not built: a distinct copy for a name paused with no recorded failure since its restarts; a debounce scaled by the number of uncertified names times the pinned certmagic rate (this answers the question of whether the debounce should wait). The budget is never loosened using events.
6. **Answered in the fix round:** the restore-failure sentence was reworded (deviation 11). Still open for `systems`: measure whether renewals really stop with an ACME issuer or when the failed config changes the issuer.
7. **Answered (footprint decision):** the exception is 85 KB and the last raise; the split is the first step of the next plan that grows the page.

### Still open

**Needs the maintainer**
- The manual real-domain check (BLOCKED, checklist above); the manual screen-reader pass ([checklist](../accessibility/m4a-screen-reader-checklist.md), PENDING).
- Whether the paused-identifier evidence lifts the release block (`reviewer` finds it enough for production) and whether `portal-staging.letsencrypt.org` joins the allowlist.
- The three upstream drafts: the maintainer posts them, and reads Caddy's security policy first for report 1 (it can crash the process).
- CI and the release numbers: recorded below (CI green at `df72d1b`; bench run 46845642337). A 1 GB VPS RSS with 0 and 3 domains: not measured (BLOCKED).

**Follow-ups before release (not built)**
- Y3: re-run the 200-name lag with the data directory kept, or log the paused set at each load, to confirm that the 9 names that never failed an attempt had `acme_paused = 1`; the lag after the loads at about 3 and 5 minutes is not measured, and VmHWM at 200 names is not measured.
- Y4: a distinct copy when a name is paused with no recorded failure since its restarts (today it says "Several attempts failed recently" and Try again is refused for up to 70 minutes); a debounce scaled by the number of uncertified names times the pinned certmagic rate; never loosen the budget using events. A name can be paused untried by three quick `domains.add` calls or by boot plus one change, not only at 200 names.
- Whether renewals really stop after a failed load with an ACME issuer (deviation 11, open question 6).
- The `/docs/security/` split, the first step of the next plan that grows it (M4b or M5): a model page plus an as-built evidence page, old anchors kept as stubs, a test that they resolve.
- `TestLagAtFiftyFailingNames` cannot pass at 200 names until it tolerates names paused untried.
- Revision 11's open questions (the status region in the step-up dialog; where the server addresses come from).
- `acme_contact_default` still rests on a hand-written fixture.

**Done in the fix round and so not open:** the Settings > Panel address hint says to use a parent domain that hosts no apps of other people (security S2); the `msgRenewalStopped` text was reworded.

### Squash-merge message (for PR #35)

```
M4a: domains, automatic HTTPS, uploaded certificates and the panel domain (plan 0006)

Adds domains for services and for the panel itself, with automatic Let's
Encrypt certificates for the names an admin lists (and nothing else),
certificates you upload (Cloudflare Origin recognised by signature), per-domain
diagnostics, and the screens for them. A failed or paused domain never takes a
running app or the panel down.

What is in it
- Explicit names only: every on-demand path is denied; a catch-all policy
  keeps a leftover name away from Caddy's default issuer (rule 12, ADR 0004
  addendum B).
- A restart budget keeps each name under Let's Encrypt's failed-validation
  limit; failing names are paused and resumed by two jobs on the existing
  scheduler timer; Let's Encrypt's own pause is a separate state.
- Uploaded certificates: strict validation, sealed keys, an in-memory map in
  the proxy, the key never in the config, logs or audit rows.
- The panel domain: IP redirect and refused IP sign-in only while its
  certificate is trusted, HSTS without includeSubDomains or preload, the
  re-secure checklist (G15 closed, G5's M4 part built), --panel-keep-ip.
- Diagnostics on demand (netpolicy), ACME settings and flags, IPv6 ingress,
  SD_FQDN, schema 6 (migration 0006), and a Pebble integration suite in CI.
- Docs: threat model Draft 6, architecture (proxy shape, reload table, Caddy
  upgrade checklist), a screen-reader checklist.

Not done, and why it matters
- The manual real-domain check has NOT been run (no real domain or VPS in the
  build environment). It is required for the exit. Cloudflare behaviour,
  IPv6 on real hosts and the Docker restart test are unproven outside CI.
- The maintainer's screen-reader pass for the new screens is pending.
- The one-off 200-name lag run did not complete (191 of 200 names measured; 9 were
  probably paused untried, not verified). A name can be paused untried at any
  size (quick adds, boot plus a change); its copy then misleads and Try again
  waits up to 70 minutes. Follow-ups are written down, not built.
- Reviews: all five (reviewer, security, systems, footprint, accessibility)
  have run; this squash includes their fix round. The certificate-restore
  message was reworded and its tests renamed.
- Lifting the Let's Encrypt paused-identifier release block awaits the
  maintainer.
- Measured on CI (full bench at cafc545, all gates pass): S2 57.1 MB (M3b
  55.0), S4 48.0 MB (M3b 48.1), binary 20.7 MB gzip.
- Three upstream reports are drafted and not posted.
- The Let's Encrypt paused-identifier text follows Boulder's source; the
  portal host rests on users' pasted error texts, not a response we recorded.
  The staging portal host is not on the allowlist (a staging pause is an
  ordinary rate limit).
- Known, accepted and written down: a new connection can be answered by the
  previous config for up to about 10 ms after a load; retired keys stay in the
  write-ahead log until a checkpoint; managed keys in DATA/caddy are unsealed.

Upgrade notes are in CHANGELOG.md (SD_FQDN is now set; keep DATA/caddy with
your backups; the IP sign-in is refused once the panel domain is trusted).

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
Claude-Session: https://claude.ai/code/session_0166T69mEirJYooPfftGrgGd
```

### CI

**CI:** (filled in by the orchestrator, 2026-12-02.) On `cafc545` (run 46845633194) `pebble` failed: the UI spec's `freshCode` could hand out a TOTP window older than one already used, which the server rightly refuses (`totp_last_counter`); fixed in the first fix round. **`df72d1b` (run 46853909541), which carries the first and second fix rounds, is green** except `bench-gate` (draft); `pebble` with the UI step passed there and on `efa7ea0`.

### Release numbers

**Release numbers:** (filled in by the orchestrator from the dispatched full bench, `workflow_dispatch` run 46845642337 at `cafc545`; `bench-gate` passed. The run's overall conclusion is "failure" only because of the `pebble` UI spec bug above, not a bench job. The later fix rounds change no idle work: the restore runs only after a failed load.) Median of per-run medians, 3 runs each, against M3b's final-code bench (plan 0005 Revision 11, run 46836498744 at `2d9ea43`):

| Scenario | M4a (`cafc545`) | runs | M3b | Limit |
|---|---|---|---|---|
| S2 live watcher | **57.1 MB**, idle CPU 0.01 %, VmHWM max 59.2 | 57.4, 57.1, 56.2 | 55.0 MB | planning 58, tripwire 80 |
| Full S4 | **48.0 MB**, idle CPU 0.00 %, VmHWM max 50.3 | 46.5, 48.1, 48.0 | 48.1 MB | tripwire 50 |
| S1 / S3 (report only) | 52.2 / 43.8 MB | | 51.7 / 43.3 MB | none |
| Binary gzip -9 | 20.7 MB (57.1 MB raw) | | 20.3 MB | 40 MB |

- **S2 +2.1 MB** (the domains code in the shared binary and its stores; RssFile 42.5 against 41.6, RssAnon 13.6 to 14.8 against 13.3 to 13.9). `footprint` expected 1 to 3 MB; it is under the planning number (58) and far under the tripwire. No written reason is needed for a raise, since no planning number is raised.
- **S4 unchanged** (48.0 against 48.1); M4a adds no idle work on the agent. VmHWM touched 50.3 MB in one run, a watch figure, not a gate.
- Not measured: VmHWM at 200 failing names (extrapolated 80 MB, at the S2 tripwire; not a result), and idle RSS with 0 and 3 domains on a 1 GB VPS (BLOCKED: no VPS here).

### Reviews required

`reviewer`, `security` (required), `systems`, `footprint` (page weight, the Background work text, the budget text) and `accessibility` (the new checklist; no UI change in this step), as step 14 says.

## Entry gate

1. **M3b is merged** (PR #15) with its CI bench numbers recorded (S2, full S4 median, binary gzip). They are the M4a baseline.
2. **This plan is approved by `reviewer`**, with sign-off from `security` (required), `systems` (required) and `footprint` (given in round 2).
3. **The maintainer has answered QM4a-1 to QM4a-5** (done, 2026-12-01).
4. **Step 1 gate.** Step 1 finishes before any other step starts. Its findings go into this plan as Revision 4.
   - **No fallback** (V2, V5, V6, V7): a finding that breaks the decision stops the milestone until the plan is revised.
   - **Named fallback** (V4, V8, V11, V14, V15, V16, V19): the fallback is taken, reviewed by the step's reviewers, and work continues. (V8: not taken; see the gate result below.)
   - **Informational** (V1, V3, V9, V10, V12, V13, V17, V20): recorded; V1 or V14 showing an unlinked module triggers a plan 0002 rule 4 row.
   - **The maintainer accepts ADR 0004 addendum B** (D1, D2, D3, D12) before step 2 starts. **Accepted by the maintainer on 2026-12-02.**
   - **Gate result (Revision 5):** passed with no STOP item (`systems` and `security`). V8 is resolved by the Provision-time subscription (maintainer decision of 2026-12-02), not by the D7 fallback.

## Goal

1. **A service can have domains.** Each domain serves the service's container port over HTTPS on `:443`, with HTTP/1.1 and HTTP/2.
2. **Certificates are automatic by default** (Let's Encrypt over ACME, HTTP-01 and TLS-ALPN-01), **or uploaded per domain** (a chain plus a private key, for example a Cloudflare Origin CA certificate).
3. **TLS problems never take a running app down.** A failed issuance, a rate limit, a bad domain, a failed proxy config, an expiring or replaced certificate: none of them stops another app, the panel, or this app's existing HTTPS.
4. **M3a's reload guarantee holds as an invariant: no route-table apply ever triggers a Caddy config load.** Deploys, rollbacks, restarts, resyncs, certificate events and certificate uploads never reload the proxy. Exposure changes (public ports, domains, the panel domain) and the D10a pause/resume jobs reload it.
5. **Diagnostics that say what to do**, and "unknown" when ServerDock cannot decide.
6. **The panel can have its own domain**, with a trusted certificate, HSTS, the IP panel redirecting to it and refusing sign-in only while its certificate is trusted, a break-glass, and a re-secure checklist (G5, G15).
7. **IPv6:** clients reach the panel and apps over IPv6; diagnostics check AAAA records.
8. **Footprint:** S2 ≤ 61 MB, S4 ≤ 46.9 MB, **no new timer of ours** (the D10a jobs use the existing scheduler timer), no new runtime dependency.

## Out of scope

- **Wildcard domains and DNS-01** (Phase 2). An uploaded wildcard certificate is allowed (D11), but each name is still added as its own domain.
- **Redirects, `www` ↔ apex redirects, basic auth, custom error pages, path routing** (Phase 2).
- **Real client IPs behind Cloudflare**, **limiting a domain to Cloudflare's addresses**, and the "is anything bypassing the CDN" check (Phase 2).
- **Cloudflare Tunnel** (Phase 2).
- **HTTP/3** (no UDP listener, kept from M2).
- **IPv6 container networks and IPv6-only remote agents** (D17).
- **An internal CA for private names** (Phase 2). A hidden `--tls-issuer internal` flag exists for the bench and tests only (D9).
- **Certificates for IP addresses.**
- **An uploaded certificate, or test certificates, for the panel domain.**
- **Notifications for certificate problems** (M8).
- **Domains on remote agents.** Every new op is `LocalOnly`.
- **Passkeys** (M4b, plan 0013).

## Decisions

Facts not yet confirmed in a run are marked **"verify at step 1"** with their V-item. Facts read in the pinned sources are cited with file and line.

1. **D1. Certificate names are listed explicitly; every on-demand path is denied.** ACME-sourced domains go into the tls app's `certificates.automate` list, generated from the database. **Rule 12 holds because only names an admin added are ever automated, and the global `automation.on_demand.permission` is a deny-all module** (D12). This replaces ADR 0004's "on-demand TLS gated by our DB" and is recorded in **ADR 0004 addendum B, accepted by the maintainer at the step 1 gate**.

2. **D2. One HTTPS server for the panel and every domain; per-request answers come from the in-memory table.** The panel server becomes the **HTTPS server** on `:443`:
   1. **Panel hosts** (IP literals, `localhost`, `--panel-host` names, the panel domain) → `serverdock_panel` (the IP → domain redirect, D14) → the panel's existing `reverse_proxy` to the control-plane socket. HSTS only on the panel domain (D15).
   2. **Every other host** → `serverdock_app` in **host mode** (upstream, static page, or 421 for an unknown name) → **one** app `reverse_proxy` dialing `{http.vars.sd_upstream}`.

   The public-port server is unchanged. The table gains a host map beside the port map, swapped atomically as one value. **When any domain exists (an app domain or the panel domain), unknown hosts get 421 from Caddy and never reach the control plane.** With no domain the `:443` routes are the one `reverse_proxy` as before M4a and the control plane answers 421 itself (Revision 7 review fixes, departure 1).
   - **No server ever sets `trusted_proxies`** (security C1), so Caddy always replaces `X-Forwarded-For` with the real peer, which the loopback-peer exemption (D14) and the per-IP sign-in back-off rely on. Phase 2's Cloudflare client-IP work must handle app client IPs **per route, never server-wide**. Golden-asserted with domains configured.
   - **Host normalisation, one function for every lookup:** lowercase, strip the port (bracketed IPv6 aware), strip one trailing dot, ASCII only (a non-ASCII Host is 421). `TestHostNormalisationTable`.

3. **D3. What reloads the proxy.**
   - **Invariant: no route-table apply ever triggers a Caddy config load.** The applier keeps a **config hash** and a **table hash**. It **always swaps the table** against the running config, and attempts a config load **only when the config hash differs from the last attempted hash**. The config hash includes only admin-controlled inputs and the **applied** pause flags (D10a), never anything a deploy, the clock or an event changes. The restart budget (D10a) may set a pause flag, but only once the applier has already decided to load (the new config's hash differs from the last attempted one). It then sets the flag, rebuilds the config, and records the rebuilt hash as the last attempted one. So the next deploy computes the same hash and does not load. A failed config load is not retried on the next deploy; it is shown in "Needs attention" ("The proxy configuration couldn't be applied: <reason>; apps keep serving with the previous configuration") until a new config loads or the admin presses "Try again" (M3a's retry path). The table may then name hosts or ports the running config does not serve yet; those answer 421 or are not listening, which is the truth.
   - **One-level fallback (Revision 3).** When a load that includes the TLS/domain part (the `automate` list, the ACME, staging and uploaded policies, the deny permission, route B, the panel domain; **not** an events subscription, which is no longer in the config, D7) fails, the applier tries **once more with the new port and table part plus the last committed TLS/domain part** (Revision 3, systems): (1) load the new full config; (2) if that fails, load the new port/table part with the **last committed** TLS/domain part, so working domains and their certificates keep serving and a later port change still applies while a domain change keeps failing; (3) only when no TLS/domain part has ever been committed in this process (boot, D4) is the retry M3a's panel-plus-ports shape with no TLS/domain part. If the retry works, it is committed, and the TLS/domain change shows `proxy_config_failed` with the first load's error. That costs one extra load, only on failure. Port bind isolation (M3a) runs inside whichever load is attempted. **Restart budget (Revision 5 final fixes):** the budget runs before **every load attempt**, including M3a's bind-isolation retries and D3's fallback retry. The fallback uses the last committed TLS/domain part **minus the names the budget pauses in that attempt**, rebuilt from the database. So one bad admin input never takes working HTTPS sites down and never keeps public-port apps down, at boot or later. **The trigger that exists today (V5): a `--acme-ca-root` file that is missing or unreadable.** ServerDock also checks for that before generating (`TestCARootPrecheck`), so the fallback is a second line of defence. Caddy accepts every e-mail and directory value at load time, and those values fail later at the CA (V5). Test: `TestFailedDomainChangeKeepsWorkingDomainsServing` (step 4, driven by a CA-root file removed after the precheck: the existing domains and their certificates keep being served, with zero cache evictions).

   | Change | Proxy effect |
   |---|---|
   | Deploy switch, rollback, redeploy, restart, maintenance page, "not running", resync | table swap, **no load** |
   | Certificate obtained, renewed, failed or expired; `paused_until` passing | **nothing** (D6 reads trust per request; the pause changes only through its jobs, or through the restart budget inside a load that is already happening) |
   | Uploading or replacing a certificate for a domain that already uses an upload | certificate-map swap, **no load** (D12; fallback: one load) |
   | Moving a domain to another service; keep-IP toggle | table swap, no load |
   | Adding or removing a domain; switching a domain between automatic and uploaded; production → test (only before any trusted certificate) | **one load** |
   | **Test → production** | **two loads**: first without the name, so `Cleanup` evicts the staging certificate (staging and production share issuer key `""`, `caddytls/tls.go` L640-652, so a direct switch would keep the staging certificate until renewal), then with the production policy |
   | `domains.pause_acme` / `domains.resume_acme` (D10a; install-wide, each job handles every eligible or due name), including "Try again now" on a paused name | one load each (jobs, through the route lock); none if nothing changes the hash |
   | Setting, changing or clearing the panel domain; changing the ACME email | one load |
   | Adding, changing or clearing a public port | one load (M3a) |
   | **Superseded by Revision 12 (Y2): the restore happens in the same call; no deploy loads.** ~~**The one recovery-load exception (Revision 8, reviewer):** a restore load (Revision 7 review fix 2) that was cut short by a cancelled context is made by the **next apply, a deploy included**, once~~ | at most one load, only after a failed load whose restore did not finish; recorded as a restart like any load |

   Every load keeps Revision 9's behaviour (a connection being opened at that instant can be closed before its request is read), and **restarts certmagic's attempts for every failing automatic name** (`ManageAsync` is tied to the app context, `tls.go` ~L630; certmagic `async.go` `doWithRetry`). **Each such restart costs up to 2 failed validations (V19).** For names with no present certificate, D10a's **restart budget** bounds this: before every load, a name that already has 2 restarts within the window is paused in that same load, and otherwise the load is recorded as a restart. This adds no load and keeps the config hash rule, because the pause flag is written before the config is built. For trusted names it is an accepted risk.
   - **No per-domain load isolation.** The generator decides which domains go in (D4). Port bind isolation is unchanged from M3a.

4. **D4. Per-route validation, and boot from the database.** The generator validates each domain: name rules (D16); its service exists and has a container port; the name is unique; **not the panel domain and not one of the current `--panel-host` names**. A failing domain is **left out** with `route_error`; the rest load. The config is always generated from the database (`persist: false`).
   - **Boot order:** (1) decrypt uploaded keys and fill the manager map with `tls_cert_put`, then compare `tls_cert_list`; (2) the D7 callback is wired before the base load where possible, and earlier events go to the bounded boot buffer; (3) the D10a restart budget runs over the names the base config would include (pausing any with 2 restarts within W and recording the rest), then `Start` loads the **base config from the database, with no Docker call**: the panel and its leaf, the panel domain, ACME settings, the deny permission, the uploaded-name policy, and every valid app domain that is not paused (route B present; host entries "not running" until the first route apply); (4) the reconciler's first route apply swaps in real upstreams and adds public ports (a load only if ports exist, M3a's boot shape, and the restart budget runs before it like before any load).
   - **If the base config fails to load** (for example the `--acme-ca-root` file is gone), `Start` falls back to the M3b-shaped panel-only base, logs the reason, and shows it in "Needs attention". The reconciler's first route apply then uses D3's one-level fallback, so public ports load (panel plus ports, without the TLS/domain part) even while the TLS/domain part keeps failing; app domains wait for the next successful full load.
   - **Generator invariants (security E3, golden-tested on every server-mode config, `TestGeneratorInvariants`):**
     - (a) every server keeps `automatic_https.disable: true`;
     - (b) `apps.pki` is present only with `--tls-issuer internal`, every CA in it has `install_trust: false`, and no `internal` issuer appears otherwise;
     - (c) the generator's final gate calls `certmagic.SubjectQualifiesForPublicCert` on every `automate` entry and every policy subject, and leaves a name that fails it out with `route_error` (on top of D16, so a name Caddy treats as local can never reach `pki`'s root install);
     - (d) `admin.disabled: true` and `persist: false`;
     - (e) `storage` is always set;
     - (f) no file log writers and no `insecure_secrets_log`;
     - (g) `disable_ocsp_stapling` stays on, because uploaded certificates could otherwise point Caddy at an attacker-chosen AIA URL (SSRF).
     - The only exec in the linked tree is `smallstep/truststore`, reached through `caddypki` `installRoot` whenever `install_trust` is nil or true; (b) keeps it unreachable.
     - **No placeholders:** every string in the generated JSON is walked, and the build fails on `{` or `}` except an allowlist of generator-owned placeholders (today only `{http.vars.sd_upstream}`) (E2; `TestNoBracesInGeneratedConfigExceptOwnPlaceholders`, also run as a fuzz target over generated configs). Uploaded PEM never passes through the JSON; `account_key` and the EAB fields are never emitted.
     - **The deny permission** is present in every server-mode config that has `automate` names or the manager policy (`TestDenyModulePresentWheneverAutomateIsNonEmpty`).

5. **D5. Challenges: HTTP-01 and TLS-ALPN-01, both on.** Caddy tries the other when one fails ([Caddy, Automatic HTTPS](https://caddyserver.com/docs/automatic-https); [RFC 8555 §8.3](https://www.rfc-editor.org/rfc/rfc8555#section-8.3), [RFC 8737](https://www.rfc-editor.org/rfc/rfc8737)).
   - **Every Caddy HTTP server answers HTTP-01 before its handlers, whatever `automatic_https` says** (`caddyhttp/server.go` L709), so `:80`, `:443` (Cloudflare following its own redirect) and the public-port server all answer challenge paths.
   - **`:80`** is answered by `serverdock_http` after Caddy's challenge handling: the probe (D8); the redirects (D6, D14); anything else 421. No `reverse_proxy` on `:80`.
   - TLS-ALPN-01 with our connection policy: **verify at step 1** (V4). **Fallback:** HTTP-01 only (`challenges.tls-alpn.disabled`); the copy then says port 80 is required, and `acme_connection` names port 80 only.
   - **Non-standard listen ports:** the ACME issuer sets `challenges.http.alternate_port` and `challenges.tls-alpn.alternate_port` to the listen ports.

6. **D6. Presence and trust are read per request, never tracked by us.** Computed in the handlers and in `cert_status`, **without touching `caddytls.TLS.managing`** (an unlocked map written by `Manage` and `Cleanup`, `tls.go` L575, L652; read by `HasCertificateForSubject`, L931-947, which is therefore never called):
   - **Lookup:** the package-level `caddytls.AllMatchingCertificates(name)` (takes `certCacheMu`, `tls.go` L925) for managed certificates, excluding the file-loaded panel leaf by its SHA-256; the manager map for uploads. Race-checked in V7.
   - **`present(name)`**: an upload is in the map (expired or not), **or** a managed certificate in date matches the name. A waiting upload name has no map entry, so it is not present.
   - **`trusted(name)`**: a managed certificate in date for which `x509.Certificate.Verify` succeeds with the system roots, `DNSName` = the name, intermediates from the cached chain, and the current time. Results are cached by (SHA-256, name); **the cache is cleared on every load**. Staging, `--tls-issuer internal` and private-directory certificates are present but not trusted. **A host with no system CA roots** makes `trusted()` always false; `panel.status` then says "this server has no system CA certificates, so ServerDock can't confirm the panel's certificate is trusted", and plan 0009's `doctor` checks for roots.
   - **`:80` for an app domain:** `present` and not a test domain → `308` to HTTPS; otherwise a 503 page "HTTPS for this address isn't ready yet. The site owner can see why in ServerDock." (`Retry-After: 60`, QM4a-2); a test domain gets the variant "This address uses test certificates that browsers don't trust; open https://… directly to test it." An expired upload still redirects; a waiting upload name gets the 503 page.
   - **Panel hosts:** see D14.

7. **D7. Certificate events update the database through a Go handler subscribed in the deny permission's `Provision` (Revision 5; maintainer decision of 2026-12-02).** **Events are best effort. No safety rule depends on an event arriving**: they only make a pause, the "Setting up" → ● change, or the re-secure checklist happen sooner.
   - **Subscription.** In server mode, `tls.permission.serverdock_deny` calls `ctx.App("events")` and `events.App.On` **in its own `Provision`**, for `cert_obtained` and `cert_failed` only, **exactly once per load**: the module instance refuses a second `On`. The handler is a plain Go value, not a Caddy module. **There is no `apps.events` in the config and no handler module** (E1: subscriptions in the config are applied in the events app's `Start`, `caddyevents/app.go` L146–150, which can run after the tls app has started certmagic goroutines that read the same map without a lock). **Agent mode subscribes to nothing.**
   - **Why `Provision` in this module is race-free (source order, Caddy v2.11.9).** Caddy documents subscriptions as provision-phase only. In `caddytls.TLS.Provision`, the global permission module is provisioned (about `tls.go` L265–275) **before** the automation policies (L282 onward) create the `magic` configs. Before those configs exist, `getConfigForName` returns nil and certmagic fails without emitting anything. So no `Emit` can run before `On` returns. A module provisioned inside a policy (for example the manager) has no such guarantee, so it must not subscribe. **Every Caddy upgrade re-reads this order in `tls.go`** (step 14 checklist; the `-race` subscription test pins it).
   - **Loads that fail** still provision the module, and so still subscribe. This is harmless: the subscription binds to the events app instance of the discarded config, which never starts.
   - **The handler never returns an error.** certmagic's `onEvent` turns a handler error into `Aborted`, which aborts issuance for `cert_obtaining`. We do not subscribe to that event, but the rule holds for every handler.
   - **The path.** The handler calls a Go callback injected only in server mode. The callback runs `domains.record_cert_event` through the registry as the system invoker, **in certmagic's goroutine, under a real 2 s `context` deadline that also bounds the database wait**: the SQLite driver interrupts a statement when its context ends, and the writer's connection wait ends with it, so no separate busy timeout is set (Revision 7 review fixes, item 8; `TestCertEventWriteGivesUpWithin2s` uses `internal/store`'s writer). The boot buffer is drained under one shared 2 s deadline and each event carries the time Caddy emitted it. No new goroutine. The event text is cleaned by `cleanEventText` in `internal/agent/proxy` (same rules as `agent.CleanText`, which that package cannot import). Because `Emit` is synchronous and `cert_obtained` fires before the certificate is cached, **the callback's duration delays the first served certificate by the same amount (V8)**, so 2 s is also the worst added delay.
   - **Boot buffer.** The callback is wired before the boot base load where possible. Events that arrive before it is wired go into an in-memory buffer of **64 entries**, guarded by a mutex and drained once when the registry is wired. Overflow is counted. There is no goroutine.
   - **What is stored.** The handler classifies `cert_failed.error` with `errors.As(err, *acme.Problem)`, never by string matching. It passes on only the identifier, the renewal flag, the issuer, the problem type and the cleaned problem detail (`agent.CleanText`, ≤ 300 characters). **`csr_pem`, `storage_path`, `private_key_path`, `certificate_path` and `metadata_path` are never read or stored.**
   - **Dropped events.** The in-memory "dropped certificate events" counter (shown in `panel.status` and by `doctor`) counts only events we received and failed to write, including boot-buffer overflow. **Events Caddy itself drops are invisible to us.** Caddy delivers no event for an attempt that a later load cancelled (`Emit` skips handlers once the load's context is done, V8). `panel.status` and the docs say so.
   - **No deadlock:** the callback never takes the route lock and never runs a load; no route-lock path holds a database write transaction across `proxy_apply`. `TestEventDuringLoadUnderRouteLockDoesNotDeadlock`.
   - **Upstream:** the E1 race is reported to Caddy with a minimal reproduction and no project details (step 14).
   - **Upgrade escape hatch (not the plan of record).** If a Caddy upgrade breaks the provisioning order above and no race-free subscription point remains, the subscription is removed. That needs a plan revision, reviewed by `systems` and `security`. Certificate state then comes from `cert_status` and the D10 read rules. The D10a restart budget still bounds failed validations against Let's Encrypt production, because it never needed events. D14's redirect would rely on `trusted` alone, which brings back the round 3 risk of following a lapsed or transferred panel domain; that revision must re-accept or mitigate it. The custom-directory event trigger and the faster pause would also be lost.

8. **D8. DNS pre-checks run only on demand, in the control plane, say "unknown" when they cannot decide, and never probe private addresses.** `domains.check` (`admin`; also run by the Add form):
   0. `name` is validated with D16 **before any lookup**;
   1. resolve A and AAAA with the host's resolver (one 4 s deadline for the whole check);
   2. compare each address with the host's interface addresses;
   3. for addresses not on an interface, **probe at most 2 IPv4 and 2 IPv6 addresses, and only if `internal/netpolicy` classes them as public**. The probe is `GET http://<addr>/.well-known/serverdock/probe/<nonce>` with `Host: <name>`, port 80, no redirects, no proxy, 256 bytes read. **The nonce is 32 lowercase hex characters from `crypto/rand`, generated per probe by the control plane, never supplied by the caller.** The `:80` handler answers that shape with `HMAC-SHA256(k, nonce|host)` and gives 404 for any other path under `/.well-known/serverdock/`. `k` is random, created on the first `:80` provision in server mode, memory only;
   4. an address in Cloudflare's published ranges (embedded, dated, built lazily) is "behind Cloudflare's proxy" and is not probed;
   5. CAA records through `github.com/miekg/dns` if linked (V14; **fallback:** no CAA pre-check, CAA problems come from the ACME error).
   - **`internal/netpolicy` (new, minimal; M5 extends it):** an address is unmapped first (IPv4-mapped IPv6 → IPv4), then classed. **Public** means none of: every entry in the [IANA IPv4](https://www.iana.org/assignments/iana-ipv4-special-registry/) and [IPv6 Special-Purpose Address Registries](https://www.iana.org/assignments/iana-ipv6-special-registry/) that is not marked globally reachable (loopback, link-local, RFC 1918, CGNAT 100.64/10, ULA fc00::/7, documentation, benchmarking, unspecified, multicast and the rest); cloud metadata addresses; **NAT64** `64:ff9b::/96` and `64:ff9b:1::/48`; **6to4** `2002::/16`; **Teredo** `2001::/32`; the host's own addresses; `meta.app_subnet`, project networks and every Docker network subnet (read just before). The dial goes through a `net.Dialer.Control` that **re-checks the IP actually dialed, after unmapping**.
   - **Non-public addresses that are not on the host** get `reach_unknown` with no request sent.
   - No hairpin NAT gives `reach_unknown`. **ServerDock cannot test from inside whether a cloud firewall lets the internet reach ports 80 and 443**; the copy says so.
   - DNS-derived text is cleaned with `agent.CleanText`, cut, stored in `dns_check_json` and rendered as text. `domains.list` never runs a lookup or the probe.

9. **D9. CA choice: Let's Encrypt only; test certificates per domain; other directories by console flag.**
   - One ACME issuer, Let's Encrypt production. **No ZeroSSL fallback.**
   - **Test certificates are a per-domain option.** Test and production names sit in two automation policies. **Turning test certificates on is refused while the domain has a trusted certificate**: not because it evicts (it does not; staging and production share issuer key `""`), but because the production certificate would keep being served until renewal and then be replaced by an untrusted one. **Turning them off is two loads** (D3). **The panel domain never uses test certificates.**
   - Settings › HTTPS has only an optional contact email (Let's Encrypt no longer sends expiry emails, [ended 4 June 2025](https://letsencrypt.org/2025/06/26/expiration-notification-service-has-ended.html)). **`acme.set` stays `admin`, and must become Sensitive if it ever gains a directory or issuer field.**
   - **No placeholders (security E2).** Caddy expands `{file.PATH}` and `{env.NAME}` in `email`, `ca`, `test_ca`, `account_key`, the EAB fields, `dns.override_domain`, the `automate` list and policy subjects, `load_files` paths, `load_pem` text, host matchers and `static_response`. If an admin token could set the e-mail to `{file.<master key path>}`, the CA would echo the file's contents in `invalidContact`. That text would land in `cert_error_detail`, which `read` scope and MCP can see, and the token holder would have the secretbox key. So braces are refused in three places:
     - (a) `acme.set` takes a **strict e-mail**: a single ASCII addr-spec of at most 254 characters, with no CR or LF and no `{` or `}`;
     - (b) the agent's `proxy_apply` strict decode refuses `{` and `}` in `acme.email`, `acme.directory`, `ca_root_file`, every `domains[].host`, `uploaded[]` and the panel domain, and re-checks `certmagic.SubjectQualifiesForPublicCert` on every host (D13);
     - (c) the generator's brace walk (D4).
     - At start, `--panel-host`, the data-directory path and `--acme-directory` are refused if they contain `{` or `}`.
   - **Contact e-mail and certmagic's `default` account (E4; accepted risk).** On a first start with two or more names and no e-mail, certmagic can register the account as `mailto:default`, which the CA rejects. It then keeps reusing `default` for the life of the process (`account.go` L229–262, L345, L474). ServerDock **does not set `account_key`** to avoid this, because that would put a private key in the config (D12). Instead:
     - `cert_failed` with `invalidContact` whose detail mentions `default` is shown as its own state, `acme_contact_default`: "Restart ServerDock or set a contact email". A restart clears it.
     - An upstream certmagic issue or PR asks it to skip `emptyEmail` (step 14).
     - Settings copy: "Clearing the email doesn't remove it from the existing Let's Encrypt account; ServerDock keeps using that account." (certmagic reuses the stored account.)
   - Console flags: `--acme-directory URL` (https only, except a loopback host for tests. Its help and the docs say: "changing this after the panel domain has a certificate replaces the panel's certificate, and browsers that saw HSTS refuse an untrusted one"; and "**with a directory other than Let's Encrypt production, every retry (after 1, 2, 2, 5, 10 … minutes) reaches that CA**; ServerDock pauses a failing name when it sees the failures"), `--acme-ca-root FILE` (roots trusted only for the directory), hidden `--tls-issuer internal` (`install_trust: false`; adds the `pki` app, its timer and its root key under `DATA/caddy`).
   - **Rate limits** ([Let's Encrypt](https://letsencrypt.org/docs/rate-limits/)): 50 certificates per registered domain per 7 days; **5 certificates per exact set of identifiers per 7 days** (Caddy issues one name per certificate, so the set is that one name); **5 failed validations per identifier per account per hour**; 300 new orders per account per 3 hours; 10 new accounts per IP per 3 hours. Removing a domain drops it from the in-memory cache (`Cleanup` → `RemoveManaged`) and the upload map, but **keeps its files**, so re-adding the name reuses the stored certificate (`ManageAsync` loads from storage first). Caddy's own retries back off up to a day for up to 30 days ([Caddy docs](https://caddyserver.com/docs/automatic-https)). **They go to Let's Encrypt staging first only when the directory is Let's Encrypt production** (V9: certmagic fills `TestCA` only for that directory). If staging succeeds, production is tried at once (`acmeissuer.go` L398). **With `--acme-directory`, every retry (1, 2, 2, 5, 10 … min) reaches that CA**, and only D10a's event trigger bounds those retries (V9). Every load restart costs up to 2 failed validations (V19); D10a's restart budget bounds those.
   - **Shorter lifetimes:** 64-day certificates from 10 February 2027, 45-day from 16 February 2028 ([announcement](https://letsencrypt.org/2025/12/02/from-90-to-45.html)). Thresholds for automatic certificates are relative to lifetime.
   - OCSP stapling stays disabled (invariant (g), D4); ARI stays on.

10. **D10. Certificate states, read rules and "Try again now".** States: **● Secure** (trusted, or an in-date upload), **… Setting up HTTPS**, **◇ Test certificate**, **◇ Not publicly trusted** (present, not a test domain, not trusted: a private directory or the internal issuer), **⏸ Paused** (only when the name is out of the **last successfully loaded** config, read from the applier's committed state, never from the `acme_paused` column, so a pause whose load failed is not shown as paused; D10a), **▲ Needs action**, **✕ Expired**, **◌ Unknown**.
    - **Two ▲ states with their own codes (Revision 5):** `acme_identifier_paused`, when Let's Encrypt has paused the name for this account (D10a; never resumed automatically), and `acme_contact_default`, certmagic's `default` contact (D9).
    - **Read rules (no timer):** a present certificate whose NotBefore is after `cert_error_at` hides the old error; "Setting up" with no event for 15 minutes since **`acme_started_at`** becomes ▲ "No result yet"; ▲ also when the last attempt failed, when less than a sixth of an automatic certificate's lifetime is left and a renewal failed, when an upload is within 14 days of expiry, or when the last config load failed (D3).
    - "Needs attention" on the Overview shows every ▲, ✕ and ⏸.
    - **"Try again now"** is offered only on a name that a pause has taken out of the applied config: ⏸ Paused (including one paused by a rate limit whose `cert_retry_after` has passed), or ▲ `acme_identifier_paused`, which is shown instead of ⏸ because only the admin can end it. It enqueues `domains.resume_acme` now: one load. It also resets `acme_pause_streak`. Limits: once a minute per domain, 10 a minute per install. It is **refused while a rate-limit window is still open, and while the name already has 2 restarts within W** (D10a restart budget; a resume then would be paused again in the same load). The refusal gives the absolute UTC time it becomes available, which is never later than `paused_until` (accepted by `security`; sound because the restart log survives removal and source switches, D10a). For a Let's Encrypt paused identifier, the copy first asks the admin to unpause the name in Let's Encrypt's portal. A failing name that is not paused gets no button: certmagic is already retrying it, and the copy says "ServerDock keeps retrying automatically".

11. **D10a. Pausing failing names to stay under Let's Encrypt's limits.**
    - **The safety rule is the restart budget. Events only make a pause happen sooner (Revision 5).** The derivation with worked cases for 1, 2 and 3 failing names is in [Revision 5, "The bound, re-derived"](#the-bound-re-derived). Result: **at most 2 restarts, so at most 4 failed validations, per name in any Let's Encrypt hour, for any number of failing names and any spacing of loads.** Two exceptions sit outside that bound: Caddy's own retries against a custom directory, and a production attempt that fails right after a staging success. Only the event trigger bounds those. The second is accepted, not counted in the budget: at worst 8 in one hour for that name only ([the bound](#the-bound-re-derived)).
    - **Restart budget (no extra load).** Every load restarts certmagic's attempt for every automatic name in that config that has no present certificate (D6), and each restart costs at most 2 failed validations (V19). So, under the route lock, once the applier knows it will load (D3), it does this for each such name in **one write transaction committed just before `proxy_apply`**:
      1. if `acme_restart_log` holds **2 or more rows for the name within the last W = 70 minutes** (Let's Encrypt's hour plus a 10-minute margin for the lag between a load and its validations), it sets `acme_paused = 1`, sets `paused_until` (below), increments `acme_pause_streak`, and **schedules the install-wide `domains.resume_acme`**;
      2. otherwise it inserts `(name, load time)` into `acme_restart_log`.

      The same transaction deletes rows older than W. **The panel domain is budgeted like an app name (Revision 10, review fixes, item 2): `PanelSpec.Paused` leaves it out of automation while it stays a panel host; the resume job un-pauses it by name; the pause job and the event trigger never touch it.** **The log is keyed by the ASCII name, not the `domains` row (security, final re-review item 5)**: neither removing a domain nor switching its source clears it, so removing and re-adding a name, or switching it to an upload and back, cannot reset the budget. **The budget runs before every load attempt**, including M3a's bind-isolation retries and D3's fallback retry. The fallback uses the last committed TLS/domain part **minus the names the budget pauses in that attempt**, rebuilt from the database. So a pass with a failed first load and a successful fallback records 2 restarts, and the name pauses at the next load. **W = 70 min is confirmed by `systems` and `security`:** certmagic's ACME limiter is 10 events per 10 s (`acmeclient.go` L406-410), so the lag at the 200-name cap is about 4 to 7 minutes; the bound holds while the lag is at most W − 60, measured at step 11 from the load to each name's **last** validation.

      **Amended in the Revision 7 review fixes (systems 5): the control plane runs the budget once, before any `proxy_apply` whose port set or TLS part differs from the last one it sent, and afterwards records `Loads − 1` extra restarts from the result** (`Result.Loads` counts the bind-isolation retries, the fallback load and the restore load that happen inside one call). A load that fails while Caddy provisions the config restarts nothing, so this over-counts, which is the safe side. The agent cannot call back into the database in the middle of a `proxy_apply`, which is why the per-attempt wording above is replaced by this one; the tests `TestRestartBudgetRunsBeforeEachBindIsolationRetry` and `TestFallbackRetryIsCountedAsARestart` assert the recorded counts after the call.

      It then rebuilds the config from the database and loads it. This is not one transaction spanning the load, because no route-lock path may hold a write transaction across `proxy_apply` (D7, no deadlock). Committing first is the safe direction: if the load fails, a restart is over-counted, never under-counted. The pause rides on a load that was happening anyway, so it adds no load, and D3's hash rule holds. **Boot applies the same rule before the base load and before the first route apply's load.** So the two boot loads, the pause load, back-to-back admin loads and crash-loop restarts are all counted in the same way.
    - **Event trigger (callback, no load; makes pausing sooner).** Each `cert_failed` for an automatic name appends its time to `cert_fail_times` (last 5, JSON) and records the error (D7). When the **rolling one-hour count** reaches `P`, or the error is a rate limit with `cert_retry_after` in the future, and the name has **no trusted certificate**, the same write enqueues the install-wide `domains.pause_acme`.
    - **`P = 2`.** With Let's Encrypt production, the second failure is usually the staging retry about 1 minute after a load (V9). The ≤ 4-per-hour bound comes from the restart budget, not from `P`. `P` only decides how soon a name with no further loads is paused, which matters most for a custom directory, where every retry counts.
    - **`paused_until`** is the latest of:
      - the end of the restart window (the oldest restart within W, + W) and the end of the failure window (the oldest of the last `P` failures + 60 min);
      - `cert_retry_after`, capped at 7 days;
      - now + a **back-off chosen by `acme_pause_streak`**: 1 h for the first pause, 4 h for the second, 24 h for the third and every later one.

      It is then **rounded up to the next 15-minute boundary**. **The streak resets to 0** on a present certificate, on `cert_obtained`, or on any admin action on the domain (including an accepted "Try again now"). Without back-off, a name that stays broken would cost 2 loads an hour forever and reach Let's Encrypt's limit of 1,152 consecutive authorization failures per identifier per account in about 24 days.
    - **Applying (one install-wide job).** `domains.pause_acme` (JobOnly, system invoker, existing scheduler) is **debounced 2 minutes, with at most one queued** for the whole install. When it runs, it takes the route lock and pauses **every eligible name**: the names that triggered it, plus every other name that passes the re-check below and has reached `P` failures in the rolling hour or 2 restarts within W. It does this in **one load**, and only if something changed the config hash. Pausing one name at a time would restart the others: 3 failing names would go 4 → 6 → 8 validations without the budget.
    - **Resuming (one install-wide job).** Each pause schedules the single `domains.resume_acme` at the earliest `paused_until`, on the existing "next due" timer. When it runs, it resumes **every name that is due** (`paused_until` ≤ now, not `acme_le_paused`) in one load: `acme_paused = 0`, `acme_started_at = now`. It then reschedules itself for the next due name, if there is one. The restart budget runs before that load, like before any load. **The generator reads only `acme_paused`**, never `paused_until` against the clock, so a deploy never changes the config hash.
    - **Re-check when the pause job runs (Revision 3).** Under the route lock, `domains.pause_acme` skips a name unless the domain still exists, is still `cert_source = 'acme'`, is neither `trusted` nor `present` (D6), and has no `cert_obtained_at` newer than the failure that queued it. Otherwise a pause load would evict a certificate that was just obtained. `domains.resume_acme` skips a domain that was removed or switched to an upload. `TestPauseJobSkipsANameThatGotACertificate`.
    - **Let's Encrypt's own pause (Revision 5).** When a `cert_failed` carries Let's Encrypt's "paused identifier" problem, matched from a recorded problem document by its problem type plus the portal URL host in the detail, **matched exactly against an allowlist** (Revision 5 open question 6; a citable sample from Boulder's source or Let's Encrypt's published error text is recorded before release, in step 14; **Revision 12: the sentence and path rest on Boulder's source, the portal host on users' pasted error texts, not on Boulder's source**), the callback sets `acme_le_paused = 1` and enqueues the pause job, which pauses the name as usual. **No resume is ever scheduled for it.** It shows ▲ `acme_identifier_paused`, with the portal link as cleaned text, never as a clickable link built from CA text. "Try again now" clears `acme_le_paused` and resumes the name, once the admin has unpaused it in Let's Encrypt's Self-Service Portal.
    - **A pause whose load fails** leaves `acme_paused = 1` in the database while Caddy still manages the name; the UI reads ⏸ from the last successful config (D10), and D3's fallback and `proxy_config_failed` apply.
    - **Boot:** `acme_paused` and `acme_restart_log` are read from the database, so a paused name stays out of the base config and crash-loop restarts are counted against the budget; the resume job's `run_after` persists in the jobs table.
    - **Trusted names are never paused** (leaving them out of `automate` would evict the certificate they serve). Every load restarts their renewal attempts, so repeated admin changes during a renewal failure can use up the hour's failed validations for that name. There is no outage while the certificate is valid: renewal starts with about a third of the lifetime left (≈30 days on a 90-day certificate, ≈15 on a 45-day one) and certmagic keeps retrying. Accepted risk; ▲ shows once a sixth of the lifetime is left.
    - Copy: "Paused to stay under Let's Encrypt's limits after repeated failures. ServerDock tries again at 14:20 UTC. Fix the problem shown below first, then press Try again now."

12. **D11. Bring-your-own certificate per domain (maintainer decision 2026-12-01).** Each app domain has one **certificate source**: **automatic** (default) or **uploaded**. The main use is a **Cloudflare Origin CA certificate** behind Cloudflare in "Full (strict)".
    - **Storage.** The chain is stored as text. The private key is sealed with secretbox, AAD `domain_certificates/<domain name>/key`, in **`secretbox.AppColumns()`**, so M3b's start and `admin reset` refusal counts uploaded keys. **The key is never returned, logged, shown again or sent to MCP; there is no reveal.** Upload, replace and switch are audited; the audit row holds the SHA-256, issuer and SANs only.
    - **Removing an upload is protected** (security X7): when an upload exists, `domains.use_automatic` and `domains.remove` (which deletes the key by cascade) run an inside-the-action check, the QM3b-11 mechanism: fresh 2FA, tokens denied, denials audited.
    - **`--forget-app-secrets`** also deletes uploaded keys and sets `cert_key_lost = 1`; such a domain serves the fallback leaf until a new upload or a switch to automatic.
    - **Validation at upload, in the control plane, before anything is stored** (refusals never echo PEM):
      - size before parsing: chain ≤ 32 KiB, key ≤ 16 KiB, at most 5 certificates;
      - PEM only: `CERTIFICATE` blocks; one `PRIVATE KEY`, `RSA PRIVATE KEY` or `EC PRIVATE KEY`; encrypted keys, `Proc-Type: 4,ENCRYPTED` or text between blocks refused ("upload the key without a passphrase");
      - the key matches the leaf (`tls.X509KeyPair`);
      - the leaf covers the domain (`VerifyHostname`; a wildcard covers exactly one label);
      - dates: not valid yet by more than 5 minutes, or expired: refused; fewer than 14 days left: warning;
      - chain order: the leaf first (reordered and reported otherwise); each certificate signed by the next one present; not checked against system roots;
      - strength: RSA 2048–8192 or ECDSA P-256/P-384; SHA-1 or MD5 leaf signatures refused; the leaf is not a CA and its EKU includes server authentication or is absent.
    - **The agent re-checks structure and safety only** (PEM shape, sizes, key matches leaf, key type and size). A refused put sets `cert_put_refused = 1`.
    - **Cloudflare Origin CA recognition** by signature against Cloudflare's embedded Origin CA roots (RSA and ECC, dated, source URL; [Cloudflare, Origin CA](https://developers.cloudflare.com/ssl/origin-configuration/origin-ca/)), never by issuer strings.
    - **Lifecycle** (computed on read): 30 days ◇; 14 days ▲ in "Needs attention"; 3 days urgent; expired ✕. Cloudflare sends no expiry notices (same source). M8 notifies at the same thresholds from the daily job. **An expired upload keeps being served** and keeps the `:80` redirect.
    - An uploaded certificate is never sent to a CA, renewed, or put in `automate`.

13. **D12. How an uploaded certificate reaches Caddy: a certificate-manager module reading an in-memory map, never the JSON config.**
    - **Preferred:** `tls.get_certificate.serverdock` reads one `atomic.Pointer` to an immutable map `name → *tls.Certificate` (with `Leaf` set, `certificates.go` L505-517). One automation policy lists the uploaded names with this manager and explicit issuers (never used). Policies with managers run in on-demand mode and take their permission only from the global `automation.on_demand.permission` (`automation.go` L294-340), which is **`tls.permission.serverdock_deny`**.
    - **The manager normalises SNI with D2's Host function** before the lookup (security, Revision 5). Without this, `UP.example.com` or a trailing dot would get the panel leaf instead of the upload. **It never returns nil** (unit test). The manager policy keeps its explicit issuers, and goldens check that the global deny and the explicit issuers are present (`TestManagerPolicyHasExplicitIssuersAndGlobalDeny`).
    - **Exact names only.** For a listed name with no upload (`byo_waiting`, `cert_key_lost`, `cert_put_refused`) the manager **returns the panel leaf**, because a nil answer plus the deny would fail the handshake before certmagic's default fallback (`handshake.go` L352-366, L395+). Visitors see a certificate warning or Cloudflare error 526.
    - **Replacing a certificate is one pointer swap**, no reload; new handshakes get the new certificate.
    - V11 confirms the manager with our `default_sni`/`fallback_sni`. **Fallback:** a custom `tls.certificates.serverdock` loader reading the same map at provision (one load per upload; the key still stays out of the JSON).
    - **Switching sources** is one load each way. Automatic → uploaded: ~~the old managed certificate may win for a moment (`tls.go` L528-575; accepted)~~ **an upload always wins: a connection policy for the uploaded names never reads certmagic's cache (Revision 7 review fixes, item 16).** Uploaded → automatic: the fallback leaf until Let's Encrypt issues.
    - Certificates reach the agent through `tls_cert_put` / `tls_cert_drop`.

14. **D13. Agent ops (all `LocalOnly`, op protocol v1, strict decode, capped results).**

    | Op | Args | Result | Rules |
    |---|---|---|---|
    | `proxy_apply` (changed) | adds `domains: [{host, upstream \| static, test, paused}]`, `panel: {domain?, keep_ip}`, `acme: {directory, email?, ca_root_file?, issuer}`, `uploaded: [host]` | adds `config_error` | at most 200 domains; the agent swaps the table always and loads only on a new config hash (D3); **strict decode refuses `{` and `}` in `acme.email`, `acme.directory`, `ca_root_file`, every `domains[].host`, `uploaded[]` and the panel domain, and re-checks `certmagic.SubjectQualifiesForPublicCert` on every host** (E2); remote agent unchanged |
    | `cert_status` | `hosts` (≤ 200) | per host: `source`, `present`, `trusted`, `not_before`, `not_after`, `issuer`, `sha256` | public data only; via `AllMatchingCertificates` and the map |
    | `tls_cert_put` | `host`, `chain_pem`, `key_pem` | `{sha256}` | structure and safety only; `key_pem` never echoed or logged; ≤ 64 KiB request |
    | `tls_cert_drop` | `host` | `{}` | |
    | `tls_cert_list` | — | `[{host, sha256}]` | boot comparison |

15. **D14. The panel domain.**
    - **Setting it** is `panel.set_domain` (admin, **Sensitive**, `SessionOnly`). One load; **the Host and Origin allowlists follow the committed config** after a successful load, for set and clear.
    - **"Trusted for redirects"** means `trusted(panel domain)`, **and** no `cert_failed` of kind `unauthorized`, `dns` or `connection` newer than **the later of `cert_obtained_at` and the `NotBefore` of the managed panel certificate being served** (read through `AllMatchingCertificates` / `cert_status`, the same basis as D10's display rule), **and** keep-IP is off. Using `NotBefore` matters because a lost `cert_obtained` event would otherwise keep the redirect, and the QM4a-5 IP sign-in refusal, off for about 60 days, until the next renewal's event (Revision 5).
    - **Affected hosts:** every panel host except loopback and the panel domain itself, that is **every non-loopback IP literal (public or private) and every `--panel-host` name**.
    - **The IP → domain redirect:** while trusted for redirects, `GET`/`HEAD` on affected hosts, on `:443` and `:80`, get `308` to `https://<panel domain>` + `r.URL.EscapedPath()` + `?RawQuery`, built only from the configured name. Not redirected: `localhost`, `127.0.0.1`, `::1` Hosts (this exemption is Host-based) and `/api/` paths.
    - **The sign-in refusal (QM4a-5, answered yes).** While trusted for redirects, on affected hosts, the control plane answers **403 with "Sign in at https://<panel domain>"** to these routes, **whatever headers the request carries** (cookies, `Authorization` or none):
      - `POST /api/v1/setup/enroll`, `POST /api/v1/setup/complete`;
      - `POST /api/v1/auth/login`, `POST /api/v1/auth/2fa` (recovery codes go through it), `POST /api/v1/auth/reauth`;
      - the actions `auth.password_change`, `auth.totp_reenroll_begin`, `auth.totp_reenroll_confirm`, `auth.recovery_regenerate`.

      So an existing IP session keeps read access and non-Sensitive actions until it expires, but cannot get fresh 2FA or change credentials there. Logout and `auth.sessions_revoke` stay allowed (removing access always works). Token-authenticated action routes are not in the refused set, so API scripts keep working. **The check runs in the control plane on the matched route after its own path normalisation**, not as a Caddy prefix match.
      - **The loopback exemption for the refusal needs both** a loopback Host **and** a loopback TCP peer. The peer is the single `X-Forwarded-For` value that Caddy always overwrites and the control plane already trusts only on its socket (M2, G2), so a remote client sending `Host: localhost` is not exempt.
      - It lifts by itself when the condition stops holding.
    - **Break-glass:** the Settings switch "Keep the panel working on the IP address" (`panel.set_keep_ip`, Sensitive) and the flag **`--panel-keep-ip`** (audited at start when it changes).
    - **Sessions** are host-scoped `__Host-` cookies; the first visit to the domain needs a new sign-in.
    - **Re-secure checklist (G5).** Raised when `trusted(panel domain)` first holds, whatever keep-IP says. **Any control-plane evaluation of `trusted(panel domain)` raises it**: a `panel.status` read, the Overview's "Needs attention", or the sign-in refusal check. The `cert_obtained` event only makes it sooner, so a lost event cannot delay it (Revision 5). It sets `meta.totp_reenrol = pending`. Settings › Security and Overview show: "Your sign-in was set up over a self-signed connection, which someone on the network could have watched. At https://<panel domain>: 1. set up your authenticator again, 2. change your password, 3. make new recovery codes, 4. sign out other sessions", each linking to the M2 action (`auth.totp_reenroll_*`, `auth.password_change`, `auth.recovery_regenerate`, `auth.sessions_revoke`). **It clears only when `auth.totp_reenroll_confirm` succeeded on a request whose Host was the panel domain, after the certificate became trusted** (the audit row records the Host). "Dismiss" clears it and is audited.
    - **Passkeys (M4b):** the change dialog warns that changing the domain later removes passkeys.
    - **The panel domain must not be** an app domain, a `--panel-host` name, an IP literal or a reserved name.
    - **Behind Cloudflare's proxy:** warned against, not refused (QM4a-4).

16. **D15. HSTS on the panel domain only, without `includeSubDomains` or `preload`.** `Strict-Transport-Security: max-age=31536000` (QM4a-1) only when `Host` is the panel domain. Browsers ignore HSTS over connections with certificate errors ([RFC 6797 §8.1](https://www.rfc-editor.org/rfc/rfc6797#section-8.1)), and the panel domain never uses test certificates.

17. **D16. Domain name rules (fuzzed).** Trimmed; one trailing dot removed; IDNA (UTS 46, lookup) to ASCII; lowercased. Total ≤ 253; labels 1–63 LDH, no leading or trailing hyphen; at least two labels; last label not all digits; no IP literal; no `*`; not `localhost` or under `.localhost`, `.local`, `.internal`, `.test`, `.example`, `.invalid`, `.onion`, `.home.arpa`; **not a current `--panel-host` name**. The UI shows the Unicode form and, when it differs, the ASCII form. `golang.org/x/net/idna` must be linked (V14; else a rule 4 row). **At most 10 domains per service and 200 in total** (the same cap is used in the budget table and R11). The generator independently refuses any name Caddy treats as local (E3: such names made `pki` try to install its root with `sudo`): `TestGeneratorNeverEmitsANameCaddyTreatsAsLocal` and invariant (c) in D4.

18. **D17. IPv6: dual-stack ingress, IPv4 containers.** Go sets `IPV6_V6ONLY=0` itself on wildcard `tcp` listeners (V17), so `net.ipv6.bindv6only` does not matter; hosts with IPv6 disabled get IPv4 only. V17 was measured on darwin with a plain Go listener, so **`TestListenersAcceptIPv6` runs on the Linux CI against Caddy's real `:443` listener**. It skips only when the host has no `::1`. **When `::1` exists but the dial fails, the test fails rather than skipping** (Revision 5). Diagnostics check AAAA, because **Let's Encrypt prefers IPv6 and falls back to IPv4 only on a network-level failure of the first HTTP-01 request** ([Let's Encrypt, IPv6 support](https://letsencrypt.org/docs/ipv6-support/)).

19. **D18. Cloudflare and other proxies.**
    - **Automatic HTTPS through Cloudflare's proxy works with HTTP-01**; `:443` answers challenges too. Community reports name WAF rules, Bot Fight Mode and cache rules as things that break it ([Let's Encrypt community](https://community.letsencrypt.org/t/fyi-for-github-pages-or-vercel-netlify-with-cloudflare/231054), [Cloudflare community](https://community.cloudflare.com/t/let-lets-encrypt-bot-bypass-always-use-https/200274)); anecdotal, **verified at step 11 on a real zone**.
    - **Diagnostics:** "behind Cloudflare's proxy"; an Origin certificate on a name that does not resolve to Cloudflare; the certificate this server actually serves for the name (a local handshake), so "doesn't cover this name" (error 526) is caught.

20. **D19. Storage and backup of certificate material.** `DATA/caddy` holds the ACME account key, managed certificates and **their private keys, unsealed**, locks, and with `--tls-issuer internal` the `pki` root key. It is in `datadir.SecretPaths`. Every directory is 0700 and every file outside `locks/` is 0600. **certmagic writes `locks/*.lock` as 0644** (`filestorage.go` L411) inside a 0700 directory. Those files hold no secret, and `doctor` exempts them (V13; step 8 test; plan 0009's `doctor` reports drift on everything else). If step 11 adds the in-process `Locker` (see Background work), the lock files go away. **Plan 0010 puts `DATA/caddy` inside the encrypted part of the state archive.** `disable_storage_clean` stays on.
   - **Restoring without `DATA/caddy` re-issues every certificate** at the next start. That counts against Let's Encrypt's 50 certificates per registered domain per week, and gives the mass first-issuance peak (budget row "Peak, 50 new names"). Plan 0010 must restore `DATA/caddy` with the database and warn when it is missing.

21. **D20. `SD_FQDN`** is the service's oldest app domain, set at the `check` stage. Domain changes apply at the next deploy.

## Design

### Overview: the proxy after M4a

```
:80   server "main"   (Caddy answers ACME HTTP-01 first)  [serverdock_http]      (no reverse_proxy)
        1 /.well-known/serverdock/probe/<32 hex>  -> HMAC(k, nonce|host); other /.well-known/serverdock/* -> 404
        2 affected panel hosts (non-loopback IP literals, --panel-host): GET/HEAD and trusted-for-redirects
             -> 308 https://<panel domain><path>?<query>     else -> 308 https://<host><port><path>?<query> (M2)
          localhost / loopback literal Hosts -> 308 https://<host><port>... (M2, never to the domain)
        3 panel domain: trusted -> 308; else 503 "not ready"
          app domain: present and not test -> 308; test -> 503 test variant; else 503 "not ready"
        4 anything else -> 421
:443  server "https"  TLS: managed (cache) -> manager (uploaded names; panel leaf if none) -> panel leaf (default/fallback SNI)
        (Caddy answers ACME HTTP-01 here too)
        route A: panel hosts  [HSTS only for the panel domain] [serverdock_panel: redirect]  [reverse_proxy -> cp.sock]
                 (the sign-in refusal is enforced in the control plane on the matched route)
        route B: any other host (only when at least one app domain exists)
                 [serverdock_app host mode]  [reverse_proxy {http.vars.sd_upstream}]
:<port> server "apps" (M3a, unchanged)
tls app: load_files [panel leaf]; automate [production names, applied-not-paused] + [test names, applied-not-paused];
         policies: ACME production; ACME staging; manager policy for uploaded names;
         automation.on_demand.permission = serverdock_deny (global); disable_ocsp_stapling; disable_storage_clean
events: no apps.events in the config; serverdock_deny's Provision subscribes cert_obtained, cert_failed
        with events.App.On (server mode only, once per load) -> Go handler -> injected callback (2 s deadline)
```

- **Tickers (plan 0002 rule 3 amendment, landing in step 4; approved by `footprint`).** One 10 s Caddy upstream-health ticker per `reverse_proxy` handler. `TestAppTickerCountsPerState`:

  | State | Caddy metrics tickers |
  |---|---|
  | no public port, no app domain (panel domain or not) | 1 (the panel's, since M1) |
  | public ports only | 2 |
  | app domains only (an upload-waiting domain counts) | 2 |
  | both | 3 |

  Never rebuilt by a table swap, a certificate-map swap or an event; only by a load. **Rejected alternative:** sharing the panel's `reverse_proxy` for route B. **If V15 shows ports and domains can share one server and one `reverse_proxy`, that is used and the amendment is dropped.**
- **One `Applier`, two hashes, last-attempted rule** (D3).
- **Remote agents:** nothing new is built in agent mode; the remote Caddy config stays byte-identical.

### Data model: migration `0006_domains.sql`

Once step 2 merges, 0006 is never edited. Additive (no table rebuild). `foreign_keys(1)` holds.

```sql
CREATE TABLE domains (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  name              TEXT NOT NULL UNIQUE,      -- ASCII form, lowercase, no trailing dot; never edited
  kind              TEXT NOT NULL CHECK (kind IN ('app', 'panel')),
  service_id        INTEGER REFERENCES services(id) ON DELETE CASCADE,
  cert_source       TEXT NOT NULL DEFAULT 'acme' CHECK (cert_source IN ('acme', 'upload')),
  test_certs        INTEGER NOT NULL DEFAULT 0 CHECK (test_certs IN (0, 1)),
  route_error       TEXT,
  acme_started_at   TEXT,                      -- add, resume, source switch, test -> production
  cert_error_code   TEXT,
  cert_error_detail TEXT,                      -- cleaned CA problem text, <= 300 chars
  cert_error_at     TEXT,
  cert_retry_after  TEXT,
  cert_obtained_at  TEXT,
  cert_fail_times   TEXT NOT NULL DEFAULT '[]', -- D10a: JSON array of the last 5 failure times
  acme_paused       INTEGER NOT NULL DEFAULT 0 CHECK (acme_paused IN (0, 1)),  -- applied pause; jobs and the restart budget only
  acme_pause_streak INTEGER NOT NULL DEFAULT 0 CHECK (acme_pause_streak >= 0), -- D10a back-off: 1 h, 4 h, 24 h, 24 h ...
  acme_le_paused    INTEGER NOT NULL DEFAULT 0 CHECK (acme_le_paused IN (0, 1)), -- Let's Encrypt paused the identifier; never auto-resumed
  paused_until      TEXT,
  cert_key_lost     INTEGER NOT NULL DEFAULT 0 CHECK (cert_key_lost IN (0, 1)),
  cert_put_refused  INTEGER NOT NULL DEFAULT 0 CHECK (cert_put_refused IN (0, 1)),
  dns_check_json    TEXT,
  dns_checked_at    TEXT,
  created_at        TEXT NOT NULL,
  CHECK ((kind = 'panel') = (service_id IS NULL)),
  CHECK (kind = 'app' OR (cert_source = 'acme' AND test_certs = 0)),
  CHECK (cert_source = 'acme' OR (test_certs = 0 AND acme_paused = 0 AND acme_le_paused = 0))
) STRICT;
CREATE UNIQUE INDEX domains_one_panel ON domains(kind) WHERE kind = 'panel';
CREATE INDEX domains_service ON domains(service_id);

CREATE TABLE domain_certificates (
  domain_id         INTEGER PRIMARY KEY REFERENCES domains(id) ON DELETE CASCADE,
  chain_pem         TEXT NOT NULL,
  key_ciphertext    BLOB NOT NULL,             -- secretbox AppColumns, AAD "domain_certificates/<domain name>/key"
  sha256            TEXT NOT NULL,
  issuer            TEXT NOT NULL,
  sans_json         TEXT NOT NULL,
  not_before        TEXT NOT NULL,
  not_after         TEXT NOT NULL,
  cloudflare_origin INTEGER NOT NULL CHECK (cloudflare_origin IN (0, 1)),
  actor_kind        TEXT NOT NULL, actor_id TEXT NOT NULL,
  uploaded_at       TEXT NOT NULL
) STRICT;

-- D10a restart budget (Revision 5 final fixes, security item 5): keyed by ASCII name, no foreign key,
-- so removing a domain or switching its source never clears it. Pruned to W (70 min) by the same transaction.
CREATE TABLE acme_restart_log (
  name              TEXT NOT NULL,             -- ASCII form, lowercase, no trailing dot (same normaliser as domains.name)
  at                TEXT NOT NULL              -- load time
) STRICT;
CREATE INDEX acme_restart_log_name_at ON acme_restart_log(name, at);
```

- **`acme_paused` is written only by `domains.pause_acme`, `domains.resume_acme` and the restart budget inside the applier's pre-load transaction** (D10a), and is cleared by `domains.remove` with the row. **`acme_restart_log` is written only by that transaction** (insert, and delete of rows older than W). **Nothing else clears it: not `domains.remove`, not a source switch, not "Try again now".** A switch to an upload clears `acme_pause_streak` and `acme_le_paused` together with `acme_paused`; the restart log is kept. A name never gets a third row within W (it is paused instead) and rows older than W are pruned, so the table stays at a few hundred rows at most.
- Separate flag columns, not a shared `needs_attention` slot (M3b's `env_lost` lesson).
- **`meta` keys:** `acme_email`, `panel_keep_ip`, `panel_keep_ip_flag_last`, `totp_reenrol`, `proxy_config_error` (the last failed config load's reason and hash, cleared by the next successful load).
- **Fixture:** `v6.db` generated by `TestGenerateV6Fixture`, with an upgrade test from `v5.db`.

### Route generation (`internal/domains`, through M3a's route lock)

- `deploy.applyRoutes` reads services, active deploys, domains (test flags, **applied** pause flags), the uploaded-name set, panel domain, keep-IP, ACME settings and the current `--panel-host` list, builds answers, validates each domain, and calls `proxy_apply`. **No other code calls `proxy_apply`.** The boot base config uses the same generator.
- The route lock never holds a database write transaction across `proxy_apply`.
- Service delete cascades its domains; the apply after it is one load if it had domains.

### Diagnostics and the UI copy

Every message has a heading (state word), what happened, and what to do. `<…>` values are cleaned. CA problem text is cleaned, cut to 300 characters and rendered as text.

| Code | Shown as | What happened | What to do |
|---|---|---|---|
| `dns_ok` | ● DNS points here | `<name>` points to `<addr>`, which is this server. | Nothing. "We can't test from inside whether your provider's firewall lets the internet reach ports 80 and 443." |
| `dns_reaches` | ● Reaches this server | `<addr>` isn't on this server, but a test request to it arrived here. | Nothing. |
| `dns_none` | ▲ No address records | `<name>` has no A or AAAA record yet. | At your DNS provider, add an A record for `<name>` pointing to `<ipv4>` (and an AAAA record pointing to `<ipv6>` if you use IPv6). New records can take from a few minutes to an hour to show up. |
| `dns_nxdomain` | ▲ Name doesn't exist | DNS says `<name>` does not exist. | Check the spelling, and that the domain is registered and its name servers are set. |
| `dns_elsewhere` | ▲ Points to another server | `<name>` points to `<addr>`, which is not this server, and a test request to it didn't arrive here. | Change the A record to `<ipv4>`. If a load balancer or CDN of yours is meant to sit in front of this server, that is fine, as long as it passes this name's requests on ports 80 and 443 through to this server. |
| `dns_aaaa_elsewhere` | ▲ IPv6 address is wrong | The A record is right, but the AAAA record points to `<addr6>`, which doesn't reach this server. Let's Encrypt tries IPv6 first, so the certificate will fail. | Fix the AAAA record to `<ipv6>`, or delete it. |
| `dns_cloudflare` | ◇ Behind Cloudflare's proxy | Requests for `<name>` go to Cloudflare first (orange cloud). | This works with automatic HTTPS or an Origin certificate. In Cloudflare, set SSL/TLS to **Full (strict)** once the certificate here is ready. If issuing fails, check that no Cloudflare WAF, bot or cache rule blocks `/.well-known/acme-challenge/`. Your app sees Cloudflare's addresses as visitor IPs. |
| `dns_private` | ▲ Points to a private address | `<name>` points to `<addr>`, which is a private or special address on this server. Let's Encrypt can't reach it from the internet. | Point the record at this server's public address: `<ipv4>` (and `<ipv6>` for IPv6), or delete the record if it is not meant for this server. (Revision 9 review fixes, item 4: only a public interface address counts as "this server".) |
| `dns_unknown` | ◌ Couldn't check DNS | This server couldn't look up `<name>` (`<timeout \| resolver error>`). | Try again. If it keeps failing, check this server's DNS settings. |
| `reach_unknown` | ◌ Couldn't confirm | `<name>` points to `<addr>`, and ServerDock couldn't confirm it reaches this server. *(Non-public:)* "It's a private or special address, or one on a network this server is directly connected to, and it isn't this server's; ServerDock doesn't test those." *(Not tested this time:)* "ServerDock didn't send a test request this time (<reason>)." *(Public:)* "Some routers don't let a server reach its own public address." | If you know `<addr>` reaches this server, continue. |
| `caa_blocks` | ▲ Your DNS blocks Let's Encrypt | A CAA record on `<zone>` allows only `<cas>`. | Add a CAA record `0 issue "letsencrypt.org"`, or upload a certificate instead. |
| `acme_connection` | ▲ Let's Encrypt couldn't connect | Let's Encrypt couldn't reach `<addr>` on port 80 or 443. | Open ports 80 and 443 to the internet in your provider's firewall (and on this server's firewall, if it has one). ServerDock keeps retrying automatically. |
| `acme_unauthorized` | ▲ Another server answered | Let's Encrypt reached a server that isn't this one. | Make sure every A and AAAA record for `<name>` points to this server. ServerDock keeps retrying automatically. |
| `acme_dns` | ▲ Let's Encrypt couldn't find the name | Let's Encrypt's DNS lookup for `<name>` failed. | Wait for new records to spread. ServerDock keeps retrying automatically. |
| `acme_rate_limited` | ⏸ Let's Encrypt rate limit (paused name) / ▲ Let's Encrypt rate limit (a trusted name whose renewal was refused; never paused) | Let's Encrypt won't issue a new certificate for `<name>` until `<time UTC>` (`<limit>`). | Nothing to do: ServerDock tries again then. Removing and re-adding the domain doesn't help. |
| `acme_paused` | ⏸ Paused | Several attempts failed recently, so ServerDock paused to stay under Let's Encrypt's limits. *(Streak ≥ 2:)* "It has paused this name `<n>` times in a row, so it waits longer each time." | Fix the problem shown with the last error, then press **Try again now** (available from `<time UTC>` when the recent-attempts window is still full), or wait: ServerDock tries again at `<time UTC>`. |
| `acme_identifier_paused` | ▲ Let's Encrypt paused this name | After many failed attempts, Let's Encrypt stopped accepting requests for `<name>` from this server's account. ServerDock won't retry on its own. | Fix the problem, then unpause the name at Let's Encrypt using the link from its message (shown as text): `<cleaned portal URL>`. Then press **Try again now**. |
| `acme_contact_default` | ▲ Contact email problem | Let's Encrypt rejected the account contact `default`. This can happen on a first start with several domains and no contact email. | Set a contact email in Settings › HTTPS. A restart alone may not clear it (Revision 10 review fixes, item 7). |
| `acme_no_result` | ▲ No result yet | Let's Encrypt hasn't finished after 15 minutes and ServerDock has no error to show. | Check DNS below. ServerDock keeps retrying automatically. |
| `acme_rejected` | ▲ Let's Encrypt won't issue for this name | `<cleaned detail>` | Use a name you control under a public domain, or upload a certificate. |
| `acme_other` | ▲ Certificate request failed | `<cleaned detail>` | ServerDock keeps retrying automatically. If it keeps failing, see the docs link. |
| `test_cert` | ◇ Test certificate | This domain uses Let's Encrypt's staging service. Browsers will show a warning. | When testing is done, switch to real certificates. |
| `not_public` | ◇ Not publicly trusted | The certificate comes from `<issuer>`, which browsers don't trust by default. | That's expected with a private certificate authority. For a public site, use Let's Encrypt. |
| `no_roots` | ◌ Can't check trust | This server has no system CA certificates, so ServerDock can't confirm certificates are trusted. | Install your system's CA certificates package (for example `ca-certificates`). |
| `proxy_config_failed` | ▲ Proxy configuration not applied | The proxy couldn't apply the latest configuration: `<reason>`. Apps keep serving with the previous configuration; new domains and changes wait. | Fix the cause, then press **Try again**. |
| `byo_waiting` | … Waiting for your certificate | This domain uses an uploaded certificate, and none is uploaded yet. Visitors see a certificate warning, or Cloudflare error 526. | Upload the certificate and key, or switch to automatic HTTPS. |
| `byo_expiring` | ◇ / ▲ Expires in `<n>` days | The uploaded certificate expires on `<date UTC>`. ServerDock can't renew uploaded certificates. | Create a new certificate (for Origin certificates, in Cloudflare › SSL/TLS › Origin Server) and replace this one. |
| `byo_expired` | ✕ Certificate expired | The uploaded certificate expired on `<date UTC>`. Browsers, and Cloudflare in Full (strict), reject it. | Replace it now, or switch to automatic HTTPS. |
| `byo_origin_not_proxied` | ▲ Browsers will reject this certificate | This is a Cloudflare Origin certificate, which only Cloudflare trusts, but `<name>` doesn't go through Cloudflare's proxy. | In Cloudflare DNS, turn the proxy on (orange cloud) for `<name>`, or switch to automatic HTTPS. |
| `served_mismatch` | ▲ Wrong certificate served | This server sends a certificate for `<sans>` when asked for `<name>`. | Upload a certificate that covers `<name>`, or switch to automatic HTTPS. |
| `cert_key_lost` | ▲ Certificate key lost | The private key was deleted with the lost master key. Visitors see a certificate warning, or Cloudflare error 526. | Upload the certificate and key again, or switch to automatic HTTPS. |
| `cert_put_refused` | ▲ Certificate couldn't be loaded | ServerDock couldn't load the stored certificate at start (`<check>`). | Upload the certificate again, or switch to automatic HTTPS. |

ACME problem types are mapped from RFC 8555 error URNs ([§6.7](https://www.rfc-editor.org/rfc/rfc8555#section-6.7)), with recorded problem documents as fixtures (Pebble enforces no rate limits).

### Actions added or changed in the registry

| Action | Risk | Scope | Flags | Notes |
|---|---|---|---|---|
| `domains.list` | read | read | — | never a lookup or probe |
| `domains.check` | read | **admin** | a burst of 6, then one every 10 s per credential (6 a minute); 20 a minute per install; 4 in flight | D8 |
| `domains.add` | mutate | admin | — | `{service, name, source, test}`; one load |
| `domains.remove` | mutate | admin | **inside-the-action check when an upload exists** (fresh 2FA, tokens denied) | one load; files kept |
| `domains.move` | mutate | admin | — | table swap |
| `domains.set_test_certs` | mutate | admin | — | turning on refused while trusted; never on the panel domain; off = two loads |
| `domains.retry` | mutate | admin | once a minute per domain, 10 per install | only on a paused name (⏸ or `acme_identifier_paused`); refused while a rate-limit window is open or the restart window is full (D10); resets the streak; enqueues `domains.resume_acme` now |
| `domains.set_certificate` | mutate | admin | **Sensitive** | `key_pem` `sd:"secret"`; audit row: SHA-256, issuer, SANs |
| `domains.use_automatic` | mutate | admin | **inside-the-action check when an upload exists** | one load |
| `domains.pause_acme` | mutate | admin | **JobOnly**, system invoker; **one per install, debounced 2 min, at most one queued** | D10a; pauses every eligible name in one load (none if the hash is unchanged) |
| `domains.resume_acme` | mutate | admin | **JobOnly**, system invoker; **one per install**, run at the earliest `paused_until` (15-minute boundaries) | D10a; resumes every due name in one load; never a Let's Encrypt-paused name |
| `domains.record_cert_event` | mutate | admin | ConsoleOnly (system), `System` = "record a certificate event from the embedded proxy on the domain's row" | D7; 2 s deadline including the database wait; never stores `csr_pem` or paths |
| `services.create` (changed) | mutate | admin | — | optional `domain`; one transaction, one load |
| `services.get`, `services.list` (changed) | read | read | — | domains with states |
| `panel.status` | read | read | — | domain, state, trusted-for-redirects, keep-IP source, re-secure checklist, no-roots warning, dropped-event count |
| `panel.set_domain` | mutate | admin | **Sensitive, SessionOnly** | one load |
| `panel.set_keep_ip` | mutate | admin | **Sensitive, SessionOnly** | table swap |
| `acme.get` | read | read | — | email only to `admin` |
| `acme.set` | mutate | admin | — | `{email?}`, a strict addr-spec (≤ 254 ASCII, no CR/LF, no `{` `}`, D9); one load; **becomes Sensitive if it ever gains a directory or issuer field** |
| `auth.totp_reenrol_dismiss` | mutate | admin | SessionOnly | audited |
| `auth.totp_reenroll_confirm` (changed) | — | — | — | audit row records the request Host (X5) |

- **Unattended work** added to `security.md`: `domains.record_cert_event`, `domains.pause_acme`, `domains.resume_acme`, and the restart budget's pause inside the applier.
- MCP gets `domains.list`, `panel.status` and `acme.get` only.
- OpenAPI and web types regenerated; the route matrix covers every new action.

### UI (SPA)

**Mockups first, a visual review with screenshots, wireframes only as labelled previews** (maintainer rule).

1. **Service › Domains** (sub-navigation Deploys · Environment · **Domains** · Settings).
   - Table at ≥ 768 px (`<caption>`, `.table-wrap`) and cards below: Domain (Unicode and ASCII when they differ), HTTPS state (word + symbol), Certificate, DNS, "Details".
   - **Add domain**: "Domain name" (hint with the A and AAAA records); "Certificate" radio group **Automatic (Let's Encrypt), recommended** / **I'll upload my own (for example a Cloudflare Origin certificate)**; under Automatic, "Use test certificates while I set this up (browsers will warn)"; **Check DNS** with its result in a `role="status"` region; **Add domain** → confirmation dialog naming the domain, the service and what happens next (with the DNS-not-ready and other-domain-failing notes).
   - Empty state with a hint and docs link.
   - While a domain is "Setting up", polling `domains.list` only while visible: 5 s for 2 minutes, then 15 s, for at most 10 minutes, then a Refresh button; one announcement per state change.
2. **Domain details** (`/services/[project]/[name]/domains/[domain]`): HTTPS (state, source, issuer, dates, SHA-256, last error with its copy, **Try again now** only when paused, the test-certificate switch); DNS (**Check again**); What this server serves; Certificate (Upload / Replace, Switch to automatic: step-up when an upload exists); Remove domain (step-up when an upload exists).
3. **Upload certificate**: **Certificate chain (PEM)** and **Private key (PEM)** labelled textareas (monospace, `autocomplete="off"`, `spellcheck="false"`) each with a **Choose file** button. Above them:
   > **About Cloudflare Origin certificates.** A Cloudflare Origin certificate is a free certificate that only Cloudflare trusts. Use it when this domain stays proxied through Cloudflare (orange cloud) with SSL/TLS set to **Full (strict)**. If you turn the proxy off, visitors' browsers will reject it. It doesn't stop anyone from reaching this server directly; ServerDock can't yet limit this domain to Cloudflare. Cloudflare doesn't remind you before it expires; ServerDock warns you 30, 14 and 3 days ahead.

   "The private key is stored encrypted and is never shown again." Step-up on submit; errors in the summary linked to the field; **the key text never goes into a store, URL, history state or browser storage, and is cleared on success and on navigating away**.
4. **New service:** optional "Domain" field.
5. **Settings › HTTPS:** contact email; the CA in use (read-only); this server's addresses; the no-roots warning when it applies.
6. **Settings › Panel address:** current access; **Panel domain** with Check DNS, the Cloudflare warning, the passkey note, the new-sign-in note, and "Once the domain works, signing in on the IP address is switched off, except over an SSH tunnel"; Save (step-up); state; "Open the panel at …" once trusted; **Keep the panel working on the IP address** (step-up; "on (set by the server flag)" and disabled when the flag is set).
7. **Settings › Security:** the re-secure checklist ("do this at https://<panel domain>") with a link per item and "Dismiss". On an IP host the links say they open the panel domain.
8. **Overview:** "Needs attention" entries for ▲/✕/⏸ domains, a failed proxy config, the panel certificate, expiring uploads (urgent first), the checklist, keep-IP info. **Services list:** a Domain column. **The refused IP sign-in page** shows "Sign in at https://panel.example.com" as a link, not an error.

**Accessibility (plan 0002 rule 6; M2 and M3a rules carry over):** states as word plus symbol, absolute dates with timezone; every row control's name includes the domain; one `role="status"` region for results and polling, the page's `role="alert"` once for failures, no focus moves, polling stops when hidden; `<fieldset>`/`<legend>` for radio groups; visible labels and `aria-describedby` hints on upload fields; file buttons name their target; dialogs name target and consequence, verb buttons, Cancel focused, Escape closes, focus returns; 44 px targets, reflow at 320 px, both themes, forced colours, reduced motion, keyboard-only; zero axe violations in all 8 projects; a manual screen-reader pass by the maintainer.

### Planner defaults (the maintainer may change any)

- 10 domains per service, 200 in total; primary domain = oldest.
- Let's Encrypt production, no ZeroSSL; HTTP-01 and TLS-ALPN-01; ECDSA P-256 for ACME certificates.
- HSTS one year, no `includeSubDomains`, no `preload`.
- Upload limits: chain 32 KiB, key 16 KiB, 5 certificates, RSA 2048–8192 or ECDSA P-256/P-384.
- Upload warnings at 30, 14 and 3 days; automatic warning when a renewal failed and a sixth of the lifetime is left.
- D10a: restart budget 2 per W = 70 min; `P = 2` in a rolling hour; back-off 1 h, 4 h, 24 h, then 24 h; resumes on 15-minute boundaries; the pause job debounced 2 min; `cert_retry_after` capped at 7 days.
- `domains.check`: 6 a minute per credential, 20 per install; "Try again now": once a minute per domain, 10 per install.

## Footprint rules for new Go code (S4)

- **No package-level work** in `internal/domains`, `internal/netpolicy` or the new proxy code. Named under `nopkginit`: the Cloudflare prefix list, the Origin CA roots, the netpolicy range tables and the copy tables (`sync.OnceValue`), and the probe HMAC key (created on the first `:80` provision).
- **Agent mode runs none of it.** The remote op table stays `{hello, logs}`; the remote Caddy config is byte-identical.
- **No new runtime dependency** (V1, V14; binary diff with the same toolchain, `-trimpath`, server build, gzip; a rule 4 row if anything is not linked).
- **No new timer of ours.** The D10a jobs use the existing scheduler timer.
- **Caddy and certmagic background work** listed in architecture.md Background work **in step 4**: certmagic maintenance now with real work (renew check and CA-paced ARI fetch per certificate); **per failing automatic name, a `doWithRetry` goroutine on its retry timer and a `keepLockfileFresh` goroutine** (V10; up to 30 days; at most 200 names, so ≤ 400 goroutines; fewer with D10a pauses); the `pki` timer with `--tls-issuer internal` only; the second app metrics ticker. Agent mode subscribes to no events and runs none of this.
- **Written exception to plan 0002 rule 3 (the 15 s floor): certmagic's lock refresher.** certmagic holds a name's issue lock across every retry wait, and `keepLockfileFresh` rewrites the lock file **every 5 s** for as long as the name keeps failing. That includes trusted names whose renewal is failing, which D10a never pauses. This is upstream code we cannot configure. It runs only while a name fails, never for healthy or no domains, and each tick is one small file write. **Step 11 measures idle CPU with 10 failing names.** If **idle CPU with 10 failing names is above 0.5 %** (Revision 10, review fixes: the trigger is the budget, not "measurable"; step 11 measured 0.07 % at 30 s and 0.09 % at 150 s, about 6 times a healthy install and well inside the budget, so the wrapper was not added), step 11 adds an **in-process `Locker` storage wrapper** (in-memory mutexes per lock name), which is safe because the data-directory lock already guarantees a single process. That wrapper also removes the 0644 lock files (D19) and the roughly 10 s stale-lock wait after `kill -9`: it stays a possible later item for those two reasons, not for footprint. `footprint` reviewed the measurement and approves.

## Footprint budget

**Allocation:** S2 ≤ 61 MB, S4 ≤ 46.9 MB (slack +2 / +0.5). Ceilings 200 / 100 MB; tripwires 80 / 50 MB. **Baseline: M3b's CI numbers.** Each step is judged by the CI full-run median plus an explained cause.

| | M3b (estimate) | M4a estimate | Limit | Cost |
|---|---|---|---|---|
| **S2 live watcher** (no domains) | ≈ 55 MB | **+0.3–0.6 MB** | ≤ 61 | code pages only (no-domain golden) |
| **S12: S2 with 2 domains** (report-only, Pebble) | — | **+1–2.5 MB** over S2 | report; ≤ 61 | ACME and x509 code pages; ≈ 10 KB per certificate; one more `reverse_proxy` and ticker |
| **S4** | ≈ 46.7 MB | **+0–0.2 MB** | 46.9 | file-backed pages; nothing registered in agent mode |
| Idle CPU | 0.00 % | 0.00 % without domains; with domains one or two more 10 s in-memory ticks, the 10-minute renew check and CA-paced ARI fetches | < 1 % / < 0.5 % | |
| Idle CPU, 10 failing names | — | the 5 s lock refresher per failing name (written exception above) | report; trigger for the `Locker` wrapper | measured at step 11 |
| Peak during issuance | — | 1 name and **10 at once** (V20: +4.7 MiB heap for 10); expected ≤ 5 MB for one | report | certmagic's concurrency from V20 |
| **Peak, 50 new names at once** | — | ≈ 23 MiB by scaling V20 (≈ 90 MiB at 200 names: certmagic's concurrency is 1,000 and not configurable) | **peak RSS under the S2 tripwire of 80 MB** (about 25 MB of headroom above the ≈ 55 MB baseline); if crossed, `footprint` decides on batched first issuance before step 12. Batching is a fallback only: each batch load restarts every unfinished name, so it goes through the restart budget, and a batch is added only by a job, never by an event | transient, not idle; happens on first setup of many names or a restore without `DATA/caddy` (D19). Measured at step 11 as the RSS peak: **50 names measured 61 MB (VmHWM); 200 names not measured, about 80 MB extrapolated (about 0.13 MB per name)**, so the 200-name case sits at the tripwire and a one-off 200-name run before release (not per push) is recorded as a step 14 item |
| At the 200-domain cap | — | managed cache ≈ 2 MB; upload map ≈ 1–2 MB; **≤ 2 goroutines per failing name (≤ 400)**, ≈ 1.6 MB of stacks in the worst case | report | V10 |
| Binary (gzip) | ≈ 20.3 MB | **≈ +0.2–0.4 MB** against M3b's released binary | ≤ 40 MB | |
| SPA JS | M3b + | ≈ +10–15 KB; per-route chunks in steps 12–13 | ≤ 250 KB first load | |
| Disk | — | `DATA/caddy` ≈ 10 KB per distinct name, kept after removal | — | |

**Raises idle RAM?** With no domains, only code (≤ 0.6 MB). With domains, a bounded amount per certificate and **up to two more ticker goroutines** (one for app domains, one for public ports, per the ticker table). While names fail, 2 goroutines per failing name (≤ 400 at the cap) and a 5 s lock-file write each (the written exception); none while every name is healthy. The D7 boot buffer is fixed at 64 small entries. No new timer of ours.

**S12 method:** `bench/run.sh` scenario 12, report-only, runnable in CI with Pebble; the Pebble variant is the reported number (the internal-issuer variant adds the `pki` timer and is a comparison only); the idle window starts after both certificates are issued and the ACME client's idle connections have closed; two numbers (same process after issuance; after a restart); median of per-run medians.

**When things are measured:** every Go step's PR records the CI full-run S4 and S2 medians against M3b's; QUICK S4 only as same-machine A/B screens; step 4: S2 RSS and goroutines with no domains, and the S4 burst assertion; **step 5 is the judged S4 checkpoint, and work stops before step 6 if its median is above 47.4 MB**; step 11: peaks (1, 10 and 50 new names), idle CPU with 10 failing names, and goroutine dumps with managed and failing names; step 14: release numbers (full S4 against M3b's CI median with VmHWM as a watch figure, S2, S12, peaks, binary, SPA) in research 05.

## Security notes

- **New inputs (fuzzed):** domain names, Host values, uploaded PEM (both processes), ACME email, the probe path, op arguments, CA and DNS text (cleaned, cut, text only), netpolicy classification (`FuzzNetpolicyClassify`).
- **Caddy placeholders (E2):** `{` and `}` are refused in the e-mail (`acme.set`), in the agent's `proxy_apply` decode, and at start in `--panel-host`, the data-directory path and `--acme-directory`. A golden and fuzz walk of every generated string allows only generator-owned placeholders. This closes a token-to-master-key read through `{file.*}` echoed back by the CA (D9).
- **Generator invariants (E3, D4):** `automatic_https` disabled on every server; `pki` only with `install_trust: false`; `SubjectQualifiesForPublicCert` on every subject; admin API disabled, `persist: false`; storage always set; no file logs or `insecure_secrets_log`; OCSP stapling off (SSRF through attacker-chosen AIA in uploads). The only exec in the linked tree (`smallstep/truststore`) stays unreachable.
- **Certificate events:** the handler stores only the identifier, renewal flag, issuer, problem type and cleaned detail, never `csr_pem` or paths; it never returns an error (D7). Events are best effort and no security decision depends on one arriving: the D14 redirect and the IP sign-in refusal read the served certificate's `NotBefore`, and the checklist is raised on any read.
- **Parsing untrusted PEM:** size caps first; standard library only; RSA ≤ 8192 bits; errors never echo PEM.
- **Private keys:** uploaded keys in secretbox `AppColumns`, never shown, Sensitive to upload, step-up to remove; the SPA never stores them; the sentinel suite plants one. ACME keys, the account key and the `pki` root key are unsealed in `DATA/caddy` (0600/0700, `SecretPaths`, encrypted archive).
- **ACME abuse (row 93):** only admin-added names; global on-demand deny.
- **The probe:** `admin`; name validated first; crypto-random nonce per probe; only public addresses after unmapping (IANA special-purpose, NAT64, 6to4, Teredo, host, Docker and app networks refused); re-checked at dial; at most 4 per check; no redirects or proxy.
- **Host routing:** only route A reaches the control plane; app domains can never equal panel hosts; allowlists follow the committed config.
- **Redirects:** targets from configured names and the escaped path and query only.
- **Sign-in refusal:** exact routes and actions, on the same host set as the redirect, whatever headers the request carries, enforced on the matched route in the control plane; the loopback exemption needs a loopback TCP peer as well as a loopback Host.
- **Sibling subdomains:** CSRF header, exact Origin check and `__Host-` cookies; copy recommends a separate parent.
- **G15 closed** (D14, D15). **G5's M4 part closed** (re-secure checklist done on the panel domain).
- **Accepted risks added by M4a** (written into `docs/security.md` at step 14):
  - Cloudflare's addresses as client IPs for apps until Phase 2;
  - a domain with an Origin certificate can still be reached directly, bypassing Cloudflare;
  - the panel behind Cloudflare's proxy keys the sign-in back-off on Cloudflare addresses (QM4a-4);
  - an app domain shows a ServerDock page over plain HTTP before its first certificate (QM4a-2);
  - an expired upload keeps being served;
  - managed keys and the ACME account key are unsealed in `DATA/caddy`;
  - stored certificates of removed domains stay on disk;
  - ServerDock can't see a cloud firewall from inside; non-public names always show "unknown";
  - **every load restarts renewal attempts for trusted names that are failing renewal; they are never paused, so repeated admin changes can use up that name's failed validations for the hour; no outage while the certificate is valid** (D10a);
  - during a switch from automatic to uploaded, the old managed certificate can be served for a moment;
  - an existing IP session keeps read access and non-Sensitive actions until it expires, after the domain becomes trusted;
  - **certmagic's `mailto:default` account (E4):** on a first start with several names and no e-mail, the account can be registered with the contact `default`, which the CA rejects until ServerDock restarts. It is shown as `acme_contact_default`. `account_key` is not set, because that would put a private key in the config. Clearing the e-mail later does not remove it from the existing account;
  - **certificate events are best effort:** Caddy delivers no event for an attempt that a later load cancelled, and such drops are invisible to ServerDock. No safety rule depends on an event (D7, D10a, D14);
  - **no server sets `trusted_proxies`** (a rule, not a risk): Phase 2's Cloudflare client-IP work must be per route, never server-wide.
- **Remote agents:** every new op is `LocalOnly`.

## Steps (each one PR-sized, in order)

1. **Spike: verify against Caddy v2.11.9 and Pebble; ADR 0004 addendum B for the maintainer.**
   - **Done (Revision 4; gate passed, Revision 5).** Do: a throwaway program against Pebble built from the pinned module source. Answer each item from the source and a run; write Revision 4. (The CI Pebble image pinned by digest, and "one certificate in CI", moved to step 11; E5, Revision 5.)

     | V | Question | Class |
     |---|---|---|
     | V1 | ACME issuer, internal issuer (`pki`) and events app linked today (binary diff 0) | informational (rule 4 row if not) |
     | V2 | `automate` manages names with every server's `automatic_https` disabled | **no fallback** |
     | V3 | HTTP-01 answered on every server, `:443` included (`server.go` L709) | informational (confirm) |
     | V4 | TLS-ALPN-01 with our connection policy | fallback: HTTP-01 only, copy changed (D5) |
     | V5 | issuance is asynchronous; a failing name never fails `caddy.Load` | **no fallback** |
     | V6 | the cache survives `caddy.Load`; unrelated additions neither re-issue nor drop certificates; Pebble authorizations across N reloads while one name fails | **no fallback** |
     | V7 | `AllMatchingCertificates` per request: cost, and **`-race` with concurrent reads during loads** | **no fallback** |
     | V8 | event names, payloads, synchronous `Emit` | fallback: D7 |
     | V9 | staging-first retries for Let's Encrypt and for a custom directory | informational (copy) |
     | V10 | goroutines and timers with 0/1/2 managed and 0/1/2 failing names; ARI cadence; lock refresher; `pki` timer | informational (Background rows) |
     | V11 | the manager with the global deny: an empty entry gets the panel leaf and never an order; `default_sni`/`fallback_sni`; exact names | fallback: the loader (D12) |
     | V12 | both directions of a source switch | informational (confirm) |
     | V13 | certmagic file modes | informational (test) |
     | V14 | `x/net/idna` and `miekg/dns` linked | fallback: no CAA pre-check; rule 4 row for IDNA |
     | V15 | ports and domains in one server and one `reverse_proxy` | both outcomes acceptable (drop or keep the amendment) |
     | V16 | Pebble: short validity, challtestsrv AAAA `::1`, both challenge ports, `alternate_port` | fallback: a clock hook in the expiry test |
     | V17 | Go's wildcard listener sets `IPV6_V6ONLY=0` | informational (test skip) |
     | V19 | failed validations per load restart, **including the two boot loads**, with Caddy's challenge switching; sets `P` | fallback: if one restart already exceeds 4, limit each attempt to one challenge type (HTTP-01 unless port 80 is closed) and re-measure; if still above 4, stop and revise |
     | V20 | certmagic's issuance concurrency limit | informational (peak test) |

     (V18 was dropped in Revision 2 together with runtime `Manage`.)
   - Gate: the [step 1 gate](#entry-gate), including the maintainer's acceptance of addendum B.
   - Tests: the spike's tests (`spike/m4a/`, build tag `m4aspike`); goroutine dumps committed.
   - Footprint: goroutine dumps; binary diff.
   - Reviewers: `reviewer`, `systems` (required), `security` (required), `footprint` (required).

2. **Schema 0006, domain and Host name rules.**
   - Do: migration 0006 with the tables `domains`, `domain_certificates` and **`acme_restart_log`** exactly as in [Data model](#data-model-migration-0006_domainssql). The `domains` columns are: `id`, `name`, `kind`, `service_id`, `cert_source`, `test_certs`, `route_error`, `acme_started_at`, `cert_error_code`, `cert_error_detail`, `cert_error_at`, `cert_retry_after`, `cert_obtained_at`, `cert_fail_times`, `acme_paused`, **`acme_pause_streak`**, **`acme_le_paused`**, `paused_until`, `cert_key_lost`, `cert_put_refused`, `dns_check_json`, `dns_checked_at`, `created_at` (bold: added in Revision 5). `acme_restart_log(name, at)` with its `(name, at)` index has no foreign key to `domains` (Revision 5 final fixes, item 5; it replaces the `acme_restarts` column). Also `TestGenerateV6Fixture`, `v6.db`; D16; the shared Host normaliser; the store layer.
   - Tests: migrations fresh and from `v5.db`; `TestOnePanelDomainAtMost`; `TestPanelKindHasNoServiceUsesProductionACME`; `TestTestCertsOnlyForAutomaticAppDomains`; `TestUploadedDomainsAreNeverPaused` (including `acme_le_paused`); `TestRestartAndStreakColumnsDefault` (`acme_pause_streak = 0`, `acme_le_paused = 0`; `acme_restart_log` empty); `TestRestartLogSurvivesDomainDelete` (deleting a `domains` row, or its service, leaves the name's `acme_restart_log` rows); `TestDomainsCascadeWithTheService`; `TestNameRulesTable`; `TestAppDomainCannotBeAPanelHost`; `TestHostNormalisationTable`; `TestUnicodeAndASCIIFormsShownWhenTheyDiffer`; `FuzzDomainName`; `FuzzHostNormalise`.
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `security` (required), `systems`.

3. **Uploaded-certificate validation and storage (built, not registered).**
   - Do: every D11 check; reordering; Origin recognition by signature; the sealed store in `AppColumns()`; the refusal counting uploaded keys; `--forget-app-secrets` and `cert_key_lost`.
   - Tests: `TestUploadRefusesKeyThatDoesNotMatch`; `TestWildcardCoversOneLabelOnly`; `TestUploadRefusesExpiredAndNotYetValid`; `TestUploadWarnsUnder14Days`; `TestChainReorderedWhenLeafIsNotFirst`; `TestChainRefusedWhenALinkIsNotSigned`; `TestWeakKeysAndSHA1Refused`; `TestEncryptedKeyRefusedWithAPlainMessage`; `TestJunkBetweenPEMBlocksRefused`; `TestSizeCapsCheckedBeforeParsing`; `TestCloudflareOriginRecognisedOnlyBySignature`; `TestRefusalsNeverEchoPEM`; `TestUploadedKeyOpensOnlyForItsDomain`; `TestUploadedKeysCountForTheWrongKeyRefusalAtStart`; `TestAdminResetRefusesWithUploadedKeysAndAWrongKey`; `TestForgetAppSecretsDeletesUploadedKeysAndFlagsDomains`; `FuzzCertUpload`.
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `security` (required).

4. **Proxy config, `:80` handler, host table, policies, the deny permission; the applier's last-attempted rule; the ticker amendment.**
   - Do: `BuildConfig` with domains (no uploaded policy yet); the **`tls.permission.serverdock_deny` module** (permission only; the step 5 subscription goes in its `Provision`) as the global on-demand permission; the D4 generator invariants, the final `SubjectQualifiesForPublicCert` gate and the brace walk; the `--acme-ca-root` precheck; the `proxy_apply` brace refusals (D13); `serverdock_http`, `serverdock_panel` (redirect), host mode; `alternate_port`s; the config/table split with **"always swap the table; load only on a new config hash; never retry a failed hash on a deploy"**; the base config at `Start` with the **panel-only fallback**; D6 via `AllMatchingCertificates`, with the trust cache cleared on each load. Land the rule 3 amendment, the Background work rows and the lock-refresher written exception.
   - Tests: the no-domain golden; **`TestDenyModulePresentWheneverAutomateIsNonEmpty`** (every server-mode config with `automate` names or the manager policy); **`TestGeneratorInvariants`** (E3 (a)–(g)); **`TestNoBracesInGeneratedConfigExceptOwnPlaceholders`** (golden walk plus a fuzz target over generated configs); **`TestGeneratorNeverEmitsANameCaddyTreatsAsLocal`** (IP literal, space, wildcard, empty); **`TestCARootPrecheck`** (missing and unreadable file refused before generating); **`TestProxyApplyRefusesBraces`** (each field in D13, and a host failing `SubjectQualifiesForPublicCert`); **`TestProductionShapeReloadsRaceFree`** (`-race`: deny plus manager stub, reloads without `Stop`, concurrent handshakes and `AllMatchingCertificates` reads); goldens with domains, test domains, an applied pause, the panel domain; `TestAgentBuildConfigGolden` unchanged; `TestNoPKIAppUnlessInternalIssuer`; the M2 redirect tests; `TestS4BurstHostIsAPanelHost`; `TestUnknownHostIs421FromCaddy`; `TestAppDomainNeverReachesTheControlPlane`; `TestDeploySwitchUpdatesPortAndDomainsWithoutALoad`; **`TestFailedConfigLoadDoesNotBlockDeploySwitch`**; **`TestFailedConfigHashIsNotRetriedOnDeploy`**; **`TestBaseConfigFailureFallsBackToPanelOnly`**; **`TestBadACMESettingsAtBootStillServePublicPorts`**; **`TestPortChangeAfterFailedDomainLoadStillApplies`**; **`TestNoTrustedProxiesInAnyServerWithDomains`** (golden); **`TestForgedXFFOnSocketIgnoredByCaddyOverHTTPS`** (with an app domain present); `TestAddDomainIsOneLoad`; `TestGeneratorRejectedDomainCostsNoLoad`; `TestHTTPRedirectOnlyWhenPresent` (expired upload redirects; waiting upload name gets 503; test domain variant); `TestTrustedNeedsSystemRootsAndTheName`; `TestTrustCacheClearedOnLoad`; `TestNeverReadsTLSManaging` (a lint test that `HasCertificateForSubject` is not called); `TestProbeAnswersOnlyTheNonceShape`; `TestRedirectTargetsIgnoreAbsoluteFormAndDoubleSlash`; `TestHSTSOnlyOnThePanelDomainWithoutIncludeSubDomainsOrPreload`; `TestChallengeAnsweredOnTheHTTPSServer`; **`TestListenersAcceptIPv6`** (Linux CI, Caddy's real `:443` listener; fails, not skips, when `::1` exists but the dial fails); `TestAppTickerCountsPerState`; `nopkginit`. The D3 fallback tests (`TestFailedDomainChangeKeepsWorkingDomainsServing`, `TestBaseConfigFailureFallsBackToPanelOnly`, `TestBadACMESettingsAtBootStillServePublicPorts`, `TestPortChangeAfterFailedDomainLoadStillApplies`) are driven by a `--acme-ca-root` file removed after the precheck, the one load-time failure V5 found.
   - Footprint: CI S2 and S4 medians; S2 RSS and goroutines with no domains.
   - Reviewers: `reviewer`, `systems` (required), `security` (required), `footprint` (required).

5. **Certificates in the agent: the manager module, uploaded policy, map, `cert_status`, `tls_cert_*`; the D7 subscription in the deny module's `Provision`.**
   - Do: D12 (or the loader), with SNI normalised by the D2 Host function; D13; the D7 subscription in `serverdock_deny`'s `Provision` (server mode only, once per load, `cert_obtained` and `cert_failed`, a handler that never returns an error, `errors.As(acme.Problem)` classification, only the allowed fields passed on); the server-mode callback adapter with the 2 s deadline (no separate busy timeout: the context bounds the wait) (step 6 plugs `domains.record_cert_event` into it); the 64-entry boot buffer; the boot put pass before the first load.
   - Tests: `TestUploadedCertServedWithoutALoad`; `TestReplaceSwapsForNewHandshakesOnly`; `TestDenyPermissionNeverIssuesOnDemand` (a listed name with no map entry: handshake gets the panel leaf, no order, and `:80` gives 503 because the name is not present); `TestWaitingUploadNameServesFallbackLeaf`; `TestManagerMatchesExactNamesOnly`; `TestManagerCertHasLeafSet`; `TestNoUploadedNameHandshakesAgainstAnEmptyMapAtBoot`; `TestUploadedCertServedFromTheFirstDomainLoad`; `TestCertPutChecksStructureOnly`; `TestCertPutKeyNeverInLogsOrErrors`; `TestWorstCaseCertPutFitsTheRequestLine`; `TestCertStatusReturnsPublicDataOnly`; `TestRemovedDomainLeavesCacheAndMap`; **`TestManagerNormalisesSNI`** (`UP.example.com`, a trailing dot); **`TestManagerNeverReturnsNil`**; **`TestManagerPolicyHasExplicitIssuersAndGlobalDeny`** (golden); **`TestNoEventSubscriptionInAgentMode`** (replaces `TestEventCallbackNilInAgentMode`); **`TestEventSubscribedOnceDeliveredOnce`** (`-race`; a second `On` is refused; one delivery per event across reloads; it must exercise **renewals driven by the maintenance goroutine during reloads**: short-validity Pebble certificates with `renew_interval` under 1 s, the deny plus manager config, and reloads without `Stop`; modelled on `security`'s `spike/m4a/zz_secreview_test.go` from the spike review); **`TestEventHandlerNeverReturnsAnError`**; **`TestEventPayloadDropsCSRAndPaths`**; **`TestCertEventWriteGivesUpWithin2s`** (a real SQLite write lock held by another connection; the callback returns within 2 s plus a small slack, and the drop is counted); **`TestBootPutPassSurvivesAnUnreadableRow`** (must: `ErrKeyUnavailable` or a parse error on one stored certificate sets that domain's `cert_put_refused` and the pass carries on with the others; it is never a boot failure; added in Revision 6, review fixes item 11); **`TestBootBufferHolds64AndCountsOverflow`** (drained once when wired; no goroutine); `TestRemoteAgentServesNoNewOp`; goleak.
   - Footprint: **the judged CI full-run S4 median; stop before step 6 if above 47.4 MB.**
   - Reviewers: `reviewer`, `security` (required), `systems`, `footprint` (required).

6. **Control plane: domain actions, route generation, boot, `SD_FQDN`, events into the database, read rules.**
   - **MUST (security M1(a), Revision 7 review fixes):** the agent's upload map is a cache of the database, and the control plane keeps it right. Before and after every load that touches uploads it compares `tls_cert_list` with the database and **drops stale entries** (an entry for a name that is not an upload domain with a stored certificate, or whose SHA-256 differs); a failed drop is retried and shown, never ignored. Order: **put, then apply** when adding or replacing an upload; **apply, then drop** when removing one or switching to automatic. **The put and the apply that lists the name run back to back under one hold of the route lock, with no other apply between them** (Revision 8, from the `systems` re-review): the agent marks an entry stale when a committed part leaves its name out, so a put followed by an apply WITHOUT the name would strand the new upload. `tls_cert_list` also reports a `stale` flag, and the reconciliation puts a stale entry that the new part lists again from the database. `TestAnApplyRacingAnUploadCannotStrandTheNewUpload`, `TestStaleListedEntryIsPutAgain`. Stale entries count against `MaxUploaded` (200), so a leak would eventually refuse new uploads. A test replays the retired-key scenario (an upload for a name, the domain switched to automatic and back with the key sealed anew or forgotten): the old certificate is never served. The agent already refuses to serve a stale entry (it marks entries for names a committed part leaves out, and only a new put clears the mark), which is the second line, not the first.
   - **Boot:** `BootPutPass` clears `cert_put_refused` and `cert_key_lost` after a successful put; `Result.ConfigError` and `Applier.BootError()` go to "Needs attention"; `proxy_apply`'s `Loads` feeds the restart budget (D10a, amended).
   - Do: `domains.list/add/remove/move/set_test_certs`, `services.create` with a domain, per-route validation, boot, `SD_FQDN`, `domains.record_cert_event` plugged into step 5's callback adapter (the boot buffer drained when the registry is wired; dropped-event counter), the D10 read rules with `acme_started_at`; check no route-lock path holds a write transaction across `proxy_apply`; registration, OpenAPI, types, route matrix.
   - Tests: `TestOneInvalidDomainDoesNotBlockTheOthers`; `TestBootWithAFailingDomainServesTheRest`; `TestBootNeverReadsAConfigFile`; `TestPanelDomainServedWithDockerDown`; `TestAppCertificatesManagedWithDockerDown`; `TestPanelHostChangeAtRestartLeavesTheCollidingDomainOut`; `TestDomainNeedsAContainerPort`; `TestDomainUniqueAcrossServicesAndPanel`; `TestMoveDomainIsATableSwap`; `TestCreateWithDomainIsOneTransactionAndOneLoad`; `TestStagingDomainTurnOnRefusedWhileTrusted`; **`TestTestToProductionIsTwoLoadsAndEvictsTheStagingCert`**; `TestServiceDeleteRemovesItsDomainsInOneLoad`; `TestSDFQDNIsThePrimaryDomainAtTheCheckStage`; `TestCertEventWritesTheRowAndIsSystemOnly`; `TestEventsBeforeRegistryAreBufferedThenWritten` (and overflow counted); `TestEventDuringLoadUnderRouteLockDoesNotDeadlock`; `TestOldErrorHiddenByANewerCertificate`; `TestSettingUpBecomesNoResultAfter15MinutesFromAcmeStartedAt`; `TestNotPubliclyTrustedState`; `TestNoRootsWarning`; `TestAddDomainNeedsAdmin`.
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `systems` (required), `security`.

7. **Uploaded certificates wired; D10a.**
   - **MUST (security M1(a)):** the put-then-apply and apply-then-drop orders and the `tls_cert_list` reconciliation of step 6 apply to `domains.set_certificate`, `domains.use_automatic`, `domains.remove` and the source switches; `TestRetiredUploadKeyIsNeverServedAfterASwitch` covers the switch to automatic and back with no drop in between.
   - **Must (Revision 6, review fixes item 1):** a certificate row exists only for an upload domain (migration 0006 enforces it with triggers). The switch to automatic deletes the row **in the same transaction as the source switch**, deleting first (`domainstore` has `deleteCertTx` and `putTx` for this): the agent's in-memory map keeps serving the upload until the load succeeds, and `tls_cert_drop` follows the load, so no window exists. Also: a warning, not a refusal, for an expired or soon-expiring **intermediate** (D11 names the leaf only); `PutCertificate` takes a `Validated` that must carry the same domain.
   - Do: `domains.set_certificate`, `domains.use_automatic` and `domains.remove` with the inside-the-action check, source switching, `cert_put_refused`; D10a: the **restart budget** in the applier's pre-load transaction (also at boot), failure times and the rolling count as the event trigger, the install-wide debounced `domains.pause_acme`, the batched `domains.resume_acme` on 15-minute boundaries, the back-off streak and its resets, the Let's Encrypt paused-identifier state (with a recorded problem-document fixture; the portal host matched exactly against an allowlist and shown as cleaned text, never as a link; the citable sample is required by step 14 at the latest), `acme_contact_default` classification, and `domains.retry` on paused names with the full-window refusal.
   - Tests: `TestSetCertificateIsSensitiveAndDeniesTokens`; `TestSetCertificateAuditRowsHoldFingerprintNotKeyOrChain`; **`TestRemovingAnUploadNeedsFreshTwoFactorAndDeniesTokens`** (both actions); `TestSwitchSourceIsOneLoad`; `TestExpiredUploadStillServedAfterRestart`; `TestRefusedPutSetsItsFlag`; `TestCertKeyLostServesFallbackLeafWithItsCopy`; `TestWaitingForCertificateMakesNoACMEOrder`; `TestUseAutomaticKeepsTheUploadUntilTheLoadSucceeds`; **`TestDeployAfterPauseRecordedCausesNoLoad`**; **`TestPauseAppliedByJobAsOneLoad`**; **`TestPausedUntilPassingDoesNotChangeTheConfigHash`**; `TestRollingHourCountsAcrossTheBoundary`; **`TestRestartBudgetPausesInTheLoadAlreadyHappening`** (a third load within W pauses the name in that load, with no extra load, and the next deploy's hash is unchanged; also at boot before the base load); **`TestRestartRecordedBeforeLoadAndKeptWhenLoadFails`**; **`TestRestartBudgetRunsBeforeEachBindIsolationRetry`** (each M3a bind-isolation retry load is budgeted and recorded like any load); **`TestFallbackRetryIsCountedAsARestart`** (a failed first load plus a successful D3 fallback records 2 restarts; the fallback is the last committed TLS/domain part minus the names paused in that attempt, rebuilt from the database; the name pauses at the next load); **`TestRemoveReaddAndSourceSwitchDoNotResetRestartBudget`** (remove and re-add, and automatic → upload → automatic, within W: the third load still pauses the name); **`TestOnePauseJobPausesAllEligibleNamesInOneLoad`** (debounce 2 min, one queued, trigger plus re-check); **`TestPauseBackoffGrowsAndResets`** (1 h, 4 h, 24 h, 24 h; reset on a present certificate, `cert_obtained`, an admin action and an accepted Try again now); **`TestResumesBatched`** (rounded up to 15 minutes; one job resumes every due name in one load); **`TestLetsEncryptPausedIdentifierIsNeverAutoResumed`** (own state, portal link as cleaned text, cleared only by Try again now); **`TestContactDefaultHasItsOwnState`**; **`TestRetryRefusedWhileRestartWindowIsFull`**; `TestPausedUntilIsTheLatestOfWindowsRetryAfterAndBackoff`; `TestNameWithTrustedCertNeverPaused`; `TestPausedNameStaysOutAtBoot`; `TestPauseShownOnlyWhenApplied`; **`TestPauseNotShownWhenItsLoadFailed`**; **`TestPauseJobSkipsANameThatGotACertificate`** (a certificate obtained, the name switched to an upload, or the domain removed after the job was queued: no load, no pause; the same for `domains.resume_acme` on a removed or uploaded domain); `TestRateLimitedTrustedNameShowsNeedsActionNotPaused`; `TestResumeJobUsesTheSchedulerTimer`; `TestRetryOnlyOnPausedNamesAndRateLimited`.
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `security` (required), `systems` (required).

8. **ACME settings and flags.**
   - Do: `acme.get/set` (strict e-mail, D9; the settings line "Clearing the email doesn't remove it from the existing Let's Encrypt account"); the flags (directory https-only except loopback, with the HSTS and retry help lines; CA root; internal issuer); brace refusal at start for `--panel-host`, the data-directory path and `--acme-directory`; no ZeroSSL; `DATA/caddy` in `SecretPaths`.
   - Tests: `TestDefaultIssuerIsLetsEncryptOnly`; `TestAcmeEmailChangeIsOneLoad`; `TestACMEDirectoryMustBeHTTPSExceptLoopback` (including braces); `TestCARootTrustedOnlyForTheDirectory`; `TestEmailOptionalAndValidated` (braces, CR/LF, more than 254 characters, several addresses, non-ASCII all refused); **`TestFlagsRefuseBraces`**; `TestCaddyStorageIsASecretPathWithPrivateModes` (every directory 0700, every file outside `locks/` 0600; `locks/*.lock` exempt, as in `doctor`); `TestInternalIssuerNeverInstallsTrust`; `TestNoRedirectForUntrustedPanelCert` (internal issuer, custom CA).
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `security` (required).

9. **Diagnostics and `internal/netpolicy`.**
   - Do: netpolicy (unmapping, the IANA tables, NAT64/6to4/Teredo, Docker and app networks, `Dialer.Control` re-check); `domains.check` with its limits; Cloudflare list; CAA; the served-certificate handshake; the copy.
   - Tests: `TestCheckTableWithAFakeResolver`; `TestCheckValidatesTheNameBeforeAnyLookup`; `TestNonceIsGeneratedPerProbe`; `TestProbeConfirmsThroughNAT`; `TestProbeRefusesAppSubnetAndDockerNetworks`; `TestProbeNeverDialsNonPublic`; **`TestNetpolicyUnmapsAndRefusesNAT64SixToFourTeredo`**; **`TestNetpolicySpecialPurposeTable`**; **`TestDialControlRechecksAfterUnmapping`**; `TestProbeAddressCountCapped`; `TestPrivateProbeResultIsNotAnOracle`; `TestProbeNoRedirectsNoProxyOneDeadline`; `TestCheckIsAdminAndRateLimitedPerCredentialAndInstall`; `TestCloudflareRangeDetected`; `TestOriginCertNotProxiedIsFlagged`; `TestServedMismatchIsFlagged`; `TestACMEProblemMapping`; `TestCAAndDNSTextCleanedAndCut`; `TestDomainsListNeverResolvesOrProbes`; `FuzzNetpolicyClassify`.
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `security` (required), `systems`.

10. **Panel domain.**
    - **Decide here (Revision 6, review follow-up):** `panel.set_domain` against the 200-row cap. `domainstore` counts the panel row in the 200, and `checkCaps(tx, 0)` is the helper to call; step 10 decides whether setting the panel domain may be refused by the cap or is exempt.
    - Do: D14 and D15: `panel.*`, allowlists from the committed config, trusted-for-redirects, the redirect, **the sign-in refusal on the matched routes and actions**, the peer-and-Host loopback rule, `--panel-keep-ip`, the re-secure checklist (Host recorded on `auth.totp_reenroll_confirm`), `auth.totp_reenrol_dismiss`.
    - Tests: `TestSetPanelDomainIsSensitiveSessionOnly`; `TestAllowlistsFollowTheCommittedConfig`; `TestIPRedirectsOnlyWhileTrustedForRedirects`; **`TestRedirectTrustUsesNotBeforeWhenObtainedEventMissed`** (no `cert_obtained` row, an older `connection` failure, a served certificate with a newer `NotBefore`: trusted for redirects; the sign-in refusal follows); **`TestReSecureChecklistRaisedWithoutAnEvent`** (raised by a `panel.status` read); `TestEveryNonLoopbackLiteralAndPanelHostRedirects`; `TestLoopbackAndAPINeverRedirect`; **`TestIPSignInRefusedOnEveryAffectedHost`** (non-loopback literals and `--panel-host` names; each listed route and action); **`TestIPSignInRefusedEvenWithABearerHeader`**; **`TestIPSignInRefusalMatchesNormalisedRoutes`** (`//`, trailing slash, `%2F`); **`TestRemoteClientWithLocalhostHostIsNotExempt`**; `TestLoopbackPeerAndHostIsExempt`; `TestLogoutAndSessionRevokeStayAllowed`; `TestTokenActionRoutesNotRefused`; `TestIPSignInReopensWhenTheDomainStopsBeingTrusted`; `TestKeepIPSwitchAndFlag`; `TestKeepIPFlagAuditedAtStartWhenItChanges`; **`TestReSecureChecklistRaisedOnTrustedEvenWithKeepIP`**; **`TestReSecureChecklistClearsOnlyAfterReenrolOnThePanelDomain`**; `TestPanelDomainCannotBeAnAppDomainOrAPanelHost`.
    - Footprint: CI S4 median.
    - Reviewers: `reviewer`, `security` (required), `systems`, `footprint`.

11. **Integration suite with Pebble.**
    - Do: the CI Pebble harness: the official `ghcr.io/letsencrypt/pebble` and `pebble-challtestsrv` images at v2.10.1, **pinned by digest**, test-only, issuing one certificate in CI (moved from step 1; E5). If the idle-CPU measurement below triggers it, the in-process `Locker` storage wrapper (Footprint rules).
    - Tests (Pebble with `PEBBLE_VA_NOSLEEP=1`, `PEBBLE_WFE_NONCEREJECT=0`):
      - `TestPebbleImageIssuesOneCertificate` (the pinned image);
      - **`TestBackToBackLoadsWithTwoFailingNamesStayWithinBudget`** (loads less than 1 s apart, two failing names, then a pause load: Pebble counts at most 4 failed validations per name; the lag from each load to each name's **last** validation is recorded, and must be at most W − 60 = 10 minutes, or W grows to 60 + the measured lag + 5);
      - **`TestNoEmailWithExistingDefaultAccount`** (an existing `users/default` account and no e-mail) and **`TestRestartHealsContactDefault`**;
      - `TestPebbleIssuesOverHTTP01`; `TestPebbleIssuesOverTLSALPN01` (unless V4's fallback);
      - `TestIssuanceFailureLeavesAppsAndPanelServing`;
      - `TestDeployDuringIssuanceCausesNoLoad`; `TestDeployWhilePauseRecordedCausesNoLoad`;
      - `TestAddDomainUnderLoadIsOneLoad`;
      - `TestFailingNameAuthorizationsStayUnderTheLimitAcrossReloadsAndBoot` (counts Pebble failed validations: at most 4 per name per hour with the two boot loads, admin loads and a crash-loop restart);
      - `TestCertificateSurvivesRestartWithoutReissue`; `TestRemovedAndReaddedDomainReusesTheStoredCert`;
      - `TestTestToProductionServesTheProductionCert` (two loads; two Pebble instances);
      - `TestBootWithAFailingDomainServesTheRest`; `TestPanelDomainServedWithDockerDown`; `TestBaseConfigFailureFallsBackToPanelOnly` (real Caddy);
      - `TestIssuanceOverIPv6Only`;
      - `TestIPPanelAnswersAgainWhenTheDomainCertExpires`;
      - `TestKeepIPFlagKeepsTheIPPanel`; `TestHSTSHeaderOnTheRealPanelDomain`;
      - `TestCertFailureShowsInNeedsAttention`;
      - `TestUploadedCertServedAndReplacedUnderLoad`;
      - `TestKill9DuringIssuanceThenRestart`; `TestKill9WhilePausedStaysPaused`;
      - `TestDockerRestartKeepsDomainsServing`;
      - `TestConcurrentCertStatusDuringLoadsIsRaceFree` (`-race`).
    - Footprint: issuance peaks (1 and 10 names, and **the RSS peak for 50 new names**, which must stay under the S2 tripwire of 80 MB; above it, `footprint` decides on batched first issuance before step 12); **idle CPU with 10 failing names** (the lock-refresher trigger); goroutine dumps with managed and failing names.
    - Reviewers: `reviewer`, `systems` (required), `security`, `footprint`.

12. **UI: Service › Domains, Domain details, upload, New service domain.**
    - Do: mockups and a screenshot review first; UI items 1–4.
    - Screen states: empty; setting up; secure; test certificate; not publicly trusted; paused (with Try again now); each ▲ code; waiting for upload; upload errors; upload success; expiring at 30/14/3 and expired; Origin not proxied; key lost; remove and switch dialogs with step-up.
    - Tests (all 8 projects): zero axe violations; add a domain and see it become Secure (Pebble); the DNS result announced once without moving focus; upload by paste and by file; no key text in the DOM, history state or storage after success, after a failed submit and after navigating away; step-up required to upload and to remove an upload; no requests while idle once nothing is setting up; Overview with a "Setting up" domain sends no requests; keyboard-only; 44 px; no CSP violations.
    - Reviewers: `reviewer`, `accessibility` (required), `security` (required).

13. **UI: Settings › HTTPS, Settings › Panel address, Security checklist, Overview, Services list, refused IP sign-in page.**
    - Do: mockups and a screenshot review first; UI items 5–8.
    - Screen states: no email / email; addresses; no roots; panel domain unset, setting up, trusted, failed, keep-IP by switch and by flag; Cloudflare warning; checklist on the domain and on the IP; Overview with each attention kind, including a failed proxy config; the refused sign-in page.
    - Tests (all 8 projects): zero axe violations; set the panel domain with step-up and land on it (Pebble root trusted only in the test browser); the IP redirects once trusted and not for `localhost`; the IP sign-in page shows the link; keep-IP switch; the checklist clears after re-enrolling on the domain; dialogs (target, consequence, Cancel focus, Escape).
    - Reviewers: `reviewer`, `accessibility` (required), `security` (required).

14. **Record and close.**
    - **Accepted-risk note (Revision 6, review fixes item 7):** `PRAGMA secure_delete = ON` overwrites replaced and deleted sealed keys in the database file, but the copy in the write-ahead log stays until the next checkpoint (SQLite's automatic one at 1000 pages, or a clean close) and in any backup or copy of `DATA` taken before. Write it into the accepted risks.
    - Do: `docs/security.md` (row 93 built; rule 12 per D1; G15 closed; G5's M4 part; new inputs and tests; the accepted risks above; unattended list with `domains.record_cert_event`, `domains.pause_acme`, `domains.resume_acme`; close-out); ADR 0004 addendum B status; `docs/architecture.md` (the on-demand wording at L63, the control-socket section's "manages no certificates", the proxy shape, the reload table and invariant, Background work, SPA timers, storage and backup); the `disable_storage_clean` comment in `proxy.go`; plan 0002; the roadmap; research 05; the screen-reader checklist; the `SD_FQDN` release note. **A citable Let's Encrypt paused-identifier sample** (Boulder's source or Let's Encrypt's published error text) replaces or confirms the step 7 fixture before release, with the portal-host allowlist checked against it; release is blocked until it is recorded. **Upstream reports, with no project details:** the E1 events race to Caddy (minimal reproduction), and a certmagic issue or PR to skip `emptyEmail` (E4). **Upstream report (no project details): a failed `caddy.Load` leaves certmagic's shared cache options bound to the discarded tls app (v2.11.9: `tls.go` L218-224, `caddy.go` L435 and L505-513, `Cleanup` at `tls.go` L531), so renewals stop and events drop until the next good load; ServerDock works around it with a restore load (Revision 7 review fixes, item 2). Re-check on every Caddy upgrade whether the restore load is still needed.** **The Caddy upgrade checklist** in `docs/architecture.md` gains: re-read the provisioning order in `caddytls/tls.go` (the permission before the automation policies, D7) and re-run the subscription `-race` test; **re-check that the catch-all automation policy (no subjects, the serverdock manager, an explicit issuer) still prevents Caddy's default public policy for a name that matches no listed subject** (`getAutomationPolicyForName`, `tls.go`), by re-running `TestALeftoverManagedNameIsNeverRenewedOrSentToACA`. **Accepted, not fixed (security, optional Low):** Caddy's `sni` matcher does not trim, but certmagic's cache lookup does, so an SNI with white space or control characters can reach a different lookup than the matcher saw; a first connection policy dropping such SNIs was not trivial in Caddy v2.11.9 (the matcher has no pattern form), so it is listed as an accepted risk. **The paused-identifier fixture (`internal/domains/testdata/paused_identifier.txt`) is synthetic and its portal host is unconfirmed** (Revision 8, item F): record a real response before release. **Revision 12:** the standards are Boulder's source (type, sentence, path) and Let's Encrypt's published text; the host rests on user reports of real error texts, not on Boulder's source and not on a response we recorded. `reviewer` finds that enough to lift the production block; the decision stays with the maintainer.
    - Tests: links resolve; CI green; full S4 green; sentinel suite green; the manual real-domain check done.
    - Reviewers: `reviewer`, `security` (required), `systems`, `footprint`, `accessibility`.

## Test plan

- **Unit:** every test named in the steps.
- **Integration (CI, Pebble):** step 11, plus the M3a and M3b suites unchanged with domains configured.
- **Sentinel suite (rule 7):** an uploaded private key, an ACME email and the probe HMAC key. The key and the HMAC key never appear in the database bytes (only the ciphertext), responses, audit rows, job rows, server or Caddy logs (DEBUG), the Caddy JSON config, browser storage or OpenAPI examples. The email appears only in `acme.get` for `admin` and in the database.
- **Route matrix:** every new action; Sensitive, SessionOnly and inside-the-action checks deny tokens and MCP; `domains.check` denies `read` and `write` tokens; ConsoleOnly and JobOnly actions are 404 for every credential; the IP sign-in refusal on affected hosts with every credential kind; the app-origin case.
- **Fuzz:** `FuzzDomainName`, `FuzzHostNormalise`, `FuzzCertUpload` (both processes), `FuzzEmail`, `FuzzProxyApplyDomains`, `FuzzCertPut`, `FuzzNetpolicyClassify`; seeds in CI; 5 minutes each locally.
- **Playwright + axe** in all 8 projects; a **manual screen-reader pass for steps 12–13** by the maintainer.
- **Bench:** the footprint section.
- **Manual real-domain check (required for exit, on the maintainer's Hetzner test host or a 1 GB VPS):**
  - a real name with test certificates, then production (two loads); ● Secure;
  - an AAAA record pointing elsewhere: `dns_aaaa_elsewhere`;
  - a name behind Cloudflare's proxy with automatic HTTPS and Full (strict), with "Always Use HTTPS" on and off; a name with an uploaded Origin certificate; proxy off: `byo_origin_not_proxied`; record which Cloudflare settings changed the outcome;
  - the panel domain: IP redirect, refused IP sign-in, SSH-tunnel sign-in still working, HSTS, the checklist; `--panel-keep-ip` and restart;
  - firewall 80 and 443 at the provider: `acme_connection`, then ⏸ Paused, then Try again now after opening them;
  - idle VmRSS with 0 and 3 domains in research 05.

## Reviews required

- **`reviewer`:** the plan and every step.
- **`security`** (required): the plan; steps 1–10, 12, 13 and 14.
- **Revision 5 re-review:** `reviewer`, `systems` (also covering footprint) and `security`, on the Revision 5 section and the changed D3, D4, D7, D9, D10, D10a, D12, D13, D14, D17, D19, budget and steps.
- **`systems`** (required): the plan (D3 invariant and applier, D4 boot, D6, D7, D10a and its restart budget, D12); steps 1, 4, 6, 7, 11 (required), 2, 5, 9, 10 and 14.
- **`footprint`** (APPROVED in round 2; required on 1, 4, 5 and 14): steps 1, 4, 5, 10, 11 and 14.
- **`accessibility`** (required on UI steps): steps 12, 13 and 14.

## Risks

| # | Risk | Likelihood | Mitigation |
|---|---|---|---|
| R1 | A step 1 finding has no fallback (V2, V5, V6, V7) | low | step 1 first; stop and revise |
| R2 | Let's Encrypt limits for names without a trusted certificate after failures and reloads | medium | D10a restart budget (≤ 4 failed validations per name per hour, independent of events); one install-wide pause job; back-off towards 24 h; Let's Encrypt's own pause as its own state; files kept after removal; "Try again" only on paused names |
| R2c | A custom `--acme-directory` gets every Caddy retry; a dropped event delays the pause | low | event trigger with `P = 2`; help text; outside the hard bound and stated (D9, D10a) |
| R2d | Restoring without `DATA/caddy` re-issues every certificate (50 per registered domain per week; the issuance peak) | low | plan 0010 restores `DATA/caddy` and warns; the 50-name peak measured at step 11 (D19) |
| R2b | Repeated admin changes during a renewal failure use up a trusted name's hourly validations | low | no outage while valid; renewal starts with a third of the lifetime left; accepted risk |
| R3 | A user locks themselves out with the panel redirect or the IP sign-in refusal | low | only while trusted for redirects; SSH tunnel exempt (peer and Host); keep-IP switch and flag; reopens by itself |
| R4 | Cloudflare settings break HTTP-01 | medium | `:443` answers challenges; diagnostics; Origin certificates; manual check |
| R5 | An uploaded certificate expires unnoticed | medium | 30/14/3-day warnings; M8 notifications |
| R6 | A wrong AAAA record fails issuance | medium | named diagnostic |
| R7 | Idle RAM | low | per-state ticker counts; no-domain golden; S12 |
| R8 | The probe says "unknown" often | medium | honest copy |
| R9 | Caddy upgrades change the APIs we use | medium | tests pinned on every Caddy bump; `AllMatchingCertificates` instead of internals |
| R10 | Same-site sibling apps | low | CSRF, Origin, `__Host-` |
| R11 | Many failing names hold certmagic goroutines and rewrite lock files every 5 s | low | **200-domain cap** (D16); ≤ 2 goroutines per failing name; D10a; idle CPU measured at step 11, with the in-process `Locker` as the remedy |
| R12 | A failed proxy config leaves new domains waiting | low | deploys keep working (table swaps); D3's one-level fallback keeps panel and public ports loading; shown in "Needs attention" |

## Traceability

### Roadmap items → steps

| Item | Steps |
|---|---|
| Domains with automatic HTTPS and diagnostics; TLS never takes a running app down | 1, 2, 4, 5, 6, 7, 8, 9, 11, 12 |
| Bring-your-own certificate per domain | 3, 5, 7, 9, 12 |
| IPv6 (ingress and diagnostics) | 4, 9, 11 |
| Accessible UI | 12, 13 |
| `SD_FQDN` | 6 |

### Plan 0002 M4a section → where

| Requirement | Where |
|---|---|
| Per-route validation; failing routes left out with a reason | D4; steps 4, 6 |
| Boot from the DB minus failing routes, never a stale file | D4; step 6 |
| ACME HTTP-01/TLS-ALPN-01 for explicit domains; `:80` serves challenges | D1, D5; steps 1, 4, 11 |
| Per-host redirect only once a valid certificate exists | D6; step 4 |
| Spike on certificate state through Caddy events; M8 alerts use certmagic | D7; step 1 |
| Diagnostics on demand, `unknown` when undecidable | D8; step 9 |
| IPv6 dual-stack | D17; steps 4, 11 |
| Panel domain: certificate, redirect while valid (trusted), HSTS (G15), re-enrol (G5); passkey note | D14, D15; step 10 |
| Console break-glass, audited | D14; step 10 |
| Certmagic failures and expiry in "needs attention" from M4a | D10; steps 6, 13 |
| HSTS without `includeSubDomains`/`preload` | D15; step 4 |
| Panel domain optional; accepted phishing risk | D14 |
| IDNA validation; only the panel domain reaches the control plane; fresh 2FA to change it | D16, D2, D14 |
| Footprint S2 ≤ 61, S4 ≤ 46.9; certmagic timers measured; full S4 | Footprint budget; steps 1, 4, 5, 14 |
| Tests | steps 4, 6, 10, 11, 12, 13 |

### Notes this plan hands to later plans

- **0007 (M5):** `internal/netpolicy` exists (unmapping, IANA special-purpose tables, NAT64/6to4/Teredo, Docker and app networks, the dial-time re-check); M5 adds https-only, redirects, the per-target allowlist and the BuildKit pre-check.
- **Phase 2 (Cloudflare awareness, real client IPs):** never set `trusted_proxies` on a server; trust Cloudflare's client-IP header per route (app domains marked as behind Cloudflare), so the panel's loopback-peer exemption and per-IP sign-in back-off keep seeing the real peer (security C1).
- **0009 (M7a):** `doctor --bundle` excludes `DATA/caddy`; `doctor` reports ports 80/443, the panel domain, keep-IP, drift from 0600/0700 under `DATA/caddy` (exempting `locks/*.lock`, which certmagic writes as 0644), **missing system CA roots**, and the dropped-certificate-event count; install docs explain DNS, firewalls and Cloudflare; the early-use guide keeps recommending the SSH tunnel; the cut-down loaded bench uses S12's Pebble variant or the internal issuer, saying which.
- **0010 (M7b):** `DATA/caddy` inside the encrypted part of the state archive, **restored together with the database**: a restore without it re-issues every certificate, which counts against Let's Encrypt's 50 certificates per registered domain per week and causes the mass-issuance peak (D19), so the restore warns when it is missing; uploaded keys restore only with the matching master key; housekeeping may remove stored certificates of names removed more than 90 days ago; the D10a jobs are scheduler jobs, covered by the quiesce check.
- **0011 (M8):** notifications for `cert_failed`, pauses, renewal failures near expiry, failed proxy configs and uploads at 30/14/3 days.
- **0012 (M9):** MCP exposes `domains.list`, `panel.status`, `acme.get` only.
- **0013 (M4b):** the RP ID is the panel domain; passkey sign-in on the panel domain only, consistent with the IP sign-in refusal.

## Questions for the maintainer

All answered (see below). Revision 2 adds no new question: every round-2 fix is a design correction inside decisions already taken. Revision 5 records the maintainer's two decisions of 2026-12-02, (the Provision-time subscription; addendum B accepted). Its open questions are for the re-review, not the maintainer ([Revision 5](#open-questions-for-the-re-review)).

1. **QM4a-1 — HSTS lifetime.** Recommended: one year, no `includeSubDomains`, no `preload`.
2. **QM4a-2 — `http://<app domain>` before its first certificate.** Recommended: a ServerDock "not ready" page.
3. **QM4a-3 — Which IP requests redirect.** Recommended: browser page loads on IP literals and `--panel-host` names; never loopback Hosts or `/api/`. (Revision 1: every non-loopback literal.)
4. **QM4a-4 — Panel behind Cloudflare's proxy.** Recommended: warn, don't refuse.
5. **QM4a-5 — Refuse sign-in on the IP once the panel domain works.** Recommended: yes. (Revision 2 makes the routes, host set and loopback test exact; the behaviour the maintainer approved is unchanged.)

## Sources

External facts (fetched or searched 2026-12-01):
- Let's Encrypt, rate limits: https://letsencrypt.org/docs/rate-limits/
- Let's Encrypt, IPv6 support: https://letsencrypt.org/docs/ipv6-support/
- Let's Encrypt, expiration emails ended: https://letsencrypt.org/2025/06/26/expiration-notification-service-has-ended.html
- Let's Encrypt, 90 → 64 → 45 days: https://letsencrypt.org/2025/12/02/from-90-to-45.html ; profiles: https://letsencrypt.org/docs/profiles
- Caddy, Automatic HTTPS: https://caddyserver.com/docs/automatic-https
- Pebble: https://github.com/letsencrypt/pebble
- Cloudflare, Origin CA: https://developers.cloudflare.com/ssl/origin-configuration/origin-ca/
- Cloudflare IP ranges: https://www.cloudflare.com/ips/
- Cloudflare and HTTP-01 (anecdotal): https://community.letsencrypt.org/t/fyi-for-github-pages-or-vercel-netlify-with-cloudflare/231054 , https://community.cloudflare.com/t/let-lets-encrypt-bot-bypass-always-use-https/200274
- IANA IPv4 Special-Purpose Address Registry: https://www.iana.org/assignments/iana-ipv4-special-registry/ ; IPv6: https://www.iana.org/assignments/iana-ipv6-special-registry/
- RFC 8555: https://www.rfc-editor.org/rfc/rfc8555 ; RFC 8737: https://www.rfc-editor.org/rfc/rfc8737 ; RFC 6797 §8.1: https://www.rfc-editor.org/rfc/rfc6797#section-8.1

Pinned sources (module cache, read by `systems`; `tls.go` L605, L810, L925, L931 also checked by the planner): Caddy v2.11.9 `modules/caddytls/automation.go` (L238, L294-340), `modules/caddytls/tls.go` (L528-575, L605-652, L925-947), `modules/caddyhttp/server.go` (L709); certmagic v0.25.6 `handshake.go` (L352-366, L395+), `config.go` (L486-493, ~L795), `async.go` (`doWithRetry`), `certificates.go` (L505-517). Everything else is "verify at step 1".

## Maintainer answers (2026-12-01)

The maintainer accepted every recommended answer:
- **QM4a-1:** HSTS on the panel domain is one year, without `includeSubDomains` or `preload`.
- **QM4a-2:** before its first certificate, `http://<app domain>` shows the "being set up" page, never the app over plain HTTP.
- **QM4a-3:** only browser page loads on the public IP redirect to the panel domain; loopback and `/api/` never redirect.
- **QM4a-4:** a panel domain behind Cloudflare's proxy is warned against, not refused.
- **QM4a-5:** yes. Once the panel domain has a trusted certificate and keep-IP is off, password sign-in, setup and recovery codes are refused on non-loopback IP addresses with a pointer to the domain; SSH tunnels, API tokens and existing sessions keep working, and IP sign-in reopens by itself if the domain stops being trusted.

Bring-your-own certificates per domain (D11, D12) are in scope by the maintainer's decision of the same day.
