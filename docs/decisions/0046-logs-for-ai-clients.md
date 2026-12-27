# 0046 — Logs for AI clients

**Changed by [0052](0052-two-factor-at-sign-in-counts-for-the-session.md):** switching log access on for a token needs the signed-in session, not a fresh code.

**Status:** accepted for [plan 0047](../plans/0047-terminal-explorer-push-and-ai-access.md), track D. **Date:** 2026-12-25. **Follows:** [ADR 0036](0036-operator-tools.md) point 3, which left log lines for a decision of their own with a switch per token. **Builds on:** [ADR 0006](0006-mcp-first-ai.md).

**Context.** Most questions about an app that misbehaves are answered by its logs. Log text can hold passwords and personal data, it is written by strangers, and an AI client usually sends what it reads to its provider.

**Decision.**

1. **Off, and per token.** An administrator switches it on when a **read** token is made, with a fresh two-factor code, for 1 to 20 named projects. There is no "all projects". The token, the switch, the projects and the owner's admin role are read from the database on every call.
2. **Three tools of their own** (`search_logs`, `deploy_log`, `trace_request`), shown only to such a token. The registry's `logs.*` and `requests.*` stay closed to MCP.
3. **Removed before a line leaves:** the known secrets of every app of the project (the values of every kept version of its secret variables and secret files, registry and database reader passwords) and their usual encodings, the common forms of keys and tokens, e-mail addresses, IP addresses, PEM blocks and lines that look like key text. The lines of one container are cleaned as one text, so that a form over two lines is found. When the secrets of one app of a project cannot be read, a version in use is gone, or they are more than one call may hold, no line of that project is given.
   - **Also looked for, for this use only:** the right side of `key: value` and `key = value` lines, the strings of JSON texts, the token after "Bearer", a "password=" setting, the password, a token as user name or a secret query parameter of a URL, what follows each line break of a value of several lines, and of all values the base64 (both alphabets, three alignments), percent and hex forms.
   - **What is left out, so that a normal log stays readable and nothing tells that a common word is a secret:** a part or an encoded form is made only of 8 bytes or more; never of a common word (localhost, password, postgres, production, development and a few more); no part is taken from a key that names a user, host, port, name, database, driver, level, mode or environment. A value marked secret is itself hidden as everywhere in the panel.
   - **The same first line is left out** of each container in the panel's and the API's `logs.search`, and of the output in a kept deploy log that does not already say it was left out.
   - **The first line of each container's read is left out,** because it can be the second half of a longer one. The answer says so, and how many lines the key filter took.
4. **A search is plain text.** Every line is cleaned first and only then searched, past ServerDock's placeholders, so that neither an answer nor the time it takes confirms a secret. The cleaning has a deadline of 10 seconds that does not depend on the search; when it is reached no line is given.
5. **Bounded:** 200 lines and 64 KiB out; 1,000 lines per container, 20 containers, 4 MiB and 5 seconds read; one read at a time over all tokens, 10 a minute per token, 20 a minute over all tokens. The audit log is never pruned and one read adds two rows (about 570 bytes), so all tokens together also have 1,000 calls in any 24 hours, refused ones included: at most about 570 KB a day. One token gets at most half of them, so that one client in a loop does not stop the logs for the others. The count is read from the audit once after a start and then kept in memory (at most 1,000 times); a call over it reads nothing and writes nothing. Nothing runs at idle.
6. **The audit** holds the token, the tool, the project and the number of lines, never a line or the search text. A read has two rows, one before anything is read and one with the number of lines: the log is append-only, so one row cannot say both. A refused call has one.

**Consequences.**

- Known values and their usual encodings are removed. **An app can still print something ServerDock cannot recognise:** its own generated passwords, a secret shorter than 8 bytes inside a file or a URL, another encoding, personal data. Switch this on only for projects whose logs the AI company may read. The dialog and the docs promise no more than this.
- One token may read logs and ask for changes. Its requests carry a mark for the person who decides, and it cannot ask to delete a service, to deploy an image it names or to build a commit it names, which can be a fork's (`Propose`). The mark is kept with the request. A client that is given a second token is not seen to be the same one: the dialog and the guide say not to.
- A kept deploy log made from a full tail begins at its second line.
- A line of output is data from strangers. The answer says so; what the client then does on its own computer is out of our hands.
- An enrolled server needs an agent with `logs/1` to read about a past time.
