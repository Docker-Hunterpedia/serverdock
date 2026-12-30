# Plan 0071 — MCP sign-in with OAuth (Phase 3C: C8)

**Status:** DRAFT, for review. Planned now, built in part 3C (v0.5.0). **No code before `security` has approved this plan.** **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), C8. **Builds on:** [plan 0012](0012-m9-api-mcp-docs.md) (MCP), [plan 0038](0038-operator-tools.md) (asking for changes), [ADR 0046](../decisions/0046-logs-for-ai-clients.md) (logs), [ADR 0053](../decisions/0053-ai-through-mcp-only.md), [ADR 0052](../decisions/0052-two-factor-at-sign-in-counts-for-the-session.md). **Screen:** none in the approved mock; see "Screens".

## Goal

You type only the panel's address into your AI client. The browser opens, you sign in to ServerDock, read what the client may do, and approve. No token is copied. The connection has at most the rights an MCP token can have today, stands in Settings, and ends at once when you end it. Today's tokens stay as they are.

## Out of scope

- New rights, tools, resources or prompts over MCP. OAuth for the REST API or the command line. Signing in to other programs with ServerDock (OpenID Connect), or to ServerDock with another account.
- Dynamic client registration, client secrets, `private_key_jwt`, device codes, `client_credentials` (D2).
- MCP revision 2026-07-28 itself. `internal/mcp` speaks 2025-06-18 and 2025-03-26. Whether to add the newer one belongs to C6; S7 only proves that clients still fall back.

## What exists

| Fact | Where |
|---|---|
| `POST /mcp` takes only a bearer token with exactly read scope. Tools: read actions, and for a marked token asking for changes and reading logs of named projects | `mcpPost` in `internal/api/routes.go`, `internal/mcp` |
| **There is no write over MCP.** `propose_change` stores a request; an administrator approves it in the panel | `internal/mcp/changes.go`, `internal/changes` |
| Tokens: `sd_` and 256 bits, stored as SHA-256, at most 365 days. Rights, owner and role are read from the database **on every call** | `VerifyToken`, `LogProjects` in `internal/auth/tokens.go`; `mayAsk` in `internal/changes/changes.go` |
| Sign-out of a person, role change, removal, password change (unless kept), login reset, `admin reset` and a restore revoke all rows of `api_tokens` | `revokeAllTx`, `personTx`, `adminreset.go`, `endOldAccess` in `internal/statebackup/restore.go` |
| Making a token needs a signed-in session, no fresh code. Members may make read tokens; only administrators may allow logs | `tokens.create`, `internal/actions/member.go` |
| The panel domain, and the exact origin for it | `PanelGuard.PanelDomain`, `auth.PasskeyOrigin` |
| When the panel leaves a name, all sessions end, in the change itself and again when the proxy has taken it over | `panelnames.go`, `panelactions.go` |

**Wrong for OAuth today:** a call without a credential is answered by `sessionPrincipal`, before `mcpPost`, so its 401 has **no** `WWW-Authenticate` header. `/.well-known/oauth-protected-resource` falls through to `spaHandler`, which answers **200 with the panel's HTML**. The redactor in `internal/bundle` knows `sd_`, not new prefixes.

## The standard, as read on 2026-12-30

[MCP authorization, revision 2026-07-28](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization) (the current one), with its pages on [discovery](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/authorization-server-discovery), [client registration](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/client-registration) and [security](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/security-considerations). It names OAuth 2.1 draft 13; the newest is [draft 18](https://datatracker.ietf.org/doc/draft-ietf-oauth-v2-1/) (2026-12-11), still a draft.

| Topic | What it asks | Source |
|---|---|---|
| Resource metadata | Must. By `resource_metadata` in the 401 or at `/.well-known/oauth-protected-resource/mcp`. `resource` must be identical to the address the client used | [RFC 9728](https://www.rfc-editor.org/rfc/rfc9728.html) |
| Server metadata | Must. `issuer` identical to the one asked for. Without `code_challenge_methods_supported` clients must stop | [RFC 8414](https://datatracker.ietf.org/doc/html/rfc8414), MCP |
| PKCE | Clients must use it, S256; the server must enforce it | OAuth 2.1, 4.1 |
| Resource indicator | Clients must send `resource` in both requests. The server may use a default when it is missing, and answers `invalid_target` for a wrong one | [RFC 8707](https://www.rfc-editor.org/rfc/rfc8707.html) |
| Registration | **Client ID metadata documents: should.** Dynamic registration: may, and **deprecated** since 2026-07-28 | MCP; [document draft 03](https://datatracker.ietf.org/doc/draft-ietf-oauth-client-id-metadata-document/) (2026-11-02; MCP names 00); [RFC 7591](https://datatracker.ietf.org/doc/html/rfc7591) |
| Redirect addresses | HTTPS or localhost only; exact match; for loopback any port. An address that does not match is never redirected to | MCP; OAuth 2.1; [RFC 8252](https://www.rfc-editor.org/rfc/rfc8252.html), 7.3 |
| Refresh tokens | Public clients: must rotate, or bind the token to its sender. A replay ends the grant | OAuth 2.1, 4.3.1 |
| Code | Single use, at most 10 minutes recommended | OAuth 2.1, 4.1.2 |
| `iss` in the answer | Should; must be announced when sent | [RFC 9207](https://datatracker.ietf.org/doc/html/rfc9207) |
| Consent page | Must show the host of the redirect address; should warn when it is only localhost; must prevent clickjacking | MCP security page; OAuth 2.1, 7.11 |

### What clients support

From their documentation. **None of it was tried against ServerDock: all of it is to be proven (S7).**

| Client | Metadata document | Redirect | Source |
|---|---|---|---|
| Claude Code | Yes. The [document](https://claude.ai/oauth/claude-code-client-metadata) was read: method `none`, loopback addresses **without a port** | `http://localhost:<any>/callback`, so the port must be ignored for `localhost` too | [docs](https://code.claude.com/docs/en/mcp), [connector docs](https://claude.com/docs/connectors/building/authentication) |
| Claude on the web, desktop, phone | Yes, when the server announces it **and** `none` | `https://claude.ai/api/mcp/auth_callback`, called from the provider's own addresses | same |
| ChatGPT | Yes, preferred; methods `none` and `private_key_jwt`. What its document says is not proven | A fixed `chatgpt.com` address, when the server sends `iss` | [docs](https://developers.openai.com/plugins/build/auth) |
| Codex | Yes, by default when announced | `http://127.0.0.1:<any>/…` | [docs](https://learn.chatgpt.com/docs/extend/mcp) |
| VS Code | A [document](https://vscode.dev/oauth/client-metadata.json) exists: public client, loopback port 33418 or a `vscode.dev` page. Its own documentation was not read | as named | the document |
| Cursor | **Not found.** Its documentation address now leads to a page about "Grok Build", which names dynamic registration or a fixed client ID | `localhost:8787`, `cursor.com` | [that page](https://docs.grok.com/build/agents-window/mcp.md) |
| Gemini CLI | **Not found;** names dynamic registration | loopback, any port | [docs](https://geminicli.com/docs/tools/mcp-server/) |

Clients without it use a token in the header, as today. The guide says which.

## Design

### D1 — A connection is a row in `api_tokens`

The one decision that keeps this small. An approved connection is an `api_tokens` row with scope `read`, the same `can_propose` and `can_read_logs` flags, and its client's address. Short-lived secrets hang below it in a table of their own.

- Every rule about MCP rights is keyed on the token id and **holds unchanged**: tools, projects, the mark "reads logs", limits per token, change requests, names in the activity log.
- Everything that revokes tokens today ends connections too, in the same transaction. There is no second list to forget.
- **"Never more than a token" is enforced by the table:** a connection has scope `read` by a check in the database, and the existing checks allow the two flags only there.
- The row's own `hash` is that of 32 random bytes nobody keeps, so the row itself opens nothing.

### D2 — Which clients: metadata documents only

The client's ID is an HTTPS address; the panel reads the client's name and redirect addresses there. **No registration endpoint:** it would let strangers write to the database, needs limits and a cleaner, and is deprecated. No built-in list of "good" clients either: it would age, and would say something ServerDock cannot check.

- **Read only for a signed-in person** who opened the consent page. A stranger cannot make the panel fetch anything.
- `netpolicy.CheckHTTPSURL`, port 443, a path other than `/`, no dot segments. The client of `netpolicy.Policy` with public addresses only, but **no redirects** (its default follows three). Status 200, JSON, 5 seconds, 5 KB. 10 documents a minute for each person, 2 at a time on the server.
- `client_id` in the document equals the address, byte for byte. `client_name` and 1 to 20 `redirect_uris` are there. `logo_uri` and all other addresses in it are never fetched or shown.
- `token_endpoint_auth_method` must be `none` or missing. A client that says it proves itself with a key is refused, not quietly treated as one without. If that shuts ChatGPT out, S7 finds it and `security` decides.
- **Nothing is cached.** The document is read when the page opens and again at approval. If it changed in between, approval is refused: "The client's details changed. Look again."

### D3 — Addresses, only on the panel domain

| Address | What | Credential |
|---|---|---|
| `GET /.well-known/oauth-protected-resource/mcp`, and without `/mcp` | `resource` = `https://<panel>/mcp`, one `authorization_servers`, `scopes_supported` = `serverdock:read` | none |
| `GET /.well-known/oauth-authorization-server` | issuer, addresses below, `S256`, `none`, metadata documents and `iss` announced | none |
| `/oauth/authorize` | a page of the panel (D5) | session |
| `POST /oauth/token` | code or refresh token against tokens | the code or token |
| `POST /oauth/revoke` | ends the connection ([RFC 7009](https://www.rfc-editor.org/rfc/rfc7009.html)); 200 also for an unknown token | the token |

- The issuer is what `auth.PasskeyOrigin` returns, with the port when it is not 443, and never comes from the request alone. Everything else under `/.well-known/` becomes a 404 instead of the panel's HTML.
- **On an IP address, `localhost` or a `--panel-host` name, or without a panel domain:** these addresses answer 404, and the 401 of `/mcp` names no metadata. Its text says why: "Signing in from an AI client needs a panel domain. Set one in Settings, or use a token." The authorize page says the same.
- ServerDock does not judge the certificate: the client does. A certificate of the own CA, or one that only Cloudflare trusts, can be right here, so refusing would be wrong. Settings shows the known state.
- A new route kind `MCPBearer` replaces `SessionOrToken` for `/mcp`: it reads the `Authorization` header only. 401 carries `resource_metadata`, `scope="serverdock:read"` and, for a bad token, `error="invalid_token"`.
- The token and revoke addresses take `application/x-www-form-urlencoded`, at most 8 KiB, each parameter once. Answers are `no-store` with the standard's error words. They keep the panel's rule on `Origin` and send no CORS headers: clients that live inside a web page are not supported.

### D4 — Rights: the person chooses, not the client

| Scope | Same as today's token | Who may give it |
|---|---|---|
| `serverdock:read` | Read | everybody, always included |
| `serverdock:ask` | "May ask for changes" | everybody who may today |
| `serverdock:logs` | "Let this client read logs", 1 to 20 projects | administrators |

- What the client asks for is a wish. **The two boxes are always there and never ticked beforehand,** also when the client asked. The standard allows giving another scope than requested if the answer names it (RFC 6749, 3.3); that clients accept more than they asked for is **to be proven (S7)**.
- Unknown scopes are ignored. The answer's `scope` says what was given. To change rights, connect again. There is no 403 with "ask for more": a tool that is not allowed is not offered, as today.
- **No administrator action exists here.** An administrator's connection reads what an administrator's read token reads, and nothing `mcp.Exposed` leaves out.

### D5 — The consent page

`/oauth/authorize` is a page of the panel, with its security headers: framing forbidden twice (`X-Frame-Options`, `frame-ancestors 'none'`), no inline script.

1. **Sign-in first.** Without a session the normal sign-in with its second factor runs. The request waits in the page's memory (`flow.svelte.ts`), not in a `next=` address and not in storage, so it cannot become an open redirect. A reload loses it: "Start again in your client." The session cookie is `SameSite=Strict`; the page's own calls send it, although the visit began elsewhere (**to be proven, S5**).
2. **`mcp.connect_check`** validates everything and returns what to show. A bad `client_id` or redirect address gives an error page **without a way back to the client**. Other errors offer "Return to the client" with the standard's error word.
3. The page shows, in this order: **the host of the client's address, large** ("claude.ai"); under it "calls itself “Claude Code”. ServerDock did not check this name."; who is signed in; where the answer goes, by host; what it may read; the two boxes; how long.
4. **For a loopback address,** a warning: "The answer goes to a program on the computer you are using now. ServerDock cannot tell which. Continue only if you started this yourself just now."
5. **Connect** (`mcp.connect_approve`) or **Cancel**, equal in size. Nothing is approved without a press, also when the same client was approved before.

**The name** is cleaned with `agent.CleanText`, cut to 40 characters, shown in quotes, and never in the title, a button or a heading. Hosts are shown in ASCII form, so a look-alike letter is visible as `xn--`.

**A fresh code, for every connection.** Approval needs a code from the last 5 minutes (`RecentCode`). Today's token does not, but a token starts with you, and this page can be opened by somebody else's link. Somebody who just signed in is not asked twice. The two boxes need no second code: neither lets a client change anything, and each change is approved on its own. Logs also need the box "I understand what is sent". This amends ADR 0052 (new ADR, S1).

**The way back** is an address the server built. The page checks once more that it is `https:` or loopback `http:` and goes there. `code`, `state` and `iss` are added; an existing query is kept.

### D6 — Redirect addresses

- The address must be in the document, compared byte for byte. **Only exception:** `http` with host `127.0.0.1`, `[::1]` or `localhost`: the port is ignored, scheme, host, path and query are not. RFC 8252 asks this for the two addresses; `localhost` is added because Claude Code sends it.
- Any other `http`, a program's own scheme (`cursor://`), a fragment or a user part is refused. An `https` address on another host than the client's is allowed and shown: the document names it.
- The token request must repeat the exact address, port included.

### D7 — Codes and tokens

| | Form | Lives | Notes |
|---|---|---|---|
| Code | `sdc_` + 256 bits | 5 minutes, once | Bound to client, redirect address, PKCE challenge, resource. Five minutes, because over SSH people paste the address by hand |
| Access token | `sda_` + 256 bits | 1 hour | Works **only** on `/mcp` |
| Refresh token | `sdr_` + 256 bits | 30 days, renewed at each use, never past the connection's end | Works only on `/oauth/token` and `/oauth/revoke` |
| Connection | — | 30, **90**, 180 or 365 days, chosen at approval | As a token today. Then sign in again. Unused for 30 days, it ends |

- All random, no JWT and no signing key: the database is asked on every call anyway, and that is what makes "at once" true. Only SHA-256 hashes are stored. **PKCE is required**, S256 only, verifier 43 to 128 characters.
- **Audience:** the connection stores its resource, `https://<panel>/mcp`. The request's `resource` must equal it (scheme and host in any case), else `invalid_target`. Missing means the only one there is. At `/mcp` the stored one must equal today's panel origin.
- The REST API asks for the prefix `sd_` before any lookup, so it refuses these tokens without new code; a test pins it. `/oauth/token` never takes an `sd_` token.
- **Code used twice** with the right verifier and client: the connection ends. With wrong details: refused, and nothing ends, so a stranger who saw a code cannot break it.
- **Rotation:** each refresh gives a new pair, and the old refresh token is marked used in the same transaction. **A used one that comes again ends the whole connection**, with an alert: "Claude Code was disconnected: an old key was used again."
- **Exception:** within 30 seconds of its first use, a used refresh token works once more. Otherwise an answer lost on the way, or two windows of one client, would disconnect people. The price: a thief who acts inside these seconds gets a key of his own that this check does not see. S7 measures if real clients need it; **if not, it goes.** For `security` to judge.

### D8 — Ending it

| What happens | Effect |
|---|---|
| **Disconnect** in Settings, or sign-out in the client that calls `/oauth/revoke` | Row revoked; the next call gets 401. Waiting change requests can no longer be approved, as for a token today |
| Person removed, signed out by an administrator, role changed, login reset, `admin reset` | Already revokes the row; a test for each |
| Password or authenticator changed | Ends, unless "keep API tokens" is ticked; its text then names AI clients too |
| The panel's domain changes or is removed | **All connections end**, where the sessions end (`panel.set_domain` and `endLateSessions`). The new owner of an old name could otherwise be sent live keys. As a second lock, D7's comparison refuses them. An empty domain while the proxy starts refuses, but revokes nothing |
| State restored from a backup | `endOldAccess` revokes the rows; it also empties the two new tables. The client asks to sign in again |
| ServerDock updates itself | Refreshing answers 503 with "try again"; nothing is used up |

A call that already runs finishes, as with a token today. What a client has read stays with it, and the page says so.

### D9 — Strangers, limits, Cloudflare

- Unauthenticated work is two fixed JSON answers and hash lookups. Wrong codes and tokens: 5 a minute for each address, burst 10, checked **before** the database, in a counter of their own, so noise there does not block API tokens. An access token that is known but expired is no guess and is not counted. Refreshes: 6 a minute for each connection. Calls: today's limits.
- At most 20 connections a person. Codes and expired tokens are deleted when the next one is made: no timer.
- **The panel's address list** (ShieldDock) comes first. Hosted clients (claude.ai, ChatGPT) call from their provider's addresses, so with a list they get 403. The page and guide say so; ServerDock never opens the list by itself.
- **Behind Cloudflare** (advised against for the panel): all visitors share Cloudflare's addresses, because the panel trusts no forwarded header, so limits per address are shared too. A bot check or Cloudflare Access in front of `/mcp`, `/oauth/` or `/.well-known/` breaks the clients; the guide names the three paths. Cloudflare can then read the keys, as it can read sign-ins.

## Data model

Migration, next free number:

- `api_tokens`: `oauth_client_id`, `oauth_resource`: empty for today's tokens, set together and only with scope `read`.
- `oauth_codes(hash PRIMARY KEY, token_id, redirect_uri, challenge, grant_expires_at, expires_at, used_at)`.
- `oauth_tokens(hash PRIMARY KEY, token_id, kind, expires_at, used_at, repeats)`, with an index on `token_id`. Both cascade.

The connection's row is made at approval, in one transaction with the session check of `createToken`, and expires with the code. Exchanging the code sets the chosen end. An approval that is never used is thus an expired token, removed by today's cleanup and hidden in the list. A used refresh token is kept until its own 30 days are over. An older program ignores the new tables, and no key of theirs opens anything there.

## Actions and activity log

| Action | Who | Notes |
|---|---|---|
| `mcp.connect_check` | signed-in person, members too | Read, `SessionOnly`; does the fetch of D2 |
| `mcp.connect_approve` | the same; logs only administrators | Change, `Sensitive`, `SessionOnly`, `RecentCode`; refused off the panel domain |
| `tokens.list`, `tokens.revoke` | as today | The list gains the client's host. Revoking works when the log is down, as today |

Both new ones join `member.go`, `pinned.go`, `held.go`, `previewguard.go` and `api-types.ts`, and are refused to every token and MCP client. An administrator ends another person's connections with "Sign out", as with tokens.

**Recorded:** approval (person, client address, redirect host, rights, projects, end), first exchange, the end and why, and a replay. Every tool call stays recorded under the connection's name. **Not recorded:** ordinary refreshes (24 a day for each client), codes, tokens, `state`, or the name as a fact. The three prefixes join the redactor. Request logs of the panel's own address must not keep the query of `/oauth/authorize`: **to be proven (S2)**.

## Screens

- **Settings › Security › API tokens** gets a second table, **Connected AI clients**: client (host, and the name in quotes), what it may do, connected, last used, ends, **Disconnect**. The dialog names the client: "It stops working at once. What it already read stays with it." Above it the panel's MCP address with a copy button, or why sign-in is not possible here.
- **The consent page** (D5) has a **Guide** link and the design of the sign-in pages. Checked at 390 px and in dark mode. Focus starts on the heading, never on Connect; the warning is read before the button.
- **The approved mock has neither.** Its tokens page shows tokens only, which stays true. Both screens go to the maintainer as pictures before S5.

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | Somebody sends you a link to approve his client | Host large, name unchecked, fresh code, nothing ticked, no approval without a press | A person can be persuaded. The client then **reads**; it changes nothing |
| T2 | A program on your computer poses as Claude Code (the document is public) | D5's warning | Cannot be prevented (MCP says the same) |
| T3 | Clickjacking, or a hostile page that approves for you | No framing; CSRF token and `Origin`; session cookie `Strict` | — |
| T4 | The code is caught on its way | PKCE, exact address, once, 5 minutes | — |
| T5 | Open redirect through the panel | Only addresses from the document, after sign-in and a press; none on a bad request | A client's own document can name any HTTPS page |
| T6 | The panel is made to call an inside address (SSRF) | Signed-in person only; public addresses judged at the dial, no redirects, 5 KB, 5 s; errors do not say what answered | The client's host learns the server's address |
| T7 | A stolen access token | One hour, `/mcp` only, shown as "last used" | Reads for up to an hour, if nobody disconnects |
| T8 | A stolen refresh token | Rotation; a replay ends the connection and alerts | If the real client never comes back, up to the connection's end. The 30 seconds of D7 |
| T9 | A stolen browser session makes itself a lasting connection | Fresh code; activity log; the list | Inside 5 minutes of a sign-in none is asked. Such a session can make a token today without any code |
| T10 | Mix-up with another authorization server | `iss` in every answer; exactly one server named | The client has to check it |
| T11 | Text in the client's document steers a person or an AI | Cleaned, cut, quoted. In the log and change requests the name stands beside the host | — |
| T12 | Strangers fill the database or the processor | No registration; approval writes only for signed-in people; limits before lookups | Shared limits behind Cloudflare |

## Failure modes

| What happens | What the user sees |
|---|---|
| The client's document cannot be read, is too large or wrong, or the server has no way out | "ServerDock could not read who this client is (claude.ai did not answer). Nothing was connected. Try again, or use a token." Clients already connected go on |
| The client knows only dynamic registration | The client reports it in its own words; the guide has them, and the way with a token |
| The browser cannot reach the program (over SSH) | The browser's own error. The guide: paste the address into the client within 5 minutes |
| The database is busy or the log not writable | Approval fails before anything is made. A refresh answers 503 and the old key stays valid |
| The client opened the page in a small window and waits | `Cross-Origin-Opener-Policy` cuts the tie between the windows, and some clients may hang: **to be proven (S7)**. If so, it is relaxed for this page only, after `security` agrees |

## Footprint

Idle: nothing. No timer, goroutine, cache or container. No new dependency: random values, SHA-256 and JSON are in the standard library, and an OAuth server library would bring storage and flows that are not used. One call: one more indexed read than today. One refresh: one small write. A client used all day leaves about 720 rows in 30 days, about 100 KB. Program about +30 KB gzip, page about +6 KB gzip in a chunk of its own: estimates, measured in S6. The slim agent gets nothing.

## Steps

| Step | Content | Proof |
|---|---|---|
| **S0** | `security` reviews this plan; the open points of D2 and D7 are answered | Written approval. **No code before it** |
| **S1** (S) | ADR (next free number): ServerDock is its own authorization server for MCP; metadata documents only; fresh code (amends 0052). Migration | Database checks refuse a connection with write scope; upgrade from the last release |
| **S2** (M) | `internal/auth/oauth.go`: connection, code, rotation, replay, verification; redactor | Table tests with a set clock; replay and the 30 seconds; two refreshes at the same moment |
| **S3** (M) | Reading the document, comparing addresses (`internal/oauthclient`) | A hostile local server: redirects, inside addresses, slow, large, wrong ID; fuzz of the comparison |
| **S4** (M) | Routes, `MCPBearer`, 401 header, `/.well-known/` as 404, limits, the two actions, ends of D8 | Route matrix on domain, IP and localhost; one test for each row of D8 |
| **S5** (M) | Consent page, waiting through sign-in, the list | Browser tests: with and without a session, passkey, code asked, Cancel, long and hostile names, 390 px, axe |
| **S6** (S) | Guide with pictures, website, Guide links, `docs/security.md`, `mcp.md`, sizes | Site built and its gates run before the push |
| **S7** (M) | Real clients on a test server with a domain; `security` reviews the code | The table below filled in; the release waits for it |

S2 to S4 ship switched off: until S5 no metadata is announced.

## Tests

- **Rights (the most important):** for each kind of token of today and the connection with the same boxes, the tool lists and every refusal are identical. An administrator's connection: no action with write or admin scope, no `Sensitive`, no session action.
- **Separation:** `sda_`, `sdr_` and `sdc_` on every REST route; `sd_` on the OAuth routes; a refresh token on `/mcp`: all refused.
- **Protocol:** each request with one thing missing, doubled or wrong; the metadata fields; PKCE `plain` refused; `iss` and `state` in every answer, also in errors. **Redirects:** other host, path, query, scheme, `127.0.0.1.example.com`, `localhost.`, user parts, encoded slashes. Only a loopback port may differ.
- **Ends:** each row of D8, and a call right after gives 401; approved but not exchanged, then the person is removed; restore; domain changed and changed back.
- **Leaks:** none of the three secrets in the server log, activity log, request log, support bundle or an error.
- **By hand on a 1 GB server, S7:** Claude Code (local and over SSH), Claude on the web and desktop, ChatGPT, Codex, VS Code: connect, list tools, call one, wait past an hour, disconnect, reconnect. Cursor and Gemini CLI: what they say, and the way with a token. Behind Cloudflare once. Which MCP revision each one ends up with.
- **Only a person can test:** the accounts at the AI companies, and whether somebody who did not build this reads the page and knows whom they let in.

## Guide and reviews

`docs/guides/mcp.md` gets two ways, side by side: **Sign in** (needs a panel domain) and **Use a token** (every client, also without a domain). With it: which clients were tried and when; reading the consent page, and when to press Cancel; the list and disconnecting; SSH; a panel address list; behind Cloudflare; after a domain change or a restore. Pictures of the page and the list, the entry in `site/src/data/guides.ts`, and the Guide links.

**Reviews required:** `security` (**this plan before any code**, then S2 to S5 and S7), `reviewer` (plan, diffs), `systems` (D7 rotation, D8), `accessibility` (S5), `footprint` (S6).

## Questions for the maintainer

1. **Only clients with a metadata document, or dynamic registration too?** Recommended: only documents. By their documentation that covers Claude, ChatGPT and Codex, and by its document VS Code. Cursor and Gemini CLI would keep using a token. Registration would add an open door for strangers that the standard is already closing. The plan is written on this.
2. **A fresh code for every connection?** Recommended: yes. It is asked once for each client, and not right after signing in. It is stricter than making a token today.
