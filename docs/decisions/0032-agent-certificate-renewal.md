# 0032 — Agent certificate renewal: hub-initiated over a stable session, a fresh key every time, promotion after the re-check, no grace after expiry

**Status:** proposed with plan 0033 (M10d), **Revision 2** (review rounds 1 and 2) · **Date:** 2026-12-13 · **Amends:** [ADR 0027](0027-server-enrollment.md) (consequence "no automatic renewal until M10d") · **Builds on:** [ADR 0030](0030-remote-servers-run-their-own-apps.md) (the sync on the hello goroutine, the per-server ops gate)

**Context.** Agent certificates last one year (ADR 0027), and agents never open streams (ADR 0009), so the hub has to start a renewal. Renewal must:
- keep the private key on the agent;
- be no weaker than enrollment;
- never lock a healthy server out when interrupted;
- not make a stolen agent key more useful.

**Decision.**

1. **When.**
   - The hub renews when the certificate has **120 days or less** left.
   - One renewal-only entry (`server_info`, the server's **ops gate held exclusively**, the exchange; at most 60 s) runs only when all of these hold:
     - the instance id is unchanged;
     - the session has been attached for **10 minutes**;
     - no confirmed takeover signal (below) in the last 24 h;
     - no issuance in the last 24 h unless it was promoted;
     - the certificate has not expired.
   - It is called by:
     - the last step of a sync;
     - the daily housekeeping run, inside its existing task bound, with skipped servers recorded;
     - the end of a remote job when a renewal was skipped;
     - the admin's **"Renew now"** (`servers.renew`: admin, audited, no step-up; it waives only the threshold).
   - There is no timer, no job kind and no separate "re-key a server" action.
2. **How.** Two enrolled ops (capability `identity/1`):
   - `identity_csr`: the agent makes a **new P-256 key** (`agent.key.next`) and returns a CSR. The hub ignores its subject.
   - `identity_install`: the agent checks the signed certificate (the pinned CA, `clientAuth`, its own name, its `.next` key, a later `NotAfter`) and stores `agent.crt.next`.
   - The hub then closes the session with the reason `renewed`, shown as **disconnected, never revoked**.
3. **Two serials, promoted after the re-check.**
   - The registry keeps the current serial and one `next` serial. An unused `next` expires after 7 days.
   - A session that authenticates with `next` is promoted **in `attachAs` after the post-attach re-check passes and before `hello` is sent**, with a **compare-and-set** on the current and next serials.
     - A lost race (revoke, re-enroll) promotes nothing.
     - A write error closes the session before `hello`, which the agent treats as a network error, not a refusal.
   - Other sessions of the name are then closed. Revoking or re-enrolling clears both serials.
4. **The agent cannot lock itself out.**
   - It dials with a complete `.next` pair first, and renames it into place only when `hello` succeeds on that session. The roll-forward runs in the dial loop.
   - After an explicit 401 for `.next` it dials at once with the current certificate. **It deletes `.next` only after that current certificate was accepted.**
   - On 503, 429 or network errors it keeps both. When both get 401 it alternates between them with normal back-off. This covers a hub that promoted but whose `hello` was lost.
5. **Takeover signals.** The hub raises Needs attention and an alert, and pauses renewal for 24 h, when:
   - a new session arrives from a different address **and the old session still answers a yamux ping** (bounded at 5 s): two live agents hold the name;
   - the **replaced** serial is presented more than 15 minutes after a promotion.

   An address change whose old session does not answer is information only, so ordinary reconnects raise no alarm. Expiry warnings name an active pause. The documented answer to a copied key is **revoke and re-enroll**.
6. **No grace after expiry.** An expired certificate never authenticates. The server is re-enrolled with a new one-time token.
7. **The hub CA is not rotated here**; that needs its own plan before year 9.

**Consequences.**
- A connected server renews with no admin action; the panel shows the expiry, the last renewal, and pending, paused or failed with the reason.
- A hub restored from a backup made before a renewal cannot authenticate a server that already promoted its files. The restore output, the guide and `doctor` say "re-enroll servers renewed after this backup", naming the ADR 0018 rollback snapshot as one way this happens.
- Cost: one signature and a few small writes per renewal, about once a year per server; no timer or goroutine.
- M10b agents without `identity/1` cannot renew. The panel warns at 30 and 7 days.
