# 0022 — ShieldDock: one classification decides step-up and alert; memory-costing features are opt-in with their own "on" budgets

**Changed by [0052](0052-two-factor-at-sign-in-counts-for-the-session.md):** "step-up" now means a signed-in session; no code is asked again for guard, channel or task changes.

**Status:** Accepted 2026-12-11 (plan [0018](../plans/0018-shielddock-revision-2.md), Revision 1a; the maintainer accepted every recommended answer, including the 22.5 MB binary ceiling once measured). It amends [ADR 0019](0019-abuse-and-host-protection.md) and does not replace it. · **Date:** 2026-12-11

**Context.**

- ShieldDock's Phase 1 is built: host checks, the panel IP allowlist with a five-minute trial and `access reset`, and alert episodes delivered through the M8 channels (plan 0015, ADR 0019). Phase 2 adds the proxy guard.
- Today, two separate questions are answered in separate places:
  - whether a settings change needs a fresh two-factor code (the action's `Sensitive` flag);
  - whether it should raise an alert (each source decides on its own).

  If the two answers drift apart, a change can skip step-up and stay silent at the same time. That is exactly what a hijacked session wants. The alert channels themselves sit outside both checks today: removing one needs no fresh code and raises nothing.
- Every alert today arrives the same way. An admin who gets a loud message for something already handled learns to ignore the loud ones.
- The heavier protections the maintainer approved on 2026-12-11 each cost memory or binary weight while they are on:
  - status-aware detection;
  - Tor and hosting-network lists;
  - in-memory top talkers;
  - country rules from Cloudflare's header;
  - a user-agent pack.

  The footprint promise (tripwire 80 MB on a single node, ADR 0011) must not move for people who do not use them.
- ADR 0019 (decision 7) and plan 0006 (D8 for Cloudflare's ranges) say ServerDock fetches nothing at run time for protection data. A Tor exit list goes stale within hours, so it cannot ship usefully inside a release.

**Decision.**

1. **One classification, computed inside the write.**
   - A single function, `shield.Classify(stored, proposed)`, compares ShieldDock's settings and returns whether a change **weakens** protection, with fixed reason codes.
   - **"Stored" is read inside the same lock and transaction as the write.** Phase 2 guard writes compare-and-swap on a version number. A verdict about a state that has since changed is never used.
   - The step-up gate, the audit row and the "protection weakened" alert all read this one result. No other code decides it.
   - The settings include the allowlist in four explicit states (off, active, trial, unreadable), `hooks_strict`, the guard rules, **and alert delivery** (the enabled channels, their targets and the daily digest switch).
2. **Unknown counts as weakening.**
   - `Classify` walks a field→rule table at run time. A field with no rule, a value it cannot compare, or a containment it cannot prove all weaken. Leaving the unreadable allowlist state weakens.
   - Tests check that every field has a rule, and move each field in both directions.
3. **Step-up follows the classification, with these exceptions.**
   - Tightening an app rule never asks for a fresh code; weakening one does.
   - **Every change to the panel allowlist keeps step-up,** because tightening it can lock the admin out.
   - **Alert-channel writes and the housekeeping task switch always need step-up** (`Sensitive`). This also refuses API tokens, MCP clients and webhooks for them: a breaking change, announced in the upgrade notes and the CHANGELOG.
   - Who may call an action (tokens, MCP) does not change.
4. **Alerts are loud by default, and say whether they need you.**
   - Each alert may be marked **quiet** (sent silently, with Telegram's silent flag) or **handled** (not sent on its own, but collected into one daily digest sent by the existing daily housekeeping job). An alert with neither mark is loud, so **the zero value is loud** and existing alert kinds are unchanged.
   - **Always loud,** whoever makes the change and however fresh their 2FA: turning the panel allowlist off, turning off "webhooks must also pass the allowlist", a console reset, any weakening from the console or an unknown path, and every weakening change to alert delivery.
   - **Silencing the alarm is announced first:** before a channel is removed, disabled or retargeted, or the digest is turned off, a loud alert goes to every enabled channel, including the one being changed (at its old target).
   - A quiet episode that receives a louder event becomes loud and sends again.
   - Five of the thirty notifications an hour are reserved for loud alerts.
   - The digest carries counts and fixed words, never client addresses or secrets. Its rows are marked only after a channel accepted it, so a restart can duplicate a digest but never skip one.
5. **Memory-costing features are opt-in, with their own "on" budgets.**
   - Each heavier feature is off by default and per service. It allocates nothing until the first service turns it on, and releases its tables when the last one turns it off.
   - With ShieldDock off, the footprint is unchanged: the idle tripwire stays 80 MB, and the guard's off path stays at 0 allocations.
   - Plan 0015's guard figures remain the gate for the core guard, on the control node and on remote nodes (the remote line stays 50 MB with the core guard on).
   - The full configuration (every feature on) gets its own written budget lines: a single-node "fully on, under attack" tripwire of 88 MB under the unchanged 200 MB ceiling; a remote-node line of 56 MB for the full configuration only; and the guard's full-configuration figures.
   - **The release binary ceiling** is proposed to rise from 22 MB to 22.5 MB gzip for the embedded lists and the features' code. **This needs the maintainer's explicit decision** (plan 0018 QR2-10). Without it, the hosting-network list is cut first.
   - **These lines enter `docs/architecture.md` only after the bench measures them** (plan 0018 FP-R2). Plan 0018 says what is cut if a figure fails.
6. **Protection data ships inside the signed release and is never fetched at run time:** Google's and Bing's crawler ranges, the hosting-network list, the country codes and Cloudflare's ranges.
   - They are generated by a reviewed script and committed with a reviewable diff.
   - Crawler ranges are consulted only when a ban is about to be decided. A verified crawler is never auto-banned.
7. **Exception to ADR 0019's no-run-time-fetch rule: the Tor exit list.** This is the only exception, and it is allowed only on these terms:
   - **Opt-in:** it exists only while at least one service has the Tor list on, on the control node. It does nothing on routes that are blind for the edge class.
   - **No new timer:** once a day, as one row of a system job kind (`shield_tor_refresh`) on the scheduler's existing next-due timer; at most one queued; deleted when the last service turns it off. It is one Background work row.
   - **Fixed target:** one HTTPS URL compiled into the binary, never a setting. It is dialled through `netpolicy`, which checks the address actually dialled after DNS resolution (public addresses only), with no environment proxy, TLS verified, no redirects and a 30 s timeout.
   - **Hostile input:** the body is capped at 512 KiB; every non-comment line must be exactly one global unicast IP address; at most 8192 entries; one bad line rejects the whole file; there is a fuzz test.
   - **Plausibility:** a list below a minimum entry count, or less than half the size of the previous list, is refused.
   - **Fails safe:** any failure keeps the previous list, and the alert names the cause (for example "refused: shrank by more than 50 %"). A list refused only for plausibility can be accepted explicitly by an admin, with step-up, an audit row and a loud alert; a parse or address refusal cannot. The stored file is parsed again at boot with the same parser and checks. A list older than 7 days stops Tor matching (fail open), an alert says so, and the age is always shown.
   - **Review:** the step needs a `security` review, and so does every later change to the fetch or the parser.

   No other run-time fetch of protection data is allowed without a new ADR.
8. **Still rejected:** a full request log or replay; a bundled GeoIP database; automatically banning a shared user agent; automatic Cloudflare trust; user-ordered rules; an AI rule form; web push. Plan 0018 gives a one-line reason for each.

**Consequences.**

- Step-up and alerts can no longer disagree, a race cannot mislabel a change, and a new setting cannot be added without a weakening rule. The cost is one small, heavily tested function that every ShieldDock write passes through, under the write's own lock.
- Some harmless changes are classed as weakening (conservative containment, unknown values). The only effect is one quiet alert, or a fresh code the admin may already have.
- Changing alert channels now asks for a fresh code and announces itself first, and removing a broken channel can take up to its bounded send time. That is the price of making "silence the alarm" visible.
- Fewer loud messages for handled events, while the zero value and every protection-removing change stay loud. Handled items wait for the digest, which goes out with the housekeeping run (24 hours after the last run, not at a fixed clock time).
- A data migration adds a quiet column and a digest time to `alerts`, after the alert-delivery migration of the parallel backend work, which already allows the `digest` send state. Existing kinds behave as before.
- People who leave the heavier features off pay nothing for them. People who turn them all on pay a stated, measured amount. If the maintainer approves the binary ceiling, the binary grows for everyone by the embedded lists, within 22.5 MB.
- ServerDock makes one outbound request a day for protection data, only when an admin has opted in. That request is now part of the attack surface (plan 0018 S28 and S35).
- Plan 0015 stays the record of its decisions. Plan 0018 extends it, and both must be read together for Phase 2.

**Alternatives rejected.**

- **Separate rules for step-up and for alerts:** they drift apart, and the gap between them is where a hijacked session hides.
- **Classifying before taking the write lock:** two concurrent writes can each be judged against a state the other replaced.
- **Treating unknown as "no change":** a new setting would skip step-up and stay silent until someone remembered to add a rule.
- **Leaving alert channels outside the classification:** the first move of an intruder would be silent.
- **A `needs_action` flag whose zero value is quiet:** any code path that forgets to set it would silence an alert.
- **Step-up on every guard change:** it trains admins to approve prompts without reading them, and it slows the tightening that should be easy during an attack.
- **Dropping step-up for a tightening allowlist change:** it can lock the admin out of the panel.
- **One urgency for all alerts:** loud noise for handled events teaches people to ignore the loud ones.
- **Turning the heavier features on by default, or raising the idle tripwire:** it breaks the 1 GB promise for everyone to serve a few.
- **Shipping the Tor list in the release:** it is stale within hours, so it would block the wrong addresses.
- **Fetching every list at run time:** it adds outbound traffic, hostile parsing and a moving target where a signed, reviewed copy is good enough.
