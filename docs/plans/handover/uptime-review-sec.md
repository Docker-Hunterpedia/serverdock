APPROVED WITH REQUIRED CHANGES

First security review of the code of the uptime checks (plan 0063, S1 to S3), commit d0676bb1. Done **by reading only**: my tests were queued for the shared slot, never started, and were ended when the feature moved behind v0.3.0. No finding below has been reproduced by a run. Line numbers are of d0676bb1.

No way was found to get past the address rule, to run code, or to read an answer's text.

## Required

### R1 (high). The call ends before its checks can: a lost network gives "unknown" and no alert
`internal/uptime/checker.go:204` gives a call 75 s. `internal/probe/probe.go` asks 2 at once (it was 5), 10 s each: 25 checks need 130 s, and `probeOpTimeout` is 135 s. From 15 checks that time out (80 s) the whole call ends as `no_answer`: every check in it becomes unknown, also those that answered, and `Live.apply` sets the failures in a row to 0.
- **Scenario:** 50 checks a minute from web1; web1 loses its network and packets are dropped. The calls soon hold 25 checks, each call is cut at 75 s, no check reaches 3 failures, and neither `uptime_down` nor `uptime_checker` is sent. The owner of 15 slow addresses can do the same to the other checks in the call.
- **Same effect, smaller:** `uptime.test` and a round of the same server exclude each other in the agent (`probeop.go:39`, `TryLock`). A test that runs up to 10 s turns a whole round into `no_answer` and clears its count.
- **Fix:** derive the call's limit from `MaxChecks`, `Parallel` and `Timeout` in one place, used by the op and by the checker. A call that ends early gives the answers it has; only checks not asked are unknown. "The agent is busy" leaves the checks due and records nothing. Tests: 25 and 50 checks that all time out must end in one `uptime_checker` alert; a test during a round changes no state.

### R2 (medium). Slow addresses hold off certificate renewal and agent upgrades
`cmd/serverdock/uptimewiring.go:21` takes `ForRead`, which counts as an operation in use for the whole call. `TryExclusive` (`internal/deploy/serverops.go:505`) then refuses the agent upgrade (`agentupgrade.go:60`) and the certificate renewal (`serverrenew.go:206`). The daily renewal tries once a day and does not wait.
- **Scenario:** five or more slow checks on web1 keep a call running nearly all the time. Upgrades answer "another operation is running", and day after day the renewal can be skipped until the agent's certificate ends and the server drops off.
- **Fix:** a lease that never enters the in-use count (as `ForStream`), but is refused while an exclusive holder has the server. A probe that is cut off costs nothing. Test: `TryExclusive` succeeds while a probe hangs.

### R3 (medium). `alerts.recent` tells what `uptime.list` holds back
`uptime.showFor` gives AI clients no address, and `visible` hides checks without a project from members. But the alert's detail holds scheme, host and port, and `alerts.recent` (`internal/alerts/alerts.go`) returns title and detail to every reader: MCP, read tokens, members. `investigate.overview` returns the title (the check's name). `docs/security.md` says "AI clients no address".
- **Scenario:** an AI client reads `tcp db1.internal:5432` out of an `uptime_down` alert; a member learns of a check that belongs to no project.
- **Fix:** in `alerts.recent`, for the uptime kinds: no address in the detail for AI clients, and no alert of a check without a project for members (the `KindAdoption` branch there is the pattern). The same for the title in `investigate.overview` for members. Add both actions to `TestTokenInAnAddressLeaksNowhere`, looking for the host too.

### R4 (medium). A removed server's checks go to the next server with that name
`uptime_checks.server_name` is a plain name, and `inTheWay` (`internal/servers/remove.go:39`) does not list checks.
- **Scenario:** web1 is revoked and removed. Its checks stay, unknown and silent. Months later another machine is enrolled as web1 and is sent the sealed addresses, tokens included, and private ranges are asked from a network the tick was not given for.
- **Fix:** add "Uptime checks" to `inTheWay` ("choose another server or remove them"), compared with NOCASE. Test it.

### R5 (low). Cloud metadata addresses are missing from "never"
`internal/netpolicy/probe.go:34` names only `fd00:ec2::254` of the metadata addresses inside `fc00::/7`. With the tick these are allowed: `fd20:ce::254` (Google) and `fd00:a9fe:a9fe::1` (Linode), both in the providers' documentation. From memory, not confirmed: `fd00:c1::a9fe:a9fe` (Oracle), `fd00:42::42` (Scaleway), and AWS's other services in `fd00:ec2::/32`.
- **Effect:** small. It needs an administrator and the tick; Google also asks for a header that a check does not send. But the rule promises "every metadata address, tick or not".
- **Fix:** add the two; confirm and add the others; refuse `fd00:ec2::/32` whole. Extend `TestProbeRule`.

## Should

1. **A refused address is silent for ever.** A name that starts to resolve to `0.0.0.0`, loopback or a private address (hijacked or broken DNS) goes from up to unknown, and no alert is ever sent (`tell` looks at failures only). Keep "never down", but send one quiet alert when a check that was up stays unknown for a reason of its own (`address_refused`, `address_own_port`, `networks_unknown`, `agent_old`).
2. **Project and app are remembered from the last save or start.** `check.projectID` and `check.service` are read only in `Checker.read` (`internal/uptime/store.go`). After a domain moves to another app, alerts (name and host) go to the old app's channels until a restart; after a project is deleted, its limited channel is still aimed at instead of all channels. Read both when the alert is raised.
3. **One row that cannot be opened stops the panel.** `Load` returns the error of `Box.Open` and `server.go:1131` ends the start, and with it the proxy of all apps. Treat that check as `address_lost`, log its name and go on, without writing NULL over the sealed value.
4. **An alert after change or removal.** `save` puts a new object in the map and `remove` deletes it, but the old object's `gen` never changes, so `tell` compares it with itself. A round that runs meanwhile can raise `uptime_down` for the old address or a removed check, and nothing resolves it. Compare with `k.checks[id]` under the lock.
5. **`cert_days` of an agent is not checked** (`internal/agentops/client.go:386`). A hostile agent can send any number: `now + days*86400` overflows and a senseless date reaches alerts and the page. Refuse it outside about -36500 to 36500, and for checks that are not HTTPS.
6. **Server names differ by case.** `servers.name` is NOCASE, so "WEB1" is accepted for web1 and stored as typed. `busy`, the load cap and `others` then see two servers, and their calls refuse each other. Store the name as the table has it.
7. **"Slowly" is not true for a taken-over panel** (`docs/security.md`, plan T2). Closed ports answer in milliseconds and nothing limits calls per minute. Either a small limit in the agent that leaves room for a round and 10 tests a minute, or say it as it is.
8. **A failed send is not tried again.** The checker raises `uptime_down` once and sets `alerted`; the alert engine retries a failed or capped send only when the alert is raised again. For the systems review.
9. Old comments: "0033" in `0035_uptime.sql`, "5 at once" in `internal/agent/protocol.go`.

## Looked at and found good (from reading)

- **DNS that changes, redirects, proxy:** the address is judged in the dialer's `Control` at every connection, after unmapping; redirects are not followed; no environment proxy.
- **Address forms:** IPv4-mapped, IPv4-compatible, NAT64, 6to4, Teredo, link-local and names such as `127.1` end refused. Docker networks are judged before the server's own addresses.
- **The panel itself:** loopback never; own addresses on 80 and 443 only, with a plain GET without cookies. A public address that the provider maps to the server (NAT) is not on an interface, so all its ports can be asked; such a request meets the provider's firewall like any other.
- **Who:** create, update, pause, resume, remove and test need an administrator's session (pinned); no token, no AI client, no member.
- **Secrets:** address and word sealed with the row's id, registered for re-keying, redacted in the audit log, scrubbed from the support bundle, fixed words instead of Go's errors.
- **A hostile answer:** 16 KiB of headers, 256 KiB of text through a 4 KiB window, no unpacking, 10 s; none of its text is kept, sent on or shown.
- **The agent's answer:** count, order, ids, reasons, times and status are checked; only `cert_days` is not (should 5).
- **The page:** no raw HTML; an address is shown as text, never as a link.
- **Migration:** bound values, checked states, history removed with the check.

## Not tried

- None of my own tests ran (R1, R2, R5, should 2, 5 and 6 had or needed one). The branch's own tests were not run either.
- Whether 25 long addresses full of `&` go over the 64 KiB limit of a request line, since JSON may write `&` as six characters. If so, all checks of that call become unknown. Worth one test.
- A real connected server, real DNS changes, IPv6-only servers.
- S6 and later, and anything after d0676bb1.
