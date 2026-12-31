APPROVED WITH REQUIRED CHANGES (7)

Systems review of `wip/vulns` at 32b9c095 against 31e1e8e7 (plans 0059, 0061). "Shown" = run in a private copy, since deleted; the worktree is unchanged. "Read" = from the code only.

# REQUIRED

**1. Debian: wrong fixed versions, and the kernel advice is wrong for almost every row (high for Debian servers).** `internal/vuln/debian.go:111` and `:195` (`branchFix`), `:142`.
The list's fourth flag, `F` ("a fix exists" for this release), is described in the file's comment and never read. `branchFix` knows a fix of this release only by `debNNu`, which Debian's kernel versions do not have (`6.12.123-1`); otherwise it gives unstable's version.
Shown with today's real trixie list and a running 6.12.43 kernel: 7,162 findings, 7,145 with a fix such as `7.3.10-1`. With 6.12.123-1 installed and not running, "Needs a restart" appears 0 times. A waiting 6.12 kernel is below 7.3, so it reads "not among your waiting updates".
Also shown: with every source package of trixie at its newest version, 3,235 findings have a "fix", none of them flagged `F`: the fix is only in unstable. The page then says "Check for updates again", for ever. A high one would also raise a loud alert that no update can close.
Fix: without `F`, `Fixed` stays "". With `F`, take the lowest listed other version above the installed one, else unstable's. Tried: 6,799 kernel findings get a fix, all 6,799 say "restart" with 6.12.123-1 installed, the 3,235 become 0, and the package's tests pass. Add a kernel case with a real row to the tests.

**2. A new problem used in attacks can stay silent (high).** `internal/security/alerts.go:512-516`.
`security_used_alerted` is cleared only when nothing urgent is left. Shown: day 1 one used and one high problem (alert); the used one is fixed, the high one stays; days later another used one appears: no alert.
Also shown: when CISA's list was not read (`UsedKnown` false), `used` is 0 and an open "used in attacks" alert closes after two runs. Unknown must not close (D7).
Fix: return before `Observe` when `!bad && !v.UsedKnown`; run the `used == 0` case only with `v.UsedKnown`, and clear the mark there always. Tried: both hold and the tests pass. Simpler still: always observe "used" as an episode of its own; then the mark and the look through open episodes can go.

**3. The first night after the update can flood, with the check off (medium).** `internal/security/support.go:96`, `alerts.go:97-119`.
One loud alert for each database past its date, plus Docker and the system. Shown with 70 PostgreSQL 14 databases and the check off: 64 loud alerts, all 64 shared episode slots full, and the next alert of another source (`host_check`) was dropped. The hourly limit of 30 notifications is shared too.
Fix: one episode for each product and version ("PostgreSQL 14: support has ended (12 databases)"), key `database:postgres:14`. `closeGone` then works the same way.

**4. A check that stops working tells nobody (medium).** `alerts.go:21`, `status.go:219-246`.
Shown: the list fails for 30 days: state "unknown" with the right reason, 0 alerts. An administrator who switched it on to be warned hears nothing. The same holds for an old service file, too little memory and a refused list.
Fix: one **quiet** episode under its own key ("The daily check has not worked since ...") when the check is on, the system is supported and the state has been unknown for more than 3 days (`maxFetchAge`); closed when it is ok, or off.

**5. The refused shorter list (the deviation): keep the rule, show it better (medium).** `check.go:255-258`, `status.go:241-245`, `web/src/routes/(shell)/shield/vulnerabilities/+page.svelte:123-127`.
- *Is refusing right?* Yes. Taking it on the third day closed alerts silently.
- *Does it heal by itself?* Only when the publisher's list is again at least half as long, or the server gets another release. Otherwise never. After 3 days the state is "unknown" for good, though the publisher is healthy.
- *Does an administrator see it?* The distribution's list: yes, on the page at once, as "The last download failed: refused: ...". The remedy (off and on) stands only in the guide. CISA's list: **no**. Shown: state ok, no reason, "used" known. `security.status` has `sources[].error`, but no page uses it. After 30 days the page says "Used in attacks: unknown" without a reason. End of support shows its error.
Fix: for `whyShorter`, add to the reason "If this stays so, turn the daily check off and on to accept the new list." Show the errors of all sources on the Vulnerabilities page. Point 4 covers the silence. No new button is needed.

**6. A lock file can make the panel hold and write without a limit (medium).** `internal/deps/osv.go:176` (500 for each package, no total), `deps.go:438-489`, `status.go:77`.
Plan 0061 promises "one failed check" for a file made to do harm (T3), but the answers are held in the panel. Shown with 5,000 entries and a false OSV that gives 3,000 problems a page: 600,000 findings, 500 MB peak in the test process (the false server included), 76 MB in the database, **another write waited 15 s**, and each `dependencies.status` took 8 s. The size of real OSV pages was not checked; a normal app has some hundreds of findings.
Fix: stop at a total of, say, 5,000 refs and set `complete = false`; the state is then "incomplete".

**7. A hung Docker blocks ShieldDock's Overview (medium; read).** `support.go:146-152`, `web/src/routes/(shell)/shield/+page.svelte:114`.
`security.status` inspects up to 200 images one after another, each with a 30 s limit and no limit in all. The Overview awaits it before it shows anything, so the allowlist and server checks are hidden for minutes, just when they are needed. The failed ones then read "The image does not say", which is not true.
Fix: one limit of about 10 s for all images; after the first failure the rest say "Docker did not answer". On the Overview, load this card after the others are shown.

# OPTIONAL

1. **Clock ahead once.** `last_good` in the future counts as fresh. Shown: 60 days ahead for one run, then no end-of-support download in the next 20 days. `asked_at` has the same fault: an app's old answer stays "ok" (`deps/status.go:232`; read). Treat a time more than a day ahead as old.
2. **Disk full** (read). In `keep` and `small` a failed write ends the job without a reason on the page, and a failure at CISA's file stops the distribution's list too, against the comment at `check.go:147`. Store "the list could not be stored" and go on.
3. **Time** (read). Three downloads of 3 minutes and two reads of 5 are 19 minutes, over the job's 15; then nothing is recorded. Do not read again after `ErrTime`.
4. **Words.** "The repository could not be read" also covers an enrolled server that is offline and a builder that does not start (`deps.go:295`, `lockread.go:46`). Say "or its server did not answer".
5. **Debian's guide.** In today's two lists no row is both high and flagged `F`. On Debian the alert comes in practice only from CISA's list. Say so in the guide.
6. After automatic updates the page says "unknown: the installed packages changed" until the next daily run (known, in the plan). Honest, but frequent.

**What can be removed**
- The eight `result_*` columns and their fields: write the list and the findings in one transaction after OSV answered, and keep only `problem` when it did not. Cost: one more read of the repository when OSV was down. Cheap only now, before 0042 ships.
- `security_used_alerted`, see point 2.
- `sources[]` in `security.status`, if point 5 does not show it.
- Otherwise the size fits: one job kind each, no timer, no new module, `fetch` shared with netdata.

# LOOKED AT, NOTHING FOUND

- **Restart in the middle:** temporary files are removed at the next run; a stop between the new list, the result and the row reads as old or "not read yet", never as newer than it is. Findings are replaced in one transaction. A missed check after a deploy is made up daily.
- **Half a list, no internet, long outage:** refused or recorded; old results are marked old; unknown after 3 days (72 h for apps).
- **Jobs:** two waiting ones become one, `low_priority`, one lock key; off during a run is respected.
- **Migrations:** 0041 and 0042 only add tables. A database without the switch makes no request. An older backup is migrated before `HoldRestored` marks the app checks as waiting. Kept rows without files read "Not checked yet".
- **Tables:** `osv_records` is swept daily, findings go with the app, `security_sources` has three rows. `DATA/vulns` stays small and 64 MB of disk stay free.
- **Child:** limits on both sides, not started under 200 MB free or with an old service file; one failed check.
- **Enrolled servers and older agents:** no agent message changed; the pages say "on this server only"; an app built elsewhere is "not checked".

# NOT CHECKED

- v0.3.0 has no tag here: the upgrade was read, not run with a real v0.3.0 database. Going back to the older program after the migration was not looked at.
- A real OSV request, BuildKit, real systemd with cgroup v2, a real 1 GB server, a real full disk, browser tests, Ubuntu's real lists. Bookworm's list was only counted, not matched.
- Points 3 to 7: the fixes were not tried.
- The lock file readers (left to the security review) and the merge of `feat/phase-3a`.

Run: tests of `fetch`, `child`, `eol`, `deps`, `store` and the job tests of this part in the worktree, and `security` and `vuln` in the copy with the fixes of points 1 and 2.
