# 0057 — Dependency names are sent to OSV.dev, only on request

**Status:** accepted with plan 0061. **Date:** 2026-12-29.

**Context.** Knowing which packages of an app have known problems needs a database that is too large to keep on a small server. OSV.dev answers questions about single packages, so the question has to hold the package's name and version. OSV.dev is run by Google and no privacy statement of its own was found.

**Decision.**

1. The check is off for every app. Only an administrator in a signed-in session switches it on, and the dialog says what is sent and to whom.
2. Only ecosystem, name and version are sent. Packages that the lock file shows to come from somewhere else are not sent.
3. The decision is about one repository: a changed repository or a restore needs a new click.
4. ServerDock calls no AI model (ADR 0053). "Copy for your AI" copies names, versions and ids, which a person pastes.

**Consequences.**

- Google learns which packages an app uses, with their known problems, and the server's address. This cannot be taken back.
- Private package names can be sent when the file does not name their source.
- No database on the server, and nothing runs for apps that are not switched on.
