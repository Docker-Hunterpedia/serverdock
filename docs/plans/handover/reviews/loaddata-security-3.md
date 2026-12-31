CHANGES REQUIRED: one small point (a regression of the fix for point 2). The rest is approved.

Third security look at "Load data" (plan 0057), `ce548fcf..db0504a6`; line numbers are of `db0504a6`. "Run" means run in a copy of that commit, which is removed again.

## Required

### 1. LOW to MEDIUM. The end of a deleted app's upload stops the timer of the next upload
`internal/loads/loads.go:374-385` (`dropLocked`).

When the row is gone, `dropLocked` now goes on to `s.disarm()`. There is one timer, and it may belong to another file by then. Run with a small test: upload A arrives, its app is deleted, somebody begins and sends B, then A's request ends. Result: B is `ready`, its file is on the disk, and no timer is armed. Neither the daily sweep nor `settle` touches a `ready` row, so B stays in plain text until a restart, and blocks every other upload. If B was only begun, the one slot stays taken the same way. This breaks "or for an hour without use" in `docs/security.md`. Before this change `dropLocked` returned without touching the timer.

**Smallest fix.** In the branch without a row: call the `cancel` of this id, `s.remove(id)`, `return true`, and leave the timer alone. Test: as above, B's timer is still armed after A ended.

## The six points

| Point | Result |
|---|---|
| 1 HIGH, a state backup made during a load | Solved. `endOldAccess` ends every open load. `TestARestoredStateBackupSettlesNoLoad` goes through a real backup and restore; the same against a live MySQL (`TestIntegrationRestoredStateBackupTouchesNoDatabase`) run: passes |
| 2 the file of a deleted app | Solved for waiting, arriving and queued, with tests; one regression, see above |
| 3 rows in the database's log | Solved for Postgres. `TestIntegrationLoadLeaksNoRow` now reads the container's log; run for Postgres and MySQL: passes |
| 4 other roles in the database beside | Solved. `CONNECTION LIMIT 0` until the exchange, the old limit is set in its transaction, own rights of the database are named. `TestIntegrationLoadDatabaseBesideIsClosed` run: passes |
| 5 the two proofs | Solved. Not root: uid 70 for `pg_restore` and `psql`, 999 for `mysql`. All ten kill points run: pass |
| 6 the answer before the file is gone | Solved. The `loads` tests ran five times without a failure |

## The other changes

- **SHA2 instead of MD5:** right. The digests are compared only with each other, within one load, and are shown nowhere. 64 characters fit the limits of the lists.
- **The four lines in `sharedRules`:** `sharedNone` is right. A load moves no app to another project and brings back no variables; the apps it starts take today's values. `loads.cancel` and the volume job name no service, so the test does not ask for them. The test over all actions passes.
- **Opening to outside during a load:** refused, also while a cut load is being settled. Correction to my second review: a queued or running job of the database refused it before, too (`databaseIdle`). What was open was the settling after the job, and that is closed now.
- **Transaction ids of MySQL 9.7:** right; round trip with 9.7.4 run: passes.
- **`docs/security.md` on a deleted app's file:** true once the required point is fixed.

## The two known gaps: neither has to be closed before the merge

- **No test for `OnDone` to `JobEnded` in `server.go`.** I read the wiring and it is right. If it broke, the file would still go with the next upload, the daily housekeeping or a restart. Worth a small test later.
- **MongoDB's container log.** Checked here with mongo 8.0.40: a duplicate `_id` and a large restore write no row into the log. A unique index over duplicate rows does: `dup key: { n: "planted-dup" }`, one value for each index that fails. `mongod` writes the same line when an app builds such an index, and I know of no setting of the free version that stops it. No promise in the docs is broken, because the sentence about the log speaks of Postgres.

## Minors

1. `docs/security.md`: say that MongoDB's log can hold one value when a unique index cannot be built.
2. `docs/security.md` says "only a superuser can connect" to the database beside. An owner who is no superuser can lift the limit from another database. That needs an owner somebody set by hand.
3. The guide says "the result says when there were some" about rights of the database. The check before loading says it.

## Not checked

- The browser dialogs and specs, the pictures, WebKit and Firefox.
- The integration tests for hostile dumps, putting back a backup, volumes, and MySQL 9.7 beyond the one named above.
- The command-line restore while a load is cut off.
- The full test suite. Run: `loads`, `loadfile`, `backup`, `statebackup`, `restore`, parts of `deploy` and `cmd/serverdock`, `agentops`.

One test failed in `agentops`: `TestRemoteSubnetPickReturnsExistingOwnNetwork`. It fails the same way here on the base `cc51bae1`, so it is not from this branch. I did not look for its cause; the handover does not name it.
