# 0049 — A builder is an enrolled server that agreed to build on its own console

**Changed by [0052](0052-two-factor-at-sign-in-counts-for-the-session.md):** choosing a builder needs a signed-in administrator, not a fresh code.

**Status:** accepted for plan 0045. **Date:** 2026-12-25. **Amends:** [ADR 0021](0021-builds.md), [ADR 0030](0030-remote-servers-run-their-own-apps.md).

**Context.** ADR 0021 builds on the panel's server only, and ADR 0030 keeps builds off enrolled servers. A build can need more memory than a small panel server has, and an arm64 server needs an arm64 build. Emulation would need a privileged container and is slow.

**Decision.**

1. **Building is switched on at the server itself** (`serverdock-agent builder on`, root), with limits of its own. The panel cannot switch it on: it runs a container without seccomp.
2. **A default builder per processor**, chosen by a signed-in administrator with a fresh code. A build runs there; with none chosen it runs on the panel's server if that has the processor, and is refused otherwise. An offline builder fails the build: there is no quiet fallback.
3. **The image goes to its server through the panel** as an archive that is checked on both sides and ends with a mark that it is whole. The panel stores it nowhere and sets commit, tag and limits itself; the build records which server made it.
4. **GitHub Actions is the second way**: a generated workflow that pushes to a registry and calls a signed deploy hook with the digest. ServerDock writes nothing to GitHub.

**Consequences.**

- Root on a builder can read the source, the git credential and all variables of what is built there, and controls its images. This is said where it is chosen and in the threat model (A13).
- One builder per processor, one build at a time: no pool, no shared cache, no registry of ServerDock's own.
- Nothing runs on a builder between builds.
