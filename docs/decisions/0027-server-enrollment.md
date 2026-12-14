# 0027 — Server enrollment: a single-use token, then a per-agent client certificate

**Status:** accepted with plan 0028 (review round 1 resolved) · **Date:** 2026-12-13 · **Amends:** [ADR 0003](0003-outbound-agent.md) (P-256, not Ed25519)

**Context.** In Phase 1 every remote agent authenticates with one shared token and names itself with `?id=`. Any token holder can claim any non-reserved name and replace that agent's session (security open item #3). ADR 0003 chose "single-use enrollment token, then an mTLS identity"; ADR 0009 made the hub CA able to sign agent client certificates with the `clientAuth` EKU only. Phase 2 needs a real per-server identity before any remote write operation exists.

**Decision.**

1. **A server is a registry row** (`servers`): name, state (`pending`, `enrolled`, `revoked`), the hash of a one-time token, and the serial of the one certificate that is valid for it.
2. **Enrollment token.** `sde_` + 256 random bits, stored as SHA-256, shown once, 1 hour by default and at most 24 hours, bound to one name, consumed by a compare-and-update in the same transaction that records the new certificate.
3. **The key stays on the agent.** The agent makes an ECDSA P-256 key and sends a CSR; the hub ignores the CSR's subject and extensions and issues a certificate with the `clientAuth` EKU only, the URI SANs `urn:serverdock:role:agent` and `urn:serverdock:agent:<name>`, for 1 year. P-256 rather than Ed25519 for the reason in ADR 0009.
4. **mTLS on the existing agent listener.** The listener requests a client certificate and the hub verifies it (hub CA only, `clientAuth`), so a refusal is an explained 401 counted on the failure limiter. With one, the name comes from the certificate and the registry must hold that name as `enrolled` with that serial and fingerprint. This path does not depend on the shared token. Without a certificate, the Phase 1 shared token still works, but never for a name the registry knows (any state, any case).
5. **Revocation is the registry.** Revoking clears the serial; the hub re-checks at every connection, right after attaching, and before every operation on every remote session, and closes a session that no longer holds. No CRL or OCSP: the hub is the only relying party.
6. **Re-enrolling is a takeover, on purpose.** A token issued for an enrolled server (`reenroll`, which must be asked for) lets whoever uses it replace that server's certificate: that is how a lost key or a rebuilt machine comes back. It is Sensitive (fresh 2FA) and audited.
7. **Still read-only.** This decision gives identity, not power: the op table is unchanged until M10b widens it for certificate sessions only, under its own review. *Done by [ADR 0030](0030-remote-servers-run-their-own-apps.md) (M10b): enrolled sessions get the `EnrolledOK` scope, and the shared token is removed.*

**Consequences.**
- A token holder can no longer impersonate or replace an enrolled server. The shared token remains for un-enrolled names (Phase 1 setups, the bench) and is deprecated; it was removed in M10b ([ADR 0030](0030-remote-servers-run-their-own-apps.md) decision 9).
- Losing `DATA/pki/ca.key` still means re-enrolling every server (ADR 0009); the state backup covers it.
- Certificates expire after a year. *(Amended by [ADR 0032](0032-agent-certificate-renewal.md): M10d renews them from 120 days before expiry; an expired certificate is still never renewed, and re-enrolling still replaces one.)* `servers list` shows the expiry.
- A registry that cannot be read is not a revocation: the op fails and the session stays; a connection waits (503).
- A lost hub CA is refused at start while servers are enrolled with it: restore `DATA/pki` or revoke them.
- A self-update that rolls back restores the database (ADR 0018), so a revoke or add made during its trial is undone: redo it.
- Cost: one indexed read per agent connection and per remote operation, one signature per enrollment. No background work.
