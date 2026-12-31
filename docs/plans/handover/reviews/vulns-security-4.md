APPROVED WITH 1 REQUIRED CHANGE

Fourth security review of `wip/vulns`, commit 32b9c095 (93c99171..32b9c095, without what came from `feat/phase-3a` 31e1e8e7). Everything was run on an export of that commit, not on the worktree, which the builder has changed since. "Shown" = run; "read" = from the code only.

# The three required points of the third review: solved

**1. Strict `requirements.txt` reader.** No accepted file was found that names an index to pip.
- Shown: about 65,000 random files (every line end Python knows, quotes, backslashes, continued lines, comments, shortened options, encodings, `--hash` lines) went through both pip 24.0's parser and this reader. In no case did pip take a private index or `--find-links` from a file the reader accepted.
- 11 files were accepted although pip refuses them; the four I printed had the option inside a comment.
- Read: BOM and encoding comments, and the 8 MB limit (the builder reports a larger file, it does not cut it).
- What still lets private names leave: SHOULD 1, and `-r`/`-c`, which the guide now names.

**2. Alert of a removed Git source.** It stays while the active deploy has a commit and closes after a deploy without one (`internal/deps/status.go:358`, test passes; read: only a Git build and a promotion write the commit into a snapshot). The page says that the old version still runs.

**3. Lists of another form.** The Ubuntu, Debian and CISA cases of the last review are errors now, and tests hold them. Shown for Ubuntu over five days with `comment` renamed: the last result and the open alert stay, the reason is on the page from day 1, and the state is "unknown" from day 4.

# REQUIRED

**1. When CISA's list is refused, no page says so (low to medium).** `internal/security/status.go:254` and the Vulnerabilities page.
Shown: with a much shorter CISA list, five days in a row give state `ok`, no reason, and "used in attacks" from the old list as if it were current. The error is only in `sources` of `security.status`, which no page shows. After 30 days the page says "Used in attacks: unknown", still without a reason. During that time a problem newly used in attacks raises no "used in attacks" alert. `docs/guides/vulnerabilities.md:38` says "the page says why". This matters more now, because the refusal no longer ends by itself.
Fix: when the CISA source has an error, return it with the vulnerability state and show one line, for example "CISA's list could not be renewed: <reason>. The one in use is from <date>." Test it with the shorter list.

# The deviation from plan 0059 (a list under half the size stays refused)

Safe, and better than the old rule: nothing closes on a shortened list, and off and on is a deliberate act of an administrator that forgets only the lists.
- **Distribution list: visible.** Reason on the page from day 1, "Unknown" from day 4 (shown).
- **End of support: visible.** The page shows the error (read).
- **CISA: not visible.** See REQUIRED 1.
- No notification is sent when a check is stuck; an administrator has to open the page. Acceptable for this release.

# The merge: no rule lost

Compared line by line with both parents: `main.go`, `member.go` (and `member.golden`), `sharedguard.go`, `held.go`, `previewguard.go`, `maintenance.go`, `jobs.go`, `system.go`. Every rule of both sides is there. In `kinduser_test.go` the one new line is right: `shown` asks for a session and for an administrator. In `server.go` the only lines that differ from our side are ones that phase-3a changed. The migrations are 0041 and 0042, and the newer-schema test was moved to 43.

# Minor 7 (folder after more than 50 newer builds): may wait

It needs more than 50 builds after the one that runs, and a changed folder that was not deployed. Then the wrong folder of the same, approved repository is read, and an alert could close wrongly until the next deploy. No other repository or app is reached beyond what the dialog already says. Keep it in the plan as open; the right fix is the folder in the deploy snapshot.

# SHOULD

1. `--trusted-host pypi.acme.test` is accepted and the names are sent (shown; `internal/lockfile/lines.go:432`). It is not an index, but it is only written for a private one, set for example in `pip.conf`. Accept only `pypi.org`, `files.pythonhosted.org` and `pypi.python.org`; treat any other host as another source. One small condition.
2. The reason "much shorter than the one before" does not say what to do. Add "Turn the daily check off and on to accept it."
3. `go.mod`: a replaced module written with an escape in quotes (`"git.acme.t\x65st/s"`) is read by Go but not by us, and its name is sent (shown). Nobody writes this by accident; `strconv.Unquote` for a quoted word would close it.

# Not checked

- The builder's commits after 32b9c095.
- Real lists, a real OSV request, newer versions of pip than 24.0, BuildKit, systemd, browser tests, accessibility.
- The code that came from `feat/phase-3a`, and the generated API files of the merge.
- The whole test suite.

Run: all unit tests of `security`, `vuln`, `lockfile`, `deps`, `actions`, `store`, `mcp`, `child`, and selected ones of `deploy` and `cmd/serverdock`: all pass.
