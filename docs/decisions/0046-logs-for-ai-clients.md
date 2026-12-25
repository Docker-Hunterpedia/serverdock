# 0046 — Logs for AI clients

**Status:** accepted for [plan 0047](../plans/0047-terminal-explorer-push-and-ai-access.md), track D. **Date:** 2026-12-25. **Follows:** [ADR 0036](0036-approvals-config-files-and-restore-tests.md) point 3, which left log lines for a decision of their own with a switch per token. **Builds on:** [ADR 0006](0006-mcp-first-ai.md).

**Context.** Most questions about an app that misbehaves are answered by its logs. Log text can hold passwords and personal data, it is written by strangers, and an AI client usually sends what it reads to its provider.

**Decision.**

1. **Off, and per token.** An administrator switches it on when a **read** token is made, with a fresh two-factor code, for 1 to 20 named projects. There is no "all projects". The token, the switch, the projects and the owner's admin role are read from the database on every call.
2. **Three tools of their own** (`search_logs`, `deploy_log`, `trace_request`), shown only to such a token. The registry's `logs.*` and `requests.*` stay closed to MCP.
3. **Removed before a line leaves:** the secret values of every app of the project and the reader passwords of its databases, the common forms of keys and tokens, e-mail addresses, IP addresses, PEM blocks and lines of long base64. When the secrets of one app of a project cannot be read, no line of that project is given.
4. **A search is plain text,** matched again after the removal and past ServerDock's placeholders, so that it cannot confirm a secret.
5. **Bounded:** 200 lines and 64 KiB out; 1,000 lines per container, 20 containers, 4 MiB and 5 seconds read; one read at a time over all tokens, 10 a minute per token. Nothing runs or is kept at idle.
6. **The audit** holds the token, the tool, the project and the number of lines, never a line or the search text.

**Consequences.**

- What ServerDock does not know to be secret leaves with the lines: an app's own generated passwords, names, orders, messages. The dialog says so.
- A secret config file is looked for by its lines, as in the panel: a value an app prints without the rest of its line is found only if the common forms find it.
- A line of output is data from strangers. The answer says so; what the client then does on its own computer is out of our hands.
- An enrolled server needs an agent with `logs/1` to read about a past time.
