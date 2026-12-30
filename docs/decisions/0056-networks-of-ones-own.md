# 0056 — Networks: automatic and visible, and one's own when wanted

**Status:** the behaviour is accepted by the maintainer (2026-12-28); the technical part was tested ([research 10](../research/10-phase-3a-proof.md)). **Date:** 2026-12-28.

**Context.** ServerDock makes two kinds of network by itself: one through which its proxy reaches the apps, and one per project in which services find each other by name. The panel never says so. A Compose file that keeps `frontend` and `database` apart is refused. In Dokploy and Coolify a shared network lets short names such as `db` reach another project's database.

**Decision.**

1. The automatic networks stay the default, and the panel shows what they are for. Nobody has to make or join a "proxy" network.
2. A project can have its own networks. A service that has one talks only inside the networks it shares; the others stay in the project network.
3. A network can be shared by projects of one server. Names in it are always `service.project`, never the bare service name.
4. "No internet" is honest or not offered: every app is on the proxy's network today, which has a way out. A service without a domain can stay off it.
5. An import keeps networks that separate, and drops the old proxy's network. It never merges two networks silently.
6. A network does not span servers.
7. Networks of one's own are always `internal`. The proxy's network is the only way out: a second one would move the default gateway of a running container.
8. Joining, leaving, and internet on or off apply at once, without a restart (Docker 25, 28 and 29).

**Consequences.**

- A web app that is broken into cannot reach the database when the project says so.
- More states to show, to check and to clean up.

## Amended while building (plan 0053)

- Point 3: the name in a shared network is `service.project.internal`. A name without `.internal` could resolve on the internet for a service that has left the network.
- Point 4: a service without internet is moved from the proxy's network to a second bridge of the same size with no way out (`serverdock-<id>-off`, `internal`, no traffic between containers), at the same host number. A service with a domain, a public port or database access from outside cannot be without internet.
- A database or app is put in a shared network only when it runs without the `NET_RAW` capability.
- Point 5 comes in two parts. Moving in from an old panel (3B) keeps separating networks. Compose files and adoption keep them in a later release; until then they are refused with the reason, and nothing is merged.
