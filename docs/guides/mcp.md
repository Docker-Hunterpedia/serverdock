# Read-only MCP for AI clients

ServerDock has a read-only [MCP](https://modelcontextprotocol.io) endpoint, so an AI client such as Claude Code or Claude Desktop can look at your server: services, deploys, domains, checks and host facts. **Nothing it can call changes anything** (plan [0012](../plans/0012-m9-api-mcp-docs.md), ADR [0006](../decisions/0006-mcp-first-ai.md)).

## Set it up

1. In **Settings › Security › API tokens**, create a token with **Read** scope and a short expiry. MCP refuses write and admin tokens: a token pasted into an AI client should be the weakest one.
2. Add the server to your client. For Claude Code:

   ```sh
   claude mcp add --transport http serverdock https://panel.example.com/mcp \
     --header "Authorization: Bearer sd_..."
   ```

   Other clients: the endpoint is `POST https://<panel>/mcp` (Streamable HTTP, JSON responses), with the token in the `Authorization` header.

## What it offers

- One tool per read action with read scope, named like the action with `_` for `.` (`system_info`, `services_list`, `deploys_get`, ...). `tools/list` shows them with their input schemas.
- No resources, prompts or write tools. Phase 2 adds writes that always need your approval in the panel.

## What protects you

| Risk | What ServerDock does |
|---|---|
| A secret reaching an external model | Read actions never return secrets; every string is also passed through a pattern redactor (PEM blocks, URL passwords, bearer values, `sd_` tokens, `password=` pairs) |
| Text written by an app or a log steering the model | Every result starts with a line saying it is untrusted data and never instructions, carries `"serverdock/untrusted": true`, and has control and bidi characters removed |
| A leaked token | Read scope only, an expiry, 60 calls a minute, and every call is in the audit log with actor kind `mcp` |
| A session or a stronger token used by mistake | Refused: MCP accepts only a bearer token with read scope |

Revoke the token in Settings › Security when you stop using the client.
