# Plan 0055 — Why it failed, and a lost login (Phase 3A: A12 and A14)

**Status:** APPROVED WITH REQUIRED CHANGES by the security and systems reviews. Those for Part 1 (security 6, systems R5 to R8) are folded in below. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), A12 and A14. **Decisions:** [ADR 0053](../decisions/0053-ai-through-mcp-only.md) points 3 and 4, [0010](../decisions/0010-panel-tls-and-auth.md), [0037](../decisions/0037-environments-and-members.md), [0046](../decisions/0046-logs-for-ai-clients.md). **Screen:** `preview/failed-deploy` (A12). A14 has no approved screen; it reuses the join page.

The two parts share no code and can be built side by side.

## Goal

- **A12:** the page of a failed deploy says in plain words why it failed, offers the fix as a button where ServerDock has one, and copies a question for the person's own AI.
- **A14:** one command on the server gives one person a new password and authenticator. Nobody else is touched and no app stops.

## Out of scope

- A12: guessing from log text; a model or an API key; fixes that change the app's code; "Ask your AI" on logs and alerts (ADR 0053 point 3 wants it there too: a later small step with the same function).
- A14: a reset by e-mail or by a button in the panel; a reset without a terminal; changing a role; a lost master key (`admin reset` stays for that). An administrator who can still sign in may remove and invite a member as today.

# Part 1 — A12, why it failed

## What exists

- Every failed deploy has a fixed `reason_code` (constants in `internal/deploy/rundeploy.go`, `alloc.go`, `deploycommands.go`) and a `reason` in ServerDock's words. `deploys.get` returns both, with `app_safe`, stages and the limits it ran with.
- `deploys/[number]/+page.svelte` already has hints for `oom`, `disk_full` and `interrupted`, and says whether the version before keeps serving.
- `investigate.deploy` gives an AI client the stage, the reason and the names of changed settings. Log text needs a token with log access (ADR 0046). `deploys.log` is never given to MCP.
- `reason` can hold cleaned text from Docker, a registry or a health check. It is fine on the page, but **it does not go into the copied question**.

## Design

**D1. One pure function, no server change.** `web/src/lib/whyfailed.ts`: `whyFailed(deploy, config, service, server, admin)` returns `{ text, fix?, question }`. No new action, column or background work. An unknown code gives the stored `reason` and no fix, so an older panel or a new code is never wrong. The question is built by its own function, which is given only names, numbers, the stage, the code and the limit: never `reason`, an image reference or the config.

**D2. The table.** The stored reason stays visible under the plain sentence when it says more.

| Code | Plain sentence | Fix |
|---|---|---|
| `oom`, with a limit | The app stopped because it reached its N MB memory limit. | **Raise the limit to 2N MB** (D3) |
| `oom`, no limit | The server ran out of memory while the app started. | link: the server's page |
| `health_timeout` | The app started but did not answer its health check in time. | link: the health check in Settings |
| `exited` | The app stopped by itself. Its log below usually says why. | none |
| `pull_failed` | The image could not be downloaded. The name may be wrong, or the registry needs a sign-in. | **Deploy again**; link: Registries |
| `pull_stalled`, `timeout`, `interrupted`, `shutdown` | what happened, one sentence each | **Deploy again** |
| `disk_full` | The server's disk is full. | link: the server's Disk page, where the preview and the button are |
| `wrong_arch` | The image is for another kind of processor. | none |
| `env_lost`, `env_gone` | The app's variables are missing. | link: Environment |
| `command_failed`, `command_timeout` | The command before or after the deploy failed. | link: its output on this page |
| `server_offline`, `server_disconnected`, `agent_too_old` | names the server | link: Servers |
| all others | the stored reason | none |

The question has its own fixed table keyed by code. A code without a sentence here, known or unknown, gets fixed words there, never the stored reason. For `server_offline` and the other server codes the question leaves the server's name out.

"The fix as a button" is true only for fixes ServerDock can do itself. A link is styled and worded as a link ("Open the health check"), not as a fix.

**D3. Raise the limit.**

- `services.set_resources` takes the complete set, so the service is **read again on click**, and its CPU limit and `no_new_privileges` are sent back unchanged.
- Offered only when all are true: D4 gives a call for this deploy (not a failed rollback or automatic update; else a link to Settings › Resources; an unknown kind gets no button); administrator; this is the service's newest deploy; the saved limit is still the one that failed; twice the limit fits in this server's memory (`system.docker`, as in `ResourcesForm.svelte`); the app is on this server; it is one container (no extra processes or copies); `app.memory` is not among `config_file.keys`. On a Git app the fix starts a build, not a deploy: the page goes to Builds with "Build N is queued; it deploys when it succeeds", and a partial failure says "The limit is saved, but the build was not started". Otherwise one sentence says why and where to change it: "The limit comes from serverdock.toml: change it there."
- If the saved limit is already higher, the button is "Deploy again".
- A dialog says what happens and what keeps running, from `app_safe` and the strategy. No 2FA code (as in Settings today).
- Two requests, so two outcomes. The limit is saved only after every known reason for a refusal was checked. If the deploy is refused all the same, the old limit is put back and the page says so; if that fails too, or the answer is lost, it says the limit is saved. After success the page goes to the new deploy. It never says "Fixed" before that deploy has succeeded.

**D4a. A button only when it is sure to run the version that failed** (code review; it replaces what the table says where they differ). No button, and a sentence with a link that says where to go: a deploy that changes data (upgrade, restore, volume switch, move; `deploys.get` returns one boolean `changes_data` from the snapshot, a small departure from D1's "no server change"); a preview (except a redeploy); an image that is not the saved one, or an upload that is not the newest (promotions are these, or a Git deploy no build made); a Git app when the commit is unknown or the branch changed; a member on a Git app (this replaces the member row below). A newer build that waits or runs is named in the dialog, with which commit goes live; it is read again after the dialog, and nothing starts when something changed.

**D4. Deploy again runs the version that failed.** `ctx.deployNow()` is wrong here: with a live version it redeploys the **old** one.

| App | Call |
|---|---|
| Image | `services.deploy` (the saved reference; the dialog names it) |
| Uploaded folder | `services.deploy` (its newest build) |
| Git, administrator | `builds.start` with the commit of the build that made this deploy (`builds.list`). No commit known: the branch's newest one, and the dialog says so |
| Git, member | `builds.start` without a commit (the server refuses a member's commit on purpose: a fork's code would get the app's secrets). The dialog says it "builds the newest commit of <branch>, which may differ from the one that failed" |
| Failed redeploy | `services.redeploy` |
| Failed rollback or automatic update, moved app, not the newest deploy | no button; link to the app |

The server's own rules (folder of the server, roles, held apps) still decide. `noStart` and `folder` of the page hide the button first.

**D5. The question** is built from fixed words, the names of project and service, deploy numbers, the stage, the sentence of D2 for the code, and the limit. Never `reason`, log text, an image reference, a domain or a variable name.

> My app shop/api failed to deploy on ServerDock. Deploy 18 stopped at "Start and health check": the app reached its 512 MB memory limit. Use ServerDock's tools to see why the deploy failed and what changed since the last version that went live. If your access allows it, also read the log of deploy 18. Then tell me what to change. Do not change anything yet.

An unknown code says "for a reason ServerDock did not recognise". The text is shown under the button, so it can be copied by hand when the browser refuses (`copyText` returns false). With no AI client the text is still useful, and the guide says how to connect one.

**D6. Builds.** A build that fails makes no deploy, so the Builds page uses the same card with `build_oom`, `disk_full`, `token_lost`, `source_gone`, `build_failed` and `timeout`. Links only, plus "Build again" (exists).

## What on the approved screen cannot be true

| On the screen | Smallest change |
|---|---|
| "The log of deploy 18, the memory use over the last day" for any AI | "If your access allows it": log access is off by default. Memory history is left out |
| "Fixed" on the failed deploy's page | the page goes to the new deploy, which reports itself |
| "Building" for every app | only for Git apps |
| "Version 17 keeps running" always | from `app_safe`; a stop-first app may be down |

# Part 2 — A14, lost login

## What exists

- `serverdock admin reset` (`cmd/serverdock/admin.go`, `internal/auth/adminreset.go`) removes everyone and **needs the server stopped**. The proxy runs in the same process, so every domain is down meanwhile.
- `access reset` and `shield off` work beside a running server: they leave a 0600 file under `DATA/run` (`shieldRequest`, `ApplyConsoleRequests`).
- Joining by invitation (`internal/auth/members.go`, `internal/api/join.go`, `(auth)/join`) already does what the new login needs: a one-time secret, a new password, a confirmed authenticator, ten recovery codes, one transaction.
- `personTx` ends a person's sessions, pending sign-ins, push devices, tokens and jobs. It needs an administrator's session; the console has none.

## Design

**D7. The command:** `sudo -u serverdock serverdock admin reset-login <name> [--data DIR]`.

- **Who may run it:** the owner of the data directory. Root on a directory of another user is refused with the exact command to run (`refuseRootOnForeignData`), as for all such commands. Nobody else can open the 0700 directory.
- Input and output must both be a terminal. There is **no `--yes`**, so the code cannot end up in a pipe, a cron mail or a CI log.
- It shows the person's role and what ends (sessions, passkeys, API tokens **by name**), then asks to type the name. An unknown name lists the people.
- It refuses when the master key is missing or wrong and names `admin reset`.
- **Not in a ServerDock terminal:** the reset ends the person's terminals, maybe this one, before the code is printed. The command looks at its own parent processes for `host-shell` (and at `SERVERDOCK_TERMINAL`, which the shell sets) and refuses there: use SSH or the server's console.

**D8. The old login dies at once, not when the new one is made.** In one transaction:

| Ends | Stays |
|---|---|
| Password: replaced by a well-formed hash of random bytes nobody knows; `password_changed_at` is set | The account, its id, role and history |
| Passkeys, recovery codes, known addresses | Other people, projects, apps |
| Sessions, half-done sign-ins, push devices, open terminals | Automatic-update rules the person approved (kept, but see below) |
| API tokens (AI clients and CI included), queued and running jobs of the person | Webhooks and CI deploy hooks: they belong to an app |
| Open invitations the person made | |
| A half-done new authenticator (the four `totp_pending_*` columns) | |

**`password_changed_at` is set,** so that `RefreshJobActor` refuses every job the old login queued, also one that arrives late. The automatic-update check reads the same column (`autoupdateApprover`), so rules the person turned on stay but **do not run until turned on again**. This is the safe side: a thief may have turned one on. The command and the guide say so.

**A request that is already running cannot bring the old login back.** These five calls check again inside their own transaction: `ChangePassword` compares the hash it verified (`AND password_hash = ?`, as `CreatePendingFor` does); `RegisterPasskey`, `ReenrollBegin`, `ReenrollConfirm` and `RegenerateRecoveryCodes` require that the calling session's row still exists (as `createToken` does).

**Why a random hash and not an empty password:** `AdminExists` means "an administrator with a password and a confirmed authenticator". Emptying the only administrator would **open first-run setup to whoever holds a setup token**, and stop that person's automatic updates. With a random hash every existing check stays right and the sign-in page behaves the same. The hash uses the normal argon2 parameters with random salt and output, so nothing is computed. The old authenticator seed stays until the new one replaces it; alone it opens nothing.

**D9. The code.** `sdreset_` and 256 random bits, made by the command and printed once. The database and the request file hold only its SHA-256, and the action's input type marks it `sd:"secret"` so that no audit row holds it. Valid for one hour **from the moment of the request** (not from when it was carried out), for one use. A new run replaces it. A sign out or a role change of the person ends an outstanding code; a removal deletes it. After an hour the person is still locked out, never back on the old login: run the command again.

**D10. Beside a running server.** The command first tries `store.Open` (the data lock). Only when that says `ErrLocked` it opens the database read-only and, after the confirmation, leaves `{username, code hash, time}` in a file with a random name in `DATA/run/login-reset/`, written as in `shieldRequest`. The order matters: after `kill -9` the read-only open fails with `ErrUnmergedWAL`, while `store.Open` works. With a read-only database that has no `login_resets` table yet, it refuses: restart ServerDock first. The server carries requests out at three moments, with no new timer:

1. at `POST /api/v1/reset/begin`, **before** `checkIP`, at most once a second (as `checkResetFile`). The command sends one such request with an empty code through the control socket, so this is normally immediate. A request with an empty code runs no `failIP` and writes no denied row; real codes keep the limits;
2. in the 10-minute look;
3. at start.

All three use **one applier under one mutex**, and do nothing while `WritesClosed` (an update trial: a rollback would undo the reset with the file gone). The applier:

- reads the files by name (regular files of its own user, never a link, at most 16, strictly decoded);
- applies only the **newest request per person** and deletes the older ones;
- deletes unused a file older than one hour or dated more than a minute in the future;
- **reads the file, commits, then removes it.** It also removes it after a definite failure (no such person, not readable as a request). After any other failure (audit or database unavailable) it keeps the file, logs, and tries again at the next moment, until the hour ends;
- treats a request whose code hash is already in `login_resets` as done, so a replay after a crash between commit and removal changes nothing. A request older than the one in the row never replaces it.

The command waits up to 10 seconds, looking at the file **first** and at the row **second** (the file goes only after the commit), and reports honestly:

| Seen | It says |
|---|---|
| the row is there | "Done. The old login of alice no longer works." and the code |
| the file is still waiting | "Requested, **not done yet**: the old login still works. It is carried out when the code is used, or within 10 minutes." and the code |
| the file is gone, no row | "It failed; nothing was changed. See the server's log." No code |

With the server stopped the command does the same work itself, under the data lock: it cancels the person's jobs with `jobs.Store.CancelPersonJobsTx` and ends the person's rows in `terminal_sessions`. With a custom `--control-socket` the command cannot wake the server and says "not done yet".

**D11. The new login.** Page `/reset`, linked from the sign-in page ("I have a reset code"). The person pastes the code, chooses a password, adds an authenticator, confirms with a code and gets ten recovery codes. The code is typed, not part of a link, so it reaches no history or proxy log. It is the join page's flow with other words: the shared steps move into one component.

- Both routes are in `refusedRoutes` (the panel guard): they are sign-in routes. The command's own request through the control socket says `Host: 127.0.0.1` and `X-Forwarded-For: 127.0.0.1` and passes.
- `POST /api/v1/reset/begin` and `/reset/complete`, auth kind `JoinOpen`, the same limits per address, one answer for wrong, used and expired, refused in the URL.
- `complete` spends the row by its hash (`used_at`, one wins), reads **user name**, role and `setup_ip`/`setup_at` in the same transaction, repeats D8's deletes (sessions, pending sign-ins, passkeys, known addresses, tokens, push devices, invitations) and calls `writeAccount` with them. The row is marked used and not deleted, so a request file that could not be removed cannot bring a used code back. **`writeAccount` overwrites these columns today**, so they must be passed in; the role never comes from the request.
- It signs the person in, as joining does.

**D12. Audit and alert.**

- `auth.login_reset`: actor `system`, target the name, intent and outcome with counts; never the code or its hash. `ConsoleOnly` with a written `System` reason and destructive, so it is listed in `docs/security-unattended.md`. Registered beside `shield.console_apply`, outside `newServerRegistry`. No HTTP, token or MCP path reaches it.
- `auth.login_reset_complete`: like `auth.join`, with the address.
- A loud alert `login_reset` to every channel and to the other people's phones: "The login of alice was reset on the server. If nobody here did this, somebody else has access to the server." A second one when the new login is made. The person's own devices are gone, so nobody sees it on them.
- The alert is written with `alerts.Record` **in the reset's own transaction** (running or stopped), each reset with its own key, raised after the commit, and `SendRecorded` sends at start what a stop left unsent. No column of its own.
- **An install without a channel sends nothing.** The alert is then only in the panel and the activity log, and the command says so.

**D12a. What a reset does not undo.** The command's last lines and `lost-login.md` say it: deploy hooks and webhooks, notification channels, changes to apps and settings, other people's accounts and tokens the person could see. Check Activity.

**D13. Wording.** The sign-in page, the wrong-password answer (the same bytes for a known and an unknown name), `first-deploy.md` and `people.md` name `reset-login` first and `admin reset` as the last way.

## Data model

Migration, next free number:

```sql
CREATE TABLE login_resets (
	user_id         INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	token_hash      BLOB    NOT NULL UNIQUE,
	expires_at      INTEGER NOT NULL,
	enrollment_hash BLOB,
	pending_seed    BLOB,     -- secretbox, AAD login_resets/<user_id>/pending_seed
	requested_at    INTEGER NOT NULL, -- unix NANOseconds of the console's request: which of two is newer
	used_at         INTEGER          -- NULL: the code is still open
) STRICT;
```

- `pending_seed` is added to `secretbox/registry.go`, so key changes include it.
- `AdminReset`, `Remove` and a state restore delete the rows. A removed person's row stays in `users`, so the cascade alone does not. A sign out and a role change mark the row used.

## Roles

| What | Administrator | Member | API token, MCP |
|---|---|---|---|
| See the reason and copy the question | yes | yes | the reason through `investigate.deploy`, as today |
| Deploy again | yes | as today; no button on a Git app (D4a) | unchanged |
| Raise the limit | yes | no, "An administrator can raise the limit" | unchanged |
| `auth.login_reset` | no | no | no; console only |
| `/reset` with a code | whoever holds the code | | no |

## Threats

| Threat | Answer |
|---|---|
| Somebody without access to the server resets a login | No network path starts one. Without a valid file `reset/begin` only answers "wrong code" |
| A bug that writes files into `DATA/run` plants a request | Same power as today: that directory already holds the socket, and `DATA` the master key. The reader takes only regular 0600 files of its own user, never a link, at most 16, strictly decoded. Every reset raises an alert |
| Somebody with root takes over an account | Root can do that anyway. It is not silent: alert and audit entry. An administrator with the server terminal is root too, and can do this to another one |
| The code is seen in the terminal's scrollback, a recording or a chat | One use, one hour, no name on it, and an alert when it is used. The person finds the code used and says so |
| Guessing | 256 bits, compared by hash, limits per address |
| A thief still holds a session, token, passkey, recovery code or the old phone | All of them end at once (D8), before the new login exists |
| Two uses at the same moment | The row is deleted by its hash in the transaction; one wins |
| The wrong person is reset | The name is typed again. The role and tokens are shown first |
| A member becomes administrator by a reset | The role is read from the row |
| A restore brings back an older password | True for every password change. The guide says: after a restore, reset again |
| The copied question leaks a secret | Built from fixed words and names only (D5); a test puts a secret into `reason` |
| An app's output steers the AI | The question holds no app text. It asks for advice, not for changes; changes still need approval in the panel |

## Failure modes

| Case | What the user sees |
|---|---|
| The only administrator runs the command and closes the terminal | Locked out until it is run again. Setup stays closed |
| The panel's address list refuses the browser | `/reset` is refused like the sign-in page. The command mentions `serverdock access reset` |
| The audit cannot be written | Nothing is changed (`audit.Execute`); the request waits and is tried again for its hour; "not done yet" |
| The server's clock is wrong | The authenticator code is refused, with the hint to check the clock, as in joining |
| Memory limit saved, deploy refused | said in these words, with Deploy again |
| Downgrade to v0.2.0 | The database copy from before the upgrade returns, and with it the old login |

## Footprint

Idle RAM and CPU: 0. No goroutine, timer or dependency. One query at start. One directory read in the 10-minute look and for each reset attempt. The page and the function are loaded with their routes; the JavaScript size check runs in S2 and S6.

## Steps

| # | Step | Proof |
|---|---|---|
| S1 | `whyfailed.ts` with table and question | Unit test for each code. It reads the `Code…` constants from an explicit list of Go files and fails on one that is neither in the table nor in the list "stored reason only" nor in the short list "not a deploy code". Codes written as literals to deploys and builds (`interrupted`, `job_failed`, `image_gone`, `deploy_not_queued`) become constants. A secret in `reason` for every code, build codes too, never reaches the question |
| S2 | Card on the deploy page: sentence, Ask your AI, links; the old hints go | Playwright: copy, refused clipboard, member and administrator, keyboard and status text |
| S3 | Raise the limit and Deploy again (D3, D4) | Playwright: CPU limit and switch unchanged; every "not offered" case; second request fails; a member on a Git app (no button, D4a). Integration with real Docker: an app that needs more than its limit fails, the button is used, the new version runs; with an older version live, the **failed** version is the one that runs |
| S4 | The card on the Builds page | Playwright, two codes |
| S5 | Migration, `auth.ResetLogin`, `ResetBegin`, `ResetComplete`, secretbox entry, the deletes in `AdminReset`, `Remove`, sign out, role change and restore; the applier | Go tests written first and seen to fail: a test for each of the five calls with the reset committed between its check and its write; kill between commit and remove, slow writer, two triggers at once; a newer request is never replaced by an older one. Each row of D8, both columns; the only administrator reset, server started: setup stays closed; twenty completions, one wins; role and `setup_ip` kept; expired code: old and new login both refused; rekey with a waiting seed |
| S6 | Routes and `/reset` page, sign-in texts | Route matrix, limits, same bytes for known and unknown name; Playwright for the whole flow |
| S7 | Command, request file, control socket, action, audit, alerts | On the built binary: running, stopped, **killed with -9, then the command**, socket not reachable, custom `--control-socket`, audit refused, inside a ServerDock terminal; the code hash is redacted on both paths; root on another owner's directory; no terminal; the code is in no log, file, audit row or database; an app answers during the whole reset |
| S8 | Guides, `docs/security.md`, `security-unattended.md`, architecture list | Link check; the guide's commands run as written |

S1 to S4 and S5 to S8 can run at the same time.

**To be proven:**

| Fact | Step |
|---|---|
| The commit of a failed Git deploy can be read from `builds.list`, and `builds.start` accepts it from a member | S3 |
| Services tell the page about extra processes and copies, so that "one container" can be decided | S3 |
| A request through the control socket passes the panel guard and the `X-Forwarded-For` rule, also with an address list and with ShieldDock | S7 |
| The read-only database shows the new row while the server runs (WAL) | S7 |
| `Revoked` ends a terminal of the person, also one on the server | S7 |
| The command in a container install (`docker exec -it`) finds the socket and has the right user | S7 |

## Guides

- New: `docs/guides/why-a-deploy-failed.md` (each reason, its fix, Ask your AI, what your AI can and cannot see), with pictures, in `site/src/data/guides.ts`, linked from the deploy and Builds pages.
- New: `docs/guides/lost-login.md` (ask an administrator; recovery code; `reset-login`; `admin reset` last), linked from the sign-in and `/reset` pages. It must be readable **without** signing in, so the link goes to the public website.

## Reviews required

- `security`: all of part 2, and D5. `systems`: D8 and D10. `accessibility`: S2, S3, S4, S6. `footprint`: with the release. `reviewer`: this plan and each diff.

## What only a person can test

- Paste the question into a real AI client, with and without log access, and see whether the answer helps.
- On a 1 GB server: lose the phone on purpose, run the command over SSH, set the new login on another device, and see the alert arrive on a second person's phone.

## Questions for the maintainer

1. **Should the reset also end the person's API tokens?** Most people only lost their phone, and a CI job that uses such a token stops. Recommendation: **yes, always**, because the server cannot tell a lost phone from a stolen one. The command names the tokens before it asks. The plan is written this way.
