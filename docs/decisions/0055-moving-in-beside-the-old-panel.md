# 0055 — Moving in beside Dokploy or Coolify: look first, copy, one hand-over of the ports

**Status:** accepted by the maintainer on 2026-12-28; to be proven on a test server (plan 0048, B0). **Date:** 2026-12-28.

**Context.** People want to try ServerDock on the server that runs their Dokploy. Both want ports 80 and 443, and ServerDock's installer refuses when they are taken. The first idea was that ServerDock takes the ports early and passes the other domains on. Dokploy puts its proxy back on 80 and 443 when some of its proxy settings change, browsers may keep using HTTP/3 to the old app, and passing encrypted traffic on is new code ([research 08](../research/08-import-dokploy-coolify.md), section 6.3).

**Decision.**

1. **Guest install:** with the ports taken, the panel answers on 8443 only, and no certificate is asked for.
2. **Look first:** a read-only report from Docker. Reading the old panel's database is a separate button for the owner, with a code and an entry in the activity log. It reads named columns in a read-only transaction and refuses versions it does not know. An API key is the other way.
3. **Copy, never share:** a volume or a database is copied after the old app was stopped. The old data stays as it was.
4. **The old proxy stays in front.** For each switched app ServerDock adds one route file to it. Go back means removing the file.
5. **One hand-over at the end:** take over the certificates, stop the old panel and its proxy, take the ports, check every domain, or put everything back.
6. ServerDock deletes nothing of the old panel by itself.
7. **At the end only ServerDock is left, and no domain goes off by surprise** (added by the maintainer on 2026-12-28):
   - A database that ServerDock does not offer as a managed one, such as MariaDB, moves as an ordinary app: the old one is stopped, its volume copied, the same version started. It has no table browser and no dumps; its volume can be backed up.
   - An app that really cannot move (it needs rights that ServerDock refuses) keeps running in its old container. ServerDock's proxy serves its domain and certificate and sends the visitors there. The panel lists it as "Runs outside ServerDock": no deploys, no backups, no logs promised.
   - A domain stops only when a person ticks that it may.

**Consequences.**

- Certificates, renewals and apps that have not moved are not touched until the end.
- The old panel stays installed and keeps using memory during the move.
- ServerDock writes into a folder of the old proxy, and trusts the visitor's address from that proxy only.
- A move needs room for a second copy of the data.
- The reader has to follow new versions of the old panels.
- Sending a domain to a container that ServerDock did not make is new. Dokploy's applications are Swarm services on an overlay network, which the proxy on the host may not reach. If the test (plan 0048, B0) fails, the Finish page says that this domain will stop, before anything is changed.
- An app that runs outside depends on Docker's Swarm mode staying on. Removing the old panel must not leave the Swarm while one is left.

## Change (2026-12-29, plan 0056)

The old panel's API key is not used. Data and records of an old server are read by our own agent there, switched on by root on that server for moving out only, with an end time. The security and systems reviews of plan 0056 found this safer: no long-lived key of another panel is stored. What is worse: while it is on, whoever took over the ServerDock panel can read everything on the old server and stop its apps.
