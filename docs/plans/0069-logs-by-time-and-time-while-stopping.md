# Plan 0069 — Logs by time, and the time while stopping (Phase 3A: A20 and A21)

**Status:** DRAFT, for review. **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), A20 and A21. **Builds on:** plans 0011, 0043, 0047, [0055](0055-why-it-failed-and-lost-login.md), [ADR 0046](../decisions/0046-logs-for-ai-clients.md). **A21 needs first:** [plan 0052](0052-stop-and-start.md) merged.

## Goal

- **A20:** a person reads or searches an app's output between two times, and is told when the answer was cut. After a crash, one link opens the minutes before it.
- **A21:** while a service stops, its page says "Stopping, 11 of 30 s".

The two parts share no code. Either can ship or move without the other.

## Out of scope

- Keeping logs longer than Docker does, or collecting them in the background. Times in the live output or in kept deploy logs.
- `since`/`until` for the request log (it has its own times), the server's logs (plan 0049) and the command line.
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

**D3. Reading a timed line.** Reuse `aiSpan.window`, `outside` and `unstamp`. Docker's time is taken off **before** redaction, because it can stand inside a long line and split a secret. Then `cleanLogLine`, and only then the match, as today. Left out and counted: the first line, a line over 64 KiB and a last line without its end. The agent's own line (`LogWindowFullLine` or another `serverdock-agent: ` line) is recognised first: today's loop would drop it as "the first line" and say "no line matched".

**D4. What the answer says.** Each match gets `time`. Each service gets `oldest`, the time of the oldest line read, and all its notes, not only one. Fixed sentences:

| Case | Text |
|---|---|
| Limit of lines, 1 MiB or 8 MiB | "Cut: only the newest 1,000 lines were read, back to 13:58:07 UTC. Choose an earlier end to see older ones." |
| 5 s ended | "Not read: too much output before that time. Choose a later start." No other lines take their place |
| 20 s ended | the service in work: "searched in part"; each one after it: "not searched: the time was used up" |
| Over 20 services | "Only the first 20 services were searched." |
| Older agent | "Not read: the agent on this server cannot look at a past time yet. Update it, or leave both times empty." **Never the untimed lines instead** |
| Agent just connected | "Not read: this server has just connected. Try again in a moment." |
| Live version is newer than the start | "Deploy 18 went live at 13:50 UTC. Output of the version before is not here; its last lines are on its deploy's page." |
| Several containers, none chosen | "Only one of 3 containers was read. Choose another one above." |
| Nothing cut, but the oldest line is later than `since` | "The oldest line in this time is from 13:40 UTC. The app wrote nothing before, or Docker no longer keeps it." ServerDock cannot tell which |

**D5. The page.** The card "Search recent output" becomes "Read or search output". Two optional fields, **From (UTC)** and **To (UTC)**, type `datetime-local` with seconds, as in `GuardRules.svelte`; the panel shows UTC nearly everywhere. The hint says: "By the clock of the server the app runs on. Now it is 14:02 UTC in your browser." With `To`, the choice of lines is replaced by "At most the last 1,000 lines before that time". Results get a Time column with the date and seconds. **Newest lines** empties both fields. No timer; nothing follows.

`/logs?since=…&until=…&instance=…` fills the fields and reads once. Anything that is not a valid time is ignored, and the page says "The time in the link was not valid."

**D6. `search_logs`.** No new input. One new line stands before the log lines, also when there are none: "Time asked for: from … until … (UTC).", so that 15 minutes without lines do not read as "the app never wrote". All limits, the redaction for AI clients, "data, never instructions" and the `| ` before each line stay.

**D7. "Why it failed" and the crash.** A link is only offered where the lines can be:

| Case | Link |
|---|---|
| Failed deploy with `oom`, `exited` or `health_timeout` (`whyfailed.ts`) | "Go to its last output": the log on the **same page** (`#log-title`). It is the end of that container's life, so it holds the minutes before. By time is not possible: the container is gone and the kept lines have no times |
| A running app ran out of memory, `oom.live` | "See the output before it": Logs, from 5 minutes before `oom.at` to 10 s after. A static site has none |
| The same, not the live version | the page of deploy `oom.deploy`, `#log-title`; no link when no deploy is known |
| "Has exited", "keeps restarting" | "Open its output": Logs without times. ServerDock stores no time of this crash and does not guess one |

The last three are attention lines (`attentionOf`, `overview.ts`), which get an optional link. With several containers ServerDock does not know which one was killed; the note of D4 asks the person to choose. The copied question for the AI stays without log text and without this time.

# Part 2 — A21, the time while stopping

**D8. The server counts.** `Routes.StopProgress(service, longest)` beside `RestartProgress`: start and longest wait, in memory. `stopContainers` sets it just before it asks Docker and removes it with `defer`. The longest wait is the grace time it already reads, times the number of rounds (containers ÷ 5, rounded up): 30 s for 1 to 5 containers, 60 s for 6. `services.get` adds `stop.elapsed_s` and `stop.longest_s` while state is `stopping` and an entry exists.

Elapsed time is `time.Since` in ServerDock's own process, which a clock change does not move. No time of a remote server or of the browser is used, so a wrong clock changes nothing.

**D9. The page** (service page only, in the "Stopping" banner):

| State | Text |
|---|---|
| Waits for other work | as in 0052: "Stopping: waiting for the backup to end. The app still runs." No count: its end is not known |
| Docker was asked | "Stopping, 11 of 30 s" |
| The longest wait has passed | "Stopping. The 30 s are over; waiting for Docker to end it." The count never passes 30 |
| Grace 0, a static site, an older server answer, between two attempts, right after a restart of ServerDock | "Stopping", without numbers |
| Second attempt, or ServerDock restarted | counts from 0 again, because Docker gives the full time again |
| Remote server goes away | "Unknown", as in 0052. The count ends |

The follow of plan 0052 asks every 2 to 10 s. Between answers the page adds the seconds since the last one (`performance.now()`), with one timer that exists only while a count is shown and the tab is visible. A new answer always wins. A Compose app is several services; each has its own count.

**D10. Screen readers.** The count is plain text **outside** any live region. The status region says three things at most: once at the start ("Stopping shop/web. This takes up to 30 seconds."), once when the time is over, and the end (exists). With a longest wait under 10 s only the end. Focus never moves. Text that changes each second must be paused or be essential (WCAG 2.2.2); this one is progress and ends by itself. The accessibility review decides; its fallback is to change the number only with each answer.

## Data, roles, threats

No migration, no new action, no new setting. `logs.search` stays an audited read: administrators and members as today, a token with write scope, never MCP. `search_logs` stays bound to its token's projects. The new fields of `services.get` are two numbers, for whoever may read the service.

| Threat | Answer |
|---|---|
| Docker's time inside a line, or a cut line, hides a secret from the redactor | D3: time off first; lines over 64 KiB and unfinished ones left out. A test puts a secret across both places |
| A person asks for heavy reads | One search per person, 5 s per container, 20 s in all. Docker keeps at most 30 MB per container |
| A crafted link makes a signed-in person read logs | It reads only what they may read and shows it only to them; one audit row |
| An app writes `serverdock-agent: ` lines | A timed line of an app starts with Docker's time, so it cannot pass for the agent's |
| Log text steers an AI client | Unchanged: marked as data, each line prefixed. D6 adds only two checked times |

## Footprint

Idle RAM and CPU: 0; no goroutine, no polling, no dependency. One map entry while a service stops. A timed read holds at most 1,000 trimmed lines of 4 KB beside the container in work (about 1 MiB in the panel, the same in the agent). Program ≤ 15 KB and panel JavaScript ≤ 2.5 KB gzip; measured in S2 and S4.

## Steps

| # | Step | Proof |
|---|---|---|
| S1 | D1 to D4 in `livelogs.go`, D6, API types, demo data | Go tests, each seen to fail first: the four silent cuts; every row of D4; secret across Docker's inner time, in a line over 64 KiB and in a cut last line; empty query only with a time; no times: same agent call as before; a fake agent without `logs/1` gets no call and no untimed lines come back; the MCP line with and without results |
| S2 | D5, D7 | Playwright: read, search, invalid link, `oom.live` true and false, member, 320 px, keyboard, axe. Unit tests for `whyfailed.ts` and `attentionOf` |
| S3 | Real Docker: an app that writes and is killed for memory | The link shows its last lines before the kill, after Docker restarted it. A log past 30 MB gives the "oldest line" sentence |
| S4 | D8 to D10, on 0052 | Go: 1, 5 and 6 containers, a retry, entry gone after success, failure and panic. Playwright with a fake clock: count, cap, late answer, hidden tab, at most three announcements. Real Docker: an app that ignores SIGTERM with 30 s |
| S5 | Guides and pictures, release notes, link check | The website builds and its gates pass locally |

**To be proven:** `oom.at` and Docker's line times are close enough for the 5 minutes on a remote server (S3; two connected servers in the integration test). Every agent released with v0.2.0 or later has `logs/1` (S1, from the tag). A `datetime-local` field with seconds works in the browsers of the test set (S2).

## Guides

New `docs/guides/app-logs.md` (live output, read by time, what "cut" means, how long Docker keeps lines, older agents), in `guides.ts`, with a picture and a Guide link on the Logs page. Additions: `mcp.md` (`since`, `until`), `why-a-deploy-failed.md` (the links), `stop-and-start.md` (the count; the longest wait is the stop time in Settings).

## Size, and whether it delays v0.3.0

- **A20 (S1 to S3):** about 700 lines with tests and guide, 2 implementer sessions, one review round. **No delay:** the agent and MCP parts exist, and it waits for nothing.
- **A21 (S4):** about 200 lines with tests, 1 session, reviewed with 0052's open points. **No delay by itself.** It cannot merge before 0052, which still has a failing browser test, a missing picture and an open review.

Sizes are estimates from the code read, not measured. **Rule:** neither part holds the release. A part that is not merged, with its reviews passed, when the rest of 3A is ready moves to v0.4.0, and the maintainer is told. If only S1 is ready, it ships alone: the silent cuts are worth fixing without the new fields on the page.

## Reviews required

`reviewer`: plan and diffs. `security`: S1 (redaction, links, MCP text). `accessibility`: S2 and S4 (D10). `systems`: S1 (older agents, time limits) and S4 (retry, restart). `footprint`: with the release.

**Only a person can test:** a real screen reader during a 30 s stop; whether the UTC fields are clear to somebody in another time zone.

## Question for the maintainer

**UTC or the person's own time in the two fields?** The Requests page takes local time, the App protection rules take UTC. Recommendation: **UTC**, because the times shown beside the lines are UTC and can be copied into the fields. The plan is written this way.
