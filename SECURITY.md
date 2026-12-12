# Security Policy

ServerDock controls Docker and, through it, the hosts it manages. We treat security reports as the highest priority.

## Reporting a vulnerability

**Please do not open a public issue.** Report privately through GitHub:
**Security → Report a vulnerability** on [this repository](https://github.com/Docker-Hunterpedia/serverdock/security/advisories/new).

Include what you found, how to reproduce it, the affected version, and its impact. We aim to:

- acknowledge your report within **3 days**;
- confirm or rule out the issue within **10 days**;
- release a fix and publish an advisory, crediting you if you wish.

## Supported versions

<!-- release-switch:pre -->
ServerDock is pre-release (Phase 1) and has no releases yet. Once releases begin, the latest minor release gets security fixes.
<!-- /release-switch:pre -->

## Scope

In scope: the control plane, the agent, the agent ↔ control-plane channel, the web UI, the REST API, the MCP endpoint, the installer, and the update mechanism.

Design rules and the threat model are in [docs/security.md](docs/security.md).

## Release signing keys

Releases are verified against two ECDSA P-256 keys. A key id is the first 16 hex digits of the SHA-256 of the key's public-key DER.

| Key | Key id | Where it is kept |
|---|---|---|
| `current` | `0c1792caeeda08e1` | The maintainer's Mac Secure Enclave, Touch ID for every signature |
| `next` | `abaefd7f0b492a7c` | A passphrase-encrypted key file kept offline (a password manager and a USB stick), not on the Mac |

Neither key has an attestation certificate, so trust rests on these published ids. They are also in the README and on the website, and the details are in `docs/release-keys/`. `serverdock verify-manifest` prints the id of the key that verified a release; check it against this table. No release has been signed yet. How releases are made and signed: [RELEASING.md](RELEASING.md).

## Retiring a release key

A release key that must no longer be trusted is retired by writing its id (16 lowercase hexadecimal characters, the name of its file in `/etc/serverdock/keys/` without `.pem`) into `/etc/serverdock/keys/retired`, one id per line. A manifest signed by a retired key is refused by `install.sh`, by the root wrapper and by `serverdock install`, and a downgrade never puts the key file back. All three read the file the same way: spaces, tabs and carriage returns are removed from every line, empty lines are ignored, and a line counts only when it equals the id exactly (no prefixes, no comments).
