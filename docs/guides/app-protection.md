# App protection

ServerDock can refuse some of the traffic that reaches your apps: too many requests, chosen addresses or countries, and scanners that look for known weak spots. Everything is off until an administrator switches it on, for each app on its own.

You find it in two places:

- **Domains > Protection** of a service: one app;

  ![The Protection page of a service: the protection state with counts of refused requests, and the Under attack switch.](images/app-protection-service.webp)

- **ShieldDock › App protection**: all protected apps, the rules for all apps, and next to it **Bans**, **Network data** and **Cloudflare lookups**.

  ![The list of apps under App protection: one enforcing, one watching and three off, each with a Settings or Turn on button.](images/app-protection-apps.webp)

  ![The Bans page with two banned addresses, the reason, the times and an Unban button for each.](images/app-protection-bans.webp)

A member can see an app's protection, without the addresses in its rules, and cannot change it.

## What it does and does not do

It helps against:

- one visitor or script that sends far too many requests;
- scanners that try paths such as `/.env` or `/wp-login.php`;
- password guessing, by limiting how often a sign-in page can be called;
- visitors you do not want, by address, country or kind of network.

It does not help against:

- **a flood that fills your server's network line.** The requests are refused on your own server, so they have to arrive first. Only a service in front of the server, such as Cloudflare, can stop that;
- **a weakness in your app.** Keep the app up to date. The content of requests is not inspected;
- **a bot that drives a real browser.** The browser check stops only simple scripts. Scripts that do not pose as page views meet only the limits, not the browser check.

The panel itself is not covered by these rules. It has its own list of allowed addresses, see [ShieldDock](../shielddock.md#panel-ip-allowlist).

## Read the state first

The top of the Protection page says what the app's server has confirmed, not only what is saved:

| State | Meaning |
|---|---|
| **Off** | Nothing is refused. |
| **Watching** | Matches are counted, nobody is refused yet. |
| **Enforcing** | The server confirmed the saved settings. |
| **Partly enforced** | Something is missing, for example network data or the visitors' real addresses. The reason stands beside it. |
| **Not enforced** | The server has not confirmed the saved settings. |

Below it are the numbers of refused requests, and of those that "would have been refused", since the server's proxy started.

Every change needs a signed-in administrator. A change that makes the protection **weaker**, such as removing a block or raising a limit, needs a signed-in session (API tokens are refused) and is noted as a quiet alert.

## A good order to switch things on

Do one step, look at the numbers for a day, then do the next.

1. **Check that addresses are right.** If the app is behind Cloudflare or another proxy, read [Behind Cloudflare](#behind-cloudflare-or-another-proxy) first. Without that, all visitors look alike.
2. **Switch on the request log** (**Logs > Requests**), "Errors only" is enough. You then see who was refused and why. See [Request logs](request-logs.md).
3. **Probe pack: On.** It watches for 24 hours, then refuses.
4. **A limit per visitor:** 600 requests a minute is a good start.
5. **A limit for your sign-in page:** add a rule with the preset "Sign-in".
6. **Bans: On.** They too watch for 24 hours first.
7. **Security headers,** one at a time, and look at the app after each.

Keep the browser check, country rules and "Under attack" for when you need them. They can get in the way of real visitors.

New rules can be saved with the state **Watch (only counts)**, so that you see what they would do.

## Limits

- **Requests a minute per visitor.** Empty means no limit.
- **Burst per visitor:** how many may come at once. 100 if you leave it empty.
- **Requests a minute for the whole app.** It protects a small server from everybody together. While a browser check is on, a quarter of it is kept for visitors who passed.

Who is over a limit gets the answer 429 and a time to wait. A page with many pictures and scripts makes many requests, so do not start too low. An office behind one address counts as one visitor. For IPv6, a /64 network counts as one visitor.

For single pages, add a rule with the action **Limit a rate**. The presets are Sign-in (`/login`, 10 a minute), Password reset (`/password-reset`, 5), Contact form (`/contact`, 5) and Search (`/search`, 60). Change the path to the one your app uses.

## Rules: addresses, countries, paths

Press **Add a rule**. Rules of one app are on its Protection page; rules for all apps are under ShieldDock.

| Action | What it does |
|---|---|
| **Always allow** | By address: no other rule, limit, ban or check applies, except "Only through Cloudflare". By path: bans, limits and the browser check are skipped; blocks, the probe pack and sensitive paths still apply. |
| **Block** | Refuses with 403. |
| **Only these addresses** | Everybody else is refused. For one app only, and by address only. |
| **Limit a rate** | See above. |
| **Browser check** | Asks for the check on a path, for a country or for a kind of network. |

A rule can name addresses or ranges, path prefixes, countries, Tor exits or hosting networks, methods, and text in the user agent. If a rule names several of these, **all** must match. A list can hold 32 rules and 1,500 addresses, and the rules of one server 5,000 addresses.

**An end.** Every rule can have an end time, in UTC. "Only these" is special: with an end time it closes the app when the end is reached, or at once without a lasting entry beside it. It never opens the app by itself.

**Countries.** Country rules need the country data (see [What is downloaded](#what-is-downloaded)); without it the rule is not saved. The country of an address is a good guess, not a fact. "Every country except these" with the action Block lets in only the countries you name, and also refuses visitors whose country is unknown. It is a filter, not a lock: a VPN gets around it.

**What a rule does not do.** A new rule or ban does not end a WebSocket or a download that is already running.

## Probe pack and bans

**The probe pack** answers 404 to paths that only scanners ask for: `/.env`, `/.git/config`, `/wp-login.php`, `/xmlrpc.php`, `/phpmyadmin`, `/backup.sql` and others. If your app really serves one of them, as WordPress does, open **Switch single probe paths off** and tick it.

**Bans** shut out an address that keeps looking:

- 10 different probe paths in 10 minutes, or about 30 missing pages in an hour, or about 60 in a day;
- the first ban lasts 15 minutes. Each further ban lasts twice as long, up to 24 hours;
- visitors through Cloudflare are slowed to 60 requests a minute instead of refused, because their address is only claimed;
- verified search engines, addresses you always allow and your own private network are never banned;
- a scanner that pretends to be cross-site is never banned, and looking for slow scans does not work during a large attack.

Probe paths only count while the probe pack is on. Paths under **Excluded prefixes** (card "Browser check") never give a strike. They start as `/api/`, `/webhook` and `/hooks/`.

When you switch the probe pack or the bans on, they watch for 24 hours. Tick "Refuse at once, without 24 hours of watch first" to skip that.

**Lift a ban.** Open **ShieldDock › Bans**, choose the server and press **Unban**. The address can be banned again for new strikes. **View requests** shows what it did, if the app keeps a request log. If at least four addresses of one network were banned within an hour, the page offers to block the range.

Bans are kept in each server's memory. A restart or an update forgets them. For a lasting ban, make a Block rule.

**Detect sign-in abuse from many networks** looks for guessing that is spread over many addresses: 100 answers with 401 or 403 on one sensitive path within 10 minutes, from at least 20 networks. The path then asks for a browser check for 30 minutes, and you get an alert. It needs three things: the path in the list of sensitive paths, bans that are On and past their 24 hours of watch, and visitors with a proven address. An app reached only through Cloudflare or a tunnel does not get it.

## Sensitive paths

List pages such as `/login` and `/admin`, or press **Add the usual sign-in pages**. On these paths you can refuse Tor, hosting networks (a person rarely signs in from a data centre, but some company VPNs do) and known tools such as curl. The first two need [downloaded lists](#what-is-downloaded).

## The browser check

**Check browsers before they reach the app** shows a short page before the first page view. The browser does a small calculation and goes on by itself. Without JavaScript, the visitor waits 8 seconds and presses Continue. A pass lasts until the end of the next day (UTC), and has to be made again when the visitor's network changes or the server's proxy restarts.

- It asks page views only. Calls from other programs, webhooks and the excluded prefixes are let through to the limits.
- It needs a domain with HTTPS. An app with only a public port cannot have it. While the check is on, the public port of an app that has a domain answers 403.
- A rule with the action **Browser check** and a path is stricter: every request to that path needs a pass. Do not use it for an API.

## Under attack

One button, with an end after 1, 3, 6, 12 or 24 hours. While it is on:

- every page view needs the browser check;
- everyone has a limit of 600 requests a minute, or your own if you set one;
- a visitor without a pass gets 60 requests a minute;
- the public port of an app with a domain answers 403. An app with only a public port gets the limits and no check.

Switching it on asks for nothing. Ending it early needs a signed-in session. Passes from before do not count while it is on, but a pass from before an attack works again afterwards.

## Security headers

You can add `nosniff`, `Referrer-Policy`, who may frame the app, `Permissions-Policy` and HSTS. A header the app sets itself is never changed. Start HSTS with a few days: a browser remembers it, and for that long it refuses the name without HTTPS. You cannot take that back.

## Behind Cloudflare or another proxy

ServerDock has to know who the visitor is. Behind a proxy it first sees only the proxy's address.

- **Cloudflare with the orange cloud.** The domain has to be marked as behind Cloudflare. Until it is, the state says "Partly enforced", and rules by address, country and ban do not match. Open the service's **Domains** tab, choose the domain and press **Mark as proxied**, or **Turn on Cloudflare's proxy** if ServerDock manages the zone. It needs a signed-in administrator; API tokens are refused.
- **A Cloudflare tunnel** made by ServerDock needs no mark. See [Cloudflare Tunnel](cloudflare-tunnel.md).
- **A proxy of your own:** under **The way in**, choose the header it sends (`X-Forwarded-For` or `X-Real-IP`) and enter its addresses, at most 16. Keep the ranges small: everyone who has an address in them can pretend to be any visitor.

**An address that Cloudflare names is a claim, not a proof.** Anyone with a Cloudflare account can send requests to your server and name any address. So for a name behind Cloudflare or a tunnel:

- "Only these" and "Always allow" by address are refused. Use an access rule at Cloudflare for that name;
- a Block by address can be got around;
- bans slow a visitor down instead of shutting them out (through the server's own tunnel they do refuse).

**Only through Cloudflare** refuses everyone who comes to the server directly, and the public port. Other Cloudflare customers still get through. A tunnel closes that gap.

These parts have not been run against a real Cloudflare account yet.

## If you lock yourself out

These rules never cover the panel, so you can normally sign in and change them. Before it saves rules that would refuse the address you are using, ServerDock stops and asks you to tick "Save anyway".

If you cannot reach the panel, use the command line of the main server:

```sh
sudo -u serverdock serverdock shield off shop/web
sudo -u serverdock serverdock shield unban 203.0.113.7
```

- `shield off` switches the protection of one app off and keeps its settings. **The app is then open, "Only these" included.** Saving its settings in the panel, or switching on Under attack, switches everything on again.
- `shield unban` removes the bans of that address for all apps on all connected servers.
- While ServerDock runs, the command only leaves a request. It is carried out within 10 minutes, or at the next request that the panel's own address list refuses. The audit log says when.
- While ServerDock is stopped, `shield off` works at once, and the app's server is told when ServerDock runs again. There is nothing to unban then on the main server. A connected server keeps its bans until its agent restarts.

If the panel itself refuses you, see the [console reset](../shielddock.md#console-reset) of its address list.

## Enrolled servers

Protection works the same on every server that runs its own proxy. The rules are sent to the server, which applies them itself and keeps them on its disk.

- **The agent must be up to date.** An older one is refused with "cannot protect apps: update its agent".
- To change one app, its server must be connected. Rules for all apps are saved at any time; servers that are away get them when they connect, and ShieldDock names them.
- After a restart of a server while ServerDock cannot reach it, and if the last change could not be saved there, apps may run without the newest blocks and limits until the connection is back. Restricted apps ("Only these", "Only through Cloudflare") stay closed.
- If a server's clock is wrong by more than two minutes, an end time less than an hour away is refused, for the rules of one app and for Under attack.

## What is downloaded

Nothing, until you switch it on under **ShieldDock › Network data**. The main server downloads each list and sends it to the servers that need it. No visitor address is sent anywhere.

| List | Source | How often | Needed for |
|---|---|---|---|
| Country data | IP to Country Lite by [DB-IP](https://db-ip.com), CC BY 4.0 | monthly | country rules, the country in the request log |
| Tor exit list | Tor Project | daily | Tor in rules and on sensitive paths |
| Hosting networks and Bing | AWS, Google Cloud, Oracle Cloud and Bing | weekly | hosting networks in rules and on sensitive paths; recognising Bing's crawler |

- Microsoft Azure is not included.
- Google's crawler addresses are built in (CC BY 4.0). To keep Bing from being banned or checked, download the third list.
- **Missing data matches nobody.** The state then says "Partly enforced". A Tor list older than 7 days is not used.
- A new list that is much shorter than the last one is refused, and the old one stays.

## Alerts

You get an alert when protection is made weaker, when it is not enforced, when sign-in abuse is seen, when the ban table is full, when network data is missing or cannot be updated, and when a request log drops lines. Alerts name apps and servers, never a visitor's address.

## Going back to an older version

An older ServerDock does not know "Only these" and "Only through Cloudflare" and opens those apps to everyone. `state restore` and `upgrade --downgrade-to` list the apps and ask you to type `open`. See [Downgrade](../install.md#downgrade).
