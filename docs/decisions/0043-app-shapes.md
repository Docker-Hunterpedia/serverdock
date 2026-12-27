# 0043 — App shapes: several containers per deploy, files without a container, ports beside the proxy

**Changed by [0052](0052-two-factor-at-sign-in-counts-for-the-session.md):** opening database access needs a signed-in administrator, not a fresh code.

**Status:** accepted. **Date:** 2026-12-25. Plan: [0043](../plans/0043-app-shapes.md). It extends [ADR 0035](0035-task-containers-and-site-rules.md).

**Context.** A service was one container that answers HTTP. Real apps also need a worker beside the website, more than one copy, a site that is only files, a port that is not HTTP, and a database that a person can reach from their own computer. Each could have been a new kind of object with rules of its own.

**Decision.**

1. **A worker is a process of the app, not a second service.** It shares the image, the variables and the volumes, and goes live in the same commit. A service per process was rejected: secrets would be copied, one webhook would start several deploys, and a crash between two commits would leave a new website with an old worker.
2. **Copies run on one server.** They cover a container that stops, not a server that fails. Copies on several servers stay out of Phase 2.
3. **A static site has no container.** Its files come from the image and are served by the proxy that runs anyway, so a site costs disk and no memory.
4. **The release step is never repeated by itself.** ServerDock cannot know how far a migration got. It says so and leaves the next step to a person.
5. **Ports that are not HTTP go through a small forwarder in ServerDock, not through Docker's published ports and not through Caddy.** Docker's rules pass by the host's firewall and cannot hold a list of addresses or limits per address. A layer 4 module for Caddy would be a new dependency, and every change would reload the proxy of all apps.
6. **A database is never open to everyone.** Access needs a list of addresses, TLS, a signed-in administrator with a fresh code, and a proof that the database refuses a wrong password. API tokens cannot open it.
7. **IPv6 for containers is off by default** and starts only where Docker's own filter for it is on.

**Consequences.**

- Everything that names "the container" of a service now names one of several: logs, restarts, metrics and alerts.
- Every deploy, and every restart of ServerDock, cuts the open connections of public ports, because the forwarder lives in the server process.
- Static sites and public ports exist on the panel's own server only. Files and listeners on enrolled servers need their own review.
- Stopping the app during a migration that does not fit the running version stays manual: maintenance page, then a stop-first deploy.
