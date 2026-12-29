# 0058 — One command releases, with the key in the Secure Enclave and one approval on GitHub

**Status:** accepted (asked for by the maintainer, 2026-12-29). **Date:** 2026-12-29. Adds to [0017](0017-signed-releases-and-rollback.md).

## Context

- A release was about twenty manual commands and two approvals, and it tripped on the state of the working copy (an untracked file, old signatures in `dist/`).
- Releasing from CI with the signing key as a repository secret would be one click. Then whoever takes over the GitHub account or an Action can sign any build, and installs would accept it.
- `release.yml` asked for the `release` environment twice, at `attest` and at `draft`.

## Decision

1. **The key stays in the Mac's Secure Enclave.** No signing key and no secret goes to GitHub. CI still builds only a draft.
2. **`make release` drives the runbook from the maintainer's machine** (`build/release.sh`). Reading the changes, the tag key's passphrase, the approval, Touch ID and the last word before publishing stay with the person. It signs only after `make release-verify`, and publishes only when the draft's digests equal the verified files.
3. **It keeps no state of its own** and rebuilds in a fresh local clone of the reviewed repository, never of GitHub.
4. **One approval.** The `draft` job no longer names the environment. It needs `attest`, which is approved, runs only for a pushed tag, and stays the only job with `contents: write`.

## Consequences

- A release still needs the maintainer's Mac, and takes its build time on it.
- The first approval covers the draft. A draft is public to nobody and worthless without the signatures.
- Someone with write access to the repository can re-run only the `draft` job of an already approved run without a new approval; it uploads the same artifacts of that run.
- A change to the texts the preflight prints must change the script; a test holds them together.
