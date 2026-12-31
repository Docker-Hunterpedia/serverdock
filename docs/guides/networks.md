# Control which services reach each other

Every service of a project reaches every other by name. You do not have to set anything up. This guide is for when you want less than that, or want two projects to talk.

Open a project and choose **Networks**.

![The Networks page of a project](images/networks-project.webp)

## What you start with

- **Website access.** Every app with a domain is reachable by the proxy.
- **Project network.** Services of one project find each other by name, such as `http://api:8080`.

## Keep the website away from the database

1. Under **Your networks**, choose **Protect the database**.
2. Read the list of who stops reaching whom, and confirm.

ServerDock makes two networks: `database` (the data and the services that use it) and `app` (every service that is not data). It applies at once, without a restart. Open connections between services that are now apart are closed.

You can also choose **Add network** and pick the services yourself. A service with a network of its own reaches only the services it shares a network with. A service in no network stays on the project network.

To undo all of it, choose **Open project**.

A website whose variables point at the database keeps reaching it: it is one of the services that use the data.

## Let two projects talk

1. Open **Docker**, then **Networks**, and choose **Add shared network**.
2. On a project's Networks page, choose **Change services** on the shared network and pick the services.

The services in it reach each other both ways, on every port. From another project, use the long name: `db.shop.internal` (service `db`, project `shop`).

A [shared variable](project-page.md) that names `db` works only for a service that can reach `db`. From another project it needs the long name and a shared network.

A copy of a project, a new environment and a preview are never put in a shared network.

A database or app that another project can reach must run without the `NET_RAW` right. ServerDock refuses one that keeps it. Deploy it again with the standard settings, then add it.

## Cut a service off the internet

On the Networks page, under **Internet**, choose **Cut off internet** for the service. It can still talk to the services it shares a network with, and your visitors are not affected if it has no domain.

A service with a domain, a public port or database access from outside cannot be without internet. Remove that first.

"No internet" needs Docker 25.0.5 or later on the server. Another network with a way out gives the service one again. The page then says so.

## Check it

![The list of who can reach whom](images/networks-matrix.webp)

**Who can reach whom** is read from the settings. It says **No** only when that is applied and nothing is known that breaks it. Otherwise it says **May still reach** (they are to be apart, but the change has not reached the containers) or **Not certain**, with the reason.

The same answer for one app is on its own page, under **Who can reach this app**. **Test a connection** tries for real: it looks up the name and opens one connection from the first service. It does not prove that others are kept out, and it does not try UDP or a password.

## What this does not stop

Networks part containers from each other. They do not close other ways.

- **The server's own address.** A separated service still reaches the others through their domains, their public ports and a database that is open from outside.
- **The server itself** stays reachable from a service with no internet, with the ServerDock panel and every public app on it.
- **A neighbour with internet** can pass data on for a service that has none.
- **Builds** have internet, whatever the running app has.
- **The cloud provider's metadata address** is still reachable from apps that have internet.
- **A name that is gone** may be asked at the server's own DNS. A name such as `db.shop.internal` is not a public one, but your DNS server sees the question.
- **A change that is not applied yet** leaves the old reach, including in a scheduled job or a command that is still running.
- **Somebody who empties the firewall by hand** (`iptables -F`, `nft flush ruleset`) while Docker runs removes the separation. ServerDock cannot see that. Restart Docker to get the rules back.

## When ServerDock will not promise

The separation is done by Docker's firewall rules. ServerDock looks at this every time:

- If Docker's iptables rules are off, if `net.bridge.bridge-nf-call-iptables` is 0, or the server runs Docker 26.0.0 or 26.0.1, it says **Networks do not separate anything on this server** and refuses a new separation.
- If it cannot check (for example Docker was not installed as a systemd service, or its settings changed since it started), it says so and shows **Not certain**.

## Good to know

- A change that says **Not applied yet** has been saved but has not reached the containers. Choose **Apply now**, or deploy the service again. **Apply now** applies what is waiting on the whole server: when that includes services of other projects, the dialog names them first. After a restore of ServerDock, while an app runs outside it, the page says so: nothing is applied by itself until you deploy that app again or remove it.
- Moving an app to another server keeps its own networks. It leaves shared networks, and the move asks you about that first. It never joins a shared network of the same name over there.
- Moving an app into a project that exists puts it in that project's networks of the same names. The move names them first.
- If you restore ServerDock from a backup, the saved networks are applied again. A separation or "No internet" that you set after the backup is gone. While an app runs outside ServerDock, nothing is applied by itself. Look at the Networks pages first: once the last such app is deployed again or removed, also by a member, the networks of the backup apply to every project on that server.
- Before you go back to an older ServerDock version, choose **Open project** and allow internet everywhere. Older versions do not know these settings, and a new deploy there opens a separated app again.
- A server that runs an older agent shows the controls as off. Update the agent first. Until then ServerDock does not start a container there that is to be separated.
- If somebody removes one of these networks by hand, ServerDock makes it again at the next start of the app.
- A small address range set with `--project-pool` has little room for own networks: a quarter of it, and at most 64 ranges, stays free for new projects. ServerDock refuses a network that does not fit, before it saves it.
