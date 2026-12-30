# Hand-over: plan 0063, uptime checks and status page

Phase 3 goes on. This branch is `wip/uptime`. Plan: [0063](../0063-uptime-and-status-page.md).

**Do not merge it as it is.** It builds, but the measuring gate of S2 is missed, and reviews and guide pictures are missing.

## State per step

| Step | State |
|---|---|
| Reviews folded into the plan | Done (table "review change -> where solved") |
| S1 address rule, probe | Done |
| S2 `probe_run`, hook on the metrics tick, measurement | Code done. **Gate missed** (below) |
| S3 checks, states, alerts, actions | Done |
| S4 Uptime page, card on the app page | Done and tested in a browser, not reviewed |
| S5 guide "Uptime checks" | Text done. **Pictures missing** |
| S6 domains rebuild, status domain | Not started |
| S7 status pages, incidents, maintenance | Not started |
| S8 editor, preview, publish, public page | Not started |
| S9 guide "Status page", footprint run | Not started |

`feat/phase-3a` is merged in again (2026-12-30). The checks use migration `0035_uptime.sql`, since 0033 and 0034 are taken. The domains rebuild of S6 takes the next free number.

## The 3 MB gate

Limit (D1 of the plan): 50 checks of one minute may cost 1 % of one processor and 3 MB of memory. Decided: the limit stays, counted as anonymous memory (`RssAnon`) of the real panel. Still missed: +3.8 MB.

The heap and goroutine profile for the last 0.8 MB is **not taken**: the permission check of the command tool blocked it twice (a profiling build in the measuring container, then the measuring test on the host). It needs the maintainer's permission.

**Test binary** (first round, `internal/uptime/measure_test.go`, 1 GB and 1 CPU, one hour): processor +0.22 %, resident memory +4.04 MB.

**Real panel** (release build, 1 GB and 1 CPU, own Docker, 3 apps, 50 HTTPS checks against a second container; three pairs of runs, each a fresh start, 3 minutes to settle, 10 minutes measured). The machine was shared and busy (load 5 to 29). MB, without / with checks:

| Pair | Before the cuts: resident | anonymous | After the cuts: resident | anonymous |
|---|---|---|---|---|
| 1 | 58.74 / 74.68 | 14.06 / 19.47 | 38.36 / 72.42 | 15.67 / 19.22 |
| 2 | 67.61 / 74.98 | 15.88 / 19.80 | 67.21 / 56.69 | 15.11 / 18.91 |
| 3 | 67.65 / 72.25 | 15.57 / 19.91 | 68.51 / 72.49 | 15.55 / 19.47 |
| Difference, anonymous | | +5.4, +3.9, +4.3 (mean **+4.6**) | | +3.6, +3.8, +3.9 (mean **+3.8**) |

- Processor: +0.2 % before and after. Met.
- Resident memory is mostly noise here: the pages of the program file changed by up to 30 MB between runs without any change (-10.5 to +34 MB as a difference after the cuts). Anonymous memory is steady.
- **Still missed:** +3.8 MB anonymous, limit 3 MB.
- Cuts made: 2 checks at a time instead of 5 (the call may now take 135 s), 1 KB connection buffers, the word looked for through a 4 KB window. No GC setting, no freeing call.

**Best proposal (for the footprint review):** say what the 3 MB counts. Measure it as anonymous memory, since file pages are shared and can be dropped by the system, and either set the limit to 4 MB with that reason written, or look at a memory profile first to find the remaining 0.8 MB (likely the TLS handshake of each new connection). Reusing connections or TLS sessions would cost less, but then a check no longer tests a new connection, so it is not proposed.

The harness for the real panel was a script outside the repository. To repeat: run a release build in a privileged container limited to 1 GB and 1 CPU with Docker inside, deploy three apps, copy the data folder once without and once with 50 checks, and compare `RssAnon` of the server process.

## Tested

Run on the last code state:

- `go vet ./...`: clean.
- `go test` for `uptime`, `probe`, `actions`, `api`, `mcp`, `store`, `secretbox`, `alerts`, `push`, `auth`, `metrics`, `agent`, `agentops`, `deploy`: pass.
- `netpolicy`: only `TestDialerJudgesTheDialledAddress` fails (no IPv6 on the machine, known).
- `cmd/serverdock`: only the 8 tests that fail when run as root (known).
- `npm run check`, `npm run check:e2e`: pass. `npm run build`: JavaScript in normal use 693.9 KB gzip (budget 800).
- Playwright `uptime.spec.ts` on desktop, phone-390 and dark: 9 pass (run before the last change, which touched Go only).

## Not tested

- The whole `go test ./...`, the whole Playwright suite, the site tests (`site/`), Linux system tests.
- An agent on a second server answering `probe_run`; only the server itself was tried in a real panel.
- How 2 at a time behaves when many checks hang: one call can take up to 125 s, and 30 s checks of that server then show "checks are running late".

## Open points

1. The gate (above). Nothing after S2 counts as accepted until it is decided.
2. Pictures: `docs/guides/images/uptime-checks-list.webp` and `uptime-checks-detail.webp` (shot lines are in `site/scripts/guide-screens.mjs`). The guide points at them now.
3. The `screens` check will report stale after the web changes; refresh from the CI artifact.
4. Reviews: footprint and systems (the gate), security (S1 to S3), accessibility (the Uptime page).
5. `CHANGELOG.md` already announces the uptime checks under Unreleased.

## Next step

Decide the gate. If it passes: get the reviews and the pictures, then S1 to S5 can ship alone. Then S6, starting with the rebuild of the `domains` table and its test on a database with every old migration.
