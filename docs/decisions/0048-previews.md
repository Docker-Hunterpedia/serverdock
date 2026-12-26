# 0048 — A preview is an environment that ServerDock makes and deletes

**Status:** accepted for plan 0045. **Date:** 2026-12-25. **Builds on:** [ADR 0037](0037-environments-and-members.md), [ADR 0021](0021-builds.md).

**Context.** People want to try a pull request before it is merged. That runs code nobody deployed on purpose, sometimes a stranger's, on a server that holds production.

**Decision.**

1. **A preview is a project row of plan 0039** (`<project>-pr-<n>`, environment `pr-<n>`), so names, networks, API and pages keep their meaning. Only ServerDock creates anything in it.
2. **One function moves a preview.** `previews.settle` compares the row, the services and the jobs in one write transaction, queues what is missing and sets the state. It can run any number of times; events, job ends, a start and the daily run call it. No new loop or timer.
3. **Nothing is copied from production unless listed.** Variables are a list of their own. A database starts empty; a copy of the newest backup that was read back is opt-in, for own branches only, made before the preview first runs, and needs a login.
4. **A stranger's code runs on a server of its own.** Forks and bots are off by default, need an enrolled server that holds nothing but previews, and an administrator's approval of each commit with a fresh code. They get no secret, credential, data or kept cache.
5. **Removal is automatic and checked**: on close, by age (7 days by default) or by button, only for the project whose id, environment and base match the row. A failed removal raises an alert and is tried again.
6. **The provider hears a commit status**, never the panel's address.

**Consequences.**

- Bitbucket, previews from images built in CI and a comment on the pull request are left out.
- A preview can reach the internet, the server's local network and its metadata address. Everyone who can push a branch can read what a preview is given.
- A preview adds apps to the server while it is open; the caps (3 per project, 10 per server, memory per container) bound it.
- A project with a database can only be previewed on the panel's server.
