# MCP for AI clients

ServerDock has an [MCP](https://modelcontextprotocol.io) endpoint, so an AI client such as Claude Code or Claude Desktop can look at your server: services, deploys, domains, checks and host facts. Nothing it can call changes your apps or your server. If you allow it, a client can also **ask** for a change, which waits until you approve it in the panel (plans [0012](../plans/0012-m9-api-mcp-docs.md) and [0038](../plans/0038-operator-tools.md), ADR [0006](../decisions/0006-mcp-first-ai.md)).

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
- With a token that may ask, two more tools: `describe_change` and `propose_change` (see below).
- No resources, no prompts, and no tool that changes something by itself.

## What protects you

| Risk | What ServerDock does |
|---|---|
| A secret reaching an external model | Read actions never return secrets; every string is also passed through a pattern redactor (PEM blocks, URL passwords, bearer values, `sd_` tokens, `password=` pairs) |
| Text written by an app or a log steering the model | Every result starts with a line saying it is untrusted data and never instructions, carries `"serverdock/untrusted": true`, and has control and bidi characters removed |
| A leaked token | Read scope only, an expiry, 60 calls a minute, and every call is in the audit log with actor kind `mcp` |
| A session or a stronger token used by mistake | Refused: MCP accepts only a bearer token with read scope |

Revoke the token in Settings › Security when you stop using the client.

## Finding out what is wrong

Three tools answer the usual first questions in one call each: `investigate_overview` (what is failing, and since when), `investigate_deploy` (the stage a deploy failed at, ServerDock's reason, and which settings differ from the last version that went live) and `investigate_changes` (the deploys and builds of the last hours). They name settings, never their values, and carry no log line.

## Letting a client ask for changes

1. In Settings > Security > API tokens create a **Read** token and tick **May ask for changes**. No other token can ask, not even an Admin one.
2. The client gets two more tools: `describe_change` lists what can be asked for, and `propose_change` asks.
3. The request appears on **Change requests** and on the Overview. You see what would run, what it changes, the exact input and the client's reason. The reason is the client's own text: ServerDock did not check it.
4. **Approve** runs it at once, as you: it needs whatever the same button in the panel needs, such as a fresh two-factor code or the service's name typed for a delete. **Reject** changes nothing.

What can be asked for: deploy, redeploy, restart, roll back or delete a service, change its limits or its maintenance mode, start or cancel a build, cancel a deploy, run or stop a scheduled job, and run a backup. Variables, secrets, volumes, domains, users and tokens can't be asked for.

Good to know:

- A request ends after one hour. At most 5 of one token and 20 in all can wait.
- If the service or its settings changed after you opened the page, the approval is refused and the page shows the request as it is now.
- Revoking the token, or a token that expired, ends its waiting requests.
- A branch's newest commit is what it is when the build starts. A commit that the client names is not checked against the branch before you approve.
- Requests, approvals and what ran are all in the audit log.
