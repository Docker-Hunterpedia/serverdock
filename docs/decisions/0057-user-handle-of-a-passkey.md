# 0057 — A passkey's user handle comes with its registration challenge; old rows are settled once

**Status:** accepted (bug report of the maintainer, 2026-12-29; the repair of old rows approved by the security review). **Date:** 2026-12-29. Adds to [0020](0020-passkeys.md).

## Context

- WebAuthn gives the authenticator a user handle (`user.id`) at registration, and it returns that handle at sign-in. ServerDock compares it with the stored one.
- Until v0.2.0, a registration made while the account had no passkey made two random handles: one went to the browser, the other was stored. Such a passkey was always refused, passkey-only and as the second factor. This concerns every first passkey, also the first one after all were removed, and both of two first registrations that overlap.
- The handle that was sent was never stored, so a migration cannot repair a row, and a wrong row looks like a right one.
- The handle is not part of what the passkey signs, and a sign-in that sends none is accepted. The credential id names the account and the signature proves the key. So the comparison finds a mix-up; it does not prove who signs in.

## Decision

1. **The handle travels with the registration challenge,** in memory, and exactly that one is stored. The check at sign-in stays.
2. **No fixed handle per account.** A new passkey takes the handle of the account's oldest one. Two first registrations that overlap get different handles: with one shared handle, a password manager would replace the first passkey with the second.
3. **Rows from before are marked** (`handle_unsure`, migration 0033). The first sign-in with a marked passkey that passes every other check (challenge, origin, domain, presence, verification, signature, counter, account) and sends a handle settles the handle and takes the mark away, in the transaction of the sign-in. It does so once, only for a handle of 16 bytes, and never for one that belongs to another account. Both ways to sign in follow the same rule.
4. **The activity log says which check refused a passkey** (`reason`, a fixed word). The browser gets the same answer for all of them. No handle, key or credential id is written.

## Consequences

- People with a broken first passkey do nothing: it works after the update.
- Settling gives an attacker no new way in: whoever can produce the signature can already sign in by sending no handle. They could store a wrong handle for that one passkey, once, so that it is refused later.
- The tolerance for marked rows has no end date: ending it would gain no security, and somebody who skips a release would lose the repair.
- Nothing may ever look up an account by the user handle.
