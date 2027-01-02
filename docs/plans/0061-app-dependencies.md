# Plan 0061 — Known vulnerabilities in app dependencies (Phase 3C: C4)

**Status:** APPROVED, with the required changes of the security and systems reviews folded in (table at the end). Both open questions were answered as recommended. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), 3C. **Builds on:** [plan 0044](0044-config-file-adopt-up-and-templates.md) and [plan 0045](0045-builds-and-previews.md) (reading a file of a repository), [plan 0059](0059-vulnerabilities-and-end-of-support.md) (downloads, CISA list, alerts). **Rules:** [features](../features.md) §15, ADR 0007, [ADR 0053](../decisions/0053-ai-through-mcp-only.md). **Screen:** ShieldDock tab App dependencies of the approved mock.

## Goal

For an app built from Git, an administrator can turn on a check of its dependencies. ServerDock reads the lock file, asks the public database OSV.dev about names and versions, and shows known problems with the version that fixes them. Roadmap: Phase 3C, C4, v0.5.0.

## Out of scope

- Packages inside container images. That needs a scanner of 100 MB and more and belongs on a build server. The page says "Not available yet".
- Apps from an image, from an upload (`serverdock up`), Compose stacks, and previews.
- Changing a dependency, opening a pull request, or stopping a deploy because of a finding.
- Finding out whether the app really uses the faulty code.

## What exists

| Piece | Where |
|---|---|
| Read one file of a repository at a commit, in a BuildKit run of its own; links that lead out are refused | `internal/build/readconfig.go` (`ReadRepoFile`, `configGlob`, `configFromOutput`). Limit 64 KiB |
| The same on another builder | `internal/agentops/build.go`, capability `agent.CapBuild` |
| Which commit was built, from which folder | `internal/deploy/buildrun.go`, tables `builds`, `git_sources` |
| Reading outside a deploy, as a job | `internal/deploy/previewread.go`, `jobs.KindPreviewRead` |
| TOML and YAML readers | Already in `go.mod` (`BurntSushi/toml`, `go.yaml.in/yaml/v3`) |

No code reads a lock file today.

## The source: OSV.dev

Looked at on the web on 2026-12-29.

- `POST https://api.osv.dev/v1/querybatch` with name, version and ecosystem. The answer has only ids and dates, in the order asked, with a page token when there is more. **The largest number of questions in one request was not found in the documentation: to be proven (S1).** Until then 500.
- `GET https://api.osv.dev/v1/vulns/{id}` for the text, other names (CVE), affected ranges.
- No key and no stated rate limit. **No privacy statement of its own was found**, and the page does not suggest one.
- The severity word (`database_specific.severity`) comes from GitHub's records. Others may have none: "Not rated".

## Design

### D1 — Opt-in for each app, with plain words

Off for every app, also for new ones. The dialog before turning on:

> The **names and versions** of this app's dependencies are sent to **OSV.dev**, a public database run by Google: now, after each deploy and once a day. This includes names of private packages if they are in the lock file. Google also sees this server's address. Your code, variables and logs are not sent.

Turning off deletes the stored list and findings and cancels the app's waiting or running `deps_check` in one step. A running job checks that the row still exists before **each** request and writes only by `UPDATE` of that row, findings in the same transaction: no row, nothing written.

Turning on is a decision about **one repository**: when the app's Git address changes, the check stops and waits for an administrator. After a restore on another server it also waits for one click, with a notice on the page. What was already sent cannot be taken back, and the dialog says so.

### D2 — When it runs

A job of its own, kind `deps_check`, in `jobs.LongKinds`: never beside a build or backup, 5 minutes at most, of which the read of the repository has 2.

| When | What it does |
|---|---|
| Turned on, or "Check now" | Reads the lock file at the commit that runs now, then asks |
| After a successful deploy with a new commit | The same. **After** the deploy, so it can neither delay nor fail one |
| Daily, as housekeeping task `dependency_check` | Compares wanted with actual: when the commit of the active deploy is not the one that was read, it queues a read; else it asks again with the **stored** list, without Git. Oldest asked first |

Several jobs waiting for one app become one. Going back to an earlier deploy counts as a deploy; the same commit needs no new read. The event after a deploy is only the fast way: a missed one is made up by the daily run. The daily task only queues jobs, so it cannot run out of its 10 minutes.

### D3 — Reading the lock file

`ReadRepoFiles`, a sibling of `ReadRepoFile`: fixed names, one BuildKit run, one `COPY` line for each name with the same pattern trick, so a missing file is not an error. The app folder is copied to `/out/app/` and the root to `/out/root/`, and the tar reader accepts exactly these paths, so two files of one name never replace each other. **To be proven (S2)** with several names.

- Looks in the app's build folder, then in the root. From the root the page says "This file covers the whole repository". Several files of one ecosystem in one folder: a fixed order, and the page names the one that was read.
- At most 8 MB for a file and 16 MB in all, written to temporary files. The cap of `serverdock.toml` stays.
- Only the exact commit of the running deploy. **An empty commit** (a build from a tag) is refused before the builder is asked: "Not checked: ServerDock does not know which commit runs. Build from a branch".
- The Git token is used as in a build and never leaves the builder.
- **Apps built on another server** are not in this release: the agent's file limit is 64 KiB. The page says "Not checked: this app is built on another server". The slim agent does not grow.

**The files are parsed only in a short-lived child** (plan 0059 D3, its limits and its unit check), never in the panel's process: whoever can push would otherwise stop the panel and every site. TOML files are **never** given whole to the TOML library (stack overflow at 8 MB, fatal): a small line reader takes only the `[[package]]` lines, with a limit on line length. JSON is read token by token with a depth limit, also in the parts that are skipped. A child that dies is "Could not be read", and nothing is tried again until the next deploy or "Check now".

### D4 — Which files

| File | Ecosystem at OSV | Note |
|---|---|---|
| `package-lock.json`, version 2 and 3 | npm | Version 1: "made by an old npm; not read" |
| `pnpm-lock.yaml`, `yarn.lock` | npm | Only the package lines are read, not the whole YAML. S5 |
| `composer.lock` | Packagist | |
| `poetry.lock`, `uv.lock` | PyPI | Names in PyPI's normal form |
| `requirements.txt` | PyPI | **Not a lock file.** Only lines with `==` count; the page gives the number of the others |
| `Cargo.lock` | crates.io | |
| `go.mod` | Go | The versions it names; the page says it is not the full list |
| `Gemfile.lock` and others | | "Not read yet" |

**One check for all formats**, after the reader and again in the OSV client: a strict pattern and length for each ecosystem's names, and for versions letters, digits and `. + - _ ~ !`, at most 128 (no `/`, `:`, `@` or space). What does not pass is counted as "not checked" and is never sent, stored, logged or shown. "Fixed in" versions from OSV pass the same check; ids match `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` **before** they go into a request path.

**Another package source.** `requirements.txt` with `--index-url`, `-i`, `--extra-index-url` or `--find-links` other than PyPI's: **nothing** is sent, and the page says "This file uses another package source". The address is never shown or stored. Since the third security review the file is read only in a strict form (lines ending in `\n` or `\r\n` and no other control character, valid UTF-8, no other encoding named; a comment, one requirement, or known options without quotes, backslashes or `$`; a line is continued only for the `--hash` lines of `pip-compile`). Anything else: nothing is sent, and the page says "cannot read this file safely". In `go.mod` the file's own module, modules under the same host and owner as the app's repository, and replaced modules are not sent; the dialog of a Go app says that names of private modules are sent.

Small readers of our own in `internal/lockfile`, no new dependency, run in the child. At most 5,000 packages; more is "too large", not a part of the list.

**Left out, and counted on the page:** folders of the same repository, Git and file addresses, and packages whose lock file names a registry other than the public one. Their names are therefore **not** sent. Where the lock file does not name the registry, ServerDock cannot tell, so D1's sentence about private names stays.

### D5 — Asking and showing

- The client reaches fixed hosts over HTTPS through `internal/netpolicy`, without redirects, with time and size limits (as plan 0059 D2). Sent: ecosystem, name, version. Nothing about the app, project or server.
- One request may hold packages of several apps; an equal name and version is asked once. Page tokens are followed, at most 20 pages for a question. If not all questions were answered, the result is "Incomplete" and never "none".
- The text of a problem is fetched once and kept until its date changes; at most 200 texts in a run, the rest the next day, shown until then by id.
- Withdrawn records are dropped. The same problem under two ids is shown once (by its CVE).
- **Fixed in:** the fixed versions the record names for this package, at most three. ServerDock does not say which one suits the app. This avoids version rules for six ecosystems.
- **Severity:** the record's word, or "Not rated". No score is calculated.
- **Used in attacks:** from CISA's list when plan 0059's check is on, else "unknown".
- **Harmful packages** (ids that begin with `MAL-`): "This package is known to be harmful", always first.
- Packages only for development are marked when the lock file says so.

**Alerts:** one episode for each app (source `app_dependencies`), loud for harmful, used in attacks, or critical and high **with** a fixed version. Development-only packages never alert, except harmful ones. The alert holds the app's name, counts and at most three package names.

**"Copy for your AI"** copies package names, versions, ids and fixed versions. No code, variable, log or address. ServerDock calls no model (ADR 0053).

### D6 — What the user sees when it does not work

| Situation | Words |
|---|---|
| Off | "Not checked", never "No problems" |
| No lock file | "No lock file in <folder>. Commit one to use this" |
| File not readable or of an unknown version | "Could not be read", with the file's name and no content |
| Git refuses | "The repository could not be read, or its server did not answer", with the time of the last good check |
| OSV not reachable | Last findings, "Last asked 2 days ago" |
| Last good answer over 3 days old | "Unknown", old findings marked old |
| A newer deploy is not checked yet | "These results are for deploy 41. Deploy 42 is being checked" |
| Deploy newer than the check, nothing queued | "Deploy 42 is not checked yet", with the last error. "Is being checked" only while a job is queued or running |
| Commit not known | "Not checked: ServerDock does not know which commit runs. Build from a branch" |
| Another package source | "This file uses another package source" |
| Built on another server | "Not checked: this app is built on another server" |
| Waiting after a restore or a new repository | "Waiting for an administrator", with the reason and the button |
| Nothing found | "No known problems in 312 packages, asked today at 04:10. 3 packages were not checked" |

## Data model

Migration, next free number:

- `dependency_checks (service_id PRIMARY KEY → services ON DELETE CASCADE, enabled_by, enabled_at, deploy_id, commit_sha, file, whole_repo, packages BLOB, package_count, left_out, read_at, asked_at, error)`. `packages` is gzip JSON, a few tens of KB for each app. A row exists only while the check is on.
- `dependency_findings (service_id, osv_id, package, version, dev, first_seen)`, deleted with the check.
- `osv_records (osv_id PRIMARY KEY, modified, cve, summary, severity, fixed)`, summary at most 300 characters. Rows without a finding are removed daily.

In the state backup, because "on" is a decision. The row also holds the repository's address and this installation's id: when either differs, the check waits.

## Actions

| Action | Who | Token and MCP |
|---|---|---|
| `dependencies.status`: apps, states, counts | Read, only for projects the caller may see | Yes |
| `dependencies.findings`: one app's list | As above, with the right to change that project | Yes, also as a read-only MCP tool |
| `dependencies.set`: on or off | Administrator, session only | **No**: a token or AI must not start sending names out |
| `dependencies.check`: check now | Whoever may deploy the app; only when it is on | No |

Texts from OSV are cleaned, shown as text and marked untrusted in MCP answers. Links are built from the checked id only.

## The approved screen: what cannot be true

| On the screen | Fact | Smallest change |
|---|---|---|
| "names and versions … are sent" | Private names too, when the file does not say where they come from | D1's text |
| Turn on for every app | Not for image, upload or Compose apps | The reason instead of the button |
| "Checked at deploy N" | The check follows the deploy and may be behind | D6's row |
| "Highest severity" always | Not every record has one | "Not rated" |
| One fixed version | A record can have several | "Fixed in 4.17.21 or 5.0.3" |
| Images: "build server only" | Not built at all | "Not available yet" |

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | Names of private packages become known | Off by default, D1's text, other registries left out, name and version checks | Files that do not name the registry, and private npm packages on `registry.npmjs.org` itself |
| T2 | Google learns what an app runs, with its known holes, and the server's address | The same; nothing else is sent | This is the price of the check, said in the dialog |
| T3 | A lock file built to eat memory (whoever can push writes it) | Parsed only in the child; no TOML library; caps, depth, package and time limits; at most 5,000 problems in one check | One failed or incomplete check |
| T4 | A link in the repository to a secret of the builder | The refusal of `readconfig.go`, tested for each name | — |
| T5 | False or hostile text from OSV | Cleaned, text only, untrusted mark | A misleading sentence |
| T6 | Forks | Previews are never checked | — |

## Footprint

Idle: nothing, no timer. After a deploy: one short BuildKit run and one request or a few. BuildKit normally still runs (it stops 5 minutes after its last use) and so stays up to 5 minutes longer on the server; written in `docs/architecture.md`. The panel's peak does not grow with the file: parsing is in the child. Daily: about 100 bytes for each package and app. Database: under 100 KB for each app. Program at most +45 KB gzip, page at most +5 KB. The slim agent does not grow.

## Steps

| Step | Content | Proof |
|---|---|---|
| **S1** (S) | OSV client: batch, pages, texts, limits | Local false server; one real run by hand settles the batch size |
| **S2** (M) | `ReadRepoFiles` | Real BuildKit: missing, linked, folder, too large, private repository; memory and time noted |
| **S3** (M) | `internal/lockfile`: npm, Composer, Poetry, uv, requirements, Cargo, Go | Golden files, fuzz, peak memory |
| **S4** (M) | Tables, job, after-deploy and daily run, actions, alerts | A deploy is neither slower nor failed when OSV or Git is down; off deletes; token cannot turn on |
| **S5** (S) | pnpm and Yarn | Golden files of each format version |
| **S6** | Left out of this release (systems review) | The page says why |
| **S7** (M) | The page, "Copy for your AI" | Every row of D6; keyboard, 390 px, dark mode |
| **S8** (S) | Guide with pictures, website, Guide link, `docs/security.md`, ADR (next free number: what is sent to OSV, only on request), sizes | Guide rule met |

Plan 0059 S2 (shared `fetch`) and S3 (child, limits, unit check) come first. CISA's list is used when 0059's check is on; without it, "Used in attacks: unknown".

## Tests

- From the reviews: deep nesting in each format at 8 MB, one 8 MB string, 8 MB of real-looking packages, and the panel keeps answering; nothing sent contains `://` or `@` outside an npm scope (fuzz); each other-source and `go.mod` rule; app and root files both present; Off while the server holds its answer; empty commit; a missed deploy made up by the daily run.
- **What is sent:** a recorded request holds ecosystem, name and version only. With the check off there is no request at all. A package from a private registry is not in it.
- **Honesty:** half an answer, an error on page two, OSV down, a newer deploy: never "No known problems".
- **End to end:** a sample app with an old `lodash` is named with its fixed version; after the update and a deploy it is gone.
- **Rights:** a member of another project sees neither the app nor its findings.
- **1 GB server, by hand:** a deploy with the check on, free memory during the BuildKit run.

**Only a person can test:** a large real repository with several apps; a private registry; whether the dialog's words are understood.

## Guide

`docs/guides/app-dependencies.md`: what is sent and to whom, how to turn it on and off, which files are read, what is left out, how to update a package, and that "no known problems" does not mean safe.

## Reviews required

`security` (D1, D3, D4, actions), `systems` (D2, D6), `footprint` (S2, S3, S8), `accessibility` (S7), `reviewer`.

## As built (2026-12-29)

- After a restore the check waits through the restore mark, not the installation id: a restore keeps that id.
- A job asks about one app only.
- The app's page has no card of its own; the check is under ShieldDock.
- Open: `ReadRepoFiles` was proven with a real BuildKit for missing files, app and root copies and a link that leads out, not for memory and time on a large repository; no end-to-end run with a real app.

## Code review (security, 2026-12-29)

- A package is sent only when the file shows it is the public registry's, where the format records that: npm and classic Yarn need the address, pnpm a resolution that is a checksum only. pnpm, Yarn 2 and later, `requirements.txt`, Poetry and `go.mod` do not record it in every case; D1's sentence about private names covers them, and the dialog names them.
- "No known problems" needs at least one checked package and always gives the number left out.
- "Partial" and everything said of the findings (commit, folder, file, left out) is stored with the findings and changed only with them.
- Another folder counts like another commit.

## Review changes

| Review change | Where solved |
|---|---|
| sec 1: a repository can stop the panel | D3 (child, line reader, depth), T3, steps S3, tests |
| sec 2: check names and versions | D4 "One check", tests (S3, S1) |
| sec 3: private packages despite another source | D4 "Another package source", D6 (S3) |
| sec should 1, 2: new repository, restore | D1, D6, data model (S4) |
| sec should 3: T1 incomplete | T1, guide |
| sec should 4: page limit | D5 (S1) |
| sys 1: a missed check never made up | D2, D6 (S4) |
| sys 2: no commit | D3, D6 (S2, S4) |
| sys 3: app and root names collide | D3 (S2) |
| sys 4: Off while a job runs | D1 (S4) |
| sys should 1: S6 out | D3, steps |
| sys should 2: depend on less of 0059 | Steps note |
| sys should 3: daily limit | D2, D5 |
| sys should 4: BuildKit time | D2, footprint |
| sys should 5: restore notice | D1, D6 |

## Questions for the maintainer (answered as recommended)

1. **Who may turn it on?** Recommended: administrators only, because names leave the server. Project members with the right to deploy may press "Check now".
2. **Ship first without apps that are built on another server (S6)?** Recommended: yes, if the agent's limit proves too small. The page then says why.

## Code review (systems, 2026-12-29)

| Review change | Where solved |
|---|---|
| 5: "ok" with nothing or another folder checked | the security review's changes (`resultCount == 0` is incomplete; folder compared with the commit) |
| 6: one text threw the answer away | findings and `asked_at` are written first, each text as it arrives, one that fails is skipped, reading stops 30 s before the job's limit, the alert is looked at after; `deps.TestTextsStopBeforeTheJobsLimit`, `TestOneTextThatCannotBeReadHidesNothing` |
| 7: priority | `low_priority = 1` |
| 9: alert tests | `deps.TestSwitchingOffClosesTheAlert` and the alert assertions beside it |

## Second review (security, 2026-12-30)

| Point | Where solved |
|---|---|
| 1: `requirements.txt` leaked with a BOM, a last line ending in `\`, a comment ending in `\` | `lockfile/lines.go`: the BOM is cut, the held line is read at the end, a comment is never continued, and every line is also looked at by itself; `TestReaders` |
| 2: a saved folder counted as what runs | the folder of the build that made the running image (`builds.source_dir`), else the saved one; `deps.TestAFolderThatIsNotDeployedDoesNotCount` |
| 3: two tests proved nothing | `security.TestTheAlertNeedsNoUpdateCheck` (nothing on CISA's list, and a Pro fix); `deps.TestNothingCheckedIsNeverNoProblems` looks on three days |
| 4: Ubuntu's list could change form silently | the parts must point at each other, and one vulnerability with a CVE must lead to a test of the file; `vuln.TestAListOfAnotherFormIsRefused`. The five releases' real lists were accepted |
| dialog | one sentence more, Poetry named |
| recommended: names that are never sent | `dependencies.set` takes `never_send` (at most 20 beginnings), stored in `dependency_checks`, applied before the list is stored, counted as not checked, kept through a restore and a new repository; `deps.TestNamesThatStayHereAreNeverSent` |
| should | an app that no longer builds from Git closes its alert (since the third review: only once a deploy no longer runs what was built from Git) and can be switched off; tests for the disk reserve, old `read-*` folders, an unread file, unfinished dpkg states and `CISARead`; a pnpm proof ends with its entry |

## Third review (security, 2026-12-31)

| Point | Where solved |
|---|---|
| required 1: `requirements.txt` could name an index unseen (other line ends, quoted or split options) | the strict form (`lockfile/lines.go`): anything outside it sends nothing, "cannot read this file safely"; `lockfile.TestARequirementsFileOutsideTheStrictFormSendsNothing`, `TestARandomlyHiddenIndexIsNeverMissedSilently`. Also checked once against pip 24.0's parser with 300,000 random files: none that it read named an index to pip |
| required 2: removing the Git source closed the alert of the running build | the alert stays until a deploy no longer runs a Git build, and the page says so; `deps.TestTheAlertStaysWhileTheGitBuildStillRuns` |
| required 3 | plan 0059 |
| 1: `never_send` shown to every reader | only a signed-in administrator; `deps.TestOnlyASignedInAdministratorIsToldWhatIsNeverSent` |
| 2: PyPI runs of `-_.` in a beginning | joined; `deps.TestNamesThatStayHereAreNeverSent` |
| 3: `replace(` in `go.mod` | read; `TestReaders` |
| 4: `-r` | named in the guide |
| 5: a slow long continuation | lines are no longer joined |
| 6: an OSV answer with another word for problems | a result with an unknown field is no answer; `deps.TestAnAnswerWithAnotherWordForProblemsIsNotAnAnswer` |
| 7: folder of a build row that was removed | open: after more than 50 newer builds the saved folder is used. It needs the folder in the deploy snapshot |

## Fourth review (security, 2026-12-31) and systems review of the code

| Point | Where solved |
|---|---|
| security should 1: `--trusted-host` with a private host | counts as another source; `lockfile.TestReaders` |
| security should 3: an escaped path in a `replace` of `go.mod` | read as Go reads it; `TestReaders` |
| systems 6: no total limit on findings | 5,000 in one check, then incomplete and nothing more is asked; `deps.TestTheProblemsOfOneCheckHaveALimit` |
| systems optional: clock, words | an answer stamped ahead of the clock is old (`deps.TestAnAnswerFromAheadOfTheClockIsOld`); "or its server did not answer" |
| security minor 7: folder after more than 50 newer builds | **open**: the fix is the folder in the deploy snapshot |
