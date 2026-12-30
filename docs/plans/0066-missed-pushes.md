# Plan 0066 — Missed pushes: show them, later catch up (Phase 3A: A16, and v0.4.0)

**Status:** Part 1 (v0.3.0): split off by the maintainer's decision of 2026-12-30, ready to build after a short look by both reviewers. Part 2 (v0.4.0): design with both reviews worked in; **both reviews again before any code**. **Author:** AI · **Date:** 2026-12-30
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

After a start, a person sees which apps have a commit on their branch that was not built here, and deploys it with one button. ServerDock starts nothing by itself.

**Not in Part 1:** any build without a person; previews (D6); the `[skip ci]` message; a second round; a "check now" button; missed calls of generic webhooks and CI hooks, which nobody can know of.

## Design

### D1. Which apps are asked about

| App | Asked |
|---|---|
| Automatic builds on, of the GitHub App or with a webhook of GitLab, Gitea or Bitbucket, and live | Yes |
| **Automatic builds off** | No, and nothing is shown: its person deploys when they want |
| No webhook, or a generic one | No |
| Never live; a preview's; the old side of a move | No |
| **Stopped** (plan 0052), or held by a restore | Yes. What Deploy does there is as today (D4) |

### D2. When and how

- A system job `missed_pushes`, queued after the trial of an update or restore has passed. **Each start** sets the one queued row to now + 2 minutes + 0 to 60 seconds at random, or inserts it, in one transaction. A crash loop so runs no check. One round; then nothing until the next start.
- **Bounds:** 100 repositories, one after the other, one second apart, 10 seconds a request, 4 minutes in all. Longest not asked first. Each result is written when it is known, and only if repository and branch are still the same.
- It is a long kind: a running build or backup can delay it by hours. That does no harm.

**The question** is the Git protocol, version 2, over HTTPS, with the credential the build uses: `ls-refs` with one `ref-prefix` per branch. 20 apps of one repository and credential are one question. Only exact names count; without the end mark it is no answer. The systems review ran this against one public repository each of GitHub, GitLab, Gitea and Bitbucket, and it worked.

**Rules for every request:**
- No redirect is followed (`http.ErrUseLastResponse`), GitHub's included: `netpolicy.HTTPClient` follows up to three. Public addresses only. The address is `Repo.FetchURL()` with `.git` added when missing; if a host refuses that form, the saved one is tried once.
- The token's host is compared with the address again before each request. A lost, unreadable or refused token never falls back to asking without one.
- **A dead host:** the first timeout or connection error, a 429, or a 403 with a wait time ends the asking of that host for the run. The others are asked. A 401, 403 or 404 is about one repository.
- At most 1 MiB after unpacking, headers and refs together; only 40 lowercase hex; `ERR` and progress lines are dropped unread. Every error becomes one of our codes before it reaches a row or a log.

### D3. The repository's fixed id

A name is no proof: after a renamed account or an expired domain, a stranger can hold it. So `git_sources.repo_id` keeps the host's own id: `repository.id` (GitHub, Gitea), `project.id` (GitLab), `repository.uuid` (Bitbucket). It is learned **only from a verified push of this repository**, and written only when it changes. It is cleared when the repository is changed, and not copied to a copied app.

The check asks for it only when there is a new commit: for GitHub, the repository list in the App token's answer if it is there (*P1 proves it*), else one GET; for the others one GET at the host's API, with the app's status token if it has one, else without a token. Id **and** path must match.

| Outcome | What the page says | Deploy button |
|---|---|---|
| Same id | Nothing more | Yes |
| No id known yet (no push since the update to v0.3.0) | "ServerDock could not check that this is still the same repository: it learns that with the next push. Look at the commit at your Git host first." | Yes |
| The host did not show the id (a private repository, a token that may only fetch) | The same, with "your Git host did not say" | Yes |
| **Another id or path** | "The repository at this address is not the one that pushed before. Its name may belong to somebody else now. Check the source before you deploy." The commit is not shown | **No**, and the ordinary Deploy on this page repeats the warning in its question |

### D4. What a person sees

Kept is only the commit of the last check. **Whether it is shown is worked out when the page is read**, so the line goes away by itself: it is shown when the commit is not what is live, no build of it exists, and no Git build of the app was queued after the check.

So the first start needs no rule: nothing has to be known from before. A failed or cancelled build of that commit has its own line already.

- **Builds page and the service's header:** "A newer commit is there: `a1b2c3d` on `main`. It was not built here. Checked 10:02." with **Deploy**. The small print says "Not built can also mean that the commit asks for no build, or that the branch was moved back": ServerDock did not look.
- **The question before the deploy** always names both: what runs now, and what will run.

| What runs now | Added to the question |
|---|---|
| A rollback | "You went back to this version. Deploying replaces it." |
| An image, a promoted version, a sent folder | "The version that runs was not built from this branch. Deploying replaces it." |
| A commit | Its short id. One that a person chose cannot be told from an ordinary one in Part 1, so the id is what helps |
| Nothing: the service is **stopped** | Plan 0052's words: this also starts it. Who may do so is plan 0052's rule |
| Held by a restore, or part of a move | Deploy is refused with today's words |

- **Could not be asked:** "ServerDock could not ask github.example about new commits (no answer)." Other codes: the token was refused, the branch is not there (only after a complete answer), not reached in this run.
- **Overview, administrators only:** "2 apps have a newer commit. 1 app could not be checked." It can be closed with today's notices; the key holds the run, so the next start can show it again. No names, no address. No alert.

### D5. The Deploy button

A new action `builds.start_shown` `{service, commit}`. It needs what `builds.start` needs, members included. No webhook, no MCP, no request of an AI tool.

1. It takes only the commit that is shown now for this app.
2. It asks the host again, with the rules of D2 and the id check of D3.
3. The branch is still at that commit: exactly **that commit** is built and deployed, through `BuildEngine.start` with the person as the actor. The server has just seen it as the branch's newest one, so the rule that a member names no commit holds.
4. The branch is elsewhere: nothing starts. "The branch has moved on to `d4e5f6a`. Look at it and press Deploy again." The page shows the new commit.
5. No answer, or another repository: nothing starts, and it says why. After "no answer" the ordinary **Deploy** is still there.

### D6. Previews: Part 2

A missed push could be read cheaply, but there would be nothing to press: Rebuild builds the old commit, and a missed close needs the host's API and an identity check of its own. So `previews.md` keeps saying what is lost and how to send it again.

### D7. More than 20 apps of one repository

`Push` builds all apps of a repository and branch, up to 100. With more, the first 100 by id are built, and the answer to GitHub and the server's log say how many were left out. After a restart D4 shows those too.

### D8. Data model and actions

**Migration, next free number:** `git_sources`: `repo_id`, `check_at`, `check_commit`, `check_result` (fixed codes, the id's outcome included). Added columns only, empty after the upgrade. Changing repository or branch clears the `check_` columns. A restore needs no change: the next check overwrites them, and nothing starts by itself.

`missed_pushes.run` is a system action declared as `autoupdate.run` is, with a written reason and a row in `docs/security-unattended.md` (`JobOnly` with a system reason makes `actions.Register` panic). `services.get` gives the line's facts. `builds.start_shown` joins `member.go`, its golden file, `held.go` and `previewguard.go` (refused).

## Threats and failures

| What | Answer |
|---|---|
| A stranger holds the repository's name | D3. Without a known id a person decides, and is told so |
| The token goes elsewhere, or a hostile answer | Rules of D2, fuzz tests |
| A made-up commit is sent to the button | Only the shown one, and only while the branch is at it |
| Killed in the run | What was judged is written; the next start asks again |
| An old snapshot or a test copy of the server starts | It shows newer commits. It deploys nothing |

## Footprint

Idle memory and CPU: **0**: one row on the scheduler's timer, gone after the run. In the run one request at a time, about 1 MiB. Program under +25 KB gzip, panel JavaScript under +1.5 KB. No new dependency.

## Steps

| Step | Content | Done when |
|---|---|---|
| **P0** (S) | D7, an own small pull request | 21 and 100 apps all build, 101 is said. The time for 100 is measured and stays under GitHub's limit for an answer |
| **P1** (M) | Package `sources/gitrefs`: newest commits, repository id, the rules of D2. Uses nothing from P2 | A local TLS server gives each case: cut, too long, other refs, redirect, SHA-256, each status, no answer; a marker in the error text and a token appear nowhere. Repository renamed, transferred, same path with another id, moved but served at the old path. A test run by hand reads the four public hosts and a private repository with a read-only token, and records which hosts show the id |
| **P2** (M) | Migration, `repo_id` from verified pushes, the job, the facts in `services.get` | One test per row of D1, D3 and D4's first paragraph. A ping and a push of another repository teach no id. Push while down, start: shown, and **no build row**. Start, kill, start hours later: waits 2 minutes again. One dead host with 24 repositories does not stop the others |
| **P3** (M) | `builds.start_shown`, the line, the question, the Overview line; guide "Pushes missed while ServerDock was down" with a picture, website data, Guide link on the Builds page; `git-providers.md` | Each point of D5, also a branch that moves between showing and pressing, and as a member. Rollback, image, stopped, held. Browser and axe tests; a member sees no Overview line; the site builds |

P0, P1 and P2 can start now; the job of P2 is finished with P1's package. The "stopped" rows need plan 0052 merged.

**Manual, 1 GB VPS:** reboot with a push meanwhile; memory before, during and after. **Only a person can test:** the real GitHub App.
**Reviews:** `security` (P1, P2's id, P3's action), `systems` (P2), `reviewer`, `accessibility` (P3), `footprint` (P2).
**Delay of v0.3.0:** small. If P1 cannot read the id on a host, its apps say so; nothing else depends on it.

---

# Part 2 — v0.4.0: catch up by itself

**Both reviews look at this part again before any code.** It adds to Part 1; the package, the job, the id check and the page stay.

### E1. The proof that pushes deploy an app

`git_sources.push_proven_at` is set by a verified push of **this repository and branch**, also one that is skipped or refused. Without it a commit is only shown, as in Part 1. It is cleared when:

- repository, branch or the automatic-builds switch is changed, the webhook is made anew or deleted, the app is copied or moved, or ServerDock is restored (`prepareRestored`);
- a caught-up build is queued: a webhook deleted at the host then causes one surprise at most;
- ServerDock was away for more than **24 hours**, or its last sign of life is over 10 minutes in the future. That is the newest time in `metrics_10m`, `jobs` and the audit log, read before the boot pass writes. One update then clears every proof, so a second quick restart cannot get around it.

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
| **C3** (M) | Second round, low priority, page, guide and ADR | A push missed between the rounds is found |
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
| Sys should 1 to 3 | D7; E3 and E7; D2 |
