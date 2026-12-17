# Plan 0035 — The preflight's hub upgrade leg takes the self-update path, and the v0.1.0 upgrade text is fixed

**Status:** APPROVED WITH CHANGES (review round 1, 2026-12-14; changes folded in below). Lighter process: three small steps, one combined review of the diff.

**Author:** planner (AI) · **Date:** 2026-12-14

**Roadmap:** Phase 2 release of v0.1.1. `RELEASING.md` §5 makes publishing depend on a green preflight, so this blocks publishing `v0.1.1-rc.1` and `v0.1.1`. Same family as plan 0009 D21 item 4 (the preflight) and plan 0010 (the self-update).

**Observed (release-preflight run 49373906276):** the hub `upgrade` leg installs `v0.1.0` with its own `install.sh`, then runs `sudo serverdock upgrade --version 0.1.1-rc.1 --base-url http://127.0.0.1:18999 --yes`. `v0.1.0` refuses this on purpose: "This ServerDock can update itself, so the update is not done here. Use: sudo serverdock update. Nothing was changed." The refusal is in `cmd/serverdock/upgrade.go`, at `case c > 0 && hasCapability(st.Installed.Capabilities, "self-update")`, and it is the same in v0.1.0. `v0.1.0`'s `serverdock update` only reports. The real path is the panel's `system.update` action.

**Code read.** At main `cd7b88e0`: both release workflows, `internal/release/workflows_test.go`, `RELEASING.md`, `CHANGELOG.md`, `cmd/serverdock/{upgrade,updatecmd,installtmpl,installstate,server}.go`, `internal/housekeeping/actions.go`, `internal/actions/{actions,policy}.go`, `internal/api/{routes,panelguard}.go`, `internal/auth/{session,store}.go`, `internal/update/update.go` and `bench/drive/main.go`.

At tag **v0.1.0**, these files were read from `raw.githubusercontent.com/<repo>/v0.1.0/…`: `internal/housekeeping/actions.go`, `cmd/serverdock/{selfupdate,upgrade,installtmpl,server}.go`, `internal/auth/{store,session}.go` and `bench/drive/main.go`. The planner had no shell, so `git show` was not used. Step 1 re-checks these facts with `git show v0.1.0:<path>`.

## Facts about v0.1.0 that the design rests on

| # | Fact (v0.1.0) | Where |
|---|---|---|
| F1 | `system.update` takes `{"version": "X.Y.Z"}`, with no leading `v`. A pre-release such as `0.1.1-rc.1` passes `ParseSemVer`. The job then needs `m.Version == want`, a newer version (`CompareVersions`) and a version at or above the floor (0.1.0). It never asks for "latest", so a pre-release is accepted. | `housekeeping/actions.go` `UpdateIn.Validate`; `selfupdate.go` `run()` |
| F2 | `system.update` is `Scope: Admin, Sensitive: true, SessionOnly: true`. **No API token can call it**, at any scope, and neither can MCP. It needs a signed-in user session, the CSRF header plus a matching Origin, and a **fresh two-factor window**. | `actions.go` registration; `policy.go`; the OpenAPI text |
| F3 | Every new session is created MFA-fresh for 5 minutes (`MFAFreshUntil: now.Add(MFAFresh)`, `MFAFresh = 5 * time.Minute`). So the session that `POST /api/v1/setup/complete` returns can call `system.update` at once, with no `auth/reauth` call. TOTP replay protection (`totp_last_counter`) would refuse the setup code if it were sent again, and no reauth means no second code is needed. | `auth/session.go` `createSession`; `auth/store.go` |
| F4 | The self-update downloads from `--release-base-url` on the **server** command: `BaseURL + "/download/v" + version + "/" + name`, with GitHub as the default. `http` is allowed only for `localhost`, `127.0.0.1` and `[::1]`, on any port. This is exactly the loopback layout the preflight already serves. | `server.go` flag and `validate()`; `upgrade.go` `validateBaseURL`, `downloadURL` |
| F5 | The unit reads `EnvironmentFile=-/etc/serverdock/server.env` and runs `serverdock server --data /var/lib/serverdock $SERVERDOCK_FLAGS`. `server.env` is written once and never touched again. There is no `IPAddressDeny` or `PrivateNetwork`, so the service can reach `127.0.0.1:18999`. | `installtmpl.go` |
| F6 | First run: the server writes `DATA/setup-token` (root can read it) at every start while no admin exists, and logs only its path. Setup takes two calls: `POST /api/v1/setup/enroll {token, username}` returns `{secret, enrollment_id}`. `POST /api/v1/setup/complete {token, enrollment_id, username, password, code}` returns `{csrf}` plus the session cookie. `bench/drive` does exactly this against `https://127.0.0.1:<port>`. | `server.go`; `bench/drive/main.go` (identical in v0.1.0) |
| F7 | The sign-in refusal on IP addresses (plan 0006 D14) only applies once a panel domain is set. A fresh install has none, and a loopback Host from a loopback peer is exempt anyway. | `api/panelguard.go` |
| F8 | The update job pauses the scheduler and waits for other jobs. It verifies, swaps, exits and restarts into a trial. If the trial passes, the update ends in phase `done`. If not, it rolls back to the old binary (`rolled_back`). `serverdock update` on the new binary reports the last update and its phase. | `selfupdate.go`; `internal/update/update.go`; `updatecmd.go` |

**`release-check.yml`** has no hub upgrade leg. Its `install` job is a fresh install of the published release only, and its `agent` job runs the agent legs, which `agent-legs.sh` handles and which are unaffected. Nothing there needs changing.

## Goal

The preflight's hub `upgrade` leg takes the path a `v0.1.0` user takes: install the newest published release, sign in, and call **`system.update` with the draft's version** against the draft's files on loopback. It then checks the same things as today: the service is active, it runs the draft's version, and it holds TCP 80 and 443 and nothing else. The user-facing text that says a `v0.1.0` install upgrades with `sudo serverdock upgrade` is corrected.

## Out of scope

| Not here | Why |
|---|---|
| Any change to `serverdock upgrade`, `serverdock update` or the self-update | v0.1.0's code cannot change, and the refusal is correct behaviour |
| A CLI way for root to start a self-update | That is a product decision (plan 0010 D8 chose panel only, with fresh 2FA). Ask `advisor` if it is ever wanted. |
| A hub upgrade leg in `release-check.yml` | It has never had one. Adding one is new coverage, not this fix. |
| Driving the panel UI (Playwright) in the preflight | The action is what the Update now button calls, and the UI is covered by the web e2e tests |
| Keeping a `serverdock upgrade` branch for a previous release without `self-update` | Dead code. The previous release is always the newest published one, and every release from `v0.1.0` on has `self-update`. The leg fails loudly instead (D3). |
| The agent legs | Unchanged |

## Design

### D1. The leg (install job of `release-preflight.yml`, `upgrade` matrix entry only)

The steps "find the newest published release" and "install the earlier release" stay as they are. The step "serverdock upgrade to the draft" is replaced by one step, **"upgrade leg, update the earlier release from the panel's action to the draft"**:

1. **The previous release must update itself.** Run `sudo serverdock version --json`. If the output does not contain `"self-update"`, fail with "the newest published release cannot update itself; this leg only covers the self-update path".
2. **Point the self-update at loopback.** Write `/etc/serverdock/server.env` with exactly one line, `SERVERDOCK_FLAGS=--release-base-url http://127.0.0.1:18999` (root 0644, via `sudo tee` to `/dev/null`). Run `sudo systemctl restart serverdock`, then wait up to 60 s until the service is `active` and `DATA/setup-token` exists. This is the documented way to set server flags (the comment in `server.env`), and the base URL is not a secret.
3. **Copy the setup token to a private file.** With `umask 077`, `sudo cat /var/lib/serverdock/setup-token > "$RUNNER_TEMP/sd/setup-token"` writes it into a 0700 directory. It is never echoed or traced. The file is deleted in the same step with a `trap`.
4. **Sign in and call the action.** This is one `python3 -I - <<'PY'` heredoc using only the standard library, about 45 lines. It takes `SD_TOKEN_FILE` and `SD_VERSION` from the environment, which the shell sets from `$RUNNER_TEMP` and `${TAG#v}`.
   - `https://127.0.0.1` with an unverified TLS context, because the panel's leaf is self-signed and the target is loopback (see Security).
   - Headers: `Origin: https://127.0.0.1` and `Content-Type: application/json`. After setup it also sends `X-SD-CSRF` and `Cookie`, both taken from the `setup/complete` answer as `bench/drive` does.
   - `setup/enroll`, then a TOTP code computed from the secret (RFC 6238 with SHA-1, 30 s steps and 6 digits; `hmac` and `base64` are stdlib), then `setup/complete` with a fixed throwaway username and password.
   - Sleep 2 s. `auth.RefreshJobActor` fails closed when a credential and a job share a second, which is the same reason `bench/drive` waits.
   - `POST /api/v1/actions/system.update` with `{"version": SD_VERSION}`. On a 2xx answer it prints `queued update to <version>: job <id>`.
   - Output rule: on an error it prints only the path, the HTTP status and the API's `error.code` and `error.message`. It never prints a request body, the token, the TOTP secret or code, the password, the cookie or the CSRF value.
5. **Wait for the result.** Every 5 s for up to 10 minutes:
   - read `systemctl is-active serverdock`;
   - read `sudo serverdock version --json`;
   - read `sudo serverdock update`.

   The step **passes** when the service is `active`, the version is the draft's, and the update report names the update from `${PREV#v}` to the draft as `done`. It **fails at once** when the report names that update as `rolled_back` or `failed`, printing "the self-update rolled back". It also fails if the deadline passes. On any failure it prints `sudo serverdock update` and `sudo journalctl -u serverdock --no-pager -n 200`; the server logs no secrets (F6). The exact report lines are those of the draft's `updatecmd.go`, either "The last finished update: A to B, done." or "The last update (A to B) ended done; …". Step 1 pins them against the code.
6. **Record the root-side state (answers open question 1; it does not decide the result).** Print the "Server updates from the panel" line of `sudo serverdock status`. Then print the result of `sudo serverdock upgrade --version "$version" --base-url http://127.0.0.1:18999 --yes` with `|| true`: the same version, so either "already installed and complete" or a repair.

The final step, "the service is up on the draft's version and holds only TCP 80 and 443", does not change and still runs for both legs. The loopback `http.server` is Python, so it does not appear in the `serverdock` socket list.

### D2. No checkout, no Go, no new action

The step needs no repository code. That is deliberate, for three reasons:

- `TestAgentLegJobsAreWiredSafely` requires that the agent job holds the workflow's **only** checkout, and this keeps that true.
- The fixed workflow on `main` can be re-run against the **existing `v0.1.1-rc.1` draft**. A client built from the tag would not exist at rc.1.
- No `setup-go`, no cache and no build happen inside a job that runs as root.

The cost is that the HTTP client lives inline and is checked as text by the workflow test, and end to end by the leg itself. `bench/drive` is the reference for its requests.

### D3. Header comment and RELEASING.md

The workflow's header comment for `upgrade` and `RELEASING.md` §5 say the following.

The leg installs the newest published release with its own `install.sh`, signs in on loopback and asks it to update itself to the draft through `system.update`. This is the same action as Settings › Updates › **Update now**, with `--release-base-url` pointing at the loopback server. The leg fails when that release cannot update itself.

The rest stays as it is: the downgrade note, "no earlier release: upgrade leg skipped", and "Publishing depends on all four being green".

### D4. The text fixes

| File | Now | Becomes |
|---|---|---|
| `CHANGELOG.md` `## v0.1.1` top part, "Breaking changes" (line 15) | "An install of `v0.1.0` upgrades with `sudo serverdock upgrade`" | "An install of `v0.1.0` updates itself: Settings › Updates › **Update now** (it asks for a two-factor code). `sudo serverdock upgrade` refuses on it and changes nothing." Plus a root follow-up sentence **only if** open question 1 shows one is needed. |
| `CHANGELOG.md` v0.1.1 "Server updates from the panel", line 47 | "`sudo serverdock upgrade` installs the new units" | Worded from open question 1, for example "after the update, `sudo serverdock host-updates enable` sets them up". Only if the leg shows the units are missing. |
| `docs/guides/first-deploy.md:86` | "**Updating ServerDock:** `sudo serverdock upgrade`." | "Settings › Updates › **Update now**. `sudo serverdock update` on the server shows the update state." |
| `site/src/pages/install/index.astro:122` | "Settings › Updates › Update now, or `sudo serverdock upgrade` on the server." | Drop "or `sudo serverdock upgrade` on the server". Per the project rule, this PR also updates site data. |
| `docs/guides/safe-server-updates.md:10` | "not set up (run `sudo serverdock upgrade`)" | Worded from open question 1 |
| `RELEASING.md` "After a key compromise" (line 212) | "tell users to run `sudo serverdock upgrade`" | "tell users to update (Settings › Updates › Update now)", plus any root step open question 1 finds for the root key set. Check whether a same-version `upgrade --reinstall` refreshes `/etc/serverdock/keys`. |

Leave these as they are:

- `docs/install.md` lines 113 and 126 are already right.
- The published `## v0.1.1-rc.1` section says nothing about upgrading.
- The `## v0.1.0` line 69 ("An install of `v0.1.0-rc.1` upgrades with `sudo serverdock upgrade`") has the same mistake if rc.1 already had `self-update`, which it did since M7b. Change it only if the maintainer agrees (open question 2).

### Data model, API, agent messages, UI

None. No product code changes. The only site change is copy (D4).

## Footprint budget

Zero. No product code, binary size, idle RAM or idle CPU changes. CI cost: about 2 to 4 more minutes on each of the two upgrade jobs (restart, setup, update and trial), well inside `timeout-minutes: 25`. `footprint` review is not required.

## Security notes

- **Permissions do not change:** the install job stays `permissions: {}`. There is no new action and no checkout. Only `github.token` reaches `gh release list`, as today.
- **Expressions:** `${{ }}` appears only in `env:`. `TAG` is checked with the release regex before use, and `PREV` is already checked in the `prev` step. The heredoc is quoted (`<<'PY'`), so the shell expands nothing inside it.
- **Secrets on the runner:** the setup token, the TOTP secret, the throwaway password and the session cookie are **not** GitHub secrets. They belong to a server that lives for minutes on an ephemeral runner. Even so, none is printed:
  - no `set -x`;
  - the token travels only as a 0600 file, never in argv or env;
  - the Python code prints only error codes and messages;
  - the journal dump on failure is safe (F6, and the API never logs credentials).

  The fixed password sits in a public workflow. That is acceptable for the same reason as in `bench/drive`, but the step comment must say "throwaway runner only".
- **Unverified TLS:** the connection goes to `127.0.0.1` on the same host. A loopback attacker would already be root on the runner. Pinning the panel fingerprint from the install output is possible but fragile; the reviewer can ask for it.
- **The panel is exposed on the runner's 443 between install and setup:** the same as the existing leg (the service already listens on 80 and 443), and setup needs the token file.
- **`server.env` with an http base URL:** loopback only. `validateBaseURL` would refuse any other http host, and every manifest is still verified against the embedded keys, so a mirror can only withhold.
- **Workflow test:** it gains needles that keep these properties (step 2).

## Steps

**Step 1. Confirm the facts, and write the leg** (one session)
- With `git show v0.1.0:<path>`, re-check F1–F8, especially:
  - `SetupComplete` creates the session through `createSession` (fresh MFA);
  - `--release-base-url` passes `validate()` with `http://127.0.0.1:18999`;
  - the exact `serverdock update` report lines of the draft (`updatecmd.go`) and whether `done` is archived before or after the next start.
- If the setup session is **not** MFA-fresh in v0.1.0, add `POST /api/v1/auth/reauth {code}`. The code must come from the next 30 s step (replay guard), so wait for the step to roll over.
- Replace the step in `release-preflight.yml` (D1, D2) and update the header comment (D3).
- Test: `actionlint` (CI), plus a dry read of the heredoc against `bench/drive` for the paths, fields and headers.

**Step 2. The workflow test** (same session as step 1)

Update `TestPreflightHasAnUpgradeLeg`:
- Remove the needle for `serverdock upgrade --version "$version" --base-url http://127.0.0.1:18999 --yes` as the update command; the D1.6 informational call stays, after `|| true`.
- Add these needles:
  - `"self-update"`;
  - `--release-base-url http://127.0.0.1:18999`;
  - `/api/v1/setup/enroll`;
  - `/api/v1/actions/system.update`;
  - `python3 -I - <<'PY'`;
  - `the self-update rolled back`.
- Add these checks on the install job:
  - no `set -x` or `xtrace`;
  - no `${{` inside any run block (use `runBlocks`);
  - no `actions/checkout@`, `setup-go` or `secrets.`;
  - every line that names `setup-token` either redirects into `$RUNNER_TEMP` or removes the file, and never contains `echo` or `printf`.

The existing assertions stay: one checkout per workflow, and the fetch job unchanged.

Test: `go test ./internal/release -run 'Preflight|AgentLeg|LeastPrivilege'`.

**Step 3. Text fixes and RELEASING.md** (one short session, after a run of the new leg)
- `RELEASING.md` §5 (D3), then the D4 table. Where a row depends on open question 1, use the answer the leg printed in D1.6.
- The site copy, and `npm --prefix site test` with the site gates.
- `CHANGELOG.md`: edit only the `## v0.1.1` section (plus `## v0.1.0` if open question 2 says so). Add no new bullet beyond a one-line "Fixed: the v0.1.0 upgrade instructions" if the reviewer wants one.

Steps 1 and 2 are one batch and get one combined review. Step 3 follows the first preflight run.

## Test plan

- **Unit:** the `internal/release` workflow tests (step 2). The site build gates (step 3).
- **Integration (the real one):** dispatch `release-preflight` from the branch (or `main` after merge) with `tag: v0.1.1-rc.1`, while it is still a draft.
  - Expected: four green server legs. Both `upgrade` legs print "queued update to 0.1.1-rc.1", then a `done` update from 0.1.0, then the 80/443 check. The agent legs are unchanged.
  - Also check that the log of the run contains no setup token, no TOTP secret and no cookie: search the downloaded log for `sd_session`/the cookie name and for a 32-character base32 run.
- **Negative check (by hand, once):** dispatch with a draft whose manifest is not newer, or point `SD_VERSION` at a missing version in a branch run. The leg must fail with the API's or the job's message, not by timing out silently. If a job failure only shows up at the deadline, step 1 adds a poll of `system.maintenance` (`update.job`) to the heredoc, which is a session read.
- **1 GB VPS:** not needed for the workflow. The rc rehearsal on the VPS already includes an Update now from v0.1.0 (RELEASING.md). Its result is the human confirmation of the D4 wording.

## Reviews required

| Review | Why |
|---|---|
| `reviewer` | Plan, then the combined diff |
| `security` | A root job in a release gate; the setup token, a password and unverified TLS on loopback; the workflow-test needles |
| `systems` | The poll and the failure modes: trial, rollback, deadline, and a job refused after it was queued |
| `footprint` | Not required (no product change) |
| `accessibility` | Not required (copy-only site change, no new UI) |

## Open questions for the maintainer

1. **What root step, if any, does a v0.1.0 install need after Update now?** After a self-update, the host-update units of plan 0030, a newer wrapper or unit text, and the root key set (`/etc/serverdock/keys`) are written only by root commands, never by the service. The leg prints the evidence (D1.6). Choose between:
   - (a) "nothing else" (the panel shows host updates as "not set up" until `sudo serverdock host-updates enable`);
   - (b) documenting `sudo serverdock host-updates enable` and/or `sudo serverdock upgrade --reinstall` after the update.

   Recommendation: decide from the first green run's output. This fixes the wording of CHANGELOG lines 15 and 47, `safe-server-updates.md:10` and RELEASING.md line 212.
2. **Fix the same mistake in the published `## v0.1.0` section** ("`v0.1.0-rc.1` upgrades with `sudo serverdock upgrade`")? Recommendation: yes, one clause. The GitHub release body of v0.1.0 can be edited too.
3. **Is `v0.1.1-rc.1` still a draft?** If yes, re-run the preflight against it with the fixed workflow; no new rc is needed, because no binary changes. If it was published anyway, its GitHub release notes body should get the corrected upgrade sentence.


## Review round 1

Verdict: APPROVED WITH CHANGES. Where this section and the text above differ, this section wins. The seven changes are folded in:

1. **Stale setup token.** `PrepareSetup` writes a fresh `DATA/setup-token` at every start, and the file from the install already exists. The leg deletes it before `systemctl restart`, then waits for the new one. The Python helper retries its first HTTPS connect for up to about 30 s.
2. **Mandatory job-status poll.** Update phases are `trial`, `done`, `rolling_back`, `rolled_back` (no `failed`), and a download, verify, version or floor refusal inside the job may write no update state. The helper reads the job through the session (`system.maintenance`, `update.job {id, state, error}`, identical at v0.1.0 and v0.1.1-rc.1, checked with `git show`) until it leaves queued/running or the server restarts, and fails at once with the job's error message.
3. **No mutating call in D1.6.** The `serverdock upgrade ... || true` call is dropped. The leg only prints the "Server updates from the panel" line of `serverdock status`.
4. **Open question 1 answered by srv-test evidence.** After a self-update `serverdock status` prints "Server updates from the panel: not set up (run: sudo serverdock upgrade)". So the v0.1.1 CHANGELOG sentence becomes: update from the panel, then `sudo serverdock upgrade` sets up server updates from the panel. The CHANGELOG line about host updates is reworded to match, `docs/guides/safe-server-updates.md:10` already says `sudo serverdock upgrade` (not `host-updates enable`) and is kept, `docs/guides/first-deploy.md:86` and `site/src/pages/install/index.astro:122` are fixed as in D4, and `RELEASING.md` (key compromise) keeps an open check on whether the self-update refreshes the root keys. The published `## v0.1.1-rc.1`, `## v0.1.1-rc.2` and `## v0.1.0` sections are left alone (open question 2 stays the maintainer's call).
5. **Test plan.** The next preflight's previous release is `v0.1.1-rc.1` (a published pre-release that has self-update). Expected output: "queued update to <draft>", then "<rc.1> to <draft>, done". The upgrade path v0.1.0 to 0.1.1 is **no longer covered by the preflight**; it was covered by hand on srv-test (0.1.0 to 0.1.1-rc.1 through `system.update`, trial passed, done, schema v17 to v20). "No new rc needed" and any rc.1 release-notes edit are removed (open question 3 is closed).
6. **One line of product text.** `cmd/serverdock/server.go:1147` said "enrolled servers and the shared token"; the shared token is gone, so it now says "enrolled servers; remote agents are read-only". This qualifies "no product code changes".
7. **Security.** `$RUNNER_TEMP/sd` is created with `install -d -m 0700` before the token is written; a `trap ... EXIT` removes it on every exit, failures included. The helper prints only `error.code` and `error.message` from responses, never other body content or credentials. Unverified TLS on loopback is accepted.
