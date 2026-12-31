# Plan 0070 — Deploy on a Git tag, and a preview of any branch (Phase 3B: B10, B11)

**Status:** DRAFT, for review. Planned now, built in part 3B (v0.4.0). **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), B10 and B11. **Needs first:** [plan 0066](0066-missed-pushes.md), at least its package `sources/gitrefs`. **Builds on:** [plan 0007](0007-m5-git-builds-push-to-deploy.md), plan 0038 D, [plan 0045](0045-builds-and-previews.md), [ADR 0048](../decisions/0048-previews.md).

Two parts that share one reader of the Git host. Each can be merged alone. "To be proven (Tn, B-Sn)" marks a fact nobody has checked, with the step that checks it. Nothing was run for this plan.

## Goal
- **Part A:** An app can deploy when a tag such as `v1.4.0` is pushed, instead of at every push to its branch. Without a pattern nothing changes.
- **Part B:** A person starts a preview of a branch that has no pull request. It has the limits, the maximum age, the variables and the data rules of every other preview.

## Out of scope

- Releases of a Git host (title, files, "latest"). Only the tag counts.
- Checking that a tagged commit is on the main branch: that needs the history. Checking a tag's signature.
- Regular expressions, path filters, a list of all tags in the panel, tag patterns in `serverdock.toml` (it is read at the pushed commit, so whoever pushes could widen its own rule).
- Previews that start by themselves for a pattern of branches (question 2), previews of a tag, Bitbucket previews (plan 0045 leaves them out).

## What exists

| What | Where | What matters here |
|---|---|---|
| GitHub push | `sources/github/github.go` `Push` | Drops every ref outside `refs/heads/`; then one `builds.start` per app |
| GitLab, Gitea, Bitbucket push | `sources/webhook/providers.go` `readPush` | GitLab's `Tag Push Hook` is no push event here; Gitea's and Bitbucket's tags are "another branch" |
| Start of a build | `deploy/builds.go` `start`, `jobs/build.go` | A build with a commit fetches **that commit**; the branch is then only a label. `NewBuild.InTx` runs in the queuing transaction |
| Same commit twice | `jobs/build.go` `SkipSeenCommit` | By commit only |
| Previews | `previews/event.go` `decide`, `settle.go`, `names.go` | One row per number. An own branch is fetched as `refs/heads/<branch>` with the commit as checksum |
| Names | `names.go`, `remove.go`, `jobs/preview.go` | All made from the number: `pr-12`. The branch's name is in none |

# Part A — Deploy on a tag

**A1 — A pattern switches the app from the branch to tags.** `git_sources.tag_patterns` is a list, empty by default. **Empty: exactly today's behaviour. Not empty: only tags deploy, and pushes to the branch do nothing.** There is no second setting.

**Both at once is not offered** (question 1). With both, an old tag could replace newer code from the branch, and nobody could say which way decides. Who wants both has a staging environment on the branch and production on tags. So for one app a tag and a push at the same moment cannot race: one of the two is ignored. Two apps of one repository, one of each kind, get one build each.

"Automatic builds" off still means off, for tags too. An app without a pattern goes on ignoring tags.

**A2 — The form of a pattern**
- Letters, digits, `.` `_` `-` `/`, and `*` for any run of characters, also none and also with `/`. Upper and lower case differ. The whole name must match.
- A pattern that begins with `!` takes names out again. A name deploys when one pattern matches and no `!` pattern does.
- At most 10 patterns, 100 characters each, 5 stars each, at least one without `!`.
- The page offers two ready choices: "Versions" (`v*` and `!*-*`, so `v2.0.0-rc.1` stays out) and "Versions and pre-releases" (`v*`).
- The matcher is about 20 lines of our own: it walks the name once with one step back per star, so no name makes it slow. `path.Match` is not used: its `*` stops at `/`, and it has ranges and escapes nobody asked for.
- **A tag's name** is judged by the rules of `build.ValidBranch` before it is matched, stored or shown. So `pkg@1.0.0` and `v1.0.0+7` do not deploy. The guide says it, and the page says "A tag was pushed whose name ServerDock cannot use", without the name.

**A3 — Which commit.** An annotated tag is an object of its own that points to a commit. What is built is always the **commit**. The readers take it from the field that names a commit, never from `after` alone:

| Host | Event for a tag | Commit from | To add at the host |
|---|---|---|---|
| GitHub App | `push` with `refs/tags/…` | `head_commit.id` | Nothing: the App has `contents: read` and `push` |
| GitLab | `Tag Push Hook` | `checkout_sha` | Tick **Tag push events** on the webhook |
| Gitea, Forgejo | `push` with `refs/tags/…` (its `create` event is ignored) | `head_commit.id` | Nothing beyond push events |
| Bitbucket | `repo:push`, a change of type `tag` | `new.target.hash` | Nothing |

*To be proven (T1), each with an annotated and a light tag. If a host does not name the commit, the reader asks it as in A6.* If no commit is found, nothing is built and the page says so.

GitHub sends **no event when more than three tags are pushed at once** ([its documentation](https://docs.github.com/en/webhooks/webhook-events-and-payloads#push)); GitLab has [the same limit by default](https://docs.gitlab.com/user/project/integrations/webhook_events/). The guide and the field's hint say it.

A **generic webhook** of an app with patterns must send `tag` and `commit`; without them it is refused with that sentence. The CI image hook is not touched.

**A4 — Versions only go up.** If a tag's name ends in a version (2 to 4 numbers, perhaps `-rc.1`; the text before it is kept), it deploys by itself **only when it is higher than the highest one judged so far** (`seen_tag`) with the same text before it. A pre-release is lower than its version.

| What is pushed | Result |
|---|---|
| Higher version | Built and deployed |
| Lower version (`v1.9.4` after `v2.0.0`), or two tags whose events arrive in the wrong order | Not deployed. The page: "v1.9.4 is older than v2.0.0. Deploy it by hand if you want it." |
| **The same version on another commit** (a moved or re-made tag) | Not deployed. "v1.4.0 now points to another commit." |
| The same tag and commit again | A duplicate while a build of it waits, runs or was good, as today |
| A name without a version (`production`) | Deployed whenever it is pushed or moved, in the order of arrival |
| **A deleted tag** | Nothing. What runs goes on; the version and its image stay for a rollback |

- `seen_tag` and its commit are compared and written in the transaction that queues the build (`InTx`), where patterns, repository and switch are read again. So two events cannot both win.
- It is cleared when the patterns or the repository change, for a copy, a move and a restore. That is also the way to follow an older line: the pattern `v1.*`.
- For tags the duplicate rule compares **tag and commit**, not the commit alone. Otherwise `v1.2` on the commit of `v1.0` would be answered "duplicate" while `v1.1` runs.
- `[skip ci]` in the commit's message does not stop a tag: release tools write it into the very commit they tag, and a tag is a decision of its own.
- Held by a restore, stopped, part of a move: refused by the same checks as a push.

**A5 — Who may push a tag.** **Whoever can push a tag can deploy any commit of the repository, also one nobody has reviewed.** A protected branch does not protect against that. ServerDock cannot see who may tag; protected tags are the Git host's matter. This sentence stands beside the field, not only in the guide, with a link to the guide's part on protecting tags at each host. Turning patterns on is `services.set_git_source`: an administrator with a signed-in session, as today.

**A6 — By hand**
- `builds.start` gets `tag`. ServerDock asks the host for `refs/tags/<name>` through `gitrefs` (`ls-refs` with `peel`, which returns the commit; to be proven, T1) with the credential of the build, 10 seconds, nothing kept.
- An app with patterns has no "newest commit": without a tag or commit `builds.start` answers "This app deploys tags. Name one." The Deploy button opens a dialog with one field, filled with the highest tag known. The first deploy goes the same way.
- A member may name a tag, but only one that matches the patterns. It is not a named commit in the sense of `MemberCommitMessage`: the host was asked for a tag of the app's own repository, so a fork's commit cannot come in. An administrator may name any tag. `commit` stays the administrators'.
- A lower tag deployed by hand does not lower `seen_tag`, and counts as "chosen by hand" (0066, D6).

**A7 — What is shown as the version.** "v1.4.0 (a1b2c3d)" in builds, deploys, rollback and notifications. The tag is kept with the build (`builds.tag`) and in the deploy's snapshot beside `commit`, so it survives when old builds are pruned. It is what the tag was then, not where it points now. Commit statuses go to the commit; GitLab's names the tag as its ref (to be proven, T3). `SD_COMMIT` stays; no new variable.

**A8 — A tag that was missed (changes plan 0066)**
- An app with patterns is not asked about its branch. The check asks for `refs/tags/` with the fixed text of its patterns as prefix, `peel`, and the 1 MiB limit of 0066. Over the limit is "not known".
- **The highest matching version** is compared with `seen_tag`. Higher, not chosen by hand, no build of that tag and commit: it is built, once. Several missed: only the highest. `seen_tag` empty: only noted.
- **Names without a version cannot be caught up:** nothing tells which came last. The page says "A tag missed while ServerDock was down cannot be found for this app. Deploy it by hand."
- 0066, D6 must read "an ordinary build of the branch **or of a pushed tag**". Its message check is skipped for tags.

# Part B — A preview of any branch

**B1 — Who starts one.** A person, or an API token with write access: `previews.start {project, branch}`. That is who may press Rebuild today. A CI job can use such a token. **No pattern starts previews by itself:** on a small server the three places would fill up with work nobody looks at.

Previews must be on for the project, with its saved settings; there is no second switch. The form says "Start a preview of a branch". On an open one the same action means "take the newest commit".

**B2 — Only branches of the project's own repository.** ServerDock asks the host for `refs/heads/<branch>` (`gitrefs`, the settings' fetch token or the GitHub App). The commit comes from that answer, never from the caller. The build fetches the same ref with the commit as checksum, as for an own pull request today. So **a fork cannot appear here**, and there is no approval.

One exception is kept: a branch under `dependabot/` or `renovate/` is refused with "Open a pull request for it: a bot's code needs an approval." A bot with another branch name is not recognised; the guide says so, as today.

**B3 — The row and its names**
- A branch preview is a row of `previews` with `from_branch = 1` and a number of its own from 900,000,001 on; the pull request readers accept numbers up to 899,999,999. So every action, job and check that names a preview by number stays, and the table is not rebuilt.
- People see "Branch `feature/login`" and `br-3`, never the large number. Project `shop-br-3`, environment `br-3`, address `br-3-web-shop.preview.example.com`.
- **The branch's name is in no address, project, network, label, file or command.** It is a checked value (`ValidBranch`), kept for display and for the one ref. A branch called like another app's address can therefore take nothing.
- One function writes `pr-12` or `br-3`; the three places that build it in SQL or text today use it.
- One open preview for each branch: a unique index on project and branch. The same branch started again uses its row and its number.

**B4 — The same limits.** `max_open` for the project and 10 for the server count both kinds together. Memory, processor, server, login, wildcard and `max_age_days` after the last push are the settings'. Over the limit it waits, as today.

**B5 — Its variables and its data.** `settle` makes it with the same code as every preview. It gets **only the variables listed for previews**, never a value of production by itself. Its databases are its own: empty, or loaded from the newest checked backup when the settings say so, behind a login, before the apps first run. So production's data is in it only when an administrator chose that for all previews. It is not a staging copy (plan 0064, part B). A project marked "real data from X" has no previews of either kind.

**B6 — Pushes, and a deleted branch**

| Host | A push updates it | A deleted branch removes it | To add at the host |
|---|---|---|---|
| GitHub App | `push` | `push` with `deleted` | Nothing |
| GitLab | `Push Hook` | `Push Hook` with zeros in `after` | Tick **Push events** on the preview webhook |
| Gitea, Forgejo | `push` | `delete` (it sends no push for this) | Tick **Push** and **Delete** |

*To be proven (B-S3).* Without these events the preview stays at its commit until somebody presses "Take the newest commit"; the page says that beside the button.

- A new webhook-only action, `previews.branch_event`, is called only when an open branch preview of that branch exists. Any other push writes nothing, so pushes cannot fill the activity log.
- Push events carry no time that orders them. So the event is a knock: ServerDock **asks the host** where the branch is now (5 seconds) and takes that commit. Only if the host does not answer does the signed event's commit count. A wrong one cannot be built: the checksum refuses it, and Rebuild asks again.
- A deletion is asked about too: a branch may have been pushed again meanwhile. "Gone" is a complete answer that contains the host's `HEAD` but not the branch. Only if the host does not answer does the signed event decide.
- `[skip ci]` does not stop a preview, as for pull requests today.

**B7 — A pull request comes later.** **One preview, not two.** An event of an **own** pull request without a preview looks for an open branch preview of the same branch. If there is one, the row gets `pull_number`. Address, project, data and age stay; from then on the pull request's events count, and its close removes the preview. The page says "Branch feature/login, pull request 12".

- A fork's or bot's pull request **never** joins, although its branch may have the same name. It gets its own row and waits for approval.
- The other way round: starting a branch that already has an open own pull request preview answers with that one.
- A second pull request from the same branch gets its own preview, as today.
- After the close a person may start the branch again: `pull_number` is emptied.

**B8 — Missed while ServerDock was down (changes plan 0066).** A branch preview without a pull request is asked about with the Git protocol, together with the apps of its repository, not with the host's API. New commit: updated. Branch gone, by the rule of B6: removed. One with a pull request is asked as 0066, D8 says, by `pull_number`.

## Data model

One migration, next free number, additive:

- `git_sources`: `tag_patterns` (JSON list, default `[]`), `seen_tag` (its commit is 0066's `seen_sha`), `check_tag`. `builds`: `tag`. New codes for 0066's `check_result`.
- `previews`: `from_branch` (0 or 1, with a check that it fits the number), `pull_number`; a unique index on project and branch for branch rows, and one on project and `pull_number`.

After the upgrade every pattern list is empty and every preview is a pull request's. A copy of an app takes the patterns, with automatic builds off as today; `copycolumns_test.go` forces a decision for each new column. A restore clears `seen_tag`; previews are removed there already.

## Actions, roles, tokens, MCP

| Action | Who | Token | MCP |
|---|---|---|---|
| `services.set_git_source` with `tag_patterns` (left out: unchanged, but emptied with a new repository) | Administrator, signed in | No, as today | No |
| `builds.start` with `tag` | Write; members by A6 | Write | No |
| `previews.start` (new) | Write, members too | Write | No |
| `previews.branch_event` (new) | Webhook only | No | No |
| `services.get`, `builds.list`, `previews.list` show patterns, tag, branch | Read | Read | Yes. Names from Git are marked untrusted, as `previews.list` is |

New actions join `memberApps`, `previewguard.go` (refused inside a preview), `held.go` and `api-types.ts`. The command line gets `--tag` for a build, and `previews PROJECT start BRANCH`; it accepts `br-3` where it takes a number.

## Screens

- **Git source form** (`GitSourceForm.svelte`): under "Automatic builds" a choice, "At every push to main" or "Only when a tag is pushed". The second shows the patterns, one per line, the two ready choices, a field "Try a name" that answers "deploys" or "does not", with the pattern that decided, and the sentence of A5. For GitLab: "Tick Tag push events."
- **Builds page:** the tag before the commit; one line for the last tag that was not deployed, with the reason and **Deploy…**.
- **Previews page:** a button **Preview a branch…** with one field; the column "Pull request" becomes "For". The sentences that say "pull request" for every preview (`previews.ts`, `PreviewLine.svelte`, `previewguard.go`) get a second form.
- **The approved mock** (`preview/project/previews`) says "A copy of an app for each open pull request" and shows addresses `pr-42.shop.example.com`. Both are not true: a preview copies the project, and an address names the service too. It has no tag field.
- Errors are tied to their field, results are announced once, checked at 390 px and with the keyboard.

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| 1 | A tag deploys code nobody reviewed | A5, beside the field; only administrators turn it on | The Git host's rules decide who may tag |
| 2 | An old or moved tag replaces the running version | A4 | Names without a version follow every move. That is their use |
| 3 | A hostile tag or branch name, or a slow pattern | `ValidBranch` first, ASCII only, never in an address, file or shell; A2, fuzz | — |
| 4 | A fork gets in through a branch of the same name | B2; joining only for own pull requests (B7) | A bot with an ordinary branch name |
| 5 | A branch preview reads production's secrets or data | B5: the same code and tests as today | Everyone who can push a branch can read what previews are given |
| 6 | A token fills the server with previews | B4, at most 20 waiting, one question to the host at a time for each project | It can use all places of its project |

## Failure modes

- **The host does not answer** by hand: "The Git host did not answer. Nothing was started." Not there: "There is no tag v1.5.0 in this repository."
- **A tag is moved while its build waits:** the pushed commit is built; the move is noted. **A build fails:** as any build; the same tag and commit may be sent again.
- **Killed before queuing:** nothing was noted; the next start asks. **Branch deleted and pull request closed at once:** one removal.
- **Going back to v0.3:** the database of before the update comes back, without patterns and branch previews. Containers and volumes of one made since stay, as [previews.md](../guides/previews.md) says for a restore.

## Footprint

Idle memory and CPU: **0**. No timer, no poller, no cache; the start check is 0066's one job. A question to the host is one request of at most 1 MiB. Program about +25 KB gzip, panel about +3 KB gzip with its pages: estimates, measured in B-S5. No new dependency. A branch preview costs what any preview costs, inside the same limits.

## Steps

| Step | Content | Proof |
|---|---|---|
| **T1** (M) | `gitrefs`: one tag with `peel`, tags by prefix. The four readers read tags | Recorded events of real hosts, annotated and light, made, moved and deleted; every claim of A3 confirmed or corrected here |
| **T2** (S) | Matcher and version order, as pure functions | Tables and fuzz; the longest name against the worst pattern stays under a millisecond |
| **T3** (M) | Migration; `tag_patterns` in the source; `builds.start` with `tag`; A4 in the queuing transaction; the tag in snapshot, lists and statuses | A test for each row of A4; two events at once; an app without patterns behaves as before (old tests unchanged) |
| **T4** (M) | Form, Builds page, dialog, command line, guide, ADR "tags only go up" (next free number) | Browser and axe tests; site built |
| **T5** (S) | Missed tags (A8) | 0066's table test with the tag rows |
| **B-S1** (M) | Row, numbers, one name function, index | Existing preview tests pass unchanged; hostile branch names appear in no name |
| **B-S2** (M) | `previews.start` | Real Docker: started, limit reached, aged out, no variable of production |
| **B-S3** (M) | `previews.branch_event`, deletion, missed while down (B8) | Events in every order, twice, host silent; each host's deletion |
| **B-S4** (M) | A pull request joins (B7) | Every order of start, open, push, close, delete; a fork with the same branch name |
| **B-S5** (M) | Page, command line, guides with pictures, website data, sizes | Site built and its gates run before the push |

T1 first: it can change A3. Part A is releasable after T5, part B after B-S5. The guide of part A is written with T4, in the same pull request.

## Test plan

- **Unit and fuzz:** names with `*`, `@`, `+`, `%2f`, line breaks, 256 characters, lookalikes; versions with zeros in front, huge numbers, `-rc.10` against `-rc.2`; every payload cut short.
- **Integration:** a local Git server over HTTPS with real Docker: tag on an old commit, two tags of one commit, tag and branch pushed together with one app of each kind, `[skip ci]`, a held and a stopped app, rollback then a new tag, a private repository; branch then pull request with the data kept; upgrade from v0.3 and back.
- **Manual, 1 GB VPS:** one app on tags and one branch preview beside it: memory before, during and after.
- **Only a person can test:** the real GitHub App, GitLab with Tag push events, Gitea, Bitbucket; protected tags at each host; whether A5's sentence is understood.

## Guide and reviews

`docs/guides/deploy-on-a-tag.md`, new, with its entry in `site/src/data/guides.ts`: patterns with examples, what goes up and what does not, moved and deleted tags, **protect your tags** at each host (to be proven, T4), staging on the branch and production on tags. `previews.md`: "A preview of a branch without a pull request", the added webhook events, what is lost while ServerDock is down. `git-providers.md` says today that tags are ignored: corrected. Guide links on the Builds and Previews pages.

**Reviews required:** `reviewer` (plan and diffs), `security` (A3 to A6, B2, B6, B7, threats), `systems` (A4, A8, B3, B6 to B8), `accessibility` (T4, B-S5), `footprint` (B-S5).

## Questions for the maintainer

1. **May one app deploy on the branch and on tags?** Recommended, and planned: no, one of the two (A1). "Both" can be added later without changing the data of anybody.
2. **Should a pattern such as `feature/*` start previews by itself?** Recommended, and planned: no (B1). A CI job with a token can do it for who wants it.
3. **Is a lower version never deployed by itself, also as a wanted fix of an old line?** Recommended, and planned: yes; it is shown with a Deploy button, and the pattern `v1.*` follows an old line.
