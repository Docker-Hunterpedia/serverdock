# Plan 0038 — Operator tools: one-off commands and a CLI, change requests from AI clients, more alert channels, more git providers, config files, promote and clone, restore tests

**Status:** APPROVED, 2026-12-22. The reviewer agent's second round asked for five corrections and needed no third round once they were in; they are in the text now. The first round and the threat model gave 15 findings each; all are taken in. **Author:** AI · **Date:** 2026-12-22

**Builds on:** [plan 0037](0037-daily-app-features.md) (its branch is this one's base). **Migration:** `0022_operator_tools.sql`, one file for all seven tracks, written first so the tracks can be built side by side.

## Goal

Seven Phase 2 items that reuse what ServerDock already has (the action registry, task containers, sealed versions, the backup pipeline, the webhook resolver) and add no timer, no idle goroutine and no container that stays.

| Track | Roadmap line |
|---|---|
| A | "CLI"; "One-off run commands" |
| B | "MCP write actions: `pending_approval`, approve in the panel, execute" (ADR 0006); part of "MCP investigation tools" |
| C | "More notification channels"; "per-project alert routing" |
| D | "GitLab, Gitea, Bitbucket" (push to deploy and commit statuses); `[skip ci]` |
| E | "mounted config files" |
| F | "Promote staging → prod; clone environment" |
| G | "automated restore tests" |

A roadmap line that bundles more than its track builds is split, and only the built part is ticked.

## Out of scope

Every other open Phase 2 line. In particular: PR previews and Compose diff review, environments as an object of their own, request-ID tracing, volume backups, new database engines, `serverdock up` and `serverdock.toml`, Claude Code skills, an interactive terminal, logs for AI clients (that needs its own ADR and a per-token opt-in), OAuth to a git provider.

## A. One-off commands and the CLI

- **`services.run_command`** `{service, command: [argv], timeout_s}`: mutate, scope **admin**, `bindGate` in the transaction and `tasksGate`, like `cron.create`. It runs in a task container of the live version: same image, variables, mounts, network, limits and policy. No TTY, no stdin. Timeout 10 s to 24 h, default 1 h.
- **It is run by the `Cron` engine**, not by `Runner.runTask` (which ends its command when ServerDock stops). A one-off is an entry in `Cron.active` under the key **minus its task id**, so it never meets a job id. Its row is written, and its id returned, before the container is made. `adopt` takes over running rows of kind `run` as it does scheduled ones; `Hold` stops them when the service is deleted.
- **A deploy leaves it alone:** `endLeftovers` and `adopt`'s last step look only at the kinds `before_deploy` and `after_deploy`.
- **Limits:** one one-off per service, two on the whole installation, counted apart from the four places of scheduled jobs, so a long one-off never makes a schedule skip. A third is refused at once, never queued.
- **`services.command_stop`** `{service, run}` (admin). A stop does not cut a start that is under way: Docker may finish a cut call, so the start gets up to 20 s to answer and the container is then ended; **`services.command_runs`** `{service, run?}`: the last 20, read risk, write scope (a command line can hold something private), not `AuditRead` (the CLI asks every second while a command runs). Output is read with the existing `services.command_output`. None is an MCP tool.
- The command is `sd:"secret"` in the input, so the audit log (which is never pruned) records only the program's base name and the number of arguments. The full argv is in `task_runs`, which is pruned.
- A failure is not an alert: a person is looking at it.
- **The CLI is the same binary**, a client of the REST API with an API token; it never opens the data directory. Every command is `serverdock app <verb>`: `login`, `logout`, `list`, `info`, `deploy`, `redeploy`, `restart`, `rollback`, `logs`, `run`, `jobs`, `call`.
  - `login https://panel[:port]` reads the token from the terminal without echo, or from a pipe; never from an argument or an environment variable. It is stored in `<user config dir>/serverdock/cli.json`, mode 0600 in a 0700 directory, written to a temporary file and renamed; a symlink, another owner or wider permissions are refused.
  - **TLS:** the system roots. With `--fingerprint sha256:…` (or after the shown fingerprint is confirmed at a terminal) the leaf certificate's SHA-256 is pinned instead: it is checked in `VerifyConnection`, which also runs on resumed sessions, and an empty pin is an error, never "accept". There is no `--insecure`, and `http://` is refused.
  - **No redirect is followed**, and the token is bound to the scheme, host and port it was given for.
  - `run shop/web -- npm run migrate` waits, prints the output at the end and **exits with the command's own exit code** (125 when ServerDock could not run it). Ctrl-C stops the run; a second one leaves it running and says so.
  - `deploy`, `redeploy`, `rollback` follow the deploy to its end unless `--no-wait`; exit code 0 only when it is live.
  - `call <action> [json|-]` runs any action the token may run; `--json` prints raw answers. Text from the server is printed with control characters removed.

## B. Change requests and investigation tools (MCP)

- **A read token may be allowed to ask.** `tokens.create` gets `can_propose` (read scope only; the CHECK is in the schema). Every other read token sees exactly the tools it saw before.
- **`propose_change` and `describe_change` are handlers of the MCP server**, not registry actions: a registry read would be offered to every read token, and a mutate is denied to MCP. `can_propose` is read from the database on each call. They cannot execute: they use the new `Registry.Check(name, raw)`, which decodes, validates and returns the action's facts and target, and has no path to `Execute`.
- **What can be asked for** is a list in code: `services.deploy`, `services.redeploy`, `services.restart`, `services.rollback`, `services.set_resources`, `services.set_maintenance`, `services.delete`, `builds.start`, `builds.cancel`, `deploys.cancel`, `cron.run`, `cron.stop`, `backups.run`. Each targets one service. A test fails if one has an input tagged `sd:"secret"` or is SessionOnly, ConsoleOnly, JobOnly or Sensitive.
- **The plan.** These actions have no dry run, so each request carries a before/after summary: the service's live deploy number, image, state, limits and maintenance switch, the input's fields, and for `cron.run` the job's command. The AI client gets back only `{"status": "pending_approval", "request": 12, "expires_at": …, "summary": …}`, built from what a read token can already read.
- **What is shown is what runs.** The request stores the service's id. `changes.list` returns the plan and a **digest** of action, input, service id and that displayed state; `changes.approve` requires the digest. If anything changed (a deleted service with the same name again, another live version, another job command) it is 409 and the panel shows the new plan. An explicit commit is shown as "not checked: it may not be on the branch".
- **`changes.list`** (read risk, admin scope, session only), **`changes.reject`** `{id}` and **`changes.approve`** `{id, digest, confirm}` (session only, admin). Approve:
  1. refuses a request whose token is revoked, expired or no longer has `can_propose`;
  2. runs `Registry.Authorize` for the stored action **as the approving user**, with `confirm` exactly as the person typed it (never filled in by the server);
  3. sets `pending → running` by compare-and-swap;
  4. calls `Registry.Invoke` with the same actor, options and request id.
  A `mfa_required` or `confirm` refusal, before or inside step 4, puts it back to `pending`. Any other result settles it.
- **"Done" is said as what it is:** for actions that queue work the result reads "queued as deploy #14" and links the job. A restart while `running` settles it as failed: "ServerDock stopped; check the service".
- **Limits:** 20 pending in all, 5 per token, one hour. Expiry has no timer: it is applied wherever a request is read, and written when the next one is stored. The newest 200 settled requests are kept.
- **The reason** is cleaned and redacted before it is stored, at most 1,000 characters, and is shown as "text from an AI client, not checked". It never appears in a button, title or confirmation.
- **Investigation tools**, read risk and read scope, for REST, the CLI and MCP: `investigate.overview` (what is failing and since when), `investigate.deploy` `{service, number?}` (a failed deploy's stage, ServerDock's own reason, and which settings differ from the last good one: names, never values), `investigate.changes` `{service?, hours}` (deploys, builds and updates in time order: action, target, time and outcome only). **No log line, no output and no audit argument is in any of them.** They are in `remoteTextActions`.
- **Audit:** a request is recorded with actor `mcp`; the approval with the user and the request's id; the action itself as always.

## C. Alert channels and routing

- Kinds `discord`, `slack`, `ntfy`, `gotify`, `pushover`. Each is one HTTPS POST through the webhook channel's `netpolicy` client. The secret part (the Discord and Slack webhook URL, the ntfy and Gotify token, the Pushover token and user key) is sealed and never returned; an error text never quotes it. Discord and Slack URLs must be on `discord.com` or `hooks.slack.com`; ntfy and Gotify take an `https` server, public addresses only; Pushover's address is fixed.
- Quiet alerts use the service's own quiet level (ntfy 2, Gotify 1, Pushover −1, Discord's silent flag; Slack has none, and the form says so). Discord gets `allowed_mentions: {parse: []}` and `?wait=true` (without it a message that was not saved gives no error); `&`, `<`, `>` are escaped for Slack.
- **Routing:** `notify.set` gets `projects` (names; empty: every alert), stored as ids. An alert about a service goes to its project's channels and to those for everything. An alert about no project goes to **every** channel. The daily digest is about the whole server, so only channels for everything get it. An alert that ends with no channel is recorded as `no_channels`, as today, and the form says when a project has none.
- Narrowing a channel is a weakening change (plan 0018): step-up, announced first. A channel whose projects are all deleted receives everything rather than nothing.

## D. GitLab, Gitea/Forgejo and Bitbucket

- **`webhooks.provider`** (default `generic`: every existing webhook is unchanged) picks **one** verifier; the headers of the others are ignored (Gitea also sends GitHub's and Gogs's). `webhooks.create`, which also rotates, takes `provider`; changing it makes a new secret, since GitLab sends its secret in plain text.

  | Provider | Proof | Delivery id |
  |---|---|---|
  | `gitea` | `X-Gitea-Signature`: hex HMAC-SHA256 of the body | `X-Gitea-Delivery` |
  | `gitlab` | `X-Gitlab-Token`, compared in constant time | `Idempotency-Key`, else `webhook-id`; never `X-Gitlab-Event-UUID` |
  | `bitbucket` | `X-Hub-Signature`, only `sha256=` | `X-Request-UUID` |

- **Replay:** these signatures do not cover the id, so the hash of the body is remembered for 72 hours as well as the id (two rows a delivery; these hooks get a quota of 4,000 rows, so about 2,000 deliveries as today). A verified repeat answers 202 with nothing started (GitLab switches a hook off after repeated failures) and does not count as a bad attempt.
- **The payload's repository must be the source's** (host and path), so an organisation's hook or a fork's push starts nothing. Only a push to the source's branch builds. Another branch, a tag, a deleted branch and other events answer 202.
- **`[skip ci]`, `[ci skip]`, `[no ci]`, `[skip deploy]`** in the head commit's message: nothing is built, for GitHub's app deliveries too.
- **Commit statuses** use a **token of their own** (`status_credential_id`, attached by `services.set_git_source`, which is Sensitive): they need write access, and a Dockerfile can read the fetch token (G18). It never goes into `build.Request`. The credential's host must be the repository's. `builds` freezes provider, host and repository, so an edited source cannot redirect a status; when a status is sent, the credential's host must equal `builds.status_host`, else none is sent. Changing the repository clears the status provider and token unless the same call sets them. `git_tokens.delete` and the usage count of `git_tokens.list` count status tokens too. The client is its own, on `netpolicy`, and **follows no redirect**. The one other address is the fixed pair `bitbucket.org` → `api.bitbucket.org`. The link in a status is the panel's address when a panel domain is set; Bitbucket requires one, so without it no status is sent there and the form says so.
- `DeployDone`, `jobs/build.go` and `sendStatus` learn the provider; GitHub's own path does not change.

## E. Config files

- **`services.files_get`** (paths, sizes, modes, which are secret; content of plain files; write scope) and **`services.files_set`** `{service, base_version, files: [{path, content, mode, secret, keep}]}` (admin, `bindGate`, the complete list, 409 on another base version). `content` is always `sd:"secret"` in the input, so it is never in the audit log. `keep` keeps a stored content and **requires `secret: true`**: it can never turn a secret file into a readable one. `services.file_reveal` (Sensitive) shows one secret file.
- **Limits:** 20 files, 32 KiB each, 48 KiB in all, UTF-8 text without NUL; mode 0400, 0440, 0444, 0600, 0640 or 0644 (default 0444); an absolute, clean path of at most 255 characters, not under `/proc`, `/sys`, `/dev`, not Docker's own files in `/etc` (`hosts`, `hostname`, `resolv.conf`), not `/etc/passwd`, `/etc/shadow` or `/.dockerenv`, and neither inside nor above a mount of the service.
- **Stored** as immutable, encrypted versions exactly like variables (`env.go`): pruned like `pruneEnvVersions`; the snapshot freezes `file_version_id` (`hasV2Fields`, `frozen.equal` and the keep logic learn it); a rollback restores the files, follows the same rule for write tokens as variables do, and is refused when that file version is gone; a service with `files_lost` cannot deploy until its files are set again; `admin reset --forget-app-secrets` and its report cover the table.
- **How they get in:** a new op `files_put` (capability `files/1`), one file per call, its content as **base64** (at most 43.7 KiB), because an op's whole request line is at most 64 KiB and JSON writes `<`, `>` and `&` as six bytes. In the agent, before anything is started:
  1. only this installation's own container, in state `created`, never started;
  2. the path is validated again;
  3. every parent directory is looked at with `HEAD /containers/{id}/archive`; **a symlink anywhere in the path is refused** (it could lead into a mount), and the error names the link and where it leads, so the user knows which path to use, as is a target that is one or is a directory;
  4. missing parents are made as root, 0755; an existing directory gets no tar entry, so its owner and mode stay;
  5. the file is owned by the image's user when that is numeric, else by root; a secret file that a named user could not read is refused with that explanation.
  Any failure removes the container and fails the deploy: the app never runs without its files. The content is hidden from `%v` and logs, like `BackupArgs`.
- **Tasks get them too.** `task_start` creates and starts in one op, so its args carry the files, split off into `task_create` + `files_put` + `task_begin` when there are any; an agent without `files/1` refuses with `server_agent_old`.
- **Redaction:** the log redactor and the support bundle's scan learn secret files: each line of 8 characters or more (never the whole content as one value: `taskOutput` drops as much as the longest secret from the start of a cut output, so a whole 32 KiB file would blank it), of the snapshot's, the current and the live version. A line longer than 1 KiB is registered in pieces of 1 KiB.

## F. Promote and clone

- **`services.promote`** `{from, to}`: a deploy of `to` with the image `from` runs now (image id pinned, as a rollback does), with `to`'s own variables, files, limits and domains. Same server, no databases, both existing services. The transaction reads `from`'s live image id again and runs `bindGate`. **An image of another repository needs admin scope and `ack_other_image`**, like changing the image reference; every built image counts as another repository. A repository change turns `to`'s automatic updates off. `to`'s image reference changes only for a pullable image; for a built one it stays, and the answer says that the next plain deploy uses `to`'s own source again.
- **`projects.clone`** `{from, to, secrets: "copy"|"names"}` (Sensitive, admin; so never with an API token): a new project with the same services: source (**automatic deploys off**), command, health check, limits, deploy commands, files, redirects, plain variables, volume definitions (**empty volumes, never the data**), jobs (**switched off**). **Bind mounts are not cloned**: they would write to the original's host paths; they are listed. Also left out: domains, public ports, logins, webhooks, status tokens, histories, backup schedules, automatic updates. `names` leaves out secret variables and secret files and lists them; `copy` seals them again for the new service. Databases are made anew with **new** passwords; a variable that holds the old password is listed, never copied with it. Nothing is deployed. One transaction: a clone exists completely or not at all.
- Built after E, since both touch the snapshot and rollback code.

## G. Restore tests

- `backups.schedule_set` gets `restore_test_days` (0 off, 1 to 90; left out: unchanged). When a scheduled backup has been verified and the last test, passed or failed, is older than that, a test of **that backup** is queued. **`backups.test_restore`** `{service, backup?}` queues one by hand.
- **It is its own job.** Two actions, as backups have: `jobs.run_restore_test` (JobOnly) for a test asked for by hand, and a ConsoleOnly one with a System reason for a scheduled one. Its lock key is new, `restore_test` (`NewJob.validate` and the store's list learn it), one at a time on the installation: it never holds the service's lock, never mutes the service's alerts, and its failure is `restore_test_failed`, not `backup_failed`.
- **The container:** a new op `restore_test_start` (capability `restore_test/1`) with its own label `serverdock.restore_test=<id>` and **none of the service labels**, so nothing can take it for the live database; its own create check: network mode `none`, no mounts except the anonymous volumes of the image, no ports, a memory limit, restart `no`, the image id of the database, a fresh random password (never the live one). `restore_test_load` streams the dump in, `restore_test_check` counts, `restore_test_end` removes with `v=1`; each accepts only that label.
- **What passes:** the restore command ends well and the content can be read back: tables counted and a row of each read (Postgres, MySQL), `DBSIZE` for Redis. Query output and stderr are thrown away; what is recorded is counts and ServerDock's own words, since a restore error can quote rows.
- **Refused and recorded as failed, with the reason,** when the disk has less free space than 3 times the dump's raw size, or the memory check fails. At most 30 minutes.
- **Leftovers** are found by the label, not by a stored id: after a start of ServerDock and before each test. An interrupted test did not run: "ServerDock stopped while it was running".
- The page of the database and `backups.list` say "Restore tested 3 days ago: 42 tables", "never tested", or the failure.

## Interfaces fixed for the parallel work

- `taskSpec.Kind` gets `TaskRun = "run"`; `insertTask` writes `command_json` for it. E adds `CreateInput.Files []FileMount`.
- New alert kinds: `restore_test_failed`. New capabilities: `files/1`, `restore_test/1`.
- `docs/api/openapi.json`, `web/src/lib/api-types.ts` and `web/scripts/size-limits.mjs` are regenerated once, at the merge.

## Budgets

- **Idle:** no new timer, poller or idle goroutine; nothing in the first load.
- **Binary:** 23,252,853 B before the work, ceiling 23,500,000 (ADR 0034). Expected about +170 KB. That leaves under 100 KB, which ADR 0034 asks to be justified in writing: hub features, no new module. If the total passes the ceiling, it is put to the maintainer; this plan does not raise it.
- **Panel JS:** 351.8 KB of 355.5. The screens are estimated at +9 KB. **Going over needs the maintainer's written approval before the push** (ADR 0035). Without it the screens are cut in this order until it fits: clone, promote, files, change requests' details; the features stay in the API and, where a token may call them, in the CLI.

## What changed while it was built

- **Restore tests:** the disk check asks for 8 times the dump's raw size for Postgres and 3 times for the others, plus 1 GiB, and the agent stops a test below 1 GiB. 256 MB of memory stay free beside the test. A test that could not start or was cut off is `not_run`, not failed; it does not use up the interval; the same holds when the storage does not answer, the disk fills or the test's container runs out of memory. A storage key that may not read is failed: a real restore would be refused too. A test that reaches its 30 minutes is failed, because a backup that hangs is a finding. So is one whose connection to the storage breaks in the middle of the stream: it cannot be told from a damaged backup. `backups.schedule_set` refuses tests that can never fit in this server's memory. A queued test starts last, and a restore or a build stops a running one (systems review). `restore_test/1` was dropped: the ops are local-only.
- **Config files of a stop-first app** are written before the old version stops (systems review). An image with a named user and a mode without world-read is refused for every file, not only secret ones.
- **Secrets and gates:** the ntfy topic is sealed like a token. The gate for a command also looks at the live version's bind mounts, not only the saved ones.
- **Promote** says that the target's image reference changed, because a moving tag can mean something else at the next deploy.
- **Clone** also leaves out commands, jobs, redirects and health paths that hold an old database password, and swaps the password in variables and files, with a note, instead of only listing them (security review).
- **Change requests** cannot carry line breaks in one-line settings; the texts of a client are quoted (security review).
- **A delivery whose build could not be queued** is forgotten, so it can be sent again.
- **The binary** is built with the tags of Caddy's own releases, which leaves out unused database drivers, so the ceiling holds. **The panel's JS ceiling** is 500 KB, set by the maintainer (ADR 0036).

## Security notes

`security` reviews the diff of every track; `accessibility` the screens; `systems` E's snapshot change, A's adoption and the migration; `footprint` the numbers.

- New secrets at rest (`service_file_versions`) join `secretbox.AppColumns()`: re-key, the start check and the reset cover them.
- Nothing here lets a token, a webhook or an MCP client do more than before; B adds a way to *ask*, D's webhooks can only start a build of the source's own branch.

## Tests

Each track: unit tests for its rules and every refusal named above, the policy rows of `rest_test.go`, and for A, E, F, G an integration test against a real Docker (for E: a symlinked parent that leads into a bind mount). One Playwright spec per screen on all layouts, with axe. By hand in a browser before the push: every new screen against a real server with Docker, desktop and phone. A real GitLab, Forgejo or Bitbucket delivery is **not** tested here; the fixtures follow their documents, and the guide says so.

## Steps

1. Migration and this plan. 2. A, B, C, D, E and G side by side, then F. 3. Merge; regenerate the shared files once. 4. Measure size and footprint; record them here. 5. Reviews and fixes. 6. Guides (`docs/guides/cli.md`, `mcp.md`), `security.md`, `features.md`, `roadmap.md`, changelog, ADR 0036. 7. One push.
