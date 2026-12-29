# Plan 0061 — Known vulnerabilities in app dependencies (Phase 3C: C4)

**Status:** DRAFT, for review. Nothing built. **Author:** AI · **Date:** 2026-12-29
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

Turning off stops the requests at once and deletes the stored list and findings. What was already sent cannot be taken back, and the dialog says so.

### D2 — When it runs

A job of its own, kind `deps_check`, in `jobs.LongKinds`: never beside a build or backup, 5 minutes at most.

| When | What it does |
|---|---|
| Turned on, or "Check now" | Reads the lock file at the commit that runs now, then asks |
| After a successful deploy with a new commit | The same. **After** the deploy, so it can neither delay nor fail one |
| Daily, as housekeeping task `dependency_check` | Asks again with the **stored** list, without Git. New problems appear for old code |

Several jobs waiting for one app become one. Going back to an earlier deploy counts as a deploy.

### D3 — Reading the lock file

`ReadRepoFiles`, a sibling of `ReadRepoFile`: fixed names, one BuildKit run, one `COPY` line for each name with the same pattern trick, so a missing file is not an error. **To be proven (S2)** with several names, and that the commit already fetched is not fetched again.

- Looks in the app's build folder, then in the root of the repository. From the root the page says "This file covers the whole repository".
- At most 8 MB for a file and 16 MB in all, written to a temporary file, not held in memory. The cap of `serverdock.toml` stays as it is.
- Only the exact commit of the running deploy. It is never a newer one of the branch.
- The Git token is used as in a build and never leaves the builder.
- **Apps built on another server:** the file has to come back through the agent's connection. Whether its limit allows 8 MB is **to be proven (S6)**. Until S6 the page says "Not checked: this app is built on another server".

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

Small readers of our own in `internal/lockfile`, no new dependency. JSON is read as a stream. At most 5,000 packages; more is "too large", not a part of the list.

**Left out, and counted on the page:** folders of the same repository, Git and file addresses, and packages whose lock file names a registry other than the public one. Their names are therefore **not** sent. Where the lock file does not name the registry, ServerDock cannot tell, so D1's sentence about private names stays.

### D5 — Asking and showing

- The client reaches fixed hosts over HTTPS through `internal/netpolicy`, without redirects, with time and size limits (as plan 0059 D2). Sent: ecosystem, name, version. Nothing about the app, project or server.
- Page tokens are followed to the end. If not all questions were answered, the result is "Incomplete" and never "none".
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
| Git refuses | "The repository could not be read", with the time of the last good check |
| OSV not reachable | Last findings, "Last asked 2 days ago" |
| Last good answer over 3 days old | "Unknown", old findings marked old |
| A newer deploy is not checked yet | "These results are for deploy 41. Deploy 42 is being checked" |
| Nothing found | "No known problems in 312 packages, asked today at 04:10. 3 packages were not checked" |

## Data model

Migration, next free number:

- `dependency_checks (service_id PRIMARY KEY → services ON DELETE CASCADE, enabled_by, enabled_at, deploy_id, commit_sha, file, whole_repo, packages BLOB, package_count, left_out, read_at, asked_at, error)`. `packages` is gzip JSON, a few tens of KB for each app. A row exists only while the check is on.
- `dependency_findings (service_id, osv_id, package, version, dev, first_seen)`, deleted with the check.
- `osv_records (osv_id PRIMARY KEY, modified, cve, summary, severity, fixed)`, summary at most 300 characters. Rows without a finding are removed daily.

In the state backup, because "on" is a decision. After a restore elsewhere the check stays on and says so.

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
| T1 | Names of private packages become known | Off by default, D1's text, other registries left out | Files that do not name the registry |
| T2 | Google learns what an app runs, with its known holes, and the server's address | The same; nothing else is sent | This is the price of the check, said in the dialog |
| T3 | A lock file built to eat memory (whoever can push writes it) | Caps, streams, package limit, time limit; no command gets a name from it | One failed check |
| T4 | A link in the repository to a secret of the builder | The refusal of `readconfig.go`, tested for each name | — |
| T5 | False or hostile text from OSV | Cleaned, text only, untrusted mark | A misleading sentence |
| T6 | Forks | Previews are never checked | — |

## Footprint

Idle: nothing, no timer. After a deploy: one short BuildKit run and one request or a few. BuildKit may have stopped by then and is started again; its memory and time on 1 GB are **to be proven (S2)**. The panel's own peak while reading an 8 MB file: at most +20 MB, **to be proven (S3)**; if it is more, reading moves into plan 0059's child. Daily: about 100 bytes for each package and app. Database: under 100 KB for each app. Program at most +45 KB gzip, page at most +5 KB. The slim agent, close to its ceiling, may grow by at most 10 KB in S6.

## Steps

| Step | Content | Proof |
|---|---|---|
| **S1** (S) | OSV client: batch, pages, texts, limits | Local false server; one real run by hand settles the batch size |
| **S2** (M) | `ReadRepoFiles` | Real BuildKit: missing, linked, folder, too large, private repository; memory and time noted |
| **S3** (M) | `internal/lockfile`: npm, Composer, Poetry, uv, requirements, Cargo, Go | Golden files, fuzz, peak memory |
| **S4** (M) | Tables, job, after-deploy and daily run, actions, alerts | A deploy is neither slower nor failed when OSV or Git is down; off deletes; token cannot turn on |
| **S5** (S) | pnpm and Yarn | Golden files of each format version |
| **S6** (S) | Apps built on another server | 8 MB through a real agent; an old agent gives a plain reason |
| **S7** (M) | The page, "Copy for your AI" | Every row of D6; keyboard, 390 px, dark mode |
| **S8** (S) | Guide with pictures, website, Guide link, `docs/security.md`, ADR (next free number: what is sent to OSV, only on request), sizes | Guide rule met |

Plan 0059 S2 and S5 come first (shared `fetch`, CISA, alerts).

## Tests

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

## Questions for the maintainer

1. **Who may turn it on?** Recommended: administrators only, because names leave the server. Project members with the right to deploy may press "Check now".
2. **Ship first without apps that are built on another server (S6)?** Recommended: yes, if the agent's limit proves too small. The page then says why.
