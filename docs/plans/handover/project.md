# Handover: plan 0051 (project page and shared variables)

Branch `wip/project`. Work is paused. **Do not merge it as it is** (see "Before a merge").

## State per step

| Step | State |
|---|---|
| S1 tabs and Grid | built |
| S2 migration, saved card places, Canvas | built |
| S3 service page (sections, filter, five tabs, `/settings` redirect) | not built |
| S4 create dialogs, "Open full page" | not built (the template link is in the Create menu) |
| S5 Logs, Variables and Terminal dialogs | not built |
| S6 store, sealing, three variable actions, ADR 0065 (0058 on `main` is another one) | built |
| S7 `${{project.NAME}}` and `${{environment.NAME}}`, the `ref` mark, resolving, redaction | built |
| S8 rollback rules, links, used by, stale list, "Deploy N services", detach warning | built |
| S9 kept rows, name swap, move and copy rules | built |
| S10 title, description, Settings tab, empty environment | built |
| S11 delete project (`services.delete` with `of_project`, `projects.delete`) | built |
| S12 Variables tab, reveal with a code | built |
| S13 guides, Guide links, website data, API files | partly: the guide pictures are missing |

Differences from the plan:

- Values are revealed one card at a time, because one two-factor code works once.
- "Deploy N services" leaves out stopped services and services built from an upload, and says so.
- The project description is marked secret in the audit arguments.
- `environments.delete` also takes an empty list, to delete an environment with no service.
- A value under 8 characters works, but is not hidden in logs. The page says so where it is typed.
- The JavaScript size is counted in the `newDashboard` track (703.4 KB of 800). No new track.

## Before a merge

1. **Two migrations are numbered 0034.** `feat/phase-3a` has `0034_login_reset.sql`; this branch has
   `0034_project_page.sql`. Git does not report it. Rename this one to the next free number and run
   the store and upgrade tests. Check text and tests that name the number.
2. `CHANGELOG.md` conflicts with `feat/phase-3a`: keep both sides. Then run `make openapi` and
   `cd web && npm run types`.
3. Run the tests again. The last fixes were not run (see "Tested").
4. Add the guide pictures, or remove the image lines until they exist:
   `docs/guides/images/project-page-canvas.webp`, `project-page-grid.webp`,
   `project-settings.webp`, `shared-variables.webp`. `site/scripts/guide-screens.mjs` has the lines.
   The website was not built, so missing pictures were not checked.
5. Reviews (below).

## Reviews

Security and systems reviewed S1, S2 and S6 to S9 as they were at commit 2117b6b. Both said
"approved with required changes". All required changes are made and have tests. **Nobody has checked
the fixes.** S8/S9 work done after 2117b6b, and all of S10 to S12, has had no review.

Needed: security (the fixes, S10, S11, reveal in the page), systems (the fixes, S11 delete and the
server side of S10), accessibility and footprint (all pages), then reviewer.

What was asked, so it can be checked without the review files.

Security, required (all done):

1. An admin API token must not attach a project that holds `${{project.X}}` references to another
   production project (`environments.set`). Signed-in administrator only; refuse if unreadable.
2. A token or member must not bring back a removed reference or an old shared value by rollback.
3. Redaction must fail closed when a shared set exists but cannot be opened.
4. Shared values under 8 characters must not be searched for in logs, the journal or the bundle.
5. Tests for reveal, deploy and build end to end, adopted writers, Compose with an admin token,
   rollback through the action, the refusals and the largest sets.

Security, should (done): build logs also hide the parts of a filled-in build secret;
`Redactor.Plus` keeps the line mode; a misplaced comment in `snapshot.go`.

Systems, required (all done):

1. A short shared value must not fail the deploy.
2. A variable that no app refers to must not mark apps as changed.
3. Dragging one card must not move the others.
4. After a save, a tab must show places that another person set.
5. "Arrange" needs its own audit row.
6. A move that keeps the name must not overwrite the destination's shared variables without a tick.
7. "Go back" must say that shared values changed.
8. Tests through the runner for the paths above.

Systems, should: 1 (kept empty production row), 2 (card places follow a move), 3 (errors in
redaction), 4 (pruning) and 5 (size sentence in the plan) are done.

One gap in security item 5: no test is only about the railpack and adopted writers keeping or not
getting the mark; `TestSharedMarkCarried` and `TestMarkRefs` cover the mark itself.

## Waiting for Stop and start, and for networks

- Stop and Start (0052): the menus of Canvas and Grid and the service page have no entry yet. Use
  `web/src/lib/power.ts` and `PowerDialog.svelte` of that work after it is in `feat/phase-3a`.
  The stale list already leaves out services with the state `stopped`. Check that "Deploy N
  services" and delete project behave with stopped services.
- Networks (0053): add the tab in `web/src/routes/(shell)/projects/[project]/+layout.svelte`.

## Tested

Last full run, at commit 982536d:

- `gofmt`, `go vet ./...`: clean. `golangci-lint`: not run.
- Go tests of actions, agentops, audit, build, changes, compose, databases, mcp, policy, previews,
  redact, secretbox, servers, store: pass.
- Failed there and fixed afterwards: two tests in `internal/api` (no request body for the new
  actions), one in `internal/auth` (a package-level call), two in `internal/deploy` (expected
  output and action table), `TestEveryActionThatChoosesWhatRunsIsDecided` in `cmd/serverdock`.
- `cmd/serverdock` also has 8 host SSH and updates tests that fail when run as root. A goroutine
  dump was printed in that run; its cause was not checked.
- `npm run check`: 0 errors. Web node tests: 145 pass. `npm run build`, `make build`: pass.
- Playwright (desktop, phone at 390 px, dark; project-settings, project-page, environments,
  previews, environment): 243 pass, 1 skipped, 8 failed. All 8 were test locators; fixed.

**Not run after the last fixes:** none of the Go or browser tests. Only `go vet` of
`internal/deploy`, `internal/api`, `internal/auth` and `cmd/serverdock` (clean).

Also not tested: the other browser tests, the website build, delete project against a real engine,
a browser test of the delete dialog.

## Next step

Renumber the migration, merge `feat/phase-3a`, run the Go tests of `internal/api`, `internal/auth`,
`internal/deploy`, `internal/store` and `cmd/serverdock`, and the two browser specs
`project-settings` and `previews`. Then the reviews. Then S3 to S5.
