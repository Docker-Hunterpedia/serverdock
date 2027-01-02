# Plan 0074 — Deploy lock for a service (Phase 3B: B13)

**Status:** systems review worked in on 2027-01-02 ([last section](#changes-of-the-systems-review-2027-01-02), which wins over older text); security review worked in the same day. **APPROVED.** Built in v0.4.0. **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), B13. **Builds on:** [plan 0052](0052-stop-and-start.md) (merged), plans 0021, 0038, 0044, 0046. **Touches:** [0066](0066-missed-pushes.md) part 2 and [0070](0070-deploy-on-a-tag-and-branch-previews.md).

The maintainer: *"Deploy lock per service, with a reason and who set it. While it is on, pushes, webhooks, image updates and deploys by hand are refused or held with that reason. Restart, stop, and a rollback by an administrator still work. Show it on the service page and in MCP."*

## Goal

A person locks a service, for example before a holiday. Until it is lifted, no new version goes live, whoever asks, and everybody who tries is told why.

## Out of scope

- A lock for a whole project, a time when it ends by itself, repeating windows ("never on Friday"). A lock in `serverdock.toml`: whoever can push could then lift it.
- Blocking other changes. Settings can be saved and wait for the next deploy, as today. Domains, maintenance, scheduled jobs, one-off commands, backups and Delete are as today; the question before Delete names the lock.
- A second person's approval (Phase 4).

## What exists

| What | Where | What matters here |
|---|---|---|
| Rows are made in four functions only | `internal/jobs`: `enqueueDeployTx`, `enqueueBuildTx`, `EnqueueDataDeployTx`, `EnqueueAutoUpdateDeployTx` | Each runs in the queuing write transaction. This is the one place for the check |
| A build queues its deploy as it ends | `deploy/buildrun.go` `queueBuilt` | Goes through `enqueueDeployTx`, so a lock set during the build is seen |
| Rules of a Stop | `deploy/stopped.go`, `jobs/stop.go` | The model for who may lift, and for cancelling queued work in the same transaction |
| A push that started nothing | `deploy/refusedpush.go`, `services.refused_push_*` | Keeps the newest one and shows it on the page |
| Refusals to a Git host | `api/hooks.go` `webhookErrorText` | Sends the text of a `UserError` to the host as it is |

## Design

**D1. The rule.** While a service is locked, nothing may queue a build or a deploy for it. One exception: a **rollback by an administrator** (`Actor.Admin()`: a signed-in administrator, or an administrator's token with admin scope). Work that starts or stops what is already live is not touched.

**D2. Refused, not held.** Nothing waits in a queue. A held deploy would run days later, with nobody looking, on settings that have changed since. What is kept is a note: the **newest** refused push.

| Way in | While locked | When the lock goes |
|---|---|---|
| Push (GitHub App, GitLab, Gitea, Bitbucket), generic webhook, CI image hook | Refused; the newest is noted on the page | **Nothing by itself.** The page offers Deploy |
| Tag push (0070), missed push after a restart (0066) | The same. Both count it as judged (D8) | The same |
| Automatic image update | Skipped with "the service is locked"; the policy stays on and does not count a failure | The policy goes on in its next window. The question before lifting says so |
| Deploy, build or redeploy by hand; upload (`serverdock up`); API token | Refused with the reason | Nothing |
| Rollback by an administrator | **Works.** The lock stays on | — |
| Rollback by a member, or by a token without admin scope | Refused: "Only an administrator can roll back a locked service." | Nothing |
| Approved change request from an AI client | Runs as the person who approves, so by the rows above. Asking for one is refused at once, except for a rollback | Nothing |
| Promote **to** it | Refused. Promote **from** it, compare and copy work: they only read | Nothing |
| Compose file, template update, closing a template's sign-up, pooler | Settings are saved, this service is left alone and named in the result. A sign-up is not reported closed | A person deploys |
| Restart, Stop, Start | **Work** | — |
| Start when the containers are gone | Refused: "Its containers are gone, so Start would have to deploy. Lift the lock first." A redeploy would also apply saved changes | Nothing |
| Move to another server, and Go back after one | Refused: both deploy. A lock cannot be set while a move is under way | Nothing |
| Restore of a database or a volume **in place** | Works: the version stays the same | — |
| Switch to other data, database upgrade and its undo | Refused: they are deploys | Nothing |
| Restore of ServerDock | The lock comes back as it was in the backup | — |
| Previews | Not affected: a preview has services of its own. A preview's service cannot be locked | — |

**D3. One check.** `jobs.RefuseLocked(ctx, tx, service, kind, byAdmin)` in a new file `internal/jobs/deploylock.go`. The four functions above call it right after the check for a pending delete, before anything is written. `NewDeploy` gets `ByAdmin`, set from the actor in `queueFrom`. Left out it is false, so a forgotten caller is refused, not let through. No way in has a check of its own; the page may disable a button, but the transaction decides.

- Two more calls are needed because the row made there belongs to **another** service: the start of a move (the old app) and Go back (the new app).
- A test reads the source: every `INSERT INTO deploys` and `INSERT INTO builds` stands in a function that calls the check.
- SQLite has one writer, so a push and a lock at the same moment have a clear order. A service that is both stopped and locked is told first that it is stopped, as today.

**D4. What is queued or running when the lock is set.** In the same transaction:

| Found | What happens |
|---|---|
| Queued build or deploy, also one that waits for a retry | Cancelled: "the service was locked" |
| Queued rollback | Stays: it was allowed when it was queued |
| Running build | Goes on. Its deploy is refused as it is queued. The image is kept: "Built, not deployed: the service was locked." |
| Running deploy | **Finishes.** The question says so and offers its page, where it can be cancelled |
| Data deploy, move, adoption | The lock is refused: "wait until it has ended" |

So after the lock is written, no queued work is left that would need a second check when it starts.

**D5. Who may set and lift it**

| Who | Set | Lift, or change the reason |
|---|---|---|
| Administrator, signed in | Yes; also over a member's lock, which then becomes the administrator's | Yes, always |
| Member, signed in | Yes | Only a member's lock. Else: "An administrator locked this service; ask one to lift it." |
| API token, `serverdock app`, CI | No | **No.** A token that may deploy could lift the lock for its own deploy |
| MCP, change requests | No, and cannot be asked for | No |

Both actions are `SessionOnly`. Lifting needs no 2FA code: it starts nothing.

**D6. The reason is untrusted text.** It is required, one line, 1 to 200 characters. Control and direction-changing characters are refused at saving (`agent.CleanText` must leave it unchanged). It is stored as plain text; the field says: "Everybody who can see this app reads this, and so do AI clients you connected. No passwords."

| Place | What it gets |
|---|---|
| Page, `services.get`, `services.list` | The reason, as text only: escaped, never a link or Markdown |
| Refusal to a person or an API token | A fixed sentence with the reason in quotes, code `service_locked` |
| Answer to a Git host or CI hook, commit status, job error, deploy row, alerts, "Ask your AI" | **Only** "the service is locked", without the reason |
| MCP | A field `lock.reason` in the result of a read tool, which is already marked as untrusted data. **Never** in an error text, a tool description or a sentence of ours: there it could be read as ServerDock's own instruction. A refused `propose_change` says "the service is locked; see lock in services_get" |
| Activity log | As an argument of the action, cleaned as all are |

So the error is a type, `jobs.LockedError`, whose `Error()` is the fixed text without the reason. Only the answer to a signed-in person or a token adds it. A path that forgets this says too little, not too much.

**D7. Words**

- **Service page,** a banner under the header with a lock icon: "**Locked** since 23 December by Anna: 'No deploys before the fair'. New versions are refused. Restart, Stop and Start work." With **Lift the lock**, or for a member the sentence of D5.
- Deploy, Redeploy and Build stay visible, unavailable (`aria-disabled`, still reachable with the keyboard), with the reason read with them. Roll back works for an administrator; its question says: "This service is locked. Your rollback goes live, and the lock stays on."
- **Settings › Deploys:** "Lock deploys…" opens a dialog with one field and the list of what is running or will be cancelled (D4). The same entry is in the service's menu.
- **Refused push:** "A push of `a1b2c3d` arrived on 28 December and was not deployed: the service is locked."
- **Lifting:** "Nothing is deployed now. New versions can go live again. The push of `a1b2c3d` was not deployed; use Deploy for the newest commit." If automatic updates are on: "Automatic updates go on in their next window."
- **Services list and project cards:** a lock icon with the word "Locked".
- **CLI:** exit 1 and "shop/web is locked by Anna since 23 December: 'No deploys before the fair'. Lift it in the dashboard." The text is cleaned for the terminal as other server text is.

**D8. Changes to other plans.** 0066, E2 and E3: "locked" stands beside held, moved and stopped, so a commit refused then is judged and not caught up later. 0066, part 1: its line is shown, with Deploy unavailable. 0070, A4 and A8: a tag refused by a lock is written to `seen_tag`, or the next start would deploy it. Whichever plan is built second makes the change.

## Data model and actions

One migration, next free number, added columns on `services`: `locked_at`, `lock_reason` (length check), `locked_by` (user id), `locked_by_admin`, `refused_push_locked` (0 or 1, because `refused_push_reason` has a fixed list). Empty after the upgrade. A copy of a service has no lock; `copycolumns_test.go` forces that decision. `NoteRefusedPush` names the first that fits: held, stopped, locked, moved.

| Action | Risk, scope | Who |
|---|---|---|
| `services.lock_deploys` {service, reason} | mutate, write, session only | administrators, members |
| `services.unlock_deploys` {service} | mutate, write, session only | by D5, asked again in the transaction |
| `services.get`, `services.list`: `lock` {at, by, by_admin, reason} | read | as today, MCP too |

Both new actions join `member.go`, `member.golden`, `previewRules` (refused) and the adoption guard. The name in `by` follows the rule the deploy list uses for names. No agent change: an older agent is not concerned.

**Going back to an older version:** it refuses the new database. After restoring the backup from before the update there is no lock, and pushes deploy again. The guide and the release notes say so.

## Security notes

| Threat | Answer |
|---|---|
| A way in that nobody thought of goes past the lock | D3: one place, and the test on the source |
| A deploy token or a push lifts the lock | D5: signed-in people only |
| The reason holds an instruction for an AI client, or markup | D6 |
| The reason leaks to a Git host or a notification | D6: the default error has no reason |
| A member keeps an administrator from working | An administrator always lifts, and can roll back without lifting |
| Somebody locks and then a needed security fix waits | Shown on every page of the service. No reminder: out of scope |

A lock is a guard against mistakes. It does not stop an administrator who wants to deploy, or anybody with access to Docker.

## Footprint

Idle memory and CPU: **0**; no timer, no goroutine. One read of one row by its key in each queuing transaction. Program about +8 KB gzip, panel JavaScript about +1.5 KB: estimates, measured in K4. No new dependency.

## Steps

| Step | Content | Proof |
|---|---|---|
| **K1** (M) | Migration, `RefuseLocked` in the four functions, `LockedError`, `ByAdmin`; move and Go back | The source test. A test for each function with the lock set by hand. A forgotten `ByAdmin` is refused |
| **K2** (M) | The two actions, D4 in one transaction, D5 | Each row of D4 and D5. A push and a lock at once, 100 times, both orders. An administrator's lock against a member, also by a second request that was open |
| **K3** (M) | Every row of D2: refused push, automatic update, Compose, template, pooler, Start without containers, change requests, MCP texts | One test per row. A marker as reason appears in no hook answer, job error, deploy row, alert, MCP error or commit status |
| **K4** (M) | Page, dialogs, list, CLI, demo data, guide with pictures, website data, Guide link, release notes, sizes | Browser and axe tests at 390 px and with the keyboard, as administrator and as member; the website builds |

One implementer session each, in this order. K1 to K3 are merged together with K4: a lock that nobody can see is not finished. Tests besides these:

- **Unit:** the tables above; reasons with 200 and 201 characters, line breaks, direction marks, `<script>`, a Markdown link.
- **Real Docker:** lock during a build: image kept, old version serves. Lock during a deploy: it finishes. Rollback by an administrator while locked, then a push: refused. Restart, Stop, Start, reboot: the lock stays. Upgrade from v0.3, and a restored state with a lock. **By hand:** no memory check on a 1 GB VPS is needed; one push from a real Git host, to read what the host shows.

## Guide and reviews

New `docs/guides/deploy-lock.md` with its entry in `site/src/data/guides.ts` and a picture: when to use it, the table of what works, who may lift it, what happens after. A Guide link in the banner and the dialog. Additions in `stop-and-start.md`, `mcp.md`, `people.md`, `cli.md` and `git-providers.md`.

**Reviews required:** `reviewer` (plan and diffs), `systems` (D3, D4, D8), `security` (D5, D6), `accessibility` (K4), `footprint` (with the release).

**Risks:** Go back after a move is refused while locked, also in an emergency: an administrator lifts the lock first. People may expect the refused push to go live after lifting: the question says first that nothing is deployed.

**Question for the maintainer:** **May members lock, and lift what a member locked?** Recommended, and planned: yes, as with Stop. The other choice is administrators only; it is one line in `member.go` and one in the guide.

## Changes of the systems review (2027-01-02)

**This section wins over the text above.** Decided by the maintainer on 2027-01-02: members may lock, and lift what a member locked; only administrators lift an administrator's lock.

1. **D5.** `lock_deploys` by a member on a service an administrator locked is refused, checked in the write transaction; nothing of the lock changes. So a member can never turn an administrator's lock into their own. The model is `jobs/stop.go`.
2. **D3.** `jobs.LockedError` also satisfies `errors.As` for `*actions.UserError` with the fixed text, so hooks, `queueBuilt` and `queueFrom` need no case of their own. `deploy/autoupdate_run.go` maps it to `errAutoUpdateSkip`, or an update would count a failure.
3. **D4, running build.** Its deploy is refused as it is queued. The build ends failed: "the image was built but its deploy could not be queued: the service is locked". A later Deploy builds again. No image is kept for reuse.
4. **D4, running deploy.** A retry of a deploy that was running when the lock was set is part of that deploy and runs. All other queued work is cancelled.
5. **Refused push.** `refused_push_locked` is set and cleared in `deploy/refusedpush.go` (the `CASE` and the `WHERE`, which matches only held, stopped and moved today), in `clearRefusedPush` and in both statements of `deploy/moverun.go`; it is read in `services.go`; `copycolumns_test.go` names it. `refused_push_reason` stays NULL for a lock.
6. **Compose, template update, sign-up, pooler.** They leave a service alone before they queue, through `deploy.IsStopped`. It becomes `KeptBack(ref)`, which answers stopped or locked, and these four use it. The check in the transaction still decides.
7. **Migration.** After `0043`; the number is taken at the merge.
8. **Cut:** refusing a change request when it is asked for (the approval already refuses). The dialog has one fixed sentence instead of a list; the result of `lock_deploys` says what was cancelled and what still runs.
9. **`serverdock up`** is refused before the folder is received, and again when it is queued.

### Security review (2027-01-02, approved with these)

1. **D6.** `LockedError.Error()` and its `UserError` message never hold the reason or the name. Only the REST error writer (`api/rest.go`) adds them, by `errors.As` on `*jobs.LockedError`. No code chooses by the kind of actor. MCP, hooks, jobs and the log use `Error()`.
2. **D6.** The length is at most 200 characters, and `CleanText(reason, 800)` returns it unchanged: that function counts bytes, and an Arabic reason needs more of them.
3. **D7.** The command line leaves out the reason and the name when `CI` is set: a job's log may be public.

Tests must also prove: a marker used as the reason is absent from every MCP error, also for a token with write scope, and from hook answers, job errors, deploy rows, alerts and commit statuses; a token, an admin-scope token and an OAuth client cannot set, change or lift a lock; a member cannot lock again or lift when an administrator locked between the page load and the click; a member's rollback and a forgotten `ByAdmin` are refused.
