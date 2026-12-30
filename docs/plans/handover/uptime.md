# Hand-over: plan 0063, uptime checks and status page

Stopped on 2026-12-30: the maintainer closed the scope of v0.3.0, uptime is a later part. This branch is `wip/uptime`. Plan: [0063](../0063-uptime-and-status-page.md).

**Do not merge it as it is.** Two reviews found that a large outage is never reported, the measuring gate of S2 is missed, and S7 to S9 are unfinished.

## Reviews of S1 to S5 (commit d0676bb1), nothing fixed yet

- [Security](uptime-review-sec.md): 5 required, 9 should.
- [Systems and footprint](uptime-review-sys.md): 8 required, 7 should.
- [Accessibility](uptime-review-a11y.md): 13 required, 4 smaller.

S6 to S9 have no review.

## Order of work

1. **A large outage is never reported** (security R1, systems 1): with about 16 or more hanging checks in one call the caller gives up first, every check becomes unknown and no alert is sent.
2. New memory measurements, only after 1. The limit stays 3 MB.
3. The other required findings: systems 2 (an alert not sent the first time is never sent), 3 to 8; security R2 to R5; accessibility 1 to 13. Then the "should" points.
4. Finish and test S6 to S9 (below), then their reviews and the pictures.

## State per step

| Step | State |
|---|---|
| S1 to S3: probe, `probe_run`, checks, alerts, actions | Built, reviewed, changes required |
| S4 Uptime page, card on the app page | Built, reviewed, changes required |
| S5 guide "Uptime checks" | Text done, pictures missing |
| S6 domains rebuild (`0036_status_pages.sql`), status name, route, serving | Built (commit 359e1660). **Only partly tested** |
| S7 status pages, incidents, planned work, file writing (`internal/statuspage`) | Built, WIP commit. **Only partly tested** |
| S8 `/status-pages` screen, preview, publish | Built, WIP commit. **Never run in a browser** |
| S9 guide "Status page", links, CHANGELOG | Text done; pictures and footprint run missing |

The migrations are `0035_uptime.sql` and `0036_status_pages.sql`. Neither is merged: renumber them if v0.3.0 takes these numbers.

## Tested

After the last code change:

- `go build ./...` and `go vet ./...`: clean.
- `npm run check` (svelte-check 0 errors, 147 script tests) and `npm run check:e2e`: pass.

Earlier on the way, before later changes:

- `go test ./internal/store` (with the rebuild of `domains` on a database made by all earlier migrations, rows in every table that points at it): pass.
- `go test ./internal/statuspage` (golden page, harmful text, confirmation before publishing, incidents, planned work, who may do what): pass. `internal/api` OpenAPI golden written and passing.

## Not tested

- The Go tests of `deploy` (with the new `statusname_test.go`), `agent/proxy`, `agentops`, `domainstore`, `alerts`, `actions`, `api` (the rest), `uptime`, `mcp`, `auth`, `secretbox`, `push`, `settingssum`, `previews`, `cmd/serverdock`: queued on the shared machine and ended unfinished.
- `npm run build`, `make build` with these screens, all Playwright tests (`web/e2e/status-pages.spec.ts` is new and never ran).
- A certificate for a status name (the Pebble test of the plan), a real status name served by the proxy, the site build and its gates (`docs/guides/status-page.md` is new).

## The 3 MB gate

50 checks of one minute may cost 1 % of one processor and 3 MB of memory, counted as `RssAnon` of the real panel. Processor: +0.2 %, met. Memory with the release build, three pairs: +3.6, +3.8, +3.9 MB (mean +3.8): **missed**.

The maintainer allowed a memory profile and the main session took it on 2026-12-30 (one pair, 50 checks, 4 minutes each, a profile build, busy machine; figures as reported to me, not checked here): `RssAnon` 20.06 MB without and 22.82 MB with checks (+2.7 MB; one pair, **not** a new gate result). Live heap nearly the same (about +0.25 MB system certificates, under 0.1 MB for the checker's own data), stacks the same, garbage collections 10.6 against 4.4 on average. So nothing is kept that should not be: the rest is garbage between two collections, mostly TLS record buffers in `probe.contains` (1.7 MB) and the agent's JSON. Next idea: reuse one read buffer and read less of the body; then three new pairs with the plain build.

## Smaller open points

- Pictures: `uptime-checks-list.webp`, `uptime-checks-detail.webp`, `status-page-editor.webp`, `status-page-public.webp` in `docs/guides/images/` (shot lines in `site/scripts/guide-screens.mjs`). The guides point at them.
- The `screens` check will report stale after the web changes; refresh from the CI artifact.
- Where S6 to S8 differ from the plan, to write into the plan: one action `status_pages.publish` also unpublishes; `status_pages.list` also gives the checks that can be shown; a resolved incident stays 14 days; planned work lasts at most 7 days; at most 10 pages; `domains.retry` works for a status name.
