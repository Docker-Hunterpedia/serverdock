# Uptime checks

ServerDock asks an address again and again, and tells you when it stops answering. It can ask a web page or API (HTTP) or a port (TCP).

## Add a check

1. Open **Infrastructure › Uptime** and choose **Add check…**.
2. Give it a name and the address, for example `https://shop.example.com` or `db1.example.com:5432`.
3. For a web page you can set the expected status (200 to 399 unless you change it) and a word the answer must contain.
4. Choose how often: every 30 seconds, 1, 5, 10 or 30 minutes.
5. Choose **Check from**. Pick a server that does not run the app. Then an outage of that server is still seen.
6. Choose **Test now** to ask once without saving, then **Add check**.

![The Uptime page with its checks, their states, answer times and the last 90 days.](images/uptime-checks-list.webp)

An address with a user name, a password or `#` is refused. An address may hold a token in its path or query. It is stored sealed, and only an administrator who is signed in sees all of it. Members see the address without the query. API tokens, alerts and status pages see only `https://host`.

## What the states mean

- **Up:** the last answer was good. After an outage, two good answers are needed.
- **Down:** 3 failures in a row. The outage starts at the first of them.
- **Unknown:** ServerDock cannot say. The reason is shown: the asking server is not connected, the address is not allowed, checks are running late, or ServerDock was stopped. Unknown is never shown as up or down, and it does not count in the percentage.
- **Paused:** nothing is asked and no alert is sent.

![One check: a day of answer times and the list of outages.](images/uptime-checks-detail.webp)

## Alerts

Alerts go to the channels of **Settings › Notifications**. A check that belongs to a project also reaches that project's channels.

- **Down**, once, when an outage starts.
- **Back**, a quiet message with the length of the outage.
- A second outage within an hour of the last message is recorded and shown, but not sent.
- **All checks from a server fail:** one message instead of many, when at least 3 checks of one server fail together. The addresses are down, or that server has lost its network.
- **Certificate:** 14 days and 3 days before it ends.

## What ServerDock cannot see

- **If this server is down, ServerDock cannot tell you.** It is the server that sends the alerts. Use an outside service to watch the panel's address.
- A server that checks itself does not see when its own network is down. A server that asks its own address does not pass the provider's firewall, so "Up" does not prove that visitors get through.
- Checks run from your servers only. There is no ping, DNS or UDP check, and no check that signs in.

## What an address may be

An address is judged on the server that asks, after its name is looked up.

- Never asked: the server itself (`localhost`), link-local and cloud metadata addresses, and Docker, app and project networks.
- On the asking server's own address only port 80 and 443 are asked.
- Private networks (10.x, 172.16.x, 192.168.x and the like) need the box **Also ask private network addresses**.
- A refused address is **Unknown**, not down: it was not asked.

A redirect is not followed. A `301` or `302` is an answer, and is good when the expected status includes it.

## Limits

At most 100 checks. One asking server takes at most 25 questions every 15 seconds on average, so for example 50 checks of 30 seconds. History is kept for 90 days, answer times for 24 hours.
