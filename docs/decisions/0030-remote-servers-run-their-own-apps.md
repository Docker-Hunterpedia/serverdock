# 0030 — Remote servers run their own apps: a per-server proxy, an enrolled-only op scope, sync on connect

**Status:** Accepted (implemented in M10b, plan 0031 Revision 2; reviews of the code taken) · **Date:** 2026-12-13 · **Amends:** [ADR 0009](0009-agent-channel-tls.md) decision 7 (the shared token is removed) and decision 8 (remote agents are no longer read-only once enrolled), [ADR 0012](0012-docker-client-and-op-protocol.md) (a third op scope), [ADR 0027](0027-server-enrollment.md) decision 7 and its consequence on the shared token

**Context.** M10a gave every remote server its own identity: a client certificate checked against the registry before every op. Remote agents still run only `hello` and `logs`. Phase 2 needs apps deployed to other servers, reachable on their own domains, with the local server's safety rules: health gate, blue-green, rollback, honest state. Four questions have lasting answers:
- where a remote app's traffic enters;
- which ops a remote agent serves, and how it limits them;
- what a server owns;
- how the hub learns a remote server's state without new idle work on the hub (the 1 GB budget, ADR 0011) or on the agent (the 20 MB slim gate, ADR 0008).

**Decision.**

1. **A remote server serves its own apps.** `serverdock agent --proxy` runs the embedded Caddy in edge mode (`:80` for ACME and redirects, `:443` for that server's app domains, no panel). Domains point at that server, and app traffic never crosses the hub. Edge servers run the full `serverdock` binary. The slim `serverdock-agent` (ADR 0031) has no Caddy and runs workers only.

   Rejected: the hub proxies remote apps. That puts every request through the hub's 1 GB VPS and the agent channel, or publishes container ports on the remote, and makes the hub a single point of failure.
2. **A project owns its server.** `projects.server_name` is set when the project is created and never changes; services inherit it, because service-name DNS is a per-host Docker network. Addresses and project subnets are unique per server.
3. **A third op scope: `EnrolledOK`.** The zero value is still local-only.
   - `RemoteOK` (any remote session) is only `hello` and `logs`. `EnrolledOK` requires a session authenticated by a registry-held certificate and is re-checked before every op.
   - The hub refuses an `EnrolledOK` op on any other session. The agent serves it only when it runs with an identity, so both sides enforce the scope, and a test pins the exact set.
   - The Docker inventory, backups, uploads, events, image removal and prune stay local-only.
4. **The agent assumes the hub may be compromised.**
   - It keeps its own instance id (`DATA/instance`, never from the hub) and touches only containers, volumes and networks that carry it. **`logs` included.**
   - It re-checks every create body against the default-deny policy.
   - On a remote server it refuses bind mounts, published ports and foreign networks.
   - Proxy upstreams and health targets must be the address of one of its own running containers.
   - It refuses `proxy_apply` panels, uploads, CA root files and other issuers.
   - It checks registry addresses itself and picks its own subnets (shared code in `internal/netpolicy`).
   - It redacts request secrets from its own errors.

   **Registry address check, honest limit (security follow-up C1):** loopback, link-local and metadata addresses are refused as resolved by the agent; DNS rebinding, registry redirects and token realms, which dockerd follows, are not covered.

   **What a compromised hub can still do:** run unprivileged, policy-checked containers with any public image on an enrolled server, and change its domains. **Those containers can reach the host's network services and cloud metadata addresses**: ServerDock does not block egress, and a `DOCKER-USER` metadata block is an optional later item. It cannot mount host paths, publish ports, join host networks, or touch another install's objects through this op set.
5. **Secrets travel inside the mTLS channel only, not sealed again.** Environment values go in `container_create`. Registry credentials go in `image_pull`, and only to servers that registry's settings allow (this server by default). The agent must give Docker plain values, and **Docker keeps them in plain text in the container's `config.v2.json` on that host**, readable by anyone with Docker or root access there. A second seal would protect against nothing the channel does not already cover. The agent never logs, echoes or stores op arguments.
6. **Sync on connect, on the session's existing goroutine, with no live events for remote servers.**
   - The hub adds no goroutine or timer per server beyond the session. After `hello`, and only after the post-attach registry re-check has passed, the session's hello goroutine runs one sync: facts, network, settle flags, apply routes, finish (remove and start), mark synced.
   - The sync's context ends when the session closes. At most 4 syncs run at once across the hub, which bounds the reconnect burst after a hub restart.
   - If the reported instance id differs from the recorded one, the sync only reads. It sends no routes and no changes, and raises a takeover-class alert until the server is revoked or re-enrolled.
   - Re-enrollment clears the name's instance, subnets and registry permissions.
   - Jobs wait at most 60 s for it. Each op is bound to the session it started on, and a replaced session reads as disconnected, never as revoked.
   - Remote state carries its time. After a hub restart it is "unknown" until the server reconnects.
   - Docker's `unless-stopped` restarts a crashed app without the hub. Crash alerts, metrics and OOM data for remote apps are "not available" until a later milestone. A server that stays disconnected for 5 minutes raises an alert.
7. **A remote server keeps serving without the hub.** The agent saves its last applied route list (versioned, no secrets) to `DATA/proxy-state.json` and applies it at start, before it dials. The apply result is the truth: a failed save is reported, not hidden.
8. **Capabilities, not protocol versions, gate features.** `hello` stays frozen at v1. `server_info` returns the agent's capabilities, instance id, Docker facts and clock. The hub sends an op, or a new optional field, only when the agent lists the capability for it. An agent without `server_info` stays read-only, and the panel says it needs an upgrade.
9. **The shared agent token is removed.** The hub answers a token with an explanatory 401. The server's old `--agent-token-file` flag is accepted and ignored, with a warning, for one release. A remote agent must be enrolled.

**Consequences.**
- A remote node runs agent + Caddy (scenario 4) only when it serves domains. A worker server runs the slim agent (scenario 3).
- Certificates for a remote domain are issued and kept on that server. Uploaded certificates, the HTTP probe, certificate-failure details, the Docker inventory and image clean-up for remote servers come later; the panel says so.
- The hub's view of a remote server can be stale, so every remote state carries its time and "unknown" is never shown as healthy.
- A compromised remote server can affect only its own services and the hub's view of it.
- Cost on the hub:
  - one indexed registry read per op (also every health-gate second of a remote deploy);
  - at most one queued row per disconnect;
  - at most 300 KiB of heap per connected server (a test checks this; it counts the live heap and the stacks, not resident memory).

  No timer, goroutine or dependency is added.

## Amendment (2026-12-25, plan 0042 B7): volume streams

This changes decision 3. `volume_out` and `volume_in` are `EnrolledOK`, for an agent that lists the capability `volume_stream/1`. The other backup ops stay local-only.

- **What stays on the control plane:** backup targets, their credentials and the data keys. The agent only sends and receives a tar stream. Data passes through the control plane: out of the server once, into the target once, and back on a restore.
- **What the agent refuses:** a volume that is not its own install's and that service's, and writing into a volume that is not empty.
- **What a compromised hub gains:** it can read a ServerDock volume of that server directly. It could already do so by running a public image with the volume mounted (decision 4). It cannot overwrite data through these ops.
- **What a compromised server can do:** send a wrong copy of its own volume, which is stored as such. The control plane parses it only as tar, with the usual caps, only to count it. It is never written to another server. Its error text is cleaned before it is stored or logged. A taken-over server can also push the good copies of its own volumes out of retention with wrong ones of similar size (1 to 90 are kept); only a much smaller copy is caught.
- **Bounds on a slow or hostile server:** besides the stall limit, a transfer that averages under 64 KiB/s over 10 minutes is ended. At most 32 found volumes are recorded for one service, and past that the service is left alone. A server has a limited time to start a copy or a restore and to say what it restored, and at most 1 MiB may follow the end of an archive.
- **Older sides:** an agent without the capability is refused with "update the agent". An older hub never asks which volumes a container mounts and never sends the two ops.
