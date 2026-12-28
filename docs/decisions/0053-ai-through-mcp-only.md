# 0053 — AI through MCP only

**Status:** accepted. **Date:** 2026-12-28. **Who decided:** the maintainer. **Changes:** point 4 of [0006](0006-mcp-first-ai.md), the light built-in AI of Phase 3.

**Context.** ServerDock answers AI clients through MCP: they read, and every change waits for a person's approval in the panel. Phase 3 was to add a second way: an API key kept in ServerDock, explanations written by a model, and a chat in the panel. That means a paid key to guard, usage costs to show, one provider's models to follow, and a loop to defend against prompt injection. People who want AI help already have a client.

**Decision.**

1. No AI provider's API key is stored in ServerDock, and ServerDock calls no model. There is no chat in the panel and no "Ask AI for SQL".
2. MCP stays the one way in, with the rules of 0006: scopes, redaction, untrusted tool output, and approval of every change in the panel.
3. **"Ask your AI"** on failed deploys, logs and alerts copies a ready question that names what to look at. It sends nothing. It holds no log text and no secret: the client reads those through MCP, with its own token's rights.
4. **Common failures get a plain explanation without AI**, from what the server knows: out of memory at the limit, a failing health check, a full disk, an image that cannot be pulled.

**Consequences.**

- No key, no AI cost and no provider to choose. The footprint does not grow.
- Nothing explains a problem by itself while nobody asks, except the plain explanations of point 4. Unusual failures need a person or their AI client.
- Somebody without an AI client gets no AI help.
- The prompt-injection review stays in Phase 3, for the MCP tools. MCP still has to be tried with real clients.
