# Handover: networks (plan 0053, ADR 0056)

Paused on 2026-12-29. Branch `wip/networks`.

## State

**Do not merge yet.** `go build ./...` and the web build work. The web part is not checked or tried in a browser, the real-Docker tests were not run since the review changes, the systems review is outstanding, and the guide's two pictures are missing.

## Done

- Plan 0053 as first built (commit 45b5ee7): own and shared networks, "no internet", connection test, project Networks page, Docker page, guide.
- `feat/phase-3a` merged in (it may have moved since). The migration is `0035_networks.sql`.
- The security review's 12 points and the accessibility review's 16 points are in the code (details below, with what is missing).
- Service page card "Who can reach this app" with its Internet line (`web/src/lib/networks/ServiceReach.svelte`).
- A planned move asks the new server's Docker version and filter, asks a tick for own networks it joins in an existing project, and names a shared network of the same name it does not join.
- The restore command and the S3 restore guide say that a later separation is undone.
- Canvas and card menu: what the project page needs is in the plan, "Built".
- CI: `ci.yml`, job `integration-packages`, builds `SD_TEST_BINARY`; the connection test fails in CI without it. The workflow was never run.

## Tested

- Passed after the security changes: `go test` of `internal/deploy`, `agentops`, `mcp`, `alerts`, `push`, `actions`, `api`, `checks`, `policy`, `netprobe`.
- `npm run build` works; JS 699.3 KB gzip of 800.
- Real Docker (at 45b5ee7 only): `TestSeparatedAppsCannotReachEachOther`, `TestNoInternetCutsTheWayOut`, `TestConnectionTestSaysWhatItFinds` passed on Docker 29.

## Not tested

- `npm run check`, `npm run check:e2e`, `web/scripts/reach.test.mjs` (new `verdict` test).
- All browser tests, also `web/e2e/networks.spec.ts` (new cases never run), `axe-routes`, the service page specs; phone, dark, forced colours, zoom, screen reader.
- The three real-Docker tests after the changes (the test helper now takes address ranges).
- `go test` of `cmd/serverdock`, `store`, `previews`, `localops`, `agent/...` since the merge. As root, 8 tests of `cmd/serverdock` and one IPv6 test of `netpolicy` fail already.
- No real-container test of: Docker daemon restart and a removed network repaired; stop-first restore; a task and a cron run of an offline app; refusal of a container that keeps `NET_RAW` in a shared network; the connection pooler; an enrolled server with a real agent; an agent without `networks/1`; two installs on one Docker; two projects with a `db` in one shared network. IPv6 is not planned.

## Next step

1. Run `npm run check`, `check:e2e`, the script tests and `networks.spec.ts` (desktop, phone-390, dark). Fix what fails.
2. Run the three real-Docker tests again.
3. Do the open points below, then get the systems review and a second look by security and accessibility.
4. Make the guide pictures `docs/guides/images/networks-project.webp` and `networks-matrix.webp` (entries are in `site/scripts/guide-screens.mjs`).

## Open review points

### Security: proof with a real daemon (required change 1)

With `"iptables": false` in `daemon.json` (or the unit), Docker makes no rule for `enable_icc=false`; with `net.bridge.bridge-nf-call-iptables=0` the rule exists but traffic on a bridge does not pass it. Then every app reaches every other on the app network. The code now detects this, refuses a new separation and shows "Not certain". **Still to do:** prove it in a throwaway `docker:*-dind` with `iptables: false`: first the attack (a "separated" web app connects to the database's app-network address), then the refusal. Idea: build the integration test binary static (`go test -c -tags integration`) and run it inside the dind container, so it reads that system's `daemon.json`. Do not change the firewall of the build machine.

Note: without a systemd unit for Docker the answer is "could not be checked" (not a refusal), unless `daemon.json` turns iptables off.

### Security: missing tests for changes already made

- Required 2 (IPv6): engines 26.0.0 and 26.0.1 count as "does not separate"; an IPv6 address on the app network counts only when the `--app-ipv6` filter check failed. No test.
- Required 4 (tasks): a task is now always joined between create and start where the agent can. **The review asked for a test with a save between the two; not written.**
- Required 3: tested for groups and repair; the alert `networks_not_applied` has no test of its own.
- "Should" 2 (drift shown as a warning), 3 (no names of others' containers or networks in `--docker-page own`; foreign container names only to administrators), 4 (`projects.networks` is not an MCP tool), 5 (a name swap of a move connects shared networks again), 6 (the move asks a tick for networks it joins): no tests. The move's new checks of the target server have none either.
- "Should" 7: the real-Docker tests listed under "Not tested".

Accepted risk, named in the guide: firewall rules flushed by hand while Docker runs are not seen (reading live rules needs root).

### Security review in full (for reference)

Verdict at 45b5ee7: approved with required changes.

1. (high) Docker's packet filter off is not detected, so "No" is shown while all reach all. Fix: the agent reads on apply and read: `iptables` off in unit or `daemon.json`, `bridge-nf-call-iptables` not 1, settings changed since Docker started; `ip6tables` alone does not count. Off: refuse new separation and preset with the reason; show saved ones as not separating. Cannot be judged: "could not be checked", no refusal. Projects without own networks need the read too. Tests: each off setting, unreadable, normal.
2. (medium) The IPv6 warning misses link-local (engines 26.0.0/26.0.1, CVE-2024-32473) and is a false alarm with `--app-ipv6=on`.
3. (medium) One service that cannot be joined blocked every project's separation and repair. Fix: apply per group of projects that share a network; skip a gone container; a failed repair raises `network_rev` so the page shows pending. Test: a failing service in one project, a separation in another.
4. (medium) A task starting during a save kept the old reach and the change counted as applied.
5. (medium) Guide and `docs/security.md` must name the limits: the server's own address (domains, public ports, open database), the server itself reachable with no internet, a neighbour with internet, builds, cloud metadata, DNS of a gone name, pending changes.

Should: (1) the test helper must dial only inside the source's ranges; (2) show drift (a separated service still on the project network); (3) no foreign names leave a server in `own` mode; (4) MCP: decide on `projects.networks`; members and read tokens saw foreign container names; (5) name swap in a move must connect shared networks again; (6) a move into an existing project joins same-named networks silently; (7) real-Docker tests.

Checked with nothing found: reach at every address; first start applies before the start; only the server sets names; the helper has no capability, no root, read-only, exact create policy; agent ops check label, name shape, `internal` and project; every change needs an administrator's session and is confirmed and audited; database triggers keep "no internet" and public ways apart.

### Accessibility review in full (for reference)

Verdict at 45b5ee7: changes required (1-7 blocking, 8-16 before merge, 17 minor). All are in the code; **none is checked in a browser**.

1. "No" was shown before it was true. Rule: "No" only when applied and nothing known breaks it; else "Not yet" or "Not certain" with the reason; warnings repeated under the table; Docker page says members are from saved settings and marks pending ones.
2. A preset looked "in use" from a network name. Derive from membership; show icon with "In use" or "Not applied yet"; the pressed button can apply.
3. The table was unreadable on a phone: one block per service below 40rem; hidden caption; "From, to" as corner header.
4. A refused save lost the input: keep the dialog open with values and show the error inside; check the shared network name in the dialog.
5. No choice the server always refuses: pooler not selectable ("Follows <database>"); a preview is not offered shared networks.
6. Confirmation: one plain sentence, lists "Stop reaching" and "Start reaching", closing sentence only when something parts, danger style for remove and cut off, project name in the title.
7. Focus after removing a network goes to "Your networks"; a failed refresh keeps the old data marked with the time; "Try again" keeps focus.
8. A test result is cleared after a change.
9. A failed test says what was expected and what to do; no claim "through the project network".
10. Status words: "Checking what this changes…" until confirmed; closed connections only when something parted; "No changes."; after a shared network is added, say where to put services.
11. Name field: focus on error, hint always shown, dialog says what a ticked service reaches.
12. Guide needs its two pictures (**open**). Says that a website whose variables point at the database keeps reaching it (done).
13. "Cut off internet"; "Cannot be cut off: reachable from outside at …" with a link; "Internet: Through x".
14. "Not applied yet" says what to do; members are told to ask an administrator.
15. Docker page: "Try again", one line per kind of network, project rows link to their Networks page, danger button to remove.
16. Browser tests: keyboard, refused save, focus after remove, pending cells, 320 px (written, never run).
17. Minor: "Copy" for long names, Refresh announces, sentence on foreign members (done). Breadcrumb links are 13 px high (app-wide, not changed).

## Other notes

- The systems review was not received.
- The custom `--project-pool` limit (own networks need about a /18) stays unless systems says otherwise.
- The differences from the plan are in `docs/plans/0053-networks.md`, "Built".
