# Handover: restore ServerDock from the dashboard (plan 0054, part A)

Phase 3 is paused. This is where the work on branch `wip/restore` stands.

## State

- Last code commit: `cf6c9f9` ("WIP Restore: review changes ..."). The commit before it, `50d8520`, is the last complete state.
- `go build ./...`, `go vet -tags e2e ./internal/e2e` and `vite build` work on `cf6c9f9`.
- **Do not merge it as it is.** No test ran on `cf6c9f9`, the Go and web type checks were not finished, at least one Go test is expected to fail (see below), and the security review of the second half has not arrived.

## Done and tested (up to `50d8520`)

- Plan 0054 part A, steps S1 to S7: keep apps added or deployed since the backup (S3), practice run, upload, restore job, go back, 7 day expiry, the restore page, notice, guide, security notes, decision 0063.
- The first security and systems reviews of S1 to S3: all changes done.
- `feat/phase-3a` (v0.2.1) is merged in. No new database migration; the next free number was 0036.
- Go tests of the touched packages on `50d8520`: all pass, except 8 tests in `cmd/serverdock` (SSH keys, terminal job, updates set job) that already fail when run as root.
- Before the merge: browser tests of the restore page passed (desktop, 390 px, dark), and `TestE2ERestoreAtStart` passed on real systemd.

## Half done in `cf6c9f9`, not tested

1. All 13 points of the accessibility review are written in the web code. New browser tests are in `web/e2e/restore.spec.ts`. They were never run, neither against the old page (to see them fail) nor against the new one. `svelte-check` found one error (a constant used before it was declared), which was fixed; the check was not run to the end after that. `npm run check`, `check:e2e` and `npm run build` (size limits) were not run.
2. Systems review: changes 1 to 5 and "should" 2 to 5 are written in Go and on the page. No new Go tests.
3. `internal/e2e/scenarios_restoreweb_test.go` (`TestE2ERestoreFromDashboard`, listed in `.github/workflows/install-e2e.yml`): the whole restore from the dashboard on real systemd with an in-memory S3 on the Docker bridge. It was never run: the release build for it failed once on a Go build cache error.

## Still open

- **Expected failure:** `TestSettleAfterAReturn` (`internal/restore/web_test.go`) writes a journal without the new `job` field. Add `Job: 9` there.
- Systems change 6: none of the tests is written (table below). Also tests for changes 1 to 5 (each refusal of `blocked`, the 10 minute wait, `Settle` with an older `done` and an older `returned` journal, the files of a try, `RehearseKept` with little space, a newer kept state).
- Systems change 2: add two failing restores in a row to the systemd scenario; the sites must come back.
- Accessibility point 5: run exactly the three go-back lines (stop, `state back`, start) in the systemd scenario. `state back` asks to type `back`, so use `runWithPTY`. Check the guide and `docs/security.md` for places that show the command without the stop and start lines.
- "Load" in systems change 1: `internal/restore/blocked.go` looks for jobs of kind `database_load` and `volume_load`. These kinds come with the load-data branch. After that merge, also refuse while the table `loads` has a row in state `waiting`, `arriving`, `ready` or `running`.
- Systems "should" 1: when the update button branch is in `feat/phase-3a`, merge it (conflicts expected in `server.go`, `maintenance.go`, `CHANGELOG.md`). Its wait of 10 minutes on a full disk must not apply while a restore is on trial. Keep both `trial || restoreTrial` conditions; its `return` after a failed `finish` stays before the gate opens.
- The guide picture `docs/guides/images/restore-from-s3-page.webp` is not taken. Guide text and pictures must match the new page.
- Screenshots check: `web/src` changed, so refresh from the CI artifact if the check says stale.
- Security review of `a8fc735..b4d2b2e`: not received.
- Plan S8 (1 GB server): read `memory.peak` of the unit's cgroup before and after one practice run, and `high` and `oom_kill` in `memory.events` (both must not rise). Write the numbers into `docs/architecture.md`.

## Next step

Fix the journal test, run `gofmt`, `go vet` and the Go tests of `internal/restore`, `internal/statebackup`, `internal/hostupdate`, `internal/api` and `cmd/serverdock`; then `npm run check`, `npm run build` and `restore.spec.ts` (desktop, phone-390, dark, forced-colors). Then write the missing tests, then the systemd scenario.

## Review 1: accessibility and operator use (on b4d2b2e), verdict "changes required"


## Review 2: systems and footprint (on a8fc735..b4d2b2e), verdict "approved with required changes"

Restore from the dashboard (plan 0054 S4 to S7), systems and footprint review of a8fc735..b4d2b2e. Later commits and uncommitted work in the worktree were not reviewed.

**Tried:** peak memory (one process, generated state); 19 deliberate breaks of `internal/restore/web.go` and `compare.go` against that package's restore tests. **Read only, not run:** everything else, so findings 1 to 5 come from the code. systemd, Docker and a real 1 GB server were not used. The start limit in finding 2 is calculated from the unit.

The core holds: slow work before the restart, one journal, the old state returns by itself, nothing runs at idle.

### Required before merging (most serious first)

#### 1. A restore can start during an adoption or an unfinished update
`internal/restore/web.go` `Restore` and `restore`; `internal/jobs/system.go` `EnqueueStateRestore`. Plan D2 says it is refused in both cases. The code only looks at queued and running *jobs* of four kinds.

- **Adoption.** Between two of its steps no job runs (that is why `updater.waitForAdoption` exists). The old app can be stopped and the new one not started yet. The restored database does not know the adoption, so nobody continues it or brings the old app back.
- **Update.** `update.json` can still say `trial` while the server is open: on this branch when `MarkDone` failed. The next start runs `update.Boot` first and counts it. If the restored state then fails its first try, the next start is attempt 3: `Rollback` puts the update's snapshot over the restored database, with the backup's `keys` and `pki`. The restore journal goes on with its second try on that mix. wip/updatebtn makes this rarer, but `rolling_back` or an unreadable file still has no guard here.

**Change:** one check, asked in `Restore` and again after `Sched.Pause()`: refuse when `jobs.AdoptionUnderWay` says yes or cannot be read, or when `update.json` is there and is not `Terminal`, or cannot be read. `maint.selfUpdating` is close, but it ignores a read error of the file. Test each case.

#### 2. Two failed restores in ten minutes leave ServerDock down, with all sites
`internal/restore/web.go` `Restore`; the unit's `StartLimitBurst=5`, `StartLimitIntervalSec=10min`.

A restore whose state does not become ready costs three starts: two tries and the return. The person tries the same backup again:

| Start | What |
|---|---|
| 1, 2, 3 | First restore: try, try, old state back |
| 4, 5 | Second restore: try, try |
| 6 | Refused by systemd. This was the start that returns the old state |

The proxy is in the same process, so every site is down until somebody runs `systemctl reset-failed`. A rolled-back update shortly before a failing restore does the same.

**Change:** refuse a restore, a go-back and an update while the last journal says `returned`, or the last update was rolled back, less than 10 minutes ago. Name the time from which it works. `Journal.Ended` and the archived update state have what is needed; no new state. Add the second failed restore to the systemd scenario.

#### 3. A restore that was cut off can be shown as a finished one
`Settle` and `Status` in `web.go`; the restore page.

The journal of the *last* restore stays. If ServerDock is killed while it prepares a new one, no new journal exists, and both places read the old one:
- the job gets the old restore's reason ("the restore did not finish: ..."), or "ended by a restart" instead of "nothing was changed";
- at b4d2b2e the page finds its session still valid, sets `job = 0`, which hides the failed job, and shows the old card: "Restored. ServerDock is as it was in the backup of <old date>".

The person believes the new restore worked. That breaks the rule "never claim success".

**Change:** write the job's id into the journal (`job`; older readers ignore it). `Settle` uses the journal's reason only for that job; any other gets "nothing was changed", except a job in a database that was put back. The page keeps its job id and shows that job's failure before the last result. Tests: `Settle` with an older `done` and an older `returned` journal; the page after a cut-off attempt.

#### 4. Fetched and uploaded files have no owner except a timer
`web.go` `fetch`, `drop`, `sourceExists`.

- Every try of a storage copy downloads a new file of up to 512 MiB and leaves it for an hour, also after a wrong passphrase. Five tries are five copies on a small disk.
- The hour counts from the upload, but a try counts for 30 minutes and the job may wait 10 more. Upload, try after 45 minutes, restore after 65: the file is gone. The page says "try it again", which fails too, because `sourceExists` looks at `done` and not at the file. Only a new upload helps, and nothing says so.
- The same can happen after the job has held up all deploys for 10 minutes. Nothing is changed then.

**Change:** a new try deletes the file of the try before it, unless a restore is pending; a failed try of a storage copy deletes its own. Start the hour again at each try and do not delete what a pending restore uses. `sourceExists` checks the file and says "upload it again".

#### 5. "Check going back" does not look at free space
`internal/statebackup/restore.go` `RehearseKept`. `Rehearse` and `StageKept` call `spaceFor`; this one does not. It writes the kept state twice, on the disk that the apps' databases use too. With little space it fills the disk for a moment and other apps get write errors.
**Change:** the size walk and `spaceFor` of `StageKept`, shared by both. One test with little free space.

#### 6. The tests pass with the important parts removed
19 breaks: 1 was caught (the scheduler's pause), 14 passed, 4 did not compile and say nothing.

| Passed although broken | Needed before merging |
|---|---|
| Writes are never closed before the state is prepared | Yes: assert that the gate is closed at the exit |
| Open apps are not computed again; the tick is not needed; the list of open apps is always empty | Yes: it is a security promise of D4 |
| A second restore is accepted while one is pending; a job of another process runs | Yes |
| Restore without a service manager is accepted | Yes: ServerDock would stay down |
| "Deployed since" and "roles that differ" are always empty | Yes: one filled row each in `TestCompare` |
| A try never expires; the hour timer does nothing; `Settle` leaves the files | With change 4 |
| No `state.restore_started` row | Yes, one assertion |
| The prepared folders are not synced | No test can show it; keep the comment |

No test sends a restore through `runServer`: the unit test calls `Boot` and `Done` itself, the browser test answers the actions itself, and the systemd scenario writes the journal by hand. So the wiring (settle order, clean exit, gate, jobs) is untested. Add one Go test: try, restore, `runServer` returns with exit 0, start again, go back. Let the systemd scenario begin with the action, not with a hand-written journal.

### Peak memory
Database 27 MiB (40,000 audit rows, 86,400 metric rows), archive 26 MiB, soft limit 64 MiB as in the server, `disablethp=1`. Anonymous memory of the process, read every 5 ms:

| | 1 CPU | 4 CPUs |
|---|---|---|
| Before | 8 MiB | 9 MiB |
| Try, peak | 83 MiB in 1.0 s | 80 MiB in 1.4 s |
| Passphrase check, peak | 79 MiB | 81 MiB |
| The job, peak | 79 MiB | 83 MiB |
| Afterwards | 16 MiB | 18 MiB |

So about **75 MiB more for about a second**, nearly all of it the key derivation. On top of the 80 MB idle tripwire that is about 155 MB: under `MemoryHigh` (256 MB). No child process is needed. This is a test process, not the whole server, and file cache is not counted. The three steps come one after the other.

**Still open (S8), on a 1 GB server with the unit:** read `memory.peak` of `/sys/fs/cgroup/system.slice/serverdock.service` before and after one try, and `high` and `oom_kill` in `memory.events`; both must not rise. Then write the numbers into `docs/architecture.md`, which has none for this yet.

### Should
1. **Merge with wip/updatebtn** (conflicts in `server.go`, `maintenance.go`, `CHANGELOG.md`). Its new wait on a full disk (10 minutes per failed start) also covers a restore's tries: about 20 minutes away before the old state returns. The return only renames, so do not wait while a restore is on trial. Keep both `trial || restoreTrial` conditions; its `return` after a failed `finish` must stay before the gate opens.
2. **An older backup with little space** is called broken: `examine` opens the scratch copy without `SkipPreMigrateBackup`, so a third copy is written, and its failure reads "its database failed a check". Set the option.
3. **A kept state from a newer version** gives the same wrong text, because its schema is taken as 0. Read it from the copy, as `StageKept` does.
4. **Two key derivations at once:** `Try` does not take the `kdf` lock, and between the two locks in `Restore` another try can replace the one that was confirmed. Compare `w.try` again under the second lock.
5. **A cancelled job** is shown nowhere on the page, which only knows `failed`.

### Checked, with nothing to change
| Case | Result |
|---|---|
| Killed while queued or preparing | Nothing changed; the next start deletes `new/`, `in/` and `tmp`. Only the text is wrong (change 3) |
| Killed after the journal is written | The next start goes on; what was written meanwhile is in the kept database |
| Journal write fails | On disk: it goes on. Not on disk: gate and scheduler open again |
| Power loss | Files and folders of `new/` are synced before the journal |
| Clean exit | Exit 0 and `Restart=always`; each wait for the scheduler, cron and reconciler has a limit |
| Running deploys and backups | Waited for, at most 10 minutes, then refused. Jobs queued meanwhile are lost with the replaced state, as documented |
| Older backup | Migrated before the restart. Newer: refused at the try |
| Restore against update, server update, server job | Excluded both ways, in one transaction |
| Stop and Start | Every app with a live version is held after a restore, so one stopped since the backup is not started. wip/stopstart merges its rule into the same place |
| Connected servers | Old certificates are revoked and named; servers that cannot be asked are listed |
| Apps newer than the backup | Stay, listed until a person decides |
| Go back | Same path; no second go-back; 7 days in the daily housekeeping |
| Idle cost | None: no loop; the hour timer exists only while there is a file |

Simplicity: no new service, dependency or setting. The size is justified.
