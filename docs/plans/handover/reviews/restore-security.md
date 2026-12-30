UNFINISHED (stopped when Phase 3 was paused). Verdict so far: CHANGES REQUIRED

Security review of restore from the dashboard (S4 to S7), a8fc735..b4d2b2e. Line numbers are those of b4d2b2e. The worktree moved on during the review (merge, then uncommitted edits by somebody else); those edits were not reviewed. "Reproduced" means a throwaway Go test outside the repository, run on 50d8520 or later, where `internal/restore` was the same as in b4d2b2e except, for case 2, uncommitted edits to other files (compare.go had none). The tests are kept beside this file, in `restore-security-proofs.go.txt`.

No way in was found for a stranger, a member, an API token, an MCP client or a webhook.

## Required so far (most serious first)

1. **A prepared backup can hide an administrator from the practice run.** Reproduced. `internal/statebackup/restore.go` `examine` (336), `Stage` (602).
   The database keeps any trigger it brings. A trigger "after an `auth.login` audit row, insert an administrator" was not shown: "Who can sign in" named only the owner. After the restore the first such row made the hidden administrator. It needs a victim who restores somebody else's file with that person's passphrase; docs/security.md accepts such content in general, but the page's list is then false.
   Change: after migrating, in both `examine` and `Stage`, compare tables, views, triggers and indexes in `sqlite_master` with those of a fresh database of this version, and refuse a difference. Say "Restore only a backup that you made" on the page at the upload, not only in the guide. Test with an extra trigger and an extra view.

2. **An app opens to everyone without being named or needing the tick.** Reproduced. `internal/restore/compare.go` 225 (`opens`).
   The "only these" query ignores `app_guard.enabled`. Case: `shield off` was on when the backup was made, the rule stayed stored, and protection was switched on again later. The restore brings back "off" and `opens` does not name the app.
   Change: count a rule only where `ifnull(app_guard.enabled, 1) = 1`, as `WriteRestricted` does (`internal/deploy/guardactions.go`), and the same for the allow rules. Test each reason of `opens`.

3. **The restored audit log can name the wrong person.** Reproduced. `internal/statebackup/restore.go` `recordRestore` (739, 762).
   The row carries the user id of the replaced database. `users.id` is not raised. An administrator (id 2) added after the backup restores it; the next person added gets id 2, and the row "restored by user 2" now means that person.
   Change: put the username from the replaced database into the row's arguments, and use the user as actor only when the restored database has the same id, name and creation time; otherwise `system`. Raising the next user id also works.

4. **Removing the person or ending the session does not stop a restore.** Reproduced for a removed person. `internal/restore/web.go` `restore` (829), before `Gate.Close` (874).
   The alert goes out, then the job may wait 10 minutes for other jobs. It runs as a system job, so ending the session does not cancel it, and no cancel was found in the page. An administrator who reacts to the alert cannot stop it.
   Change: just before closing the gate, check that the session exists and its user is still an active administrator; otherwise stop with "Nothing was changed". A cancel button is better still.

5. **The tests do not hold the main protections.** With each of these removed, `go test ./internal/restore` still passed: the tick for open apps, the supervised check, the 30 minutes of a practice run, "this job belongs to this process", counting wrong passphrases at the restore, the limit at the restore, the `state.restore_started` row, the alert, the free-space check, refusing a second restore while one is pending, closing the gate, the whole `opens` list, the sign-in list, and role changes. Removing the administrator check in `putStateArchive` also passed the state archive and matrix tests of `internal/api` (the rest of that package was not run).
   Change: one test each. This batch ran before edits to `web.go` were seen in the worktree, but it was not repeated on a clean copy.

## Should
- The Overview's recent activity leaves out every `state.*` row (`internal/deploy/activity.go`, `activityAudit`), so a restore is not seen there. Add start, recorded and returned.
- "Who can sign in" is left out when it is empty (`web/src/lib/restore.ts`, `groups`), and people who can no longer sign in, perhaps the one restoring, are not named. Say both.
- A changed site login password is not in `opens` (reproduced: not named); only the general sentence covers it.
- `examine` 338: an archive that states schema 0 is treated as a kept state and skips the audit head check. Pass "kept" explicitly.
- `Compare` reads all names into memory without a limit; the service has `MemoryMax=384M`. By reading only: a prepared database with huge names could kill the server during the practice run.
- The page prints `state back` without saying that ServerDock must be stopped first; the command refuses until it is. The guide says it.
- A cancelled queued restore would keep its passphrase in memory until the next call that looks at it (`aboutToStart`, 208).

## Read, nothing found
- Upload route: session only, CSRF, administrator role, id bound to the session, exact size, pace and total time, 0600 file with a server-made name.
- Unpacking: no compression, no links, fixed names, entry and size limits, authenticated whole before anything is written.
- Storage copy: checked against the recorded size and SHA-256.
- Passphrase: `sd:"secret"` inputs; not in the job payload, journal, audit arguments or log lines read. Not in any file of the data directory (existing test).
- Restore and go back: session only, administrator, one-time code used up, typed name; wrong codes count towards ending the session.
- Sessions, API tokens, invitations and queued jobs of the backup end before it is placed.
- Signed-out page: shows a sentence only from that browser's own `sessionStorage`; strangers learn nothing. RestoreNotice is asked for by administrators only.
- `sudo -u serverdock serverdock state back`: refuses while the server runs, and asks before opening restricted apps.

## Not looked at, or not finished
- The uncommitted edits in the worktree and everything after b4d2b2e.
- Seven further test-strength checks (key setting cap, file changed after the try, open apps computed again, key files, credentials, two controls): the worktree changed during that run, so its results do not count. The repeat on a clean copy of b4d2b2e was stopped before it ran.
- Uploads replaced while still being sent, and disk use by several at once: only thought through, not tested.
- Sign-in and writes during the trial after the restart; the real systemd and browser runs.
- The generated API description, the guide's pictures, and a full comparison of the page with plan D4.
