# Plan 0012 — Phase 1 M9: API, read-only MCP, docs and the Phase 1 exit

**Status:** the buildable part is implemented on branch `p1-m4b-m9` (Phase 1 completion track). The exit checks (final VPS bench, 5-minute test, dogfood window, full reviews) are maintainer items and are listed at the end.

**Roadmap:** "REST API (OpenAPI)", "Read-only MCP endpoint with scoped `read` tokens and secret redaction (ADR 0006)", "Docs site with first-deploy guide; in-UI docs links and empty-state hints" ([plan 0002](0002-phase-1-mvp-solo.md), M9).

## Goal

An AI client (Claude Code, Claude Desktop, any MCP client) can read ServerDock's state through MCP with a `read` API token, and nothing it receives can carry a secret or steer it unnoticed. A new user finds the docs from every empty screen and has a first-deploy guide.

## Scope

- `POST /mcp`: MCP over Streamable HTTP (protocol `2025-06-18`, also answering `2025-03-26` clients), JSON-RPC 2.0, single JSON responses (no SSE stream, no server-initiated messages, no session id).
- Methods: `initialize`, `notifications/initialized`, `ping`, `tools/list`, `tools/call`. Anything else is JSON-RPC `-32601`.
- Tools: every registry action with risk `read`, scope `read`, not Sensitive, not SessionOnly, not AuditRead, not ConsoleOnly or JobOnly. Tool names are the action names with `.` replaced by `_` (`system.info` → `system_info`); the input schema is the action's JSON Schema from the same reflector as OpenAPI.
- In-UI docs links and empty-state hints on the screens this track touches, and a docs link in the shell; `docs/guides/first-deploy.md`.

## Out of scope

- MCP write actions (Phase 2, ADR 0006), resources, prompts, sampling, SSE streams.
- The docs site build and hosting (Q6, maintainer): the guide is Markdown in `docs/` that the public site can render.
- The Phase 1 exit evidence (maintainer items).

## Decisions taken

| # | Decision | Why |
|---|---|---|
| D1 | **No MCP library.** The handler is about 300 lines on `encoding/json`. | The read-only subset is five methods. The Go MCP SDK would add a dependency and its schema package to every mode; the dependency rule asks for a reason the standard library is not enough, and here it is enough. |
| D2 | **Only a bearer API token with scope exactly `read`.** A session cookie, or a `write`/`admin` token, is refused with a message naming the fix. The actor is `actions.MCPActor` (read only), so the registry's policy refuses anything else too. | ADR 0006 "scoped read tokens"; a token pasted into an AI client should be the weakest one. Two independent checks (the route and the registry policy). |
| D3 | **Every tool call is audited** with actor kind `mcp`, intent first (`audit.Execute`): if the intent cannot be written, the call does not run. | Plan 0002 M9: "audited with the mcp actor kind". Plain reads over REST are not audited; MCP calls are, because their output leaves for an external model. |
| D4 | **Output is cleaned, redacted and framed as untrusted.** Every string in the output passes the control/bidi cleaner (`agent.CleanLogText`, G13) and the pattern redactor (`bundle.Redactor`: PEM blocks, URL user info, bearer/basic values, `sd_` tokens, `password=`-style pairs). The text content starts with a line saying the data is untrusted and is not instructions; `structuredContent` carries the same cleaned object; `_meta` has `"serverdock/untrusted": true`. Output is capped at 256 KiB (larger is a tool error, never truncated JSON). | ADR 0006 consequences; `docs/security.md` A9 and G13. |
| D5 | **Rate limit:** 60 calls a minute per token, burst 30, plus the existing bad-token limiter. A refused call is a JSON-RPC error with `Retry-After`. | Plan 0002 M9 security: rate limits. |
| D6 | `GET /mcp` and `DELETE /mcp` answer 405 (the spec allows a server without an SSE stream or sessions). Batches (a JSON array) are refused with `-32600`. An unknown `MCP-Protocol-Version` header is a 400. | The 2025-06-18 spec removed batching; stateless keeps it small. |

## Footprint

No timer, no goroutine, no dependency. One `limits.Keyed` map (bounded, no timer). Tools are built per `tools/list` call from the registry (a few KB, not cached).

## Security notes

- The route is `SessionOrToken` in the route table; the handler refuses sessions (D2), so no cookie can drive MCP and CSRF is not involved.
- The route matrix includes `/mcp`; a test asserts no HTTP or MCP path produces a `system` actor (the api package never holds the system invoker).
- Sentinel test: a secret env value and a registry password planted in the database never appear in any tool's output.

## Steps

1. `internal/mcp`: JSON-RPC types, tool list from the registry, call → registry → clean → redact → frame; audit and rate limit.
2. Route `POST /mcp`, `GET`/`DELETE` 405; route matrix and OpenAPI note; Settings › Security hint on using a `read` token for MCP.
3. Tests: protocol smoke (initialize, tools/list, tools/call, errors), refusals (session, write token, unknown tool, batch), audit rows, sentinel, rate limit.
4. Docs: `docs/guides/first-deploy.md`, `docs/guides/mcp.md`; in-UI docs links and empty-state hints.

## Maintainer items (Phase 1 exit, plan 0002 Part C)

- Final `bench/run.sh` on a true 1 GB VPS, the 5-minute first-deploy timing on 3 fresh VPSs, the 14-day dogfood window, the full `security` and `accessibility` reviews, the screen-reader pass, and choosing the docs site host and subdomain (Q6).
- Trying the MCP endpoint from a real client (Claude Code: `claude mcp add --transport http serverdock https://<panel>/mcp --header "Authorization: Bearer sd_…"`).
