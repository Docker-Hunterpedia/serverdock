# 0036 — A person approves what an AI client asks for, config files are written before the start, restore tests are their own job, and new size limits

**Status:** accepted for plan 0038. The maintainer set the JS ceiling in writing (2026-12-22). **Date:** 2026-12-22. **Amends:** the JS and binary rows in [`docs/architecture.md`](../architecture.md); the release build tags. **Builds on:** [ADR 0006](0006-mcp-first-ai.md), [ADR 0035](0035-task-containers-and-site-rules.md).

**Context.** Plan 0038 adds seven tools for the person who runs the apps: one-off commands and a CLI, change requests from AI clients, more alert channels, more git providers, config files, promote and clone, and restore tests. Some of them could have been built in a way that costs memory at idle or gives a token more power. These are the choices that should last.

**Decision.**

1. **An AI client can ask, never act.** A read token may be allowed to store a request. The code it reaches (`Registry.Check`) has no path to an execution. A signed-in admin approves, and the action runs with that person's rights and confirmations. There is no "approve all" and no approval by a token.
2. **An approval is for what was shown.** It carries a digest of the action, the input, the service's id and every setting on the page. Anything that changed in between makes it stale.
3. **No log line for AI clients yet.** The investigation tools answer with ServerDock's own words and names of settings. Logs can hold private data, so they need a decision of their own and a switch per token.
4. **A one-off command is a task container** like a scheduled job (ADR 0035), and outlives a restart of ServerDock. It needs `admin`, because it is any program with the app's secrets.
5. **The CLI is the same binary and an ordinary API client.** It has no way to skip the certificate check: an unknown certificate is confirmed by its fingerprint and pinned.
6. **Config files are written into the created container before it starts,** through Docker's archive call, and not mounted from the host. So they work the same on an enrolled server, leave nothing on the host's disk, and are frozen in a deploy like variables. For an app that must stop before its new version starts, the files are written before the stop, so a path that cannot work costs no outage. The agent refuses a symlink anywhere in the path, because it could lead into a mount.
7. **A restore test is a job of its own with its own lock.** It never holds the service's lock, so it delays no deploy of an image. Only one heavy job runs at a time on a server this small, so a test starts after every other waiting job, and a restore or a build that arrives stops it. A backup waits for it, at most about 30 minutes. A test that could not start or was cut off is recorded as "did not run", apart from a failed one: it says nothing about the backup and the next backup is tested. Its container has no network and none of the service's labels, so nothing can take it for the live database.
8. **A clone never deploys and never acts on the original.** It gets empty volumes and new database passwords. What it leaves out is listed, by name.
9. **Status tokens are apart from fetch tokens,** because a Dockerfile can read the fetch token.
10. **The panel's JS ceiling is 500 KB.** The new screens take the total from 351.8 to 367.4 KB, all in lazy route chunks; the first load stays at 43.7 KB. The maintainer first agreed to 366 KB and then set 500 KB. It is a ceiling, not room to fill: the allowance per track still gates every change, and any growth needs its own measured track and a reason. (Raised to 519 KB for Phase 2 with plans 0043 and 0044: see the budget table in [architecture.md](../architecture.md).)
11. **The release binary is built with `nobadger`, `nomysql` and `nopgx`,** the tags of Caddy's own releases. Caddy's certificate library otherwise links database drivers that ServerDock never opens. That took the binary from 23,566,216 to 21,667,681 bytes (gzip -9), so the 23.5 MB ceiling of [ADR 0034](0034-raise-binary-ceiling-23-5mb.md) holds, which the seven features would have passed by about 60 KB. The release gate requires exactly these tags.

**Consequences.**

- Nothing new runs at idle: no timer, no poller, no goroutine.
- An enrolled server needs the new agent for config files (`files/1`). An older agent is refused before anything changes. Restore tests run on the panel's own server, like the backups they test.
- A MySQL restore test needs about 1 GB of free memory, so turning the tests on for MySQL is refused on a 1 GB server, with the reason.
- A config file under a path that is a symlink in the image must be given by its real path; the error names it.
- Real deliveries from GitLab, Forgejo and Bitbucket, and real messages to the new alert services, were not tested before this was merged; the tests follow their documents.
