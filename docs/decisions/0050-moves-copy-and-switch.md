# 0050 — A move is a copy with a switch

**Changed by [0052](0052-two-factor-at-sign-in-counts-for-the-session.md):** a move is confirmed in the signed-in session, with no fresh code.

## Context

Plan 0046 moves an app between servers. Until then the hub never forwarded data between two agents, and a project's server was fixed.

## Decision

- A move makes a new app on the target and copies the old one into it. The old app, its volumes, variables and files are not changed or deleted. "Move" is that copy followed by a switch of what points at the app; going back is the switch the other way, without a copy.
- The hub may forward between two agents only the contents of a volume of an app that an administrator is moving or copying, after a fresh confirmation. The hub names the service and the volume on each side, each stream runs on its own session, what passes is parsed and written anew, and nothing is stored on the panel. An agent cannot ask for a transfer, choose its other end or read what another sends.
- A move and its way back are confirmed for two machines, by instance id and certificate serial. A server that was enrolled again is not the confirmed one, also when it is the same machine: going back is refused. Confirming it anew may come later.
- Keys are made where they are used. A move does not carry a private key, a certificate's or a server's identity, from one machine to another: what needs one on the new server gets a new one there.

## Consequences

- After the old server was revoked or enrolled again there is no Go back. The old app's volumes, variables, files and image stay on that server untouched, and the administrator can copy the data from there by hand.
- A compromised source can falsify only its own app's data, and a compromised target learns what the moved app holds, which the person agreed to when choosing it.
- The data passes through the panel's memory while it is copied. A panel that is compromised could read it, as it can already read what it seals for an app.
- An app whose own certificate's key would have to travel is refused, with the way around it.
