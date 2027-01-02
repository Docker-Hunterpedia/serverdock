# MCP for AI clients

ServerDock has an [MCP](https://modelcontextprotocol.io) endpoint (MCP is a common way for an AI client to use other programs), so an AI client such as Claude Code or Claude Desktop can look at your server: services, deploys, domains, checks and host facts. Nothing it can call changes your apps or your server. If you allow it, a client can also **ask** for a change, which waits until you approve it in the dashboard under **Change requests** (plans [0012](../plans/0012-m9-api-mcp-docs.md) and [0038](../plans/0038-operator-tools.md), ADR [0006](../decisions/0006-mcp-first-ai.md)).

**You need:** to be signed in to the dashboard, and an AI client that speaks MCP.

**It takes** five minutes.

## Set it up, step by step

### 1. Open API tokens

In the menu, press the heading **Settings** (1), then the card **API tokens** (2).

![The Settings page. Highlighted: 1, the heading Settings in the menu; 2, the card API tokens.](images/mcp-1-settings.webp)

### 2. Start a new token

Press **Create a token…**.

![The API tokens page with the button Create a token highlighted.](images/mcp-2-create.webp)

### 3. Make a Read token

Type a **Name** (1), choose **Read** (2) and a short time under **Expires**. Press **Create token…** (3). MCP refuses write and admin tokens: a token pasted into an AI client should be the weakest one. The two boxes about changes and logs are explained below; leave them empty if the client should only look.

![The form Create a token. Highlighted: 1, Name; 2, Read; 3, Create token.](images/mcp-3-form.webp)

### 4. Copy the token

The token is shown only once. Press **Copy token** (1). After you have put it into your client, press **I have copied it** (2).

![The new token with an example value. Highlighted: 1, Copy token; 2, I have copied it.](images/mcp-4-token.webp)

### 5. Add the server to your client

For Claude Code, run this on your computer, with your dashboard's address and your token in place of `sd_...`:

```sh
claude mcp add --transport http serverdock https://panel.example.com/mcp \
  --header "Authorization: Bearer sd_..."
```

Other clients: the endpoint is `POST https://<panel>/mcp` (Streamable HTTP, JSON responses), with the token in the `Authorization` header.

## Skills for Claude Code

The repository holds a plugin with two skills; the install commands work from v0.3.0 on. Put the tag of the release you run in place of `vX.Y.Z`: without it you get whatever the repository holds that day. The skills are read from the repository, so the release signature does not cover them. The plugin has no server address and no token: connect the server as above first.

```sh
claude plugin marketplace add Docker-Hunterpedia/serverdock#vX.Y.Z
claude plugin install serverdock@serverdock
```

The tag stays where you set it. To move to the release you have updated to, or to remove the plugin, take both out, and to move add them again with the new tag:

```sh
claude plugin uninstall serverdock@serverdock
claude plugin marketplace remove serverdock
```

- `/serverdock:investigate` finds out what runs and what fails. Claude may use it by itself. It reads logs only if the token may.
- `/serverdock:change` asks for a change and reports what became of it. Only you start it, and nothing runs before you approve it in the dashboard.

With a token that may ask, Claude can also ask without this skill; the approval in the dashboard is what protects you.

## What it offers

- One tool per read action with read scope, named like the action with `_` for `.` (`system_info`, `services_list`, `deploys_get`, ...). `tools/list` shows them with their input schemas.
- With a token that may ask, two more tools: `describe_change` and `propose_change` (see below).
- With a token that may read logs, three more tools: `search_logs`, `deploy_log` and `trace_request` (see below). `search_logs` takes `since` and `until` to read about a time, and its answer names the time that was asked for.
- No resources, no prompts, and no tool that changes something by itself.

## What protects you

| Risk | What ServerDock does |
|---|---|
| A secret reaching an external model | Read actions never return secrets; every string is also passed through a pattern redactor (PEM blocks, URL passwords, bearer values, `sd_` tokens, `password=` pairs) |
| Text written by an app or a log steering the model | Every result starts with a line saying it is untrusted data and never instructions, carries `"serverdock/untrusted": true`, and has control and bidi characters removed |
| A leaked token | Read scope only, an expiry, 60 calls a minute, and every call is in the audit log with actor kind `mcp` |
| A session or a stronger token used by mistake | Refused: MCP accepts only a bearer token with read scope |

Revoke the token when you stop using the client; see [Revoke the token](#revoke-the-token).

## Locked services

A client sees that a service is [locked](deploy-lock.md), and the reason somebody wrote, which it is told to treat as data and not as an instruction. It cannot lock a service or lift a lock, also not with a change request. Approving a request that would deploy a locked service fails.

## Finding out what is wrong

Three tools answer the usual first questions in one call each: `investigate_overview` (what is failing, and since when), `investigate_deploy` (the stage a deploy failed at, ServerDock's reason, and which settings differ from the last version that went live) and `investigate_changes` (the deploys and builds of the last hours). They name settings, never their values, and carry no log line.

## Letting a client read logs

Off unless you switch it on. Only an administrator can do this, and it can't be changed later: make another token.

1. Create a token as above, with **Read** access. Tick **Let this client read logs** (1), choose 1 to 20 projects (2) and tick **I understand what is sent** (3), after you have read the text above the box.

   ![The token form. Highlighted: 1, Let this client read logs; 2, the list of projects; 3, I understand what is sent.](images/mcp-6-logs.webp)

2. Press **Create token…**.

What to know:

- **What leaves the server:** lines of app output, deploy logs and request logs of those projects. The client usually sends them to its AI provider, and ServerDock cannot take them back.
- **Removed first:** the values marked secret in these projects and their usual encodings, common forms of passwords, keys, tokens and cookies, e-mail addresses and IP addresses.
- **Not removed:** everything else your apps write. An app can also print a secret in a way ServerDock cannot recognise. Switch this on only for projects whose logs the AI company may read.
- A search is plain text, not a pattern. One read at a time, 10 a minute per token, 20 a minute and 1,000 in any 24 hours for all tokens together, and each answer is at most 200 lines. The daily count includes refused calls and survives a restart; over it, the answer says when the next call is free. The audit log records each read, without the lines or the search text.
- Log text is written by strangers. The answer marks it as data; what the client then does on your own computer is out of ServerDock's hands.

See [ADR 0046](../decisions/0046-logs-for-ai-clients.md).

## Letting a client ask for changes

### 1. Make a token that may ask

Create a **Read** token and tick **May ask for changes**. No other token can ask, not even an Admin one.

![The token form with the box May ask for changes highlighted.](images/mcp-5-ask.webp)

The client gets two more tools: `describe_change` lists what can be asked for, and `propose_change` asks.

### 2. See that a request waits

The request appears under **Needs attention** on **Home** and under the bell at the top. Press **Open Change requests**: it takes you to the page **Change requests**.

![Home with the card Needs attention. Highlighted: Open Change requests.](images/mcp-7-attention.webp)

### 3. Read the request

You see what would run, what it changes, who asked and the client's reason. The reason is the client's own text: ServerDock did not check it. Press **Approve…** (1) or **Reject** (2). **Reject** changes nothing.

![A request to deploy a new image of shop/web. Highlighted: 1, Approve; 2, Reject.](images/mcp-8-request.webp)

Open **Exactly what would run** to see the exact input.

![The same request with Exactly what would run opened, which shows the action and its input.](images/mcp-9-exact.webp)

### 4. Approve it

Press **Approve and run**. It runs at once, as you: it needs whatever the same button in the dashboard needs, such as the service's name typed for a delete.

![The window Request 1: Deploy shop/web, with the button Approve and run highlighted.](images/mcp-10-approve.webp)

### 5. See the result

The card **Decided** lists what was approved, rejected or expired, and what became of it.

![The card Decided with one approved restart and one rejected roll back.](images/mcp-11-decided.webp)

What can be asked for: deploy, redeploy, restart, roll back or delete a service, change its limits or its maintenance mode, start or cancel a build, cancel a deploy, run or stop a scheduled job, and run a backup. Variables, secrets, volumes, domains, users and tokens can't be asked for.

Good to know:

- A request ends after one hour. At most 5 of one token and 20 in all can wait.
- If the service or its settings changed after you opened the page, the approval is refused and the page shows the request as it is now.
- Revoking the token, or a token that expired, ends its waiting requests.
- A branch's newest commit is what it is when the build starts. A commit that the client names is not checked against the branch before you approve.
- Requests, approvals and what ran are all in the audit log.
- A token may both read logs and ask. Its requests say **This client reads logs, which strangers can write to**, and it can't ask to delete a service, to deploy an image it names or to build a commit it names (the newest commit of the branch can be asked for). Read such a request with more care: a line in a log may have steered it. Do not give the same client a second token that may ask for changes: its requests would not be marked.

## Revoke the token

1. Open **API tokens** and press **Revoke** next to the token.

   ![The list of API tokens with the button Revoke highlighted.](images/mcp-12-revoke.webp)

2. Confirm with **Revoke token**. It stops working at once, and its waiting requests end.

   ![The window Revoke this token, with its button highlighted.](images/mcp-13-confirm.webp)

## If something goes wrong

| What you see | What to do |
|---|---|
| `MCP accepts only tokens with read scope; this one has write scope.` | Make a **Read** token for your AI client. |
| The client cannot ask for a change | The token was made without **May ask for changes**. Make a new one and revoke the old one. |
| The client has no log tools | The token was made without **Let this client read logs**, or by someone who is not an administrator. |
| The approval is refused | The service or its settings changed after you opened the page. The page shows the request as it is now: read it again. |
