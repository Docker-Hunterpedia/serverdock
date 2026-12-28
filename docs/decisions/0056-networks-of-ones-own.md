# 0056 — Networks: automatic and visible, and one's own when wanted

**Status:** the behaviour is accepted by the maintainer (2026-12-28); the technical part waits for the test in plan 0048, A0. **Date:** 2026-12-28.

**Context.** ServerDock makes two kinds of network by itself: one through which its proxy reaches the apps, and one per project in which services find each other by name. The panel never says so. A Compose file that keeps `frontend` and `database` apart is refused. In Dokploy and Coolify a shared network lets short names such as `db` reach another project's database.

**Decision.**

1. The automatic networks stay the default, and the panel shows what they are for. Nobody has to make or join a "proxy" network.
2. A project can have its own networks. A service that has one talks only inside the networks it shares; the others stay in the project network.
3. A network can be shared by projects of one server. Names in it are always `service.project`, never the bare service name.
4. "No internet" is honest or not offered: every app is on the proxy's network today, which has a way out. A service without a domain can stay off it.
5. An import keeps networks that separate, and drops the old proxy's network. It never merges two networks silently.
6. A network does not span servers.

**Consequences.**

- A web app that is broken into cannot reach the database when the project says so.
- More states to show, to check and to clean up.
- What applies at once and what needs a restart is said in the panel, after it was measured.
