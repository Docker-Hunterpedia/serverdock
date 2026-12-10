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

ServerDock is pre-release (Phase 1) and has no releases yet. Once releases begin, the latest minor release gets security fixes.

## Scope

In scope: the control plane, the agent, the agent ↔ control-plane channel, the web UI, the REST API, the MCP endpoint, the installer, and the update mechanism.

Design rules and the threat model are in [docs/security.md](docs/security.md).

## Release signing keys

Releases are verified against two ECDSA P-256 keys: `current` is in the maintainer's Mac Secure Enclave (no third-party attestation; trust rests on the published key id), `next` is on an offline YubiKey whose PIV attestation certificates are under `docs/release-keys/`. **No release has been signed yet, so no key id is published here.** When the first release is made, both key ids (the first 16 hex digits of the SHA-256 of the key's public-key DER) will be listed here, in the README and on the website. How releases are made and signed: [RELEASING.md](RELEASING.md).

## Retiring a release key

A release key that must no longer be trusted is retired by writing its id (16 lowercase hexadecimal characters, the name of its file in `/etc/serverdock/keys/` without `.pem`) into `/etc/serverdock/keys/retired`, one id per line. A manifest signed by a retired key is refused by `install.sh`, by the root wrapper and by `serverdock install`, and a downgrade never puts the key file back. All three read the file the same way: spaces, tabs and carriage returns are removed from every line, empty lines are ignored, and a line counts only when it equals the id exactly (no prefixes, no comments).
