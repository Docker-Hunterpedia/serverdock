# Status page

A status page is a public page that says which of your services work. ServerDock makes it from your [uptime checks](uptime-checks.md). It is private until you publish it.

## Make a page

1. Open **Infrastructure › Status pages** and choose **New status page…**.
2. Give it a title. An introduction and the page's time zone are optional.
3. Under **What the page shows**, tick the checks to show and give each the name visitors read. Checks with the same group name are listed together.
4. Visitors do not see the address of a check. Tick **Also show its address** to show the scheme, host and port. A path or a query is never shown.
5. Choose **Save the page**, then **Preview** to read it as visitors would.

![A status page in the dashboard: its title, domain and the checks it shows.](images/status-page-editor.webp)

## Give it a domain and publish

1. At your DNS provider, point a name such as `status.example.com` at this server.
2. Enter it under **Own domain** and save the page. ServerDock gets its certificate.
3. Choose **Check DNS**. Publishing needs a check that finds the name leads here.
4. Choose **Publish…**. The dialog lists what everybody will see. Read it before you confirm.

A page needs a domain of its own. It cannot use a wildcard, a private name, an uploaded certificate, a Cloudflare tunnel or a redirect. The domain is changed or removed on the status page only, not with your apps' domains. To change it, unpublish the page first.

![The published page: what works, planned work, an incident and 90 days of history.](images/status-page-public.webp)

After publishing, a change that shows something new asks you to confirm it: another check, another name, or an address. If a check's address changes to another host, the page stops showing the address until you tick it again.

**Unpublish** makes the address answer "not found" at once. Search engines may keep a copy. They are asked not to list the page unless you tick **May be found by search engines**.

## Incidents

ServerDock never publishes an outage by itself: the bars show it, and you write what to say. Choose **Write an incident…**, name what it touches, pick a stage (Investigating, Found the cause, Watching the fix, Resolved) and write the message. Add messages as you learn more. A resolved incident stays on the page for 14 days.

## Planned work

Choose **Plan work…** with a start, an end (at most 7 days later) and the checks it touches. The page shows it 7 days before. While it runs, no alert is sent for those checks and their time down is shown as planned.

## What the page cannot do

- **It is served by the same server as ServerDock.** If that server is down, the page is down too.
- The page is a file that is written when something changes and every 10 minutes. It says when it was last written. If that time is old, the state is not known.
- The page runs no JavaScript, sets no cookie and loads nothing from elsewhere.
- Days before a check began have no data.

## Limits

10 pages, 100 checks on a page. Messages of at most 2,000 characters.
