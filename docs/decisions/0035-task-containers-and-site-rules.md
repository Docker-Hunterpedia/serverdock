# 0035 — Commands run in task containers, a job timer, site rules in the proxy, and 355.5 KB of panel JS

**Status:** accepted for plan 0037. The maintainer approved the JS ceiling in writing (2026-12-22). **Date:** 2026-12-22. **Amends:** the "one next-due timer" rule and the JS row in [`docs/architecture.md`](../architecture.md).

**Context.** Apps need commands that are not the app itself: a migration before a deploy, a nightly cleanup. They also need simple rules in front of them: a login, a redirect, a maintenance page. ServerDock's budgets allow no container per feature and no polling.

**Decision.**

1. **A command runs in its own short-lived container** of the app's image, not in the running container. It gets the app's variables, mounts, network, limits and the same refusals as the app (`policy.CheckCreate`), and the label `serverdock.task` in place of `serverdock.attempt`, so no code that looks after versions takes it for one. The maintainer chose this over `exec`: a job cannot take memory from the app's own limit, and it is never killed by a deploy.
2. **Commands are argument lists.** A shell runs only when the list says so (`/bin/sh -c`), which the panel's form does by default and shows.
3. **The scheduler of jobs has one timer of its own**, armed only while at least one job is on. The durable job queue could not carry it: it runs one job per service at a time, so a long nightly job would hold up every deploy of that app. Waiting for a run is one long request to the agent, not polling.
4. **Runs outlive ServerDock.** The row is written before the container exists. A restart or an update of ServerDock waits for the same container again.
5. **Before fails: stop. After fails: keep and alert** (maintainer, 2026-12-22).
6. **Site rules are answered in the proxy's own route table**, next to stop-first's maintenance page. No Caddy reload, no extra process. Order: maintenance, login, redirect.
7. **Site passwords are PBKDF2-HMAC-SHA256, 600,000 rounds**, from the standard library. The panel's own argon2id costs 19 MiB a try, too much for a proxy that strangers can ask. One check runs at a time, wrong tries make an address wait, and a right password is remembered in memory only as a keyed digest.
8. **It fails closed.** An agent that does not know the rules is not given a protected app.
9. **The panel's JS ceiling goes from 350 to 355.5 KB.** The new screens measure +9.4 KB, all in lazy route chunks; the first load does not grow. (One shared chunk for the Svelte and SvelteKit modules has since brought the total to 351.8 KB.) The alternative was to leave out a screen for something the API can do.

**Consequences.**

- A task can use as much memory again as the app's limit while it runs. At most four jobs run at once on the hub.
- `Authorization` belongs to ServerDock on a protected app.
- The next panel feature needs its own track and reason; 0.6 KB is left.
