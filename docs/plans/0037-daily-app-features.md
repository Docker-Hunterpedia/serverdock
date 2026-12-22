# Plan 0037 — Daily app features: jobs, deploy commands, `.env` import, site rules

**Status:** implemented on `daily-app-features` (one PR with the fix for an interrupted install). Scope agreed with the maintainer 2026-12-22; one agent, no separate plan review, one security review of commands and passwords. Decision record: [ADR 0035](../decisions/0035-task-containers-and-site-rules.md).

**Roadmap:** Phase 2, "cron jobs, pre/post-deploy commands", "redirects, basic auth, maintenance mode", "import `.env`".

## What it adds

| Feature | Behaviour | Actions |
|---|---|---|
| Scheduled jobs | A command on a five-field schedule with its own timezone, in a short-lived container of the live version. Never overlaps itself. Output and recent runs are kept; a failure alerts | `cron.list`, `create`, `update`, `remove`, `run`, `stop`, `runs`; `services.command_output` |
| Command before a deploy | Runs in the new image before it takes traffic. A failure stops the deploy; the old version keeps running. It may run twice after an interruption | `services.set_deploy_commands` |
| Command after a deploy | Runs once the new version is live. A failure keeps the new version and alerts. A cancel, or a newer deploy or rollback, stops it | the same |
| `.env` import | Paste or choose a file, see what is new and what changes, add it to the list, then save. Nothing is removed. Read in the browser | none (`services.env_set`) |
| Redirects | One exact path to a path or an `https://` address; a whole domain to another domain of the same service | `services.set_redirects`, `domains.set_redirect` |
| Password protection | Several people, each with their own login (HTTP Basic) | `services.set_login`, `remove_login`, `services.site` |
| Maintenance page | A switch per app with its own text; the app keeps running behind it | `services.set_maintenance` |

Compose stacks are translated into ordinary services, so all of it applies to them too.

## Limits

| What | Limit |
|---|---|
| Jobs per service, running at once on the hub | 20, 4 |
| A job's time | 10 s to 24 h (default 1 h); a deploy command 10 s to 1 h (default 10 min) |
| Output kept | the last 32 KiB of a run, for the last 20 runs of a job; 100 runs listed |
| A time missed while ServerDock was down | runs late within 10 minutes, else recorded as missed |
| Logins, redirects per app | 20, 50; all site rules of one server together 24 KiB |

## Out of scope

Patterns in redirects, custom error pages, single sign-on in front of an app, commands during a rollback (it runs neither), jobs for databases (their backups have a schedule of their own).

## Known

- A task shares the volumes, variables and limits of the app; it can damage the app's data like the app can.
- An app that reads the `Authorization` header itself conflicts with password protection.
- A login on a public port travels without encryption. The panel warns; it does not refuse.
- Site rules are checked when a request starts. A connection that is already open (a WebSocket) outlives a new login, a removed one and the maintenance page.
- Behind a CDN, visitors share its addresses, and so the count of wrong passwords.
- An agent without `tasks/1` or `rules/1` is refused with `server_agent_old`; a protected app never falls back to open.

## Footprint

- Binary (linux/amd64, `gzip -9`): 23,221,050 B of 23,500,000. No new module.
- Panel JS: 345.5 to 354.9 KB, over the old 350 KB ceiling, so the ceiling is 355.5 KB (ADR 0035). Sharing the Svelte and SvelteKit modules in one chunk then brought it to 351.8 KB as the CI measures it, and the first load from 45.2 to 43.6 KB.
- Idle: one goroutine on the hub. Its timer exists only while a job is on.
