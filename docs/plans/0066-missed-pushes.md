# Plan 0066 — Missed pushes: show them, later catch up (Phase 3A: A16, and v0.4.0)

**Status:** Part 1 approved by security and systems (v0.3.0; the changes of their second look are worked in). Part 2 (v0.4.0): systems looked again on 2027-01-02 and its changes are in the [last section](#part-2-changes-of-the-systems-review-2027-01-02), which wins over older text; security looked again the same day ([its changes](#part-2-security-review-2027-01-02)). **APPROVED.** **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), A16. **Builds on:** plans 0007, 0038 D, 0045, 0046, [0052](0052-stop-and-start.md), [0054](0054-restore-serverdock-and-update-button.md).

The maintainer decided: *in v0.3.0, after a start, show "a newer commit is there" with a Deploy button and deploy nothing by itself. Check the repository's fixed id wherever it can be read, and say so when it cannot. Automatic catching up moves to v0.4.0.*

## What exists

**There is no catch-up.** Checked in the code:

| What | Where | What matters here |
|---|---|---|
| GitHub push | `sources/github/github.go` `Push` | One `builds.start` per app of the repository and branch, but **at most 20** (`LIMIT 20`), silently |
| Other pushes | `sources/webhook/providers.go` `provider` | One webhook per app. `last_used_at` is set before event, repository and branch are looked at, so it proves nothing |
| Start of a build | `deploy/builds.go` `start`, `jobs/build.go` | Replaces queued builds and stops a running one. A build by hand has no commit until BuildKit ends. A member may not name a commit |
| Down or updating | `api/middleware.go` | No answer, or 503. GitHub does not send again by itself ([documentation](https://docs.github.com/en/webhooks/using-webhooks/handling-failed-webhook-deliveries)) |
| Previews at a start | `previews/hooks.go` `Boot` | Repeats cut steps; never asks the host |
| A check after a restart | `jobs/restartcheck.go` | The model: one row, moved at each start |

Path filters, triggers on tags, SSH addresses and deploy keys do not exist. A Compose file cannot build from Git, so it has no branch to watch. An app with `serverdock.toml` is an ordinary Git app.

---

# Part 1 — v0.3.0: show it

## Goal

After a start, a person sees which apps have a commit on their branch that this ServerDock has no build of, and deploys the branch with one button. ServerDock starts nothing by itself.

**Not in Part 1:** any build without a person; previews (D6); the `[skip ci]` message; a second round; a "check now" button; missed calls of generic webhooks and CI hooks, which nobody can know of.

## Design

### D1. Which apps are asked about

The table is applied when the hosts are asked **and** when the page is read: switching automatic builds off hides the line at once.

| App | Asked |
|---|---|
| Automatic builds on, of the GitHub App or with a webhook of GitLab, Gitea or Bitbucket, and live | Yes |
| **Automatic builds off** | No, and nothing is shown: its person deploys when they want |
| No webhook, or a generic one | No |
| Never live; a preview's; the old side of a move | No |
| **Stopped** (plan 0052), or held by a restore | Yes. What Deploy does there is as today (D4) |

This table is about the commit line and about who is asked. A warning about the repository (D3) is shown whatever these settings say, because a build can still be started.

### D2. When and how

- A system job `missed_pushes`, queued after the trial of an update or restore has passed. **Each start** sets the one queued row to now + 2 minutes + 0 to 60 seconds at random, or inserts it, in one transaction and **before** `sched.Run`, or an overdue row would be picked first. A crash loop so runs no check. One round; then nothing until the next start.
- **Bounds:** one repository after the other, one second apart, 10 seconds a request, 4 minutes in all (an install has at most 100 services). What was not reached is asked first, then the longest not asked. Each result is written when it is known, and only if repository and branch are still the same.
- It is a long kind: a running build or backup can delay it by hours. That does no harm.

**The question** is the Git protocol, version 2, over HTTPS, with the credential the build uses: `ls-refs` with one `ref-prefix` per branch. 20 apps of one repository and credential are one question. Only exact names count; without the end mark it is no answer. The systems review ran this against one public repository each of GitHub, GitLab, Gitea and Bitbucket, and it worked.

**Rules for every request:**
- No redirect is followed (`http.ErrUseLastResponse`), GitHub's included: `netpolicy.HTTPClient` follows up to three. Public addresses only. The address is `Repo.FetchURL()` with `.git` added when missing; if a host refuses that form, the saved one is tried once. What a redirect **means** is in D3.
- The token's host is compared with the address again before each request. The one fixed exception is `bitbucket.org` with its API at `api.bitbucket.org`, as in `commitstatus`. A lost, unreadable or refused token never falls back to asking without one.
- **A dead host:** the first timeout or connection error, a 429, or a 403 with a wait time ends the asking of that host for the run. The others are asked. A 401, 403 or 404 is about one repository.
- At most 1 MiB after unpacking, headers and refs together; only 40 lowercase hex; `ERR` and progress lines are dropped unread. Every error becomes one of our codes before it reaches a row or a log.

### D3. The repository's fixed id

A name is no proof: after a renamed account or an expired domain, a stranger can hold it. So `git_sources.repo_id` keeps the host's own id: `repository.id` (GitHub, Gitea), `project.id` (GitLab), `repository.uuid` (Bitbucket). It is learned **only from a verified push of this repository**, and written only when it changes and the app still has the address the delivery was compared with. It is cleared when the address is changed, and not copied to a copied app.

The check asks for it when there is a new commit or a warning stands: for GitHub, the repository list in the App token's answer if it is there (*P1 proves it*), else one GET; for the others one GET at the host's API, with the app's status token if it has one, else without a token. Id **and** path must match.

| Outcome | What the page says | Button at the line |
|---|---|---|
| Same id | Nothing more | Yes |
| No id known yet (no push since the update to v0.3.0) | "ServerDock could not check that this is still the same repository: it learns that with the next push. Look at the commit at your Git host first." | Yes |
| The host did not show the id (a private repository, a token that may only fetch) | The same, with "your Git host did not say" | Yes |
| **Another id or path**, or the id question is answered with a redirect | Warning: "The repository at this address is not the one that pushed before. Its name may belong to somebody else now. Check the source on the Builds tab before you deploy." | **No**, and no commit, on the page and in `services.get` |
| **`ls-refs` of the address with `.git` is answered with a redirect** and the saved address does not answer either (where a redirect goes is not looked at) | Warning: "The repository has moved. Check the source on the Builds tab before you deploy." It is not "no answer" | **No**, as above |

**The warning is kept apart from the commit line** (`repo_warning`, `repo_warning_at`). It survives a restart, a build, and a later "no answer", "did not say" or "not reached": a stranger's host could else clear it by staying silent. It goes only when the repository's address is changed, a verified push of this repository arrives, or a later check finds the right id.

**The question of both Deploy buttons**, the one at the line and the ordinary one, shows the warning or the sentence for "not known" and "did not say", with date and time of the check. It is read when the question opens. It is display only: nobody asks the host again.

**What stays:** the id is as old as the check, so a name taken over after it is not noticed until the next start. That is so for every Deploy today. Whoever takes over a self-hosted server can answer any id. The guide says both.

### D4. What a person sees

Kept is only the result of the last check; each result replaces the whole earlier one, so "no answer" also empties the commit. **Whether the line is shown is worked out when the page is read.** All of these must hold:

- the check is **from this start** of ServerDock: an old answer in a restored database, a snapshot or before a restart is never shown;
- the commit is not what is live, and no build of it exists;
- no Git build of the app is queued or running, and none was queued after the check. A build by hand has no commit until it ends;
- D1 still holds.

So the first start needs no rule: nothing has to be known from before. A failed build of that commit has its own line already. When a refused push of the same commit is shown, only that line is.

- **Builds page and the service's header:** "There is a newer commit on `main`: `a1b2c3d`. It was not built here. Checked 30 December, 10:02." with **Deploy**. The small print says "Not built can also mean that the commit asks for no build, or that the branch was moved back": ServerDock did not look.
- **The question before the deploy** always names both: what runs now, and what will run.

| What runs now | Added to the question |
|---|---|
| A rollback | "The version that runs now was rolled back to: commit `…`. Deploying replaces it." |
| An image, a promoted version, a sent folder | "The version that runs was not built from this branch. Deploying replaces it." |
| A commit | Its short id. One that a person chose cannot be told from an ordinary one in Part 1, so the id is what helps |
| Nothing: the service is **stopped** | Plan 0052's words: this also starts it. Who may do so is plan 0052's rule |
| Held by a restore, or part of a move | Deploy is refused with today's words |

- **Could not be asked:** "ServerDock could not ask github.example about new commits (no answer)." Other codes: the token was refused, the branch is not there (only after a complete answer), not reached in this run.
- **Overview, administrators only,** counted by the same rules: "2 apps have a newer commit. 1 app could not be checked." It can be closed with today's notices; the key holds the run, so the next start can show it again. No names, no address, and the run's activity entry has only numbers. No alert.

### D5. The Deploy button

The button is the ordinary Deploy: it calls today's `builds.start` **without a commit**. The question says: "This builds the newest commit of `main`: `a1b2c3d`, or a newer one if there is one." So the text never promises a commit that the branch has left behind, and nobody gets a right they do not have beside it: members, tokens, holds, moves and stopped services are as today. No new action.

### D6. Previews: Part 2

A missed push could be read cheaply, but there would be nothing to press: Rebuild builds the old commit, and a missed close needs the host's API and an identity check of its own. So `previews.md` keeps saying what is lost and how to send it again.

### D7. More than 20 apps of one repository

The limit stays at 20 in v0.3.0. New is that it is said: the answer to GitHub and the server's log say how many apps were left out, and after the next start D4 shows them. Building up to 100 changes the webhook handler's time and moves to Part 2.

### D8. Data model and actions

**Migration, next free number:** `git_sources`: `repo_id`, `check_at`, `check_commit`, `check_result` (fixed codes, the id's outcome included), `repo_warning`, `repo_warning_at`. Added columns only, empty after the upgrade. Changing repository or branch clears the `check_` columns; the warning follows D3. A restore needs no change: answers from before this start are not shown.

`missed_pushes.run` is a system action declared as `autoupdate.run` is, with a written reason and a row in `docs/security-unattended.md` (`JobOnly` with a system reason makes `actions.Register` panic). `services.get` gives the facts of the line and the warning. No action for people is added or changed.

## Threats and failures

| What | Answer |
|---|---|
| A stranger holds the repository's name | D3: the warning stands until a push, a new address or the right id. Without a known id a person decides, and is told so |
| The token goes elsewhere, or a hostile answer | Rules of D2, fuzz tests |
| Deploy, and then an old delivery is sent again: the older commit goes live | As today. The guide says: use Deploy **or** send the deliveries again, not both |
| Killed in the run | What was judged is written; the next start asks again |
| An old snapshot or a test copy of the server starts | It shows newer commits. It deploys nothing |

## Footprint

Idle memory and CPU: **0**: one row on the scheduler's timer, gone after the run. In the run one request at a time, about 1 MiB. Program under +25 KB gzip, panel JavaScript under +1.5 KB. No new dependency.

Measured (Part 1, against feat/phase-3a without it): program **+28 KB** gzip -9, built without the web app, about 3 KB over the figure above, accepted for v0.3.0; panel JavaScript +1.3 KB, CSS +0.1 KB.

## Steps

| Step | Content | Done when |
|---|---|---|
| **P0** (S) | D7. It holds nothing up | 20 apps: nothing is said. 23 apps: 20 build, and the answer and the log say 3 were left out |
| **P1** (M) | Package `sources/gitrefs`: newest commits, repository id, the rules of D2. Uses nothing from P2 | A local TLS server gives each case: cut, too long, other refs, a redirect of `ls-refs`, of the id question and one that only adds `.git`, SHA-256, each status, no answer; a marker in the error text and a token appear nowhere. Repository renamed, transferred, same path with another id, moved but served at the old path. A test run by hand reads the four public hosts and a private repository with a read-only token, and records which hosts show the id |
| **P2** (M) | Migration, `repo_id` from verified pushes, the job, the warning, the facts in `services.get` | One test per row of D1 and D3 and per condition of D4. A ping and a push of another repository teach no id; nor does a push during a change of the source. The warning stays after a build by hand, a restart and a silent host; a verified push, a new address and the right id each clear it. A build queued before the check, still running: no line. A restored database whose check gets no answer: no old commit. Push while down, start: shown, and **no build row**. Start, kill, start hours later: waits 2 minutes again. One dead host with 24 repositories does not stop the others |
| **P3** (S) | The line, the question of both buttons, the Overview line; guide "Pushes missed while ServerDock was down" with a picture, website data, Guide link on the Builds page; `git-providers.md` | Both buttons show the warning and the "not known" sentence. Rollback, image, stopped, held; as a member. Browser and axe tests; a member sees no Overview line; the site builds |

P0, P1 and P2 can start now; the job of P2 is finished with P1's package. The "stopped" rows need plan 0052 merged.

**Manual, 1 GB VPS:** reboot with a push meanwhile; memory before, during and after. **Only a person can test:** the real GitHub App.
**Reviews of the code:** `security` (P1, P2's id and warning), `systems` (P2), `reviewer`, `accessibility` (P3), `footprint` (P2).
**Delay of v0.3.0:** small. If P1 cannot read the id on a host, its apps say so; nothing else depends on it.

---

# Part 2 — v0.4.0: catch up by itself

**Both reviews look at this part again before any code.** It adds to Part 1; the package, the job, the id check and the page stay.

### E1. The proof that pushes deploy an app

`git_sources.push_proven_at` is set by a verified push of **this repository and branch**, also one that is skipped or refused. Without it a commit is only shown, as in Part 1. It is cleared when:

- repository, branch or the automatic-builds switch is changed, the webhook is made anew or deleted, the app is copied or moved, or ServerDock is restored (`prepareRestored`);
- a caught-up build is queued: a webhook deleted at the host then causes one surprise at most;
- ServerDock was away for more than **24 hours**, or its last sign of life is over 10 minutes in the future. That is the newest time in `metrics_10m` and of a job queued or started, read before the boot pass writes. (Changed after the security review: the audit log and the end of a job do not count, because console commands on a stopped server write them.) One update then clears every proof, so a second quick restart cannot get around it.

### E2. What "handled" means

`git_sources.seen_sha` is the newest commit ServerDock has judged. It is written when a verified push queues a build or is a duplicate (in that transaction), is skipped, or is refused as held, moved or stopped (not for "unavailable"), and by the check. How a build ended does not matter: each commit is tried once at most. A build row with the commit counts too. It is cleared with the first point of E1.

### E3. The judge

One function on facts, so that a path filter can be added; a list of changed files that a host cut short must then mean "not known". H is the branch's newest commit. The first line that fits wins.

| Case | Result |
|---|---|
| No answer, or left over | Nothing changed. Said |
| H is `seen_sha`, or a build of H exists | Nothing |
| No proof, never live, or a version chosen by hand (E4) | **Shown**, as in Part 1 |
| A build or deploy of the app is queued or running; its server is away; its data is being switched | Not judged; second round, then said |
| Id or message not readable | Shown |
| The message asks for no build | Noted |
| Stopped, held, part of a move | Refused by the checks a push meets, and noted |
| Else | **Build and deploy H** |

The message is read with `fetch` of that one commit, `deepen 1` and `filter tree:0`; exactly one plain commit object of at most 64 KiB, its hash equal to H; only its message part is searched. One second round comes 5 minutes later for the "try again" codes. Each start sets the row back to round 1. A new run starts 10 minutes after the newest finished one at the earliest: that moves the check, it never skips it.

**Queuing**, in one transaction: `seen_sha` goes from the value read before asking to H; repository, branch, switch and proof are unchanged; nothing of the app is queued or running; E4 is asked again; the proof is used up. If one fails, nothing is written.

**The call** goes through `SystemInvoker.InvokeAs` with the actor a push would have, so holds and `RefreshJobActor` stay, and the log says executor `system` and the run's id. The guard and `caught_up` are handed over inside the program and are not fields of `BuildStartIn`. Build and deploy get `low_priority`: a person and a new push go first. The label is "Caught up after a restart: no delivery was received".

### E4. Never over a version chosen by hand

The app's newest deploy that is not a "redeploy", and its newest build, must be ordinary builds of the branch. A rollback (also a failed one), an image, a promoted version, a sent folder, a named commit and a move are not; nor are rows that are gone. `builds.commit_named` may be empty: for old rows of a person that means "not known", so leave it.

It is asked again when the caught-up build starts and in the transaction where `queueBuilt` queues its deploy, as hours may pass. Automatic builds must also still be on. If not: superseded, "You chose another version meanwhile."

### E5. An older delivery that is sent again

A and B were missed, B was caught up, then somebody sends A again: today's code would put A live over B. So while `check_result` is set, the **build job** of a push asks the host once for the branch. If the branch is at another commit that has a queued, running or good build, this build ends superseded. Otherwise it builds, and `check_result` is cleared when the branch was at its own commit. No answer: it builds as today and `check_result` stays.

### E6. Previews

At most 50 open previews a run, one GET of the pull request each: the GitHub App with `pull_requests: read`, GitLab and Gitea with the status token only.

- Number, repository id and path come from the **answer** and must match the settings and `preview_settings.repo_id`, kept from verified deliveries.
- The result is an ordinary `previews.event` with the pull request's own `updated_at`, so `decide` and the approval of forks stay. A guard inside the program lets it change only a row that is still open and at the commit read before asking. It never makes a preview and never sets `hook_last_used_at`.
- Its delivery id is a hash of repository id, number, commit, state and time, with a prefix of its own.
- Only `closed` and `merged` are a close; `locked`, a 404 and unknown words are "not known". Fork: one function shared with the webhook readers; a missing repository means fork.

### E7. Steps

| Step | Content | Proof |
|---|---|---|
| **C1** (M) | `push_proven_at`, `seen_sha`, `commit_named`, `caught_up`; clearing, 24 hours, restore | One test per point of E1 and E2; away 23 and 25 hours and in the future; two quick starts after a long absence; restore, then two starts |
| **C2** (M) | Message, judge, queuing, E4 twice, E5 | Every row; a rollback while the build waits and while it runs; a build by hand is not stopped; A and B sent again in both orders, and A twice: B is live |
| **C3** (M) | Second round, low priority, page, guide and ADR; `Push` builds up to 100 apps of a repository and branch, and says how many were left out | A push missed between the rounds is found. The time for 100 apps is measured and stays under GitHub's limit for an answer |
| **C4** (M) | Previews, a merge of its own with its own migration | Missed push and close, fork, 404, `locked`, no status token, other id, closed meanwhile, real delivery after ours |

**What stays open for the reviews:** a snapshot younger than a day can deploy; a self-hosted server under a stranger's control can answer any id; plan 3B's deploys on a Git tag must fit E3. The guide says: to stop automatic deploys use the switch, do not only delete the webhook.

---

## Review changes

| Review change | Where |
|---|---|
| Sec R1 the id decides | Part 1 D3 (shown and said); Part 2 E3 (decides) |
| Sec R2 proof, R3 24 hours | E1. Not needed while nothing starts by itself |
| Sec R4, Sys 7 named commits; Sec R4, Sys 2 nobody's work is stopped | E4, E3 |
| Sec R5 redirects | D2; the rest E6 |
| Sec R6 honest log, inner fields, declaration | D8, E3 |
| Sec R7, R8 tokens, hostile answers | D2; the commit object E3 |
| Sec R9 who sees it | D4 |
| Sys 1 asked again while waiting | E4 |
| Sys 3 old delivery sent again | E5. Narrower than asked: only when the newer commit has a build that did not fail, or A would be lost |
| Sys 4 time and round of the row | D2, E3 |
| Sys 5 `.git`, dead host | D2 |
| Sys 6 honest words | D4. **Not taken over:** a build by hand writing `seen_sha`; without a proof the commit is shown either way |
| Sys 8 low priority | E3 |
| Sys 9 previews last and apart | D6, C4 |
| Sys cuts | Kept cut, but `check_commit` is back: Part 1 has no `seen_sha` to show from |
| Sys should 1 to 3 | D7 and C3; E3 and E7; D2 |
| **Second look,** Sec P1.1 redirects | D2, D3 |
| Sec P1.2, P1.3, presses; Sys P1-1 | Fall away: `builds.start_shown` is dropped, D5 |
| Sec: the warning on both buttons, stored apart | D3, P2, P3 |
| Sec should: write condition of `repo_id`, Bitbucket's API, no commit with a warning, self-hosted servers | D3, D2 |
| Sys P1-2 running build; P1-3 only this start | D4 |
| Sys should: limit stays 20, one line for a refused push, not both Deploy and sending again | D7, D4, threats |

## Part 2: changes of the systems review (2027-01-02)

**This section wins over the text of Part 2 above.**

1. **E3, new row above "Else":** the id check did not answer "same", or a `repo_warning` stands: **Shown**. Nothing is deployed from a repository whose id is not known to be the right one.
2. **E2.** `seen_sha` of a refused push is written by `NoteRefusedPush` in its own transaction. It matches exactly held, moved, stopped and locked. `api/hooks.go` and the judge both call it, only for a refusal by `refused(err)`, never for "unavailable". Without that, an app that was stopped at the time would be deployed at a later start.
3. **E5 is cut.** A delivery sent again is a person's act, and Part 1's advice stays: use Deploy **or** send the delivery again, not both. The guide says that an old delivery sent again can put the older commit live.
4. **E1, E2 for GitHub.** A skipped push returns before any app is read. One UPDATE beside `learnRepo`, by repository, branch and installation, sets `push_proven_at`, and `seen_sha` for a skipped message.
5. **E4.** An ordinary build of the branch means: the deploy's `image_ref` is the `image_tag` of a build of this service with `source` git, `ref` the branch and `commit_named` 0; and the newest build is such a build. It is asked when the build is queued and once more in `queueBuilt`'s transaction, not at the build's start. A refusal there ends the build as failed: "You chose another version meanwhile."
6. **Declarations.** `missed_pushes.run` may now deploy. C2 corrects `MissedPushesReason`, the action's summary, `deploy/held.go` and `docs/security-unattended.md`.
7. **Low priority** is `NewBuild.Low`, stored with `builds.caught_up` and carried to the deploy that `queueBuilt` queues, also after a restart.
8. **E3.** "Locked" ([plan 0074](0074-deploy-lock.md)) stands beside stopped, held and moved.
9. **C3.** The limit stays at 20 apps of one repository and branch; what was left out is already said.
10. **`fetch` with `tree:0`** is proven on the four hosts before the parser is written. A host that refuses it means "shown".
11. **E6.** `preview_settings.repo_id` does not exist yet; C4 adds it. C4 is built last and merged apart.

## Part 2: security review (2027-01-02)

**This section wins over the text of Part 2 above.**

1. **E1, the proof ends.** It counts only while `push_proven_at` is less than **30 days** old. The judge asks this, and the queuing transaction again. An older proof means Shown. Otherwise somebody who takes over the expired domain of a self-hosted Git server could, without the webhook's secret, have a commit built with the app's secrets at the next start.
2. **E3, queuing.** Also in that transaction: `repo_id` is unchanged and `repo_warning` is empty.
3. **E1, 24 hours.** The last sign of life is read and the proofs are cleared in **one transaction, before this start writes anything else**. No readable time, or a failed read, counts as away.
4. **E6, previews.** A poll starts or updates a build only if all hold: ServerDock was not away for more than 24 hours (judged once, at the start); `preview_settings.repo_id` is known and equals the id of the answer; the last verified delivery of these preview settings is less than 30 days old (C4 stores that time, for GitHub too). Otherwise nothing changes. A close needs only the id. The shared fork function treats bot authors as forks.
5. **E2.** `NoteRefusedPush` writes `seen_sha` only for 40 lowercase hex characters: a call without a commit must not empty it.
6. **E4.** Builds of a push and caught-up builds store `commit_named` = 0. NULL is not 0.
7. **E3.** The fetch of the commit follows the request rules of D2, and the 64 KiB limit holds while unpacking.
8. **Found on the way:** `sources/github` remembers a delivery only by `X-GitHub-Delivery`, which the signature does not cover. It remembers the hash of the body too, as `sources/webhook` does. Built with C1.

Tests must also prove: a proof of 31 days deploys nothing; an unknown or other id, or a warning, deploys nothing, also when it changes between judging and queuing; a start killed right after a long absence still ends without proofs; a restore and a snapshot older than a day start no build and no preview; a lying host's answer about a preview changes nothing; the token reaches no other host and no redirect.
