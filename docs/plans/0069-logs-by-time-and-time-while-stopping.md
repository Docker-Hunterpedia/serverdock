# Plan 0069 — Logs by time, and the time while stopping (Phase 3A: A20 and A21)

**Status:** Approved with changes worked in (security, systems, accessibility; table at the end). **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), A20 and A21. **Builds on:** plans 0011, 0043, 0047, [0055](0055-why-it-failed-and-lost-login.md), [ADR 0046](../decisions/0046-logs-for-ai-clients.md). **A21 needs first:** [plan 0052](0052-stop-and-start.md) merged.

## Goal

- **A20:** a person reads or searches an app's output between two times, and is told when the answer was cut. After a crash, one link opens the minutes before it.
- **A21:** while a service stops, its page says "Stopping, 11 of 30 s".

The two parts share no code. Either can ship or move without the other.

## Out of scope

- Keeping logs longer than Docker does, or collecting them in the background. Times in the live output or in kept deploy logs.
- `since`/`until` for the request log (it has its own times; only its fields change to UTC, S6), the server's logs (plan 0049) and the command line.
- A count for Restart, Delete, a deploy or a scheduled job. A percentage or a bar. A count on the Services list, which follows nothing by itself.

## What exists

| What | Where | What it means here |
|---|---|---|
| **The agent can already do it** | `agent/protocol.go` `LogWindow`, `dockerapi/logwindow.go`, capability `logs/1`, `hub.Session.LogsWindow` | No agent or protocol change. With `until` it keeps the last 1,000 lines or 1 MiB, reads from 15 minutes before when no `since` is given, and gives up after 5 s |
| An agent without `logs/1` | `hub.ErrNoPastLogs`, `ErrAgentConnecting` | It is never sent the fields. The caller must say so |
| **`search_logs` already has `since` and `until`** | `mcp/logs.go`, `deploy/ailogs.go` | It reads all copies, says what was cut and refuses an old agent. Only D6 and the guide are missing |
| The panel's `logs.search` | `deploy/livelogs.go` `search` | The newest 200 to 5,000 lines of one container per service; no times |
| Container logs | Docker's `local` driver, 3 files of 10 MB | Older output is gone. A restart keeps the container and its log; a new deploy does not |
| A failed deploy | `deploy/deploylog.go` | **Its container is removed.** Its last 2,000 lines, without times, are on its own page |
| Memory kills of a running app | `services.get` `oom.at`, `oom.deploy`, `oom.live` | The only crash whose time is stored |
| Stop | 0052: `deploy/power.go` `stopContainers` | Containers stop **at the same time, up to 5 at once** (`inParallel`), not one after the other |
| Progress of a restart | `Routes.RestartProgress`, `restartOf` | In memory, per server: the model for D8 |

**Cuts that `logs.search` does not tell today**, fixed here: (1) after 20 s the services not reached are missing without a word; (2) at 8 MiB of one container it stops silently, and the last, unfinished line is shown and could hold the start of a secret; (3) with more than 20 services it says "more lines matched", which is wrong; (4) it keeps the **oldest** 500 matches, and before a crash the newest ones matter.

# Part 1 — A20, logs by time

## Design

**D1. The action.** `logs.search` gets optional `since` and `until` (RFC 3339), checked as in `mcp/logs.go`: valid, and `until` after `since`. With one of them `query` may be empty: that is reading. With neither, the request, the agent call and the lines read are the same as today. Together with `sources: requests` they are refused.

**D2. Bounds.** `since` alone: the newest `tail` lines from that time, at most 5,000. With `until`: the last 1,000 lines or 1 MiB before it, 5 s per container; without `since`, from 15 minutes before. One answer: 500 lines, 20 services, 20 s, one search per person, as today.

A timed answer keeps the **newest** 500 lines, sorted by time over all services. The list is trimmed after each container, so memory does not grow with the number of services. A search without times keeps today's order and choice.

**D3. Reading a timed line.** Reuse `aiSpan.window`, `outside` and `unstamp`. Docker's time is taken off **before** redaction, because it can stand inside a long line and split a secret. Then `cleanLogLine`, and only then the match, as today. Left out and counted:

- the first line, a line over 64 KiB and a last line without its end;
- a line over 16 KiB whose second part does not start with Docker's time: a line of the other stream can stand between its parts, and the time would stay inside. `unstamp` reports this, so `search_logs` gains it too;
- a line without Docker's time that is not the agent's. It is never shown without a time.

**Only in a read with times** is a `serverdock-agent: ` line (such as `LogWindowFullLine`) taken as the agent's own, and it is looked at first: today's loop would drop it as "the first line". In a read without times an app can print the same text itself, so there it stays an ordinary line.

**D4. What the answer says.** Each match gets `time`. Each service gets `oldest`, the time of the oldest line read, and all its notes, not only one. Fixed sentences:

| Case | Text |
|---|---|
| Limit of lines, or 1 MiB with `until` | "Cut: only the newest 1,000 lines were read, back to 13:58:07 UTC. Set To to that time to see older ones." |
| 8 MiB, or 20 s ended in this container, without `until`; also in a search without times | "Read in part: the **newest** lines were not reached. Set a time in To, or read fewer lines." Docker gives the oldest first |
| 5 s, or what is left of the 20 s, ended with `until` | "Not read: too much output before that time. Choose a later start." No other lines take their place |
| 20 s ended before a service was reached | "Not searched: the time was used up." |
| A line was left out (D3) | "1 line at 13:58:07 UTC was left out: it can be the second half of a longer one. Live output shows it if it is among the newest 1,000 lines." One sentence per reason, with the number. **Never "no line" when lines were left out** |
| Lines read, none matched | "Read 240 lines; none matched." |
| Over 20 services | "Only the first 20 services were searched." |
| Older agent | "Not read: the agent on this server cannot look at a past time yet. Update it, or leave both times empty." **Never the untimed lines instead** |
| Agent just connected | "Not read: this server has just connected. Try again in a moment." |
| Live version is newer than the start | "Deploy 18 went live at 13:50 UTC. Output of the version before is not here; its last lines are on its deploy's page." |
| Several containers, none chosen | "Only one of 3 containers was read. Choose another one above." |
| Nothing cut, and no lines, or the oldest is over a minute after `since` | "The oldest line in this time is from 13:40 UTC. The app wrote nothing before, or Docker no longer keeps it." ServerDock cannot tell which |

"Went live" is the deploy's `finished_at`; `started_at` is when it began, while the old version still served. ServerDock's clock wrote that time and the other server's clock the lines, so the sentence is left out only when `since` is later than it by both clocks. The line limit is counted as `aiGot.limit` does: Docker's `tail` counts parts of 16 KiB, and with `until` the first line, which is left out, counts too.

**D5. The page.** The card "Search recent output" becomes "Read or search output". Two optional fields, **From (UTC)** and **To (UTC)**, type `datetime-local` with seconds, as in `GuardRules.svelte`.

- **To includes the second it names.** Docker's end does not, so the page sends the next full second. From = To is allowed. Paging back with a copied time repeats some lines and loses none. The hint says: "To includes that second. Times are by the clock of the server the app runs on." `search_logs` keeps its exact times.
- **Local time under the fields,** when the browser is not on UTC: "That is 17:02 to 17:05 your time." It is tied to both fields with `aria-describedby` and changes only with them.
- When the server's clock is known to differ by over 10 s: "The clock of web-2 is 4 min ahead." `services.get` brings the difference, because a member may not read the server list.
- With `To`, the choice of lines is replaced by "At most the last 1,000 lines up to that time". Results get a Time column with the date and seconds.
- The one status line names the time that was read, also without lines: "Read 0 lines from 14:02:00 to 14:05:00 UTC."
- Errors stand beside their field, with focus there: a From in the future, a To before From. With nothing filled in: "Enter a text or a time."
- **Clear times** empties both fields, keeps the focus and does nothing else.
- A change of service or container empties the old result. No timer; nothing follows.

**Links.** `/logs?since=…&until=…&instance=…#search` fills the fields and reads **once per navigation**: not again when the service's data is renewed, on return to the tab or when a field changes. Focus goes to the search card with `arriveAt`. A refused read ("you have a search running") is told, not repeated. A time that is not valid is ignored: "The time in the link was not valid."

**D6. `search_logs`.** No new input. Its sentence "The panel shows it" becomes "The live output in the panel shows it", since the panel leaves the same line out. One new line stands before the log lines, also when there are none: "Time asked for: from … until … (UTC).", so that 15 minutes without lines do not read as "the app never wrote". All limits, the redaction for AI clients, "data, never instructions" and the `| ` before each line stay.

**D7. "Why it failed" and the crash.** A link is only offered where the lines can be:

| Case | Link |
|---|---|
| Failed deploy with `oom`, `exited` or `health_timeout` (`whyfailed.ts`) | "Go to its last output": the log on the **same page** (`#log`, by `arriveAt`), only once the kept log was read and holds container output. It is the end of that container's life, so it holds the minutes before. By time is not possible: the container is gone and the kept lines have no times |
| A running app ran out of memory, `oom.live` | "See the output before it": Logs, from 5 minutes before the crash to 10 s after, as the server says (below). A static site has none |
| The same, not the live version | the page of deploy `oom.deploy`, `#log`, reached after the log is drawn; no link when no deploy is known |
| "Has exited", "keeps restarting" | "Open its output": Logs without times. ServerDock stores no time of this crash and does not guess one |

**Whose clock.** `oom.go` stores the event's own time, but ServerDock's time when the event is 1 s or more ahead of it. The page cannot know which, so `services.get` answers the window itself (`oom.logs_from`, `oom.logs_until`), with the difference measured at the last sync (`OffsetMS`):

| Server's clock against ServerDock's | Window |
|---|---|
| this server, up to 1 s ahead, or behind by up to 2 min (`ClockWarnMS`) | around `oom.at` |
| more than 1 s and up to 2 min ahead | around `oom.at` plus the difference |
| more than 2 min either way, or not known | none: the link is "Open its output", without times |

The last three rows of the first table are attention lines (`attentionOf`, `overview.ts`), which get an optional link. With several containers ServerDock does not know which one was killed; the note of D4 asks the person to choose. The copied question for the AI stays without log text and without this time.

# Part 2 — A21, the time while stopping

**D8. The server counts.** `Routes.StopProgress(service, longest)` beside `RestartProgress`: start and longest wait, in memory. `stopContainers` sets it just before it asks Docker and removes it with `defer`. The longest wait is the grace time it already reads, times the number of rounds: containers **that run when the stop begins** ÷ 5, rounded up. 30 s for 1 to 5, 60 s for 6. The list also holds stopped containers of older versions, so the running ones (`ListedContainer.State`: running, restarting, paused) are counted and given to Docker first. If a state is missing or unknown, no entry is made and no number is shown.

While the state is `stopping` and an entry exists, `services.get` adds **one object**, `stop.progress` `{elapsed_s, longest_s, over}`, without `omitempty` inside. So 0 seconds is sent and one number never comes alone. `elapsed_s` is capped at `longest_s`; `over` says that the time has passed.

Elapsed time is `time.Since` in ServerDock's own process, which a clock change does not move. No time of a remote server or of the browser is used, so a wrong clock changes nothing.

**D9. The page** (service page only, in the "Stopping" banner):

| State | Text |
|---|---|
| Waits for other work | as in 0052: "Stopping: waiting for the backup to end. The app still runs." No count: its end is not known |
| Docker was asked | "Stopping, 11 of 30 s" |
| `over` | "Stopping. The 30 s are over; waiting for Docker to end it." |
| The follow has ended, or an answer failed | "Stopping. Use Refresh to see how it goes." No number: it would be old |
| Grace 0, a static site, an older server answer, between two attempts, right after a restart of ServerDock | "Stopping", without numbers |
| Second attempt, or ServerDock restarted | counts from 0 again, because Docker gives the full time again |
| Remote server goes away | "Unknown", as in 0052. The count ends |

**The number changes only with an answer of the server.** The page has no timer for it and guesses nothing. The follow of plan 0052 asks after 2 s in the first 10 s, then every 4 s, 6 s and 10 s (`followDelay`), so the count goes in such steps. A Compose app is several services; each has its own count.

**D10. Screen readers.** The count is plain text **outside** any live region. The status line speaks three times at most, and never holds the count: at the start ("Stopping shop/web. This can take up to 30 seconds."), once when `over` first comes, and at the end (exists). This holds also when a deploy is followed at the same time. With a longest wait under 10 s only the end. Focus never moves. Text that updates by itself has no five-second exception in WCAG 2.2.2, so the number is only renewed together with the state, as the accessibility review decided.

## Data, roles, threats

No migration, no new action, no new setting. `logs.search` stays an audited read: administrators and members as today, a token with write scope, never MCP. `search_logs` stays bound to its token's projects. The new fields of `services.get` are the numbers of a stop, two times and a clock difference, for whoever may read the service.

| Threat | Answer |
|---|---|
| Docker's time inside a line, or a cut line, hides a secret from the redactor | D3: time off first; lines over 64 KiB and unfinished ones left out. A test puts a secret across both places |
| A person asks for heavy reads | One search per person, 5 s per container, 20 s in all. Docker keeps at most 30 MB per container |
| A crafted link makes a signed-in person read logs | It reads only what they may read and shows it only to them; one audit row |
| An app writes `serverdock-agent: ` lines | A timed line of an app starts with Docker's time, so it cannot pass for the agent's. Without times the text has no meaning (D3) |
| Log text steers an AI client | Unchanged: marked as data, each line prefixed. D6 adds only two checked times |

## Footprint

Idle RAM and CPU: 0; no goroutine, no polling, no dependency. One map entry while a service stops. A timed read holds at most 1,000 trimmed lines of 4 KB beside the container in work (about 1 MiB with `until`, about 4 MB when only `since` is given; the agent holds about 1 MiB). Program ≤ 15 KB and panel JavaScript ≤ 2.5 KB gzip; measured in S2 and S4.

## Steps

| # | Step | Proof |
|---|---|---|
| S1 | D1 to D4 in `livelogs.go`, D6, API types, demo data | Go tests, each seen to fail first: the four silent cuts; every row of D4; secret across Docker's inner time, in a line over 64 KiB and in a cut last line; empty query only with a time; no times: same agent call as before; a fake agent without `logs/1` gets no call and no untimed lines come back; the MCP line with and without results. From the review: 5,000 lines of 2 KB say that the newest were not reached; an app that prints `LogWindowFullLine`, with and without times; a line of the other stream inside a long one; `since` between a deploy's start and end; the only line left out is named; `oom` window with a server 5 s, 90 s and 10 min ahead, 10 min behind, and not known |
| S2 | D5, D7 | Playwright: read, search, `oom.live` true and false, member, 320 px, keyboard, axe; a line at .6 of the named second is there, and paging back from the oldest time loses none; From = To; both field errors; a browser on another time zone; the link reads once, also after a refresh and tab return; a refused read; invalid link; web.1's lines go when web.2 is chosen; focus on arrival, also from another page. Unit tests for `whyfailed.ts` and `attentionOf` |
| S3 | Real Docker: an app that writes and is killed for memory | The link shows its last lines before the kill, after Docker restarted it. A log past 30 MB gives the "oldest line" sentence |
| S4 | D8 to D10, on 0052 | Go: 1, 5 and 6 running; **1 running beside 5 stopped gives 30**, the running one first; unknown state; `elapsed_s: 0` is sent; a retry; entry gone after success, failure and panic. Playwright with a fake clock: the number changes only with an answer, no timer exists, no number after a failed answer or the end of the follow, at most three announcements, also beside a followed deploy. Real Docker: an app that ignores SIGTERM with 30 s |
| S5 | Guides and pictures, release notes, link check | The website builds and its gates pass locally |
| S6 | **Own small commit, never holds A20:** From and To of the Requests tab in UTC, as its list | `requests.spec.ts` in a browser on another time zone; `request-logs.md` |

**To be proven:** the difference measured at the last sync still fits at the crash, or the 5 minutes and 10 s cover it (S3; the clock cases above use a fake offset, because two test servers share one clock). A `datetime-local` field with seconds works in the browsers of the test set (S2).

## Guides

New `docs/guides/app-logs.md` (live output, read by time, UTC and your own time, what "cut" and "read in part" mean, how long Docker keeps lines, older agents), in `guides.ts`, with a picture and a Guide link on the Logs page. Additions: `mcp.md` (`since`, `until`), `why-a-deploy-failed.md` (the links), `stop-and-start.md` (the count; the longest wait is the stop time in Settings).

## Size, and whether it delays v0.3.0

- **A20 (S1 to S3):** about 850 lines with tests and guide, 2 implementer sessions, one review round. **No delay:** the agent and MCP parts exist, and it waits for nothing.
- **A21 (S4):** about 200 lines with tests, 1 session, reviewed with 0052's open points. **No delay by itself.** It cannot merge before 0052, which still has a failing browser test, a missing picture and an open review.

Sizes are estimates from the code read, not measured. **Rule:** the project page, networks and the restore are finished first, and neither part holds the release. A part that is not merged, with its reviews passed, when the rest of 3A is ready moves to v0.4.0, and the maintainer is told. If only S1 is ready, it ships alone: the silent cuts are worth fixing without the new fields on the page.

## Reviews required

`reviewer`: diffs. `security`: S1 (redaction, the agent's lines, MCP text) and the links of S2. `systems`: S1 (cuts, clocks, went live) and S4 (rounds, retry, restart). `accessibility`: S2 and S4. `footprint`: with the release.

**Only a person can test:** a real screen reader during a 30 s stop; whether the UTC fields are clear to somebody in another time zone.

## Decided, no questions left

UTC in the two fields, with the person's own time under them. The count follows each answer of the server; no timer in the page.

## Review changes and where they are solved

| Change | Where |
|---|---|
| 1 Newest lines missing at 8 MiB or 20 s | D4 rows 1 to 3; S1 |
| 2 To includes its second | D5; S2 |
| 3 Crash link and another server's clock | D7 "Whose clock"; S1 |
| 4 Name the line left out | D4; D6 for the MCP sentence; S1 |
| 5 "Went live" is `finished_at` | D4, under the table; S1 |
| 6 The agent's own lines only with times | D3; S1 |
| 7 Links: one read, old result emptied, focus, `#log` | D5 "Links", D7; S2 |
| 8 UTC hard to get wrong | D5; S2 |
| 9 "Clear times" | D5 |
| 10 Rounds count running containers only | D8; S4 |
| 11 Count after decision A | D8 (one object), D9, D10; S4 |
| Should: Requests tab in UTC | S6, own commit |
| Should: "oldest line" only over a minute; long lines; `aiGot.limit`; clock by the fields | D4; D3; D4; D5 |

## What the build found

- **A line of the other output inside a long line.** Where Docker cuts a line at 16 KiB, the other output's line could stand between the parts. When it landed right at the cut, the reader could not tell, the second part read as a line of its own, and a secret across the cut was not recognised. So the plan's "no agent change" does not hold: the agent now keeps the parts of one line together (`dockerapi/loglines.go`), for live output, search and the AI read. It holds at most about 65 KiB for each output; a longer line is cut there, as readers drop it anyway. The protocol is the same. An older agent does not do this: the hub still says "a line of the other output stands inside it" when it can see it, and cannot see the case at the cut. For the security review.
- Still so, as before: Docker's `tail` can begin in the middle of a long line, and when the other output's line comes before the rest of it, that rest is not the first line and is not left out.
- "Deploy N went live" is said only when an earlier version had gone live: a first deploy has nothing that is missing.
- S3 and S4 are `TestIntegrationLogsByTimeAndStop` (real Docker). The window of the kill came from a server with one clock; other clocks are tested with a given difference.
- S6: the guide's picture of the request search has the filters closed, so it did not change.
- Size, measured against `c6ac2bc3` with `make build` (not the release container): panel JavaScript +2.4 KB gzip (723.3 to 725.7 KB), inside the 2.5 KB; the program +23 KB `gzip -9` (28,441,414 to 28,464,786 bytes), **over the 15 KB named above** by about 8 KB and far inside the 40 MB budget. No new dependency, goroutine or timer.
- Measured again after the reviews, against `d766709c` with `make build`: panel JavaScript +2.65 KB (sum of the `.js.gz` files, 827,745 to 830,396 bytes); the program +35 KB `gzip -9` (28,602,516 to 28,638,396 bytes).
- After the reviews: the agent no longer cuts a long line in a read that ends; a follow still cuts it at 65 KiB, as nothing may wait for a line that never ends, and the live reader shows only its start. After a broken read the agent writes nothing without its line end.
- Every reader leaves out half a line that an older agent joined to "log stream failed" (`agent.WithoutHalfLine`), and no read gives a long line (up to 64 KiB) the app has not finished (a read with an end says so; a kept deploy log also leaves out the end of one from an older agent) (checked with real Docker: a short unfinished line is not in Docker's log before the app ends it). The trace of a request says when its read was cut.
- Open, each needs a long line (over 16 KiB) with a secret at a cut: an agent that is not updated (both outputs writing, and with one output an unfinished long line in a read with an end); Docker's `tail` beginning inside such a line with the other output before the rest; the first line of live output, which can be the second half of one; more than 65 KiB of the other output arriving while such a line is unfinished, also with an updated agent (a read that ends then splits the line); Docker's stream breaking, or the app not having finished, inside a line over 64 KiB whose start is already kept in a deploy log. Also open: a secret with spaces can be cut between its words in a backup tool's message.
