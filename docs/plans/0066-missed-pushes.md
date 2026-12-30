# Plan 0066 — Catch up on missed pushes (Phase 3A: A16)

**Status:** DRAFT, for review. **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), A16. **Needs first:** [plan 0052](0052-stop-and-start.md) (Stop and Start) merged. **Builds on:** plans 0007, 0038 D, 0045, 0046, [0054](0054-restore-serverdock-and-update-button.md).

## Goal

A push that arrives while ServerDock is down is not lost. After a start, ServerDock asks each Git host once for the newest commit of the watched branches, deploys what it missed, and says what it could not find out. Open previews get a missed push and a missed close. Roadmap: Phase 3A, "Missed pushes are caught up".

## Out of scope

- Polling, a check at any other time than after a start, a "check now" button. **Deploy** already builds the newest commit.
- A build that a restart cut in the middle. It is recorded as failed and alerted today (`interrupted.go`). It was not missed.
- Pull requests opened, or reopened, while ServerDock was down. Only previews that are open are asked about.
- Missed calls of a **generic** webhook and of a CI deploy hook. Their sender decides when to call, perhaps after its tests. ServerDock cannot know that a call was missed, so it does not guess. The guide says it.
- New path filters, triggers on tags or releases, SSH addresses and deploy keys. None of them exists (below).

## What exists

**There is no catch-up.** Checked in the code:

| What | Where | What matters here |
|---|---|---|
| GitHub push | `sources/github/github.go` `Push` | One call `builds.start` per app of that repository and branch with automatic builds on |
| GitLab, Gitea, Bitbucket push | `sources/webhook/providers.go` `provider` | One webhook per app |
| Start of a build | `deploy/builds.go` `start` | Refuses with automatic builds off, a restore hold, a move. A commit with a queued, running or good build is a duplicate (`SkipSeenCommit`) |
| Down or updating | `api/middleware.go`, `hooks.go` | No answer, or 503. GitHub does not send a failed delivery again ([its documentation](https://docs.github.com/en/webhooks/using-webhooks/handling-failed-webhook-deliveries)) |
| Commits that were seen | `builds.commit_sha` only, newest 50 | A skipped or refused push leaves no commit there |
| Previews at a start | `previews/hooks.go` `Boot` | Repeats steps that were cut. It never asks the Git host |
| One-time jobs after a start | `jobs/system.go`, `EnsureRecurring` | At most one queued row of a kind, on the scheduler's one timer |
| Automatic image updates | `deploy/autoupdate.go` | Never for an app built from Git |

**Path filters do not exist.** A push to the branch builds every app that watches it, also in a repository with many apps. The filters of today are: repository, branch, automatic builds on, and `[skip ci]` and its like in the newest commit's message. So nothing has to be compared over many commits now. If path filters are built later, this check must use the same filter function, and a list of changed files that the host cut short means "not known": say it, do not deploy.

A Compose file cannot build from Git (`build:` is refused), so a Compose app has no branch to watch. An app with `serverdock.toml` is an ordinary Git app: its build reads the file at the commit.

## Design

### D1. What is watched

An app is asked about when all of these hold: automatic builds are on; it is of the GitHub App, or it has a webhook of GitLab, Gitea or Bitbucket **that has worked once** (`webhooks.last_used_at`); it is not a preview's.

"Automatic builds" is on by default, also for an app that has no webhook at all. Such an app never deployed by itself, so it must not begin to after a restart.

### D2. What "handled" means

`git_sources.seen_sha` is the branch's newest commit that ServerDock has **judged**. It is written:

| When | Where |
|---|---|
| A verified push queues a build, or its commit is a duplicate | In the transaction that queues it |
| A verified push is skipped by its message | Where it is ignored |
| A verified push is refused (held, moved, stopped) | Where the refusal is noted. **Not** for "unavailable", which is our own failure |
| This check has judged a commit | D5 |

- **How it ended does not matter.** A commit whose build or deploy failed, was cancelled or was refused is handled. It is not tried again.
- A build row with that commit, in any state, counts as handled too. This covers a build by hand, and a crash between the build and the note.
- The value is **cleared** when the repository, the branch or the automatic-builds switch is changed, when an app is copied or moved, and in a restored ServerDock. Cleared means: nothing is known yet.

### D3. When it runs

- A new system job, `missed_pushes`, is queued with `EnsureRecurring` where the housekeeping row is. So it runs only after the trial of an update or of a restore has passed.
- Due 2 minutes after the start, plus 0 to 60 seconds at random. By then connected servers are usually back.
- **Several quick restarts:** a queued row stays and keeps its time. A new run is never less than 10 minutes after the last one (a `meta` time).
- What failed for the network, or because the app's server was away, gets **one** second round 5 minutes later: the job queues itself once and does not sleep. Then nothing more until the next start.
- **Bounds:** 100 repositories and 50 previews a run, one after the other, one second apart, 10 seconds for each request, 4 minutes in all. The ones asked longest ago go first. What is left over is said. The job is of the long kind and stops when an update asks for quiet.

### D4. How the host is asked

**One way for every host: the Git protocol itself, over HTTPS, with the credential the build uses.** Not the hosts' APIs: a token that may only read the repository is enough for a build, but may not be enough for an API, and an unknown host has none we know.

1. Apps are grouped by repository and credential. A repository with 20 apps is asked once, for all its branches.
2. Protocol version 2: read what the server can do, then `ls-refs` with one `ref-prefix` for each branch. The server may send more than was asked, so only exact names count. An answer without its end mark counts as no answer.
3. Only for a commit that would be deployed: its **message**, for the skip rule. `fetch` of that one commit with `deepen 1` and `filter tree:0`, which returns the commit without files. A server that does not offer `filter` is not asked for more: "The commit's message could not be read. Deploy it by hand if you want it."

| Source | Credential | Notes |
|---|---|---|
| GitHub App | Installation token for that one repository, read only | As the build does |
| GitLab, Gitea, Forgejo, Bitbucket, private | The stored fetch token | Never the status token |
| The same, public | None | |
| Generic webhook, or none | Not asked | D1 |

A `429`, or a `403` with a wait time, ends the asking of that host for this run. *To be proven (S1): steps 2 and 3 against real GitHub, GitLab, Gitea and Bitbucket, and whether these requests count toward GitHub's API limit.*

### D5. What is done with the answer

For each app, H is the branch's newest commit. The first line that fits wins.

| Case | Result |
|---|---|
| Not asked, no answer, branch not there | Nothing is changed. Said (D7) |
| H is `seen_sha` | Nothing |
| `seen_sha` is empty: first start after the upgrade, changed branch, restored ServerDock | **Only noted.** H becomes `seen_sha`; nothing is deployed |
| A build of H exists, whatever came of it | Noted, not built again. Also after a force push back to an older commit |
| The app has never been live | Noted. The first deploy is a person's |
| The version was **chosen by hand** (D6) | Noted: "A newer commit is on the branch. You chose this version by hand." |
| The message asks for no build | Noted |
| The app's server is away, or its data is being switched | Not judged; second round, then said |
| Stopped, held by a restore, part of a move | Refused by the same checks as a push, and noted as a refused push |
| Else | **Build and deploy H** |

- **A force push** needs no rule of its own: what counts is where the branch points now, not whether H follows the old commit.
- **Many commits missed:** only the newest is built, as with one push.
- **The build** goes through `BuildEngine.start` with commit H and the actor a push would have (`github:<app>` or `hook:<id>`). So holds, moves, stops, statuses and the re-check when the job runs are the same code. The build row says `caught_up`.
- **A webhook at the same moment.** The transaction that queues the build first changes `seen_sha` from the value read before asking to H, and only when repository, branch and switch are also unchanged; D6 is asked again there. If it changed, something newer came: nothing is queued. A late or repeated webhook for H finds the build and is a duplicate.

### D6. Never over a version chosen by hand

Asked in the queuing transaction. Of the app's newest deploy that is not a "redeploy", and of its newest build: is it an ordinary build of the branch? If not, a person or a tool chose the version, and the check leaves it: a rollback (also a failed one), an image, a promoted version, a sent folder, a build of a **named commit** (new flag `builds.commit_named`), a move. When the rows are gone, the answer is also "leave it".

This is stricter than a push: a push that arrives does replace a rollback, as today. Work that starts by itself after a restart must not.

### D7. How a person sees it

- **Builds page:** the build has the label "Caught up after a restart". Under the source, one line from the last check: "Checked 10:02. Up to date.", or the reason nothing was deployed, with the commit and the **Deploy** button.
- **What could not be asked** has a fixed sentence: the host did not answer; it refused the token; the branch is not there; the message could not be read; the server was away; the limit of the run was reached. Never the host's own words.
- **Overview:** one warning, "3 apps could not be checked for missed pushes", with a link. It goes with the next good check or when it is closed.
- The activity log has one entry for each run (asked, deployed, not known) and the usual entry for each build. A failed deploy alerts as always. No new alert kind.

### D8. Previews

For each open preview (not closed, not being removed) the job asks the host's API for that one pull request, because only the API says "closed".

| Host | Credential |
|---|---|
| GitHub | The App, with `pull_requests: read`. An older App without it: "could not be asked" |
| GitLab, Gitea | The project's **status token**, one GET. The fetch token may not reach the API. It goes only to its own host, and the build never sees it. *To be proven (S5)* |

The answer becomes an ordinary `previews.event` (`closed`, or `updated` with the new commit), with the pull request's own `updated_at`. So `decide` keeps its rules: an older event loses, a close wins, a fork's or bot's new commit waits for approval, a project at its limit waits. A reader for the API's form sets `Fork` by the same rules as the webhook readers. A `404` is not a close: the token may only have lost its rights. It is said on the preview's line, and the maximum age still ends it.

### D9. Data model and actions

**Migration, next free number:** `git_sources`: `seen_sha`, `check_at`, `check_result` (a code from a fixed list), `check_commit`; `builds`: `commit_named`, `caught_up`; `previews`: `check_error` (a code). All empty or 0 after the upgrade.

`prepareRestored` (`statebackup/restore.go`) clears the `git_sources` columns when the archive has them. A restore and "go back" both pass there. Previews are removed there already.

No new action for people, tokens or MCP. One job-only action, `jobs.missed_pushes`. `services.get` and `previews.list` show the new facts to whoever may read them.

## Security notes

| Threat | Answer |
|---|---|
| A build starts without a signed delivery | The host's answer over checked TLS takes its place. Whoever controls it, or may push, can start a build today too |
| The token goes elsewhere | HTTPS only, public addresses only (`netpolicy`, judged on the dialled address), no redirect followed, sent only to its stored host. Never in an error, log or activity entry |
| A hostile answer | 1 MiB limit, exact lengths, one object unpacked up to 64 KiB, hash compared with H, fuzz tests. Only a commit id and "skip or not" leave the reader |
| A fork's code runs | The approval rule is unchanged; a fork's new commit only waits |
| Deploys by surprise | Empty means "only note"; D1, D5, D6; restore clears |
| Old rights | The actor is checked again when the job runs (`RefreshJobActor`) |

## Failure modes

| What happens | Result |
|---|---|
| Killed after asking, before queuing | Nothing was noted. The next start asks again |
| Killed after queuing | The build is queued and noted in one transaction, and runs after the start |
| The caught-up build fails, or itself brings ServerDock down | Never tried again: the commit is handled |
| The update goes back to the old version | No job ran in the trial; the old database is as it was |
| The host is down for hours | Two tries, then the warning. The next start asks again |
| The whole machine is put back from a snapshot | Looks like missed pushes: the newest commits are deployed. The guide says so |

## Footprint

Idle memory and CPU: **0**. No timer, no goroutine, no cache: one row on the scheduler's timer, gone after the run. In the run: one request at a time, at most about 1 MiB. Builds wait in the one queue as after a push. Program under +30 KB gzip, panel JavaScript under +1 KB. No new dependency: the protocol is read with the standard library.

## Steps

| Step | Content | Done when |
|---|---|---|
| **S1** (M) | A small package `sources/gitrefs`: capabilities, `ls-refs`, one commit's message; limits, fuzz | Reads real public repositories on GitHub, GitLab, Gitea and Bitbucket, and a private one with a read-only token. **If step 3 of D4 fails on a host, that host says so instead of deploying** |
| **S2** (M) | Migration; `seen_sha` at every place of D2; clearing; restore; `commit_named` | One test per row of D2; a restored and an upgraded database deploy nothing |
| **S3** (M) | The judge (D5, D6) as one function on facts, and the guarded queuing | A table test with every row; races with a webhook, a build by hand and a rollback |
| **S4** (M) | The job: times, bounds, groups, second round, activity log, warning | Stop ServerDock, push, start: deployed once. Five quick restarts: one run |
| **S5** (M) | Previews | Missed push, missed close, fork, 404, status token |
| **S6** (S) | Page texts, guide "Pushes missed while ServerDock was down" with a picture, website data, Guide links on the Builds and Previews pages; `previews.md` ("When something was missed"), `git-providers.md`; ADR | Browser and axe tests pass; the site builds |

S2 before the others that touch the database. Review S1 to S3 together, then S4 to S6.

## Test plan

- **Unit:** the tables of D2, D5 and D6; protocol answers that are cut, too long, with other refs, without `filter`, with a redirect, 401, 403, 429; grouping; second round; clock set back.
- **Integration:** a local Git server over HTTPS with real Docker: missed push, force push, `[skip ci]`, 5 apps of one repository asked once, a stopped app, a rollback, a held app, a move, a connected server that is away and comes back; kill between asking and queuing; restore and go back; upgrade from v0.2.1.
- **Manual, 1 GB VPS:** reboot with a push meanwhile; memory before, during and after the run.
- **Only a person can test:** the real GitHub App, a real GitLab merge request and a Gitea pull request, closed while ServerDock is off.

## Reviews required

`reviewer`, `security` (D4, D8, D9, threats), `systems` (D2, D3, D5, D6, failure modes), `accessibility` (S6), `footprint` (S4).

## What could delay v0.3.0

- **S1 against real hosts** decides the design, so it comes first. It needs accounts with private repositories.
- **S5** needs the maintainer's GitHub App and a GitLab project. It is the part most likely to wait.
- Plan 0052 has to be merged before S3 is finished.

**A smaller first version:** S1 to S4 and S6 for apps, and previews (S5) in the next release, with `previews.md` still saying what is lost. If S1 finds that messages cannot be read on the main hosts: ask, and only **show** what was missed with a Deploy button.

## Questions for the maintainer

1. **Path filters do not exist in ServerDock today.** Recommended: build this without them, and plan them apart. Until then a caught-up push builds every app of the repository that watches the branch, as a push does.
2. **If S5 is not proven when the rest of 3A is ready, may previews follow in the next release?** Recommended: yes. A missed close is made good by the maximum age, and a missed push by the next one.
