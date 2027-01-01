# Plan 0059 — Known vulnerabilities and end of support (Phase 3C: C1, C2)

**Status:** APPROVED, with the required changes of the security and systems reviews folded in (table at the end). Both open questions were answered as recommended. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), 3C. **Rules:** [features](../features.md) §15, [ADR 0007](../decisions/0007-telemetry.md), [ADR 0053](../decisions/0053-ai-through-mcp-only.md), [ADR 0054](../decisions/0054-root-helper-for-buttons.md). **Sister plans:** 0060 (SSH), 0061 (app dependencies). **Screens:** ShieldDock tabs Overview, Vulnerabilities and End of support of the approved mock.

## Goal

ShieldDock names the known vulnerabilities in this server's own packages, worst first. It marks those used in attacks and says whether a waiting update fixes them. A second page says when support ends for the system, Docker, databases and apps. Roadmap: Phase 3C, C1 and C2, v0.5.0.

**Done when:** a known old package is named with the update that fixes it, and without its source the page says "unknown".

## Out of scope

- Connected servers (3D). Every page says "On this server only".
- Packages inside container images (needs a build server; not built now). App dependencies: plan 0061.
- Installing only some updates. The existing button installs all waiting updates.
- Distributions other than Ubuntu LTS and Debian stable; packages from other repositories.
- A second program (`debsecan`, Trivy, `pro`), and any call to an AI provider.

## What exists

| Piece | Where |
|---|---|
| Waiting updates: name, from, to, security; at most 500 | `internal/checks/aptparse.go`, `hostupdates.go`; actions in `internal/hostupdate/` |
| Install all waiting updates, with the hash of the list seen | `host.updates_upgrade` |
| Daily work with switches, no timer of its own | `internal/housekeeping/housekeeping.go`, `cmd/serverdock/maintenance.go` |
| Downloads with a cap, no redirect, last error, old file kept | `internal/deploy/netdata.go` (`fetch`, `newNetdataHub`), `internal/netdata/files.go` |
| Outgoing requests to public addresses only | `internal/netpolicy` (`HTTPClient`) |
| A short-lived child of our own program | `cmd/serverdock/hostkeys_linux.go` (`execKeysChild`, `runBounded`) |
| One alert per episode | `internal/shield/episodes.go` |
| The system's name and version | `internal/checks/parse.go` (`ParseOSRelease`; it has no code name yet) |
| Database versions, and versions read from an image's own settings | `internal/databases/versions.go`, `agentops.ImageInfo.Engines` |

Nothing reads `/var/lib/dpkg/status`, compares Debian versions or knows a CVE today.

## The sources

Looked at on the web on 2026-12-29. All addresses are constants in the program, never a setting.

| Source | Address | Size and format | Licence |
|---|---|---|---|
| Ubuntu, **CVE file** | `security-metadata.canonical.com/oval/com.ubuntu.<release>.cve.oval.xml.bz2` | bzip2, OVAL XML. jammy 15.24 MB, noble 13.63 MB, resolute 7.06 MB | CC BY-SA 4.0 |
| Ubuntu, **PKG file** | the same folder, `….pkg.oval.xml.bz2` | 2.81, 2.28 and 0.83 MB. **Not described in Ubuntu's documentation** | the same |
| Debian | `security-tracker.debian.org/tracker/debsecan/release/1/<bookworm or trixie>` | zlib, plain text "VERSION 1", about 2 MB | To be proven (S1) |
| Used in attacks | `www.cisa.gov/sites/default/files/feeds/known_exploited_vulnerabilities.json` | JSON, 2.0 MB, 1,870 entries | CC0 |
| End of support | `endoflife.date/api/v1/products/full` | JSON, about 3.1 MB, all products | MIT |

Rejected: Ubuntu's USN file (2 MB, only what is fixed, so nothing about open problems); Ubuntu's OSV archive (73 MB for all releases); asking a service about each package (that would reveal the package list).

**What leaves the server:** its address and the release name in the file's name. CISA and endoflife.date get the same request from everybody. No package name, version or host name. User-Agent is "ServerDock".

## Design

### D1 — Off until one button is pressed

ADR 0007 and features §15 say nothing leaves unasked. The page starts with one card, "Turn on the daily check". It names the four hosts, what they learn, and the size of a day's download. After that it runs daily until switched off.

The switch is **not** a housekeeping switch (those are on unless stored off). It is a positive `meta` key `security_check_on`: absent means off. Its own action `security.set_daily` (administrator, session only) sets and clears it. A database from an older version makes no request. The end-of-support page works at once from the copy inside the program (D8).

### D2 — Download

**One job kind.** The daily housekeeping task `vulnerability_check` only **queues** the job `security_check` (as `auto_update` does); it downloads nothing itself, because a task is cut off after 10 minutes. "Check now", the daily run and the re-read after an update (D5, "without download") are that same job, in `jobs.LongKinds`, with one lock key and one total limit of 15 minutes. Two waiting ones become one. After a crash or restart in the middle nothing but the next run is needed; temporary files are removed at the start of a run.

- The `fetch` rules of `internal/deploy/netdata.go`: HTTPS, status 200, no redirect, a time limit of 3 minutes, public addresses only. They move to `internal/fetch`. Caps: 32 MB for Ubuntu, 8 MB for the others.
- The body goes to a temporary file, never into memory. The old file stays in force until the new one was read well.
- Only `If-Modified-Since` is sent, and only where the host gives `Last-Modified`. **No ETag is sent back**: it is a value the other side chooses and could recognise a server by after its address changed.
- A file is refused when it is cut, is for another release, or has under half the entries of the last good one **of the same release**. It is refused for as long as it stays that small, and the last good one is kept; switching the check off and on forgets the last one. No button. (Changed after the third security review: a list accepted on the third day could close alerts it had only stopped naming.) A list in which an expected part is missing is an error too: in Ubuntu's file a problem with a CVE, a priority and a criterion that names a test and its source, and a kernel version test with a version; in Debian's a name for every problem a row points at; in CISA's identifiers that begin with `CVE-` and names.
- **The content has its own date**, saved as `content_date`: the generator's time in Ubuntu's file, `dateReleased` in CISA's, `Last-Modified` for Debian. A file older than the last good one is refused. A 304 confirms the fetch, never the content's age.
- After a good read the distribution file is **kept**: reading again after an update needs no download.

### D3 — Read in a short-lived child

The panel starts `/proc/self/exe vuln-read-child` as `execKeysChild` does in **every** point: a fixed environment (`cmd.Env`), working directory `/`, bounded output, unknown fields refused. Paths and the release go in on stdin; strict JSON of at most 2 MB comes back on stdout. No network, no database, one at a time, 5 minutes at most. The child lowers its own priority (`setpriority`, nice 19): the unit has `NoExecPaths=/`, so no `nice` program can be started.

**The child does not start unless the installed unit protects the panel.** Under systemd's usual default, one process of the unit killed for memory stops the whole unit, and with it Caddy and every public port, until `Restart=always` brings it back. The template gets `OOMPolicy=continue` (built in Phase 3A, not here). A server updated by the button keeps its old unit, so the panel reads `/etc/systemd/system/serverdock.service` itself. Without the line: "Not checked: ServerDock's service file is from an older version", with the existing repair button. When ServerDock does not run under that unit at all (a container, a development run), there is nothing to protect and the child runs.

1. The child sets `GOMEMLIMIT` to 48 MB and ends with "too large" when its **private memory** (`RssAnon`) passes 96 MB.
2. That alone is not enough (a soft limit, and no check inside one XML token), so the **parent** reads the child's `RssAnon` from `/proc` and kills it at 96 MB. `RLIMIT_DATA` is not used (S1: the Go runtime reserves more than it uses).
3. The child raises its own `oom_score_adj` to 1000.
4. It does not start with under 200 MB of `MemAvailable`: "Not checked: too little free memory".
5. Ended by SIGKILL while the job's own limit has not passed = "too little memory". No second try before the next daily run.
6. Caps: 1 GB of unpacked bytes for each pass, 1 MB for one XML token or line.

If S3 shows that this is too weak, the next step is a root-made unit of its own for the child (own memory limit, no database). Not built now.

**Reading Ubuntu's file in two passes**, so that only what concerns installed packages is held. Pass 1 reads tests, objects, states and variables. Pass 2 reads the definitions and keeps those whose tests matter.

### D4 — Measure first, then choose Ubuntu's file

**S1 comes before S3 to S5** (S2 and S6 do not need the reader). It measures with the reader **linked into the real binary**, in a container limited to 1 GB and 1 CPU, for the CVE and the PKG file of all three releases: peak RSS, CPU time, unpacked size.

| | CVE file | PKG file |
|---|---|---|
| Problems without a fix | Yes | **Probably missing** (its generator leaves them out by default): to be proven |
| Description | Yes | No |
| Priority | Yes | Yes |

**Pass mark, set beforehand: private memory (`RssAnon`) at most 64 MB and at most 120 seconds of CPU.** Peak RSS is stated beside it: the program's file pages are shared with the panel.

- The CVE file passes: use it. The plan is written on this.
- Only the PKG file passes: use it, and the page says "Problems without a fix are not listed" and drops the "No fix yet" state.
- Neither passes: stop and come back to the maintainer. No larger limit is chosen quietly.

S1 also compares the findings with Ubuntu's `pro security-status` and Debian's `debsecan` on the same machine. Every difference is explained in the research note.

### D5 — Matching

- **Installed packages:** `/var/lib/dpkg/status`, readable without root. Only `install ok installed`. Name, version, source name and source version.
- **By source package.** Ubuntu's file already lists the binary names of each source. Debian's file is by source, with an extra list where binary names differ; the *source* version is compared.
- **Version order:** a new small package `internal/debver` (epoch, version, revision, `~`). About 80 lines, no dependency. Tested against `dpkg --compare-versions`.
- **Debian's rule** (fixed version for unstable, plus fixed versions of other branches) is written from the file's format. No code of `debsecan` (GPL) is copied.
- **Fixable now:** the waiting update's version is at or above the fixed version. When the update list is older than a day or cut at 500, the answer is "not known".
- **Needs Ubuntu Pro:** only when the source says so. The CVE file's text names the Pro product; whether that is reliable for each package is **to be proven (S1)**. Without it: "A fix exists, but it is not among your waiting updates".
- **Kernel:** the running kernel counts, not older ones that are only installed. A fixed kernel that is installed but not running: "Needs a restart".
- **From another repository** (Docker's own packages, for example): not in the source, so it is counted under "Not checked", with names.
- After a good update check or installation the child runs again on the kept file, so a fixed problem goes away the same day.
- `result.json` is written by temporary file and rename, with the list's date and a hash of the package file inside, so that an old result is never shown as today's.

### D6 — What is never said

"No known problems" appears only when the distribution's file was fetched well within 3 days, **its content is at most 7 days old**, and everything matched. Otherwise the state is "Unknown" with the reason and the time of the last good answer; old results stay visible, marked old. The Overview number is a dash, never 0.

| Situation | What the page says |
|---|---|
| Never turned on | "Not checked yet" and the button |
| Other or newer release without a file | "Unknown: there is no list for <name version>" |
| Download failed | Last results, "Last read 2 days ago", the reason |
| Older than 3 days | "Unknown. The last list is from …", results marked old |
| Content older than 7 days, or without a date | "Unknown. The publisher's list is from …", results marked old |
| CISA's content older than 30 days | "Used in attacks: unknown" |
| Old service file | "Not checked: ServerDock's service file is from an older version", with the repair button |
| Too little free memory | "Not checked: too little free memory", with the time of the last good answer |
| Child ended early | "The list could not be read: too little memory / took too long / not in the expected form" |
| CISA missing | "Used in attacks: unknown"; the rest works |

### D7 — Alerts

One new episode source `known_vulnerability`, looked at after each check. (Changed after the systems review: it has three keys. `used`: loud while a problem is used in attacks; not observed while CISA's list is unknown. `server`: loud while another problem is high or critical with a fix. `stale`: quiet when the check is on and has had no current answer for more than three days. The mark `security_used_alerted` is gone. While a `used` alert is open, a further problem adds no message.) As first written: **Loud** when a problem is used in attacks, or is high or critical **with a published fix** (not one that needs Ubuntu Pro). The waiting updates are not looked at: they are known only after somebody asks, and the alert would close by itself a day later. The daily task closes the alert when the check is off, and an end-of-support alert whose database is gone. The text gives counts and at most three package names. High or critical without a fix is shown, not alerted: nobody can act on it. A newly listed problem while the episode is open makes no second alert, except that the first "used in attacks" raises its own key once. `Unknown` neither opens nor closes an episode.

The words are the distribution's: "critical" is Ubuntu's priority. Debian gives low, medium, high or nothing; nothing is shown as "Not rated".

### D8 — End of support

**Dates.** A reduced copy (product, release, dates) is built into the program and carries its date. With the daily check on, the weekly download replaces it. The **whole** product list is fetched, so no request tells what is in use. It is read as a stream and only our fixed product list is kept, about 40 KB.

**What runs here:**

| Thing | How the version is known |
|---|---|
| Ubuntu, Debian | `os-release` |
| Docker | The version the panel already holds |
| Databases ServerDock runs | `databases.engine_version` |
| Node.js, Python, PHP and others in apps | The image's **own** settings (`NODE_VERSION`, `PYTHON_VERSION`, `PHP_VERSION`), read as `ImageInfo.Engines` is. Which official images set them, and that built apps inherit them: **to be proven (S6)** |
| Everything else | "Unknown". Never guessed from a name |

Read when the page opens, at most 200 images, no timer.

**States:** Supported; Ends soon (within **90 days**, features §15); Ended; Unknown. Alerts: one quiet episode for "ends soon", a loud one for "ended", for the system, Docker and databases (since the systems review one for each database product and line of releases, so that many databases do not fill the 64 places all alerts share). Apps only show on the page. One limit of 10 s holds for asking Docker about all images together.

- **Debian** has two dates. Debian 12's regular support ended on 2026-07-11 and LTS runs to 2028-06-30. Shown: "Long-term support until 30 June 2028", state Supported.
- **Ubuntu** shows the standard date, with "Ubuntu Pro extends this" as text. ServerDock does not know whether Pro is attached.
- A built-in copy older than 180 days: "These dates are from <date>", and "Supported" becomes "Supported, as of <date>".

## Data model

- Migration, next free number: `security_sources (source PRIMARY KEY, release, last_try, last_good, last_modified, content_date, entries, small_tries, error)`. The switch is `meta` `security_check_on`.
- Files in `/var/lib/serverdock/vulns/`: the distribution's file, a reduced CISA file, a reduced dates file, `result.json` (at most 2,000 findings and a count of the rest). All can be made again, so **none is in the state backup**.

## Actions

| Action | Who | Token and MCP |
|---|---|---|
| `security.status`: counts, times, sources, end-of-support list | Read. **Not in `memberApps`**: it names the apps and databases of all projects, so a member is refused (tested) | Yes, read only |
| `security.vulnerabilities`: the list | Administrator, risk read | Yes, with an administrator's token; also an MCP tool (features §15) |
| `security.check`: check now | Administrator, session only | No |
| `security.set_daily`: the daily check on or off | Administrator, session only | No |

The list helps an attacker, so members do not get it. Descriptions come from outside: cleaned with `agent.CleanText`, shown as text, marked untrusted in the MCP answer. No agent message changes.

## The approved screens: what cannot be true

| On the screen | Fact | Smallest change |
|---|---|---|
| A server picker with a second server | 3D | Remove it; "On this server only" |
| "Install N security updates", "Other waiting updates are not installed" | The job installs **all** waiting updates | "Install all N waiting updates (M fix a listed problem)". It opens the Updates page's own dialog |
| A plain sentence for each problem | Ubuntu's CVE file and Debian's have technical descriptions; the PKG file has none | The source's text, cut at 200 characters, under Details. CISA's name where there is one |
| "Checking the apps" as a step | No app is checked here | Remove it |
| Priority always there | Debian often has none | "Not rated" |
| "Ends in 10 months" as Ends soon | The rule is 90 days | Supported, with the date |
| Node.js, PHP and others always known | Only when the image says so | "Unknown: the image does not say" |
| Overview: SSH log and OSV lines | Plans 0060 and 0061 | Each line comes with its plan |

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | A false or changed list | HTTPS, fixed hosts, no redirect, size and entry checks. No signature is checked | Whoever controls the publisher can hide a problem or invent one. Nothing is installed because of a list |
| T2 | A file built to eat memory or time | Caps on packed and unpacked bytes, depth, entries; the child's own limits | One failed check |
| T3 | A bug in reading XML | Go's own readers, in a child. It is **not** a sandbox: it has the service's rights | Accepted; fuzz tests |
| T4 | Text that attacks the page or an AI client | Cleaned, text only, marked untrusted | A misleading sentence |
| T5 | The list in the wrong hands | Administrator only; never in alerts beyond three names | A stolen administrator token can read it |

No new port, secret or root right.

## Footprint

- **Idle: nothing.** No process, no timer. Results are read from the file when the page opens.
- Once a day: at most 17 MB of download, then one child, at most 64 MB of private memory for at most 2 minutes at the lowest priority. This is written in `docs/architecture.md` ("Background work").
- Disk: under 25 MB. The free-space reserve of 64 MB applies.
- Server program: at most +60 KB gzip, including the dates. Page: at most +8 KB gzip. Estimates; measured in S8. The agent gets nothing.

## Steps

| Step | Content | Proof |
|---|---|---|
| **S1** (M) | The reader inside the real binary, research note: both Ubuntu files, Debian, limits, Pro marks, Debian's licence, comparison with `pro` and `debsecan` | Numbers from a 1 GB limit against D4's pass mark. S3 to S5 wait for it |
| **S2** (S) | Shared `fetch`, sources, table, files, 304 | Tests with a local server: cut, redirect, too large, wrong release, half the entries |
| **S3** (M) | `internal/debver`, dpkg reader, child, its limits, the check of the installed unit | Same order as `dpkg` on 10,000 pairs; a child killed for memory leaves the panel running on real systemd |
| **S4** (M) | Ubuntu and Debian readers, matching, CISA, fixable, kernel | Golden results on cut real files; an old `openssl` is named with its update |
| **S5** (S) | Task, job, actions, alerts, MCP tool | Pin tests; one alert per episode; unknown never closes one |
| **S6** (M) | End of support: built-in copy, weekly file, versions from images | Each product against a real image; a clock set forward |
| **S7** (M) | Pages Overview, Vulnerabilities, End of support | Every row of D6; keyboard, 390 px, dark mode |
| **S8** (S) | Two guides with pictures, website, Guide links, `docs/security.md`, sizes | Guide rule met; budgets hold |

## Tests

- From the reviews: a database of the previous version makes no request; an old file, 304 for 8 days and a step backwards; a member refused `security.status`; the child's environment, directory and unknown fields; no start without `OOMPolicy=continue`.
- **Unit and fuzz:** version order, dpkg file (removed packages, `Source:` with its own version, cut file), OVAL and Debian readers, CISA, dates around 90 days, truncated bzip2 and zlib, unpacking bombs.
- **Integration:** containers of Ubuntu 22.04, 24.04, 26.04, Debian 12 and 13 with an old package held back; after the update the finding goes. A third-party package counts as "not checked".
- **Honesty:** each source missing on its own; no state says "none" or 0.
- **1 GB server, by hand:** a check while two apps run; `MemAvailable`, the panel's answer time, no kill in the kernel log.

**Only a person can test:** a server with Ubuntu Pro attached; whether the words are understood; a week of real daily runs.

## Guide

`docs/guides/vulnerabilities.md` and `docs/guides/end-of-support.md`: what is sent, where the words come from, what "unknown" means, what is not checked, how to turn it off.

## Reviews required

`security` (D1 to D3, actions, texts from outside), `systems` (D3, D4, D6), `footprint` (S1 and S8), `accessibility` (S7), `reviewer`.

## As built (2026-12-29)

- The kernel is matched by the source package of the running image, so another kernel flavour's findings are not listed.
- Debian: a later build on the same `debNNu` branch than a listed fix counts as fixed (debsecan looks for the listed versions).
- Open: the comparison with `pro security-status` and `debsecan`, Debian's data licence, and the test of the child under the real systemd unit.

## Review changes

| Review change | Where solved |
|---|---|
| sec 1: a list that stands still counts as fresh | D2 (`content_date`), D6, data model, tests (S2) |
| sec 2: who sees the end-of-support list | Actions; test (S5) |
| sec should 1: limit not only in the child | D3 point 2 and 6 (S3) |
| sec should 2: no ETag | D2 (S2) |
| sec should 3: child started as `execKeysChild` | D3; test (S3) |
| sys 1: old unit runs the child unprotected | D3, D6 (S3). The template line itself is built in Phase 3A |
| sys 2: a housekeeping switch is on by default | D1, Actions, data model (S2, S5) |
| sys 3: work does not fit a task | D2 (S5) |
| sys 4: measure the real binary, private memory | D4, D3 (S1) |
| sys 5: half the entries can lock | D2 (S2) |
| sys should 1: S1 blocks only S3 to S5 | D4 |
| sys should 2, 3: tell a kill; no second try | D3 point 5 |
| sys should 4: `result.json` | D5 |
| sys should 5: own unit for the child | D3, named only |

## Code review (systems, 2026-12-29)

| Review change | Where solved |
|---|---|
| 1: a list of another form must not give "none" | D2, D4: Ubuntu needs package and kernel tests, objects, versions, variables naming installed packages, the closing tag and at least one definition; past the unpacked limit is an error; Debian needs problems and rows; dates need ubuntu, debian and docker-engine with a date. Tests in `vuln` and `eol` |
| 2: the alert needed an update check | D7; `security.TestTheAlertNeedsNoUpdateCheck` |
| 3: alerts that never close | D7: `closeGone` in the daily task, the "used" mark cleared on off; tests in `security` |
| 4: Debian kernel, Ubuntu Pro origins, another kernel | finding field `flavour`; `UbuntuESM` and `UbuntuESMApps` are the distribution's; "the running kernel" is counted as not checked; tests in `vuln`, `security` |
| 7: checks ahead of people's work | both job kinds are `low_priority`; `jobs/security_test.go` |
| 9: missing tests | `child/child_test.go` (found that the answer limit was skipped; fixed), `jobs/security_test.go`, alert tests |
| should 1 to 5 | the packages' hash is taken before the reading; 64 MB stay free during a download; old `read-*` folders are removed; a file that cannot be written is said; the child says whether it read CISA's list; the list is read once per status; a distribution's `docker.io` is "unknown"; unfinished dpkg states are checked |

Still open: after automatic updates the page says "Unknown: the installed packages changed" until the next daily run.

## Code review (accessibility, 2026-12-29; also plan 0061)

| Review change | Where solved |
|---|---|
| required 1 to 3: a next step for every state | `NEXT_STEP` in `web/src/lib/security.ts` (details and Fix cell); the dependency dialog's "To fix" line and the harmful row; advice under "Ends soon" and "Ended" |
| required 4: unknown is never 0 | the filters show "?" and say so when empty |
| should 1 to 5 | not-checked count beside "no known problems"; "Off", "Not checked yet", "(old)", "(at least)"; `aria-disabled`, a running check, focus back to the row; the current ShieldDock tab scrolls into view; clearer words. Tests in `web/e2e/security-pages.spec.ts` |

## Questions for the maintainer (answered as recommended)

1. **Off until one button is pressed, or on from the start?** Recommended: off, as ADR 0007 says. On from the start would need that ADR changed.
2. **The install button installs all waiting updates.** Recommended: yes, and say so. Installing only some needs a new root job and can leave half-updated packages.

## Third review (security, 2026-12-31)

| Point | Where solved |
|---|---|
| required 3, Ubuntu: comment, severity, advisory, kernel test or `test_ref` changed form | `vuln/ubuntu.go`; `vuln.TestAListOfAnotherFormIsRefused` |
| required 3, Debian: problem lines changed | a wanted problem without a `CVE-` or `TEMP-` name is an error; `vuln.TestDebianProblemsOfAnotherFormAreRefused` |
| required 3, CISA: the identifier renamed | only `CVE-` identifiers, and a list without one or without any name is refused; `security.TestAListOfAttackedProblemsOfAnotherFormKeepsTheLastOne` |
| one rule | a much shorter list is no longer accepted on the third day (D2); `security.TestOlderAndShorterListsAreRefused` |

The five releases' real lists, CISA's and the end-of-life list of 2026-12-30 were accepted by the changed readers.

## Systems review of the code (2026-12-31)

| Required change | Where solved |
|---|---|
| 1: Debian's fixed versions and kernel advice | a fix only for a row with the `F` flag: the lowest other version above the installed one, else unstable's; `vuln.TestDebianKernelFixesAreThoseOfTheRelease`. Without the flag: "No fix yet" |
| 2: a new problem used in attacks stayed silent; unknown closed it | D7; `security.TestANewProblemUsedInAttacksAlertsAgain`, `TestAnUnknownNeverClosesTheAlert` |
| 3: one alert for each database | D8; `security.TestOneEndOfSupportAlertForAProductAndVersion` |
| 4: a check that stopped working told nobody | D7, `stale`; `security.TestACheckThatStoppedWorkingSaysSo`, `TestACheckThatWorksAgainClosesItsAlert` |
| 5: a refused list | the reason says what to do; the Vulnerabilities page shows each source that could not be renewed, with the date of the one in use (also the security review's fourth look); `security.TestASourceThatCannotBeRenewedIsSaid` |
| 7: a hung Docker blocked the Overview | one limit for all images, "Docker did not answer", and the page loads the card last; `security.TestAHungDockerDoesNotHoldTheStatus`, a browser test |
| optional | a time more than a day ahead counts as old; a list that cannot be stored is said and does not stop the others; the guide says what Debian's alert comes from. Not done: the job's time limit against downloads and reads that add up to more (review point 3 of the optional list) |
| not done | the eight `result_*` columns stay: writing list and findings at once would read the repository again after every time OSV was down and changes the states of the page, for a few dozen lines |
