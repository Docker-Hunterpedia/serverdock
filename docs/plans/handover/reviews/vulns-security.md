UNFINISHED - stopped because Phase 3 is paused. Provisional verdict: APPROVED WITH REQUIRED CHANGES

Second review of `wip/vulns`, c9ff564..5cf320d. "Shown" = run on a private copy; "survived" = I broke the code and the package's tests still passed. "Read" = from the code only.

# State of the first reviews' required points

| Point | Code | Test fails without it |
|---|---|---|
| sec 1 other sources | solved for all named cases; three new leaks (1 below) | yes for the pip lines (`--find-links` and `-f` alone: survived), `::__archiveUrl`, port; that the owner reaches the reader: survived |
| sec 2 / sys 5 nothing checked | solved; alert stays open over 4 days (shown) | state: yes; alert: NO (3) |
| sec 3 partial | solved | yes |
| sec 4 / sys 5 folder | solved for a new deploy; not for a saved, undeployed folder (2) | yes, except "failed on this folder" (survived) |
| sec 5 dialog, action, guide | solved | dialog: a browser test checks the words (not run) |
| sys 1 form of the lists | partly (4) | closing tag, package/kernel tests, variables, no definitions, Debian rows, dates: yes. Objects, versions, unpacked limit, Debian problems: survived |
| sys 2 alert without update check | solved | NO (3) |
| sys 3 alerts that never close | solved in `security` | deleted database and "used" mark: yes; check off: not proven, my change did not compile |
| sys 4 kernels, Pro | solved | origins, foreign kernel: yes. `Run` setting the flavour: survived |
| sys 6 texts | solved | yes |
| sys 7 priority | solved | yes |
| sys 8 size | measured and written down; the ceiling is still exceeded and waits for an ADR | - |
| sys 9 child, merge tests | written; they found a real fault in the answer limit | not checked by breaking the limit |

# Required (so far)

1. **Private names are still sent from a `requirements.txt` that names another index.** `internal/lockfile/lines.go`, `requirements`. Shown, each sends `acme-secret 1.0`:
   - the file begins with a UTF-8 BOM and its first line is `--extra-index-url https://...` (Windows editors write this);
   - the last line ends with `\`: the held line is dropped at the end of the file, an index line and a package line alike, and not counted;
   - a comment ends with `\`: the index line after it is taken as part of the comment. By my knowledge of pip, not run here, pip does not continue comments.
   Fix: strip a BOM; handle the held line at the end; never continue a line that begins with `#`. Add all three to `TestReaders`.
2. **A folder that is saved but not deployed counts as what runs.** `internal/deps/deps.go`, `appQuery`. The commit is the running deploy's, the folder is the saved setting. Shown: `a` runs with a high problem, the folder is changed to `b` without a deploy, and three daily runs later the state is `ok` for deploy 1 with 0 problems and the alert of `a` is closed. Fix: take the folder from the build that made the running image (`builds.source_dir`), else the saved one. Test it.
3. **Two tests that prove nothing.**
   - `security.TestTheAlertNeedsNoUpdateCheck` passes with the old rule (`Action == ActUpdate`). Likely cause (read): the test list also has a problem used in attacks, which opens the alert. Use a high problem that is not in CISA's list; add one that needs Ubuntu Pro (`!it.Pro` also survived).
   - `deps.TestNothingCheckedIsNeverNoProblems` looks once, but closing needs two looks an hour apart. It passes when "incomplete" closes the alert. Look on three days.
4. **Ubuntu's list can still change form without an error.** `internal/vuln/ubuntu.go`. Shown, no error: `test_ref`, `criterion`, `criteria`, `class=` or `source=` renamed gives 0 findings; `os_release` renamed loses all kernel findings; `object_ref`, `state_ref`, `var_ref` renamed loses some. The check covers only the tail. Fix: also require definitions of class vulnerability with a CVE id whose `test_ref` names a known test, tests whose object and state resolve, and at least one kernel pattern. Add tests, also for the four that survived above.

# Should (so far)

- An app that no longer builds from Git keeps its dependency alert for ever (shown), and its row has no "Turn off" button (read). `closeGone` should close it.
- No test notices: the 64 MB disk reserve, removal of old `read-*` folders, a file that could not be read making the result incomplete, unfinished dpkg states, `CISARead`.
- The pictures `app-dependencies-list.webp`, `vulnerabilities-list.webp` and `end-of-support-list.webp`, used by the guides, are not in the commit.
- pnpm: the "proved" mark of an entry with an unreadable key passes to the next entry (shown with a made-up file). Reset it in `flush` also when there is no package.
- The dialog does not name Poetry; the guide and `docs/security.md` do.

# The decision: private names in files that cannot prove their source

**Opt-in, per app, with the plain warning is enough. No second tick, and do not leave the formats out.** A second tick asks the same question again and protects nobody; leaving them out would end the check for pnpm, Yarn 2+, Go and most Python apps. Conditions: change 1 is made (where the file does name another source, nothing may leak), and the dialog adds: "If this app uses private packages in such a file and their names must stay secret, leave this off."
Recommended, not required: a field in the same dialog, "Never send names that begin with" (`@acme/`, `git.acme.test/`), applied before the list is stored and counted as not checked. It gives people with private packages a usable check, and is cheapest while migration 0036 is unreleased. This part is judgement, not tested with users.

# Not looked at

- The second round of broken-code checks never ran: list hash before or after the reading, age of CISA's list, dated-release count, pnpm proof, folder in `AfterDeploy`, static folder in the query, "development only" alerts, the child's limit.
- Browser tests, the whole suites, BuildKit, a real systemd unit, a real OSV request, real lists; the merged work from `feat/phase-3a` in this range; accessibility changes beyond reading the diff.
- Whether pnpm, Yarn and Poetry write their files exactly as assumed was not checked against their sources.
