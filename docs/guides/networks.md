# Control which services reach each other

Every service of a project reaches every other by name. You do not have to set anything up. This guide is for when you want less than that, or want two projects to talk. It is all on the project's **Networks** tab.

**You need:** an administrator to change networks (a member can see them and test), Docker 25.0.5 or later for "No internet", and an up-to-date agent on a connected server.

**It takes** about 5 minutes. Changes apply at once, without a restart.

## What you start with

- **Website access.** Every app with a domain is reachable by the proxy.
- **Project network.** Services of one project find each other by name, such as `http://api:8080`.

## Keep the website away from the database, step by step

### 1. Open your project

In the menu, press **Projects** (1), then the card of your project (2), here **shop**.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/networks-1-open.webp)

### 2. Open the Networks tab

Press **Networks**.

![The project shop with the tab Networks highlighted.](images/networks-2-tab.webp)

### 3. Choose Protect the database

Under **Your networks**, press **Protect the database**.

![The two presets, Open project and Protect the database. Highlighted: Protect the database.](images/networks-3-preset.webp)

### 4. Read and confirm

Read the list of who stops reaching whom. Then press **Protect the database**. Nothing changes until you do.

![The question Protect the database of shop, with who stops reaching whom and the button Protect the database highlighted.](images/networks-4-confirm.webp)

### 5. Check the result

The preset says **In use** (1). ServerDock made two networks: `database` (2) holds the data and the services that use it, and `app` holds every service that is not data. It applies at once, without a restart. Open connections between services that are now apart are closed.

![The Networks tab after the change. Highlighted: 1, Protect the database, now in use; 2, the network database.](images/networks-5-applied.webp)

A website whose variables point at the database keeps reaching it: it is one of the services that use the data.

To undo all of it, press **Open project**. This removes every network of your own in the project.

## Make a network of your own

1. Press **Add network**.

   ![The top of the Networks tab with the button Add network highlighted.](images/networks-6-add.webp)

2. Write a **Name** (1): lowercase letters, digits and `-`, starting with a letter. Tick the services, then press **Save network** (2) and confirm the question if one appears.

   ![The window Add network. Highlighted: 1, Name; 2, Save network.](images/networks-7-form.webp)

A service with a network of its own reaches only the services it shares a network with. A service in no network stays on the project network. To change or remove a network, press **…** on its box, then **Change services** or **Remove**.

## Let two projects talk

### 1. Add a shared network

In the menu, press **Docker** (1), open the **Networks** tab, and press **Add shared network** (2).

![The page Docker, tab Networks. Highlighted: 1, Docker in the menu; 2, Add shared network.](images/networks-8-shared.webp)

### 2. Give it a name

Write a **Name** (1) and press **Add network** (2). The page says **Added. Put services in it on a project’s Networks page.** The network is empty until you put services in it.

![The window Add a shared network. Highlighted: 1, Name; 2, Add network.](images/networks-9-shared-form.webp)

### 3. Put services in it

Go to a project's **Networks** tab. On the box of the shared network, press **Change services**.

![The box of the shared network reports with the button Change services highlighted.](images/networks-10-change.webp)

### 4. Tick the services

The list holds the services of this project and of the other projects on the same server. Tick them, here **blog/site** (1), and press **Save network** (2), then confirm what changes.

![The window Change reports. Highlighted: 1, the box blog/site; 2, Save network.](images/networks-11-members.webp)

### 5. Use the long name

The services in it reach each other both ways, on every port. From another project, use the long name, such as `db.shop.internal` (service `db`, project `shop`). Press **Copy** to copy it.

![The box of the shared network with the long name db.shop.internal and the button Copy highlighted.](images/networks-12-name.webp)

A [shared variable](project-page.md) that names `db` works only for a service that can reach `db`. From another project it needs the long name and a shared network.

A copy of a project, a new environment and a preview are never put in a shared network.

A database or app that another project can reach must run without the `NET_RAW` right. ServerDock refuses one that keeps it. Deploy it again with the standard settings, then add it.

## Cut a service off the internet

1. In the card **Internet**, press **Cut off internet** beside the service.

   ![The card Internet with the button Cut off internet for worker highlighted.](images/networks-13-internet.webp)

2. Read the question and press **Cut off internet**.

   ![The question Cut worker of shop off the internet, with the button Cut off internet highlighted.](images/networks-14-cut.webp)

The service can still talk to the services it shares a network with, and your visitors are not affected if it has no domain. Press **Allow internet** to undo it.

A service with a domain, a public port or database access from outside cannot be without internet. Remove that first.

"No internet" needs Docker 25.0.5 or later on the server. Another network with a way out gives the service one again. The page then says so.

## Check it

### Who can reach whom

The table is read from the settings. Read a row from the left: can this service reach the one in the column?

![The table Who can reach whom, highlighted.](images/networks-15-matrix.webp)

It says **No** only when that is applied and nothing is known that breaks it. Otherwise it says **May still reach** (they are to be apart, but the change has not reached the containers) or **Not certain**, with the reason.

### Test a connection

Choose **From** (1) and **To** (2) and press **Test** (3). ServerDock looks up the name and opens one connection. It does not prove that others are kept out, and it does not try UDP or a password.

![The card Test a connection. Highlighted: 1, From; 2, To; 3, Test.](images/networks-16-test.webp)

### On the app's page

The same answer for one app is on its own page, under **Who can reach this app**.

![The card Who can reach this app with the line Services in shop highlighted.](images/networks-17-app.webp)

## A change that is not applied yet

The page says **Not applied yet** and keeps the old reach. Press **Apply now**, or deploy the service again. **Apply now** applies what is waiting on the whole server: when that includes services of other projects, the question names them first.

![The Networks tab with a warning that a change is not applied yet, and the button Apply now highlighted.](images/networks-18-apply.webp)

After a restore of ServerDock, while an app runs outside it, the page says so: nothing is applied by itself until you deploy that app again or remove it.

## If something goes wrong

| What you see | What to do |
|---|---|
| **Networks do not separate anything on this server** | See [when ServerDock will not promise](#when-serverdock-will-not-promise). |
| **Not certain** | Read the reason under the table. |
| The controls are off | The server runs an older agent. Update it first. |
| **Cannot be cut off: reachable from outside at …** | Remove the domain or close the public port first. |
| The test says nothing answers on that port | Check that the app listens on that port. |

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

- Moving an app to another server keeps its own networks. It leaves shared networks, and the move asks you about that first. It never joins a shared network of the same name over there.
- Moving an app into a project that exists puts it in that project's networks of the same names. The move names them first.
- If you restore ServerDock from a backup, the saved networks are applied again. A separation or "No internet" that you set after the backup is gone. While an app runs outside ServerDock, nothing is applied by itself. Look at the Networks pages first: once the last such app is deployed again or removed, also by a member, the networks of the backup apply to every project on that server.
- Before you go back to an older ServerDock version, press **Open project** and allow internet everywhere. Older versions do not know these settings, and a new deploy there opens a separated app again.
- A server that runs an older agent shows the controls as off. Update the agent first. Until then ServerDock does not start a container there that is to be separated.
- If somebody removes one of these networks by hand, ServerDock makes it again at the next start of the app.
- A small address range set with `--project-pool` has little room for own networks: a quarter of it, and at most 64 ranges, stays free for new projects. ServerDock refuses a network that does not fit, before it saves it.
