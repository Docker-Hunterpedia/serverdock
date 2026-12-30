# Handover: loading data (plan 0057), stopped for v0.4.0

Branch `wip/loaddata`. WIP: not reviewed again, not ready to merge. It builds and vets.

## Done since the code reviews
- Security: points 1 (a mark per load, D6b), 2 (file deleted when its job ends), 3 (no setuid bits or capabilities from archives), 4 (tests: argv and user table, outside access stays off, no dump value kept), 5 (docs, guide, dialog), and the "should" points.
- Systems: required 1 to 12; "should" 1 to 8 (4: the first reading goes on after the upload's answer).
- Free space, asked for by the maintainer: refused before writing, with needed and free, for the upload and for the unpacked data, added up only on one disk (`loads.Store.room`, `backup.noRoom`, `volumes` loadInto). A test for each refusal. On another server only the agent's own check and the disk watch apply.
- Proofs passed on a real Docker: round trips of all four engines, hostile Postgres and MySQL (and Mongo, in the same run, no failure reported), others' databases left alone, no row leaked, put back the backup (MySQL, MongoDB, Redis 7.4 and 6.2), Postgres 14 and 18, a database called `postgres`, only another schema or large objects, root's view and procedure, a Mongo archive with several databases, full disk (figure faked), 5 GB upload and first reading under 384 MB (program 16 MB; the cgroup reached its limit, which is page cache).

## Open
1. `TestIntegrationLoadKill` (real SIGKILL) fails for faults of the test: after the kill, set the `database_load` job to `failed` before `SettleLoads` (as a start of ServerDock does; also check in `cmd/serverdock/server.go` that interrupted jobs are ended before `SettleLoads` at about line 1405: not checked); Redis seed `head -c 200000` is too long an argument, use 100000. No kill proof has passed.
2. `TestIntegrationLoadProgramsAreNotRoot` fails for a fault of the test: pass `c.program` without the quotes.
3. The volume-load integration test has not run since the merge and these changes.
4. Browser tests never run on the changed dialogs (`load-data.spec.ts`, and wide dialogs on phone-390 and phone-320, since `Dialog.svelte` changed); no new pictures in `show/loaddata`.
5. The dialog does not yet say the unpacked size, or that it is not known (findings `unpacked`).
6. Plan 0057 D3 step 4 and D1 do not yet describe the space checks above.
7. Full `go test ./...` not run on the last commit (last: `cmd/serverdock` had only the 8 known failures as root).
8. Before merging: merge the newest base (4 commits of `feat/phase-3a` not in), check migration `0036_loads.sql` for a double number, `make openapi web-types`, CI screenshots.
