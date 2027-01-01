# Request logs and request IDs

ServerDock can write one line for each request to an app: when it came, what was asked, what the answer was and how long it took. You can search these lines and follow one request into your app's own output. Both are on the **Monitoring** tab of a service.

**You need:** a deployed app. An administrator changes the settings; a member can search.

**It takes** 2 minutes to switch on.

## Switch the log on, step by step

### 1. Open the Monitoring tab

Open your app and press **Monitoring**. The card **Requests** is for searching. The settings are at the bottom, under **Request log and ID settings**.

![The page of the app web. The tab Monitoring is highlighted.](images/request-logs-1-open.webp)

### 2. Choose the request ID and what to log

Choose a **Request ID** (1) and **Errors only** under **Request log** (2). Then press **Save log settings** (3).

![The request log settings. Highlighted: 1, Request ID; 2, Request log with Errors only; 3, Save log settings.](images/request-logs-2-settings.webp)

**Request log** is Off by default. Choose:

- **Errors only:** answers from 400 up, broken connections, and what the protection refused. A good start for a small server.
- **All requests:** see below.

### 3. Or log all requests

With **All requests**, **Keep 1 in N successful requests** (1) lets a busy app write only a part of the good ones. Errors are not thinned out. **Days kept** (2) and **Visitor addresses** (3) say how long and how much of each address is kept.

![The settings with All requests. Highlighted: 1, Keep 1 in N successful requests; 2, Days kept; 3, Visitor addresses.](images/request-logs-3-all.webp)

Each line holds the time, the ID, the method, the domain or port, the path, the status, the time taken, the size, the visitor's address, how the visitor came in, the user agent, and what the [protection](app-protection.md) did. From Cloudflare it also holds the Ray ID and the country Cloudflare names. **Write the country** adds ServerDock's own answer; it needs the country data from **ShieldDock › Network data**.

The panel's own requests are not in these logs.

## Request IDs

A request ID is a number that ServerDock makes for each request, 32 characters long. The app gets it in a header, and so does the visitor in the answer. If a visitor sends you the ID with a complaint, you can find that one request.

| Setting | What happens |
|---|---|
| **Off** | No header. This is the setting of apps that existed before the update. |
| **Own header, X-ServerDock-Request-Id** | The default for new apps. `X-Request-Id` is not touched. |
| **Replace X-Request-Id** | For apps that already log `X-Request-Id`. The visitor's own value is replaced. |

Some webhook senders sign `X-Request-Id` (Mercado Pago, for one). Replacing it breaks their signature, so use the own header there.

To find a request in your app's output, **your app has to write the ID into its log lines**. Many web frameworks have a setting for that. If your app calls another container, it has to pass the header on.

## Search the log, step by step

### 1. Say what you look for

Fill in what you know, such as `errors` under **Status** (1), and press **Search requests** (2).

![The card Requests. Highlighted: 1, the field Status; 2, Search requests.](images/request-logs-4-search.webp)

- **Status:** a number such as `404`, a group such as `5xx`, or `errors`.
- **Text in the path**, **Request ID**, and **Visitor address or range**.

For more, open **More filters**: the method, what the protection did, the Cloudflare Ray ID, a time from and to (**From (UTC)** and **To (UTC)**, the same clock as the list), and **Anywhere in the line**, as plain text or as a pattern.

![The card Requests with More filters opened and highlighted.](images/request-logs-more.webp)

### 2. Read the list

The newest lines come first. Press **Details** on a line.

![The list of requests. The button Details of the first line is highlighted.](images/request-logs-5-results.webp)

### 3. Read one request

The window shows everything about the line. Press **Trace**.

![The window Request with its details. The button Trace is highlighted.](images/request-logs-6-details.webp)

### 4. Read the trace

ServerDock shows the line of the request log and every line of the project's containers that holds the ID. It reads the last 5,000 lines of each container, for at most 20 services.

![The trace of one request. Highlighted: the lines of the containers that hold the ID.](images/request-logs-7-trace.webp)

Three things can leave the trace empty:

- the app does not write the ID into its output;
- the app was deployed again since. The output of the old container is gone, and the trace says so;
- the output is too long ago.

## Other things to do

**Trace an ID you were sent.** Enter it under **Request ID** (1) and press **Trace this request ID** (2).

![Highlighted: 1, the field Request ID; 2, Trace this request ID.](images/request-logs-by-id.webp)

**Go further back.** One search reads up to 5,000 lines, then says how far back it came. Press **Read older lines**. The page also says how far back the log goes and how many lines were not written.

![Under the list, the button Read older lines is highlighted.](images/request-logs-older.webp)

**Block from a line.** In the details, an administrator can press **Block this address…** (1) or **Block this country…** (2). A new rule opens, filled in and set to end after 24 hours. Nothing is blocked until you save it. Behind Cloudflare, a block by address can be got around; see [App protection](app-protection.md#behind-cloudflare-or-another-proxy).

![The window Request. Highlighted: 1, Block this address; 2, Block this country.](images/request-logs-block.webp)

## What is hidden

**Never written:** query strings (everything after `?`), cookies, other headers, and the content of requests and answers.

**Hidden in paths.** A part that looks like a secret is replaced by `[hidden]` before the line is written:

- everything after a segment with one of these words: hooks, webhook, webhooks, reset, invite, invites, invitations, activate, verify, confirm, confirmation, magic, token, share, unsubscribe. So `/password-reset/abc123` becomes `/password-reset/[hidden]`;
- long parts that mix letters and digits, and random UUIDs. Tick **Show UUIDs in paths** if your app uses UUIDs as plain numbers of things;
- everything after the prefixes you enter under **Hide everything after these prefixes** (at most 16).

**This is not perfect.** A short code, or a token made of words, can still get in. If your app puts such codes into paths, add the prefix.

The values of the app's secret variables are also removed from what the search shows.

## Visitor addresses are personal data

You may have to tell your visitors that you keep them. Under **Visitor addresses** choose Full (the default), Shortened (`/24`, and `/48` for IPv6) or None.

Administrators see the addresses. Members and API tokens do not, unless an administrator ticks **Members and API tokens see visitor addresses** under ShieldDock › App protection. AI clients cannot read request logs at all. Every search is in the audit log.

## Visitor addresses are personal data

You may have to tell your visitors that you keep them. Under **Visitor addresses** choose Full (the default), Shortened (`/24`, and `/48` for IPv6) or None.

Administrators see the addresses. Members and API tokens do not, unless an administrator ticks **Members and API tokens see visitor addresses** under ShieldDock › App protection. AI clients cannot read request logs at all. Every search is in the audit log.

## Look up at Cloudflare

If Cloudflare stopped a request, it never reached your server and is not in your log. An administrator can ask Cloudflare from the panel.

### 1. Make a token at Cloudflare

Make an API token of its own with only **Zone, Analytics, Read** for the one zone. Do not use a token that can change anything: ServerDock cannot see what else a token may do.

### 2. Open Cloudflare lookups

In the menu, press **ShieldDock** (1), then **Cloudflare lookups** (2).

![ShieldDock. Highlighted: 1, ShieldDock in the menu; 2, the page Cloudflare lookups.](images/request-logs-cf-open.webp)

### 3. Add the zone

Give a **Label** (1), the **Zone ID** (2, 32 characters, on the zone's overview page at Cloudflare) and the **API token** (3). Press **Save zone** (4). ServerDock checks the token with one question and stores it encrypted. Up to 8 zones.

![The card Zones. Highlighted: 1, Label; 2, Zone ID; 3, API token; 4, Save zone.](images/request-logs-cf-zone.webp)

### 4. Ask

In **Look up**, choose **What to ask about** (1): a Ray ID, a visitor address, or what was blocked for a domain. Type it (2) and press **Ask Cloudflare** (3).

![The card Look up. Highlighted: 1, What to ask about; 2, the Ray ID; 3, Ask Cloudflare.](images/request-logs-cf-lookup.webp)

Or press **Ask Cloudflare** in the details of a line of the request log: it asks by the Ray ID, or by the address if there is none, from an hour before to five minutes after.

![The window Request with a zone set up. The button Ask Cloudflare is highlighted.](images/request-logs-cf-details.webp)

What the answer means:

- Cloudflare shows only requests that one of its security products acted on or flagged, and only a sample. **No event does not prove that there was no request.**
- How far back you can ask depends on your Cloudflare plan. The range is cut to what the zone allows, and the page says so. Some zones offer no security events, or no search by Ray ID.
- An answer has at most 100 events. ServerDock sends at most 20 lookups a minute, and only when you press the button.

**Forget** deletes the zone and the token here. The token stays valid at Cloudflare until you delete it there.

This part is built from Cloudflare's documentation. It has not been run against a real Cloudflare account yet.

## If something goes wrong

| What you see | What to do |
|---|---|
| **This app keeps no request log** | Choose **Errors only** or **All requests** at the bottom of the page and save |
| **No requests match.** | Change the filters, or press **Read older lines** |
| The trace is empty | See the three reasons under [Read the trace](#4-read-the-trace) |
| The search says **this server keeps no request log** | On an enrolled server, its proxy is off, or its agent needs an update |

## How long and how much

- **Days kept:** 7 by default, 1 to 30. Older lines are deleted once a day.
- **Each app keeps at most about 10 MB,** in two pieces of 5 MB. When the second is full, the first is deleted. So a busy app keeps fewer days than you set.
- **All logs of one server** share 200 MB by default. Change it under ShieldDock › App protection, **Size on each server, in MB** (50 to 2,000). When it is full, the oldest lines of the largest log go first.
- At most 40 apps of one server can keep a log.
- An app writes at most 20 error lines and 10 lines about refused requests a second, so that an attack cannot fill the disk. The rest is counted, not written.
- Nothing is written when the disk has less than 1 GB free.
- If you switch the log off, the lines are deleted at the next daily clean-up.

The lines stay on the server that runs the app, under `requests` in ServerDock's data directory. They are not in the state backup.

An enrolled server needs an up-to-date agent with its own proxy. An older one keeps no log, and the search says so.
