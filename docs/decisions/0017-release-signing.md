# 0017 — Release signing: an ECDSA P-256 signed manifest over the maintainer's own rebuild, a hardware key, attestations as an extra

**Status:** Proposed (plan 0009, M7a; answers Q5 of plan 0002 and gap G14 of `docs/security.md`). The maintainer accepted P-256 on two hardware tokens, local signing and no CI signing on 2026-12-06 (QM7a-2); the ADR becomes Accepted with plan 0009's approval. Revised for plan 0009 Revision 1 (review fixes). · **Date:** 2026-12-06

**Context.** A tampered release or update gives root on every install (`docs/security.md`, asset 10). Rule 10 says releases are signed with a manifest that binds version, OS/arch, file name and SHA-256, verified with an embedded key set. The roadmap said "cosign", plan 0002 said "stdlib `crypto/ecdsa`", and gap G14 asks this ADR to settle SBOM and provenance. The install script runs on a fresh VPS as root and must verify before it installs anything. Plan 0002 Q5 forbids a plain repository secret.

**Options evaluated** (facts retrieved 2026-12-06):

| Option | Verify on a fresh Debian/Ubuntu server | Verify inside the Go binary | Key custody | Verdict |
|---|---|---|---|---|
| **Sigstore cosign** | Needs the `cosign` tool (not packaged on the target distros) or the Sigstore Go libraries; keyless verification takes `--certificate-identity`, `--certificate-oidc-issuer` and a bundle ([cosign verify](https://docs.sigstore.dev/cosign/verifying/verify/)) | A large dependency tree (a rule 4 row, binary and S4 growth) | Keyless: the signer is the CI workflow identity, so whoever can run the release workflow can sign. Keyed and PIV-token signing exist, but verifying them on the server still needs the tool or a custom build | Rejected as the gate; GitHub's Sigstore-based attestations are used as an extra |
| **minisign** | Needs the `minisign` tool (not installed by default); the default is now SLH-DSA, with Ed25519 also supported, prehashed with BLAKE2b ([minisign](https://jedisct1.github.io/minisign/)) | Ed25519 is stdlib and BLAKE2b is in `x/crypto` (already linked through argon2); SLH-DSA is not | No hardware support mentioned | Rejected: the script cannot verify without installing a tool first |
| **GPG / OpenPGP** | `gpgv` is no longer guaranteed: Debian 13's `apt` depends on `sqv`, not `gpgv` ([apt in trixie](https://packages.debian.org/trixie/apt)) | Needs a third-party OpenPGP library | Smartcards work | Rejected |
| **ECDSA P-256 over a text manifest** | `openssl dgst -sha256 -verify` ([openssl-dgst](https://docs.openssl.org/3.0/man1/openssl-dgst/)); `openssl` is present wherever `ca-certificates` is, which depends on it ([ca-certificates](https://packages.debian.org/trixie/ca-certificates)) | `crypto/ecdsa` (`VerifyASN1`), stdlib | P-256 is on every YubiKey 5 PIV firmware (Ed25519 only from 5.7) ([YubiKey PIV](https://docs.yubico.com/hardware/yubikey/yk-tech-manual/yk5-apps-piv.html), [5.7 specifics](https://docs.yubico.com/hardware/yubikey/yk-tech-manual/5.7-firmware-specifics.html)) and in cloud KMS (`ECC_NIST_P256`, [AWS KMS](https://docs.aws.amazon.com/kms/latest/developerguide/symm-asymm-choose-key-spec.html)) | **Chosen** |

**Decision.**

1. **One signed manifest per release.** A strict, line-based text file, `serverdock-release.txt`:
   ```
   serverdock-release-manifest 1
   version 0.1.0
   floor 0.1.0
   file serverdock-linux-amd64 linux amd64 <size> <sha256>
   file serverdock-linux-arm64 linux arm64 <size> <sha256>
   file install.sh any any <size> <sha256>
   file docker.asc any any <size> <sha256>
   ```
   ASCII, LF, single spaces, lower-case hex, at most 16 KiB; file names exactly as listed (no leading `.` or `/`). One signature binds every tuple. **`floor`** is the security floor: installing or upgrading to a version below the floor of the binary or script doing it is refused without an explicit, recorded override. `docker.asc` is Docker's apt key, shipped so the host never fetches or parses it. `SHA256SUMS` is published for people; only the manifest is trusted.
2. **The signature** is `serverdock-release.txt.sig`: a DER ECDSA P-256 signature over SHA-256 of the exact manifest bytes (`openssl dgst -sha256 -sign`), at most 80 bytes.
3. **An embedded key set, current and next.** Both public keys are committed, embedded in the binary (`go:embed`), stamped into `install.sh` and the root wrapper at release time from the same files (a test checks they match), and installed to `/etc/serverdock/keys/`. Either key may verify; tools print which one did. Key ids are published outside releases (README, the website, `SECURITY.md`). **Rotation:** sign with the next key, ship a release whose current key is the old next and whose next key is new, then retire the old key. **Loss:** the next key is a second hardware token kept offline. **Compromise:** a release signed with the other key drops the compromised key; installs that never upgrade keep trusting it.
4. **Custody: the maintainer signs locally with a hardware key** (YubiKey PIV slot 9c or equivalent). Keys are **generated on the device**, PIN and touch are required for every signature, and the PIV attestation certificates are committed. **CI never holds a signing key.** No agent creates, sees or handles a private key.
5. **The maintainer signs only their own rebuild.** CI builds the artifacts in a **pinned build image** and creates a **draft** release. The maintainer:
   - checks that the tag points to the commit CI built;
   - builds the same image from their own clone and regenerates the manifest (including the stamped `install.sh` and wrapper);
   - runs `make release-verify` to diff it byte for byte against CI's manifest;
   - signs **the local manifest** only if the two are identical.

   A pre-publish check then installs from the draft assets on fresh amd64 and arm64 runners, and publishing depends on it. Builds must be bit-identical between CI and the maintainer's machine (`CGO_ENABLED=0 go build -trimpath`, the toolchain and Node pinned in the image, the SPA built from the lockfile; [Go reproducible builds](https://go.dev/blog/rebuild)). If they are not, the release stops.
6. **Verification rules** (plan 0009):
   - **fresh install:** `install.sh` verifies with `openssl` against its embedded keys and refuses when it cannot; **there is no `--no-verify`**;
   - **updates:** `serverdock upgrade`, where the **installed binary**, run as its own process after the root wrapper's check, verifies the new manifest with **its own** embedded keys before the new binary runs;
   - **repair** (`install.sh --reinstall`): `openssl`, plus the installed binary when it is usable; every verifier that can run must pass;
   - **root commands** on an installed system: the root wrapper verifies the installed binary against the manifest kept beside it, with the root-held keys, before running it;
   - the manifest's version, floor, OS and arch must match; the hashed bytes are the renamed bytes.
7. **Provenance and SBOM (closes G14 once their tests exist).** The release workflow adds GitHub artifact attestations for every artifact and an attested CycloneDX SBOM ([artifact attestations](https://docs.github.com/en/actions/security-for-github-actions/using-artifact-attestations/using-artifact-attestations-to-establish-provenance-for-builds)). They are **an extra check** (`gh attestation verify <file> -R <owner>/<repo>`), not part of the install gate. The SBOM tool is CI-only and installed outside the module; CI proves `go.mod`, `go.sum` and `go mod graph` are unchanged. The roadmap's "cosign" wording is replaced by this decision.
8. **The release workflow** runs only on tags `v*`, in a GitHub environment `release` restricted to those tags, with the maintainer as required reviewer ([environments](https://docs.github.com/en/actions/managing-workflow-runs-and-deployments/managing-deployments/managing-environments-for-deployment)). Every Action is pinned by commit SHA; there is no `pull_request_target`; `contents: write` only in the job that creates the draft, and `id-token: write` and `attestations: write` only in the job that attests. Maintainer settings: GitHub immutable releases on, and a ruleset protecting `v*` tags. One CI reproducibility job runs weekly; each release is cross-checked by the maintainer's rebuild instead of a second CI build.

**Consequences.**

- Verification needs nothing beyond what a Debian or Ubuntu server has, and no new Go dependency.
- Each release costs the maintainer a rebuild (with a container runtime), a hardware-key signature and the pre-publish check; releases are infrequent in Phase 1.
- A compromise of the GitHub account or of an Action during the draft window cannot get a malicious build signed: the maintainer's rebuild and byte diff catch it. A compromise of the maintainer's workstation can; that is an accepted risk.
- Existing installs do not trust a new `install.sh`: their updates are verified by the installed binary's keys. New installs trust `install.sh` from GitHub over HTTPS; the docs show how to check it against the signed manifest first.
- An install that never upgrades keeps trusting a retired key.
- Attestations rely on GitHub and Sigstore at verification time. They are optional, so an outage never blocks an install.
