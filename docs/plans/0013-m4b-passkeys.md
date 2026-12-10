# Plan 0013 — Phase 1 M4b: passkeys

**Status:** implemented on branch `p1-m4b-m9` (Phase 1 completion track). Reviews by `security` (required), `accessibility`, `footprint` and `systems` are maintainer-scheduled items (see the end).

**Roadmap:** Phase 1, "Passkeys for the panel once it has a domain (WebAuthn), with TOTP and recovery codes as fallback" ([plan 0002](0002-phase-1-mvp-solo.md), M4b).

## Goal

The admin can sign in with a passkey on the panel domain, either instead of the TOTP step (password + passkey) or on its own (passkey only, with user verification). TOTP and recovery codes stay the always-available fallback.

## Scope

- Register, list and remove passkeys in Settings › Security. Several per account, each with a name, created and last-used times.
- Passkey-only sign-in on the sign-in page, and "use a passkey" on the second-factor page.
- Origin and RP ID bound to the committed panel domain. On an IP address, `localhost` or any other host, passkeys are not offered and the server refuses every passkey ceremony.
- Registering and removing need fresh 2FA (`Sensitive` actions) and are audited. Neither revokes anything else.
- `admin reset` clears every passkey. Deleting the user cascades.
- Passkeys registered for another RP ID (an old panel domain) are kept but not usable; Settings lists them as "Not usable on this address", and Settings › Panel warns before the domain changes.
- ADR 0020 (passkeys) and the `docs/security.md` rows.

## Out of scope

- Step-up (fresh 2FA) with a passkey: step-up stays TOTP. A follow-up can add it on the same verifier.
- Attestation checks (`attestation: "none"`, any authenticator works), passkey sync policy, enterprise attestation.
- Passkeys on the IP address or for remote agents.

## Decisions taken

| # | Decision | Why |
|---|---|---|
| D1 | **No new dependency.** The verifier is about 300 lines of Go on the standard library (`crypto/ecdsa`, `crypto/ed25519`, `crypto/rsa`, `crypto/x509`, `crypto/sha256`). | Plan 0002 asks for "one maintained library … justified with a footprint measurement" and S4 unchanged. `go-webauthn/webauthn` brings `fxamacker/cbor`, `golang-jwt`, `google/go-tpm`, `go-viper/mapstructure` and `google/uuid`, whose `init()` work runs in agent mode too. With `attestation: "none"` the server never needs to verify an attestation statement, and modern browsers hand out the credential public key as SPKI DER (`AuthenticatorAttestationResponse.getPublicKey()`, WebAuthn Level 2/3; Chrome 85+, Safari 16+, Firefox 119+), so no CBOR decoder is needed. The fixed-layout authenticator data (rpIdHash, flags, counter, AAGUID, credential id) is parsed by hand with bounds checks and a fuzz test. Dependency row: none (binary delta measured below). |
| D2 | Algorithms: ES256 (-7), EdDSA (-8) and RS256 (-257, at least 2048-bit). The SPKI key type must match the declared algorithm. | The three algorithms every platform authenticator uses. |
| D3 | Challenges are kept **in memory**: 32 random bytes, single use (deleted on the first lookup, success or not), 2 minutes, bound to the purpose (`register`, `login`, `second_factor`), the user (for `register` and `second_factor`) and the RP ID. At most 64 live entries; inserting prunes expired ones and refuses (503 busy) when 64 are still live. No timer. | No disk writes for a short-lived value; a restart only voids an in-flight ceremony. |
| D4 | The RP ID is the committed panel domain (`PanelGuard.PanelDomain()`); the expected origin is `https://` + the request's Host, and the Host without its port must equal the panel domain. Every ceremony checks both on the server; the SPA only hides the button. | Plan 0002: RP ID = panel domain, passkeys not offered on the IP. |
| D5 | Sign-in policy: passkey-only needs UP **and UV**; the second-factor passkey needs UP (UV preferred). Registration asks for `residentKey: "required"` and `userVerification: "required"`. | Plan 0002 key decisions. |
| D6 | Counter: if the stored or the presented counter is non-zero, the presented counter must be greater than the stored one; otherwise the assertion is refused as `passkey_counter`, a denied audit row is written, and the passkey is **not** disabled (the admin sees the refusal and can remove it). Both zero is accepted (most synced passkeys never count). | Spec §7.2 step 21: the RP decides; refusing is the safe default and disabling would let an attacker with a clone lock the owner out of a key. |
| D7 | Back-off: passkey-only sign-in uses the per-IP back-offs (IP64, IP48) and the per-account 2FA back-off keyed by user id for a known credential; an unknown credential id counts against one shared `passkey:<unknown>` bucket (the `<unknown>` rule of plan 0003). The second-factor passkey shares the pending row's tries and the Account2FA back-off with TOTP. | Plan 0003's notes for M4b. |
| D8 | "Admin exists" is unchanged: a passkey belongs to an admin with a password and confirmed TOTP; a sign-in for any other user is refused as if the credential were unknown. | Plan 0003's notes; `admin reset` clears passkeys. |
| D9 | `passkeys_list` returns the credential id prefix, name, times, transports, `backup_eligible`, `usable_here` and the RP ID. Never the public key. | Nothing secret, but no reason to hand it out. |
| D10 | Changing or clearing the panel domain does **not** delete passkeys. They stay listed with "Not usable on this address" and work again if the domain is set back; the Panel settings page warns before a change. | Reversible, and plan 0002 only requires that the old passkeys stop working. |

## Footprint

- No new goroutine, no timer, no dependency. The challenge map is at most 64 small entries (well under 64 KB).
- S4: the verifier lives in `internal/auth`, which agent mode already links but never calls; the only new package-level state is one `sync.Mutex` and a map, created lazily. Binary delta and S2/S4 are measured once at the end of the track (see "Measurements").

## Measurements

- No new module in `go.mod`; no goroutine, no timer. The challenge map holds at most 64 entries of about 100 bytes.
- SPA: the passkey screens are part of the track's +5.4 KB gzip JS (see plan 0011 "As built"; the baseline is raised in `web/scripts/size-limits.mjs` with that reason).
- Not measured here: the binary delta and the full, non-QUICK S4 run (CI; maintainer item). S4 is expected unchanged: no package-level work was added (`TestNoPackageLevelWorkInNewPackages` covers `internal/auth` and the new `internal/mcp`).

## Security notes

- Challenges single-use and expiring (D3); origin, RP ID hash, type (`webauthn.create` / `webauthn.get`), UP/UV and signature checked on the server; counter regression refused (D6).
- The credential id is unique across the table; a registration that repeats an existing id is refused.
- Every ceremony is refused off the panel domain (D4). The refused-sign-in rule of plan 0006 D14 also covers the new sign-in routes.
- The registration input is size-capped (credential id ≤ 1023 bytes per spec, SPKI ≤ 2048 bytes, client data ≤ 4 KiB, authenticator data ≤ 4 KiB).
- Audit: `auth.passkey_register` and `auth.passkey_remove` are Sensitive actions (intent first); sign-in writes `auth.login` with `method: "passkey"` or `"passkey_only"`, and denials with the same method.

## Steps

1. Migration (the track's 0010 file): table `passkeys`. `admin reset` deletes the rows.
2. `internal/auth/webauthn.go`: authenticator data parser, client data checks, signature verify, challenge store. Unit tests with a software authenticator (P-256 and Ed25519) and a fuzz test of the parser.
3. Store: register, list, remove, lookup by credential id, counter update. Actions: `auth.passkeys_list` (read), `auth.passkey_register_begin`, `auth.passkey_register` and `auth.passkey_remove` (Sensitive, SessionOnly).
4. HTTP: `POST /api/v1/auth/passkey/begin` and `POST /api/v1/auth/passkey/login` (Public), `POST /api/v1/auth/2fa/passkey/begin` (Pending2FA) and the `passkey` field of `POST /api/v1/auth/2fa`. `GET /api/v1/setup/status` adds `passkey_sign_in` (true only on the panel domain). Route matrix and refused-sign-in rows.
5. UI: Settings › Security "Passkeys" card (v2 components); sign-in page "Sign in with a passkey"; 2FA page "Use a passkey instead"; Settings › Panel warning.
6. Tests: Go (above, plus route matrix, `admin reset`, wrong origin, wrong RP ID, replayed challenge, counter regression, IP host refused, TOTP fallback still works). Playwright with a CDP virtual authenticator (Chromium only; WebKit and Firefox have no virtual authenticator) plus axe.
7. ADR 0020, `docs/security.md`, CHANGELOG, roadmap annotation.

## Tests

See step 6. The test names are listed in the track's final report.

## Maintainer items

- A manual passkey sign-in on a real domain with a real authenticator (platform and roaming key).
- The full, non-QUICK S4 bench run on CI (plan 0002 rule 4 asks for it before merge).
- `security`, `accessibility`, `footprint` and `systems` reviews; screen-reader pass of the passkey screens.
