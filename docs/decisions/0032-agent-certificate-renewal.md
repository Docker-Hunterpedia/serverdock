# 0032 — Agent certificate renewal: hub-initiated over the live session, a fresh key every time, no grace after expiry

**Status:** proposed with plan 0033 (M10d) · **Date:** 2026-12-13 · **Amends:** [ADR 0027](0027-server-enrollment.md) (consequence "no automatic renewal until M10d")

**Context.** Agent certificates last one year (ADR 0027). A server left alone for a year would lose its identity and need a new enrollment token from an admin. Renewal must keep the private key on the agent, must not create a second way to get a certificate that is weaker than enrollment, and must leave honest state when it is interrupted. Agents never open streams (ADR 0009), so the hub has to start it.

**Decision.**

1. **The hub starts renewal over the existing mTLS session.** It renews when the certificate has **120 days or less** left (a third of its life), at each sync and in the daily housekeeping job, or at once when an admin asks for a re-key (`servers.rekey`). Two enrolled ops (capability `identity/1`):
   - `identity_csr`: the agent makes a **new P-256 key** (`identity/agent.key.next`, 0600) and returns a CSR.
   - `identity_install`: the agent receives the certificate the hub signed, checks it (the pinned CA, `clientAuth` only, its `.next` key, its own name, a later `NotAfter`) and stores it as `identity/agent.crt.next`.

   The hub ignores the CSR's subject, exactly as at enrollment: the name comes from the session's certificate.
2. **Two serials for a short time.** The registry keeps the current serial and one `next` serial. Both authenticate. The first connection made with the `next` certificate promotes it and clears the old serial in one transaction; any session still on the old serial is then closed. Issuing a new `next` replaces an unused one. Revoking or re-enrolling clears both.
3. **The agent switches by reconnecting.** After a successful install the hub closes the session. The agent dials with the `.next` pair; once the hub accepts it, the agent renames `.next` into place (rolled forward after a crash, as M10a does). If the hub refuses the `.next` certificate (for example a hub restored from an older backup), the agent deletes `.next` and dials again at once with its current certificate.
4. **No grace after expiry.** An expired certificate never authenticates, for renewal or anything else. A server that was offline past its expiry is re-enrolled with a new one-time token (`servers.add` with `reenroll`, or the SSH install with `--force`). The 120-day threshold means a server renews when it reconnects after being offline up to about eight months into the certificate's year.
5. **The hub CA is not rotated here.** It is valid for 10 years from first start; its rotation (agents must pin a new fingerprint) needs its own plan before year 9.

**Consequences.**
- A connected server renews with no admin action; the panel shows the expiry and the last renewal.
- Every renewal is a new key, so a re-key costs nothing extra and is the same code path.
- A server that cannot renew (an M10b agent without `identity/1`, or a hub that cannot sign) shows the expiry and what to do, with Needs attention entries at 30 and 7 days and an alert.
- Cost: one signature and three small writes per renewal, about once a year per server; no timer or goroutine.
