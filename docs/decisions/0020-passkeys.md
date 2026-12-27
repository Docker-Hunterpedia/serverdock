# 0020 — Passkeys on the panel domain, verified on the standard library

**Changed by [0052](0052-two-factor-at-sign-in-counts-for-the-session.md):** adding and removing a passkey still ask for a recent code; no step-up is asked elsewhere.

**Status:** proposed (plan [0013](../plans/0013-m4b-passkeys.md), M4b). Waiting for the maintainer and the `security` review. · **Date:** 2026-12-10

## Context

- Password + TOTP can be relayed by a phishing page. Since M4a the panel can sit on a public domain, and the maintainer accepted that risk only until M4b (`docs/security.md`, "Accepted risks").
- A passkey (WebAuthn) is bound to the origin: a relay page on another name cannot use it. WebAuthn needs a domain name (an RP ID is never an IP address) and a page without certificate errors.
- S4 (the remote agent) has the least headroom of any footprint figure, and agent mode links `internal/auth`. A WebAuthn library such as `go-webauthn/webauthn` brings a CBOR decoder, a JWT library, a TPM library and more, with their package-level work.
- With `attestation: "none"` the server never checks an attestation statement. Modern browsers give the credential public key as SPKI DER (`getPublicKey()`) and the authenticator data as raw bytes (`getAuthenticatorData()`), so no CBOR is needed.

## Decision

1. **Passkeys work only on the committed panel domain.** The RP ID is that domain; the expected origin is `https://` + the request's Host, which must name it. Every ceremony is refused elsewhere (IP, `localhost`, `--panel-host` names), on the server.
2. **Two sign-in modes.** Passkey only, with user verification required; or password + passkey instead of the TOTP code (user presence required). TOTP and recovery codes stay as the always-available fallback.
3. **Adding and removing a passkey are Sensitive actions** (fresh two-factor, audited intent first) and revoke nothing else. `admin reset` deletes every passkey.
4. **No dependency.** The verifier uses `crypto/ecdsa`, `crypto/ed25519`, `crypto/rsa` and `crypto/x509`: ES256, EdDSA and RS256 (at least 2048 bits). The fixed-layout authenticator data is parsed by hand, with bounds checks and a fuzz test.
5. **Challenges are in memory:** single use, 2 minutes, bound to the purpose, the user and the RP ID, at most 64 live, no timer.
6. **Counter regression is refused, not disabled.** Both zero is accepted (synced passkeys never count).
7. **A changed panel domain keeps old passkeys but never uses them.** They are listed as "Not usable" and work again if the domain is set back.

## Consequences

- Phishing resistance for the admin who uses a passkey on the panel domain. TOTP stays phishable, and it stays available, so the protection depends on the admin choosing the passkey.
- No change to S4 from a dependency. The browser floor for adding a passkey is the WebAuthn Level 2 accessor methods (Chrome 85+, Safari 16+, Firefox 119+); older browsers are told so and keep TOTP.
- Our own parser is code we must keep correct. The surface is small: fixed offsets, a length-prefixed credential id, an SPKI parse by the standard library.
- No attestation means any authenticator is accepted. That fits a self-hosted single-admin tool.
- Step-up (fresh two-factor) still uses TOTP. Doing it with a passkey is a later change on the same verifier.

**Note (2026-12-13).** Some password managers (Bitwarden's browser extension among them) return a registration without `getPublicKey()` / `getAuthenticatorData()`. For those, the browser sends the raw `attestationObject` and the server reads it with a small bounded CBOR reader (`internal/auth/attestation.go`: definite lengths only, depth and size caps, only the `authData` field is used, `fmt` is still not checked). The public key is taken from the COSE key in the authenticator data (ES256, EdDSA, RS256) and turned into SPKI. The original path is unchanged and preferred when the getters exist.
