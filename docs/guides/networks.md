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

## Let two projects talk

1. Open **Docker**, then **Networks**, and choose **Add shared network**.
2. On a project's Networks page, choose **Change services** on the shared network and pick the services.

The services in it reach each other both ways, on every port. From another project, use the long name: `db.shop.internal` (service `db`, project `shop`).

A copy of a project, a new environment and a preview are never put in a shared network.

A database or app that another project can reach must run without the `NET_RAW` right. ServerDock refuses one that keeps it. Deploy it again with the standard settings, then add it.

## Cut a service off the internet

On the Networks page, under **Internet**, choose **No internet** for the service. It can still talk to the services it shares a network with, and your visitors are not affected if it has no domain.

A service with a domain, a public port or database access from outside cannot be without internet. Remove that first.

"No internet" needs Docker 25.0.5 or later on the server. It does not stop a service from reaching the services next to it, and another network with a way out gives it one again. The page then says so.

![The list of who can reach whom](images/networks-matrix.webp)

## Check it

**Who can reach whom** is read from the settings. **Test a connection** tries for real: it looks up the name and opens one connection from the first service. It does not prove that others are kept out, and it does not try UDP or a password.

## Good to know

- A change that says **Not applied yet** has been saved but has not reached the containers. Choose **Apply now**, or deploy the service again.
- Moving an app to another server keeps its own networks. It leaves shared networks, and the move asks you about that first.
- If you restore ServerDock from a backup, the saved networks are applied again. A separation or "No internet" that you set after the backup is gone.
- Before you go back to an older ServerDock version, choose **Open project** and allow internet everywhere. Older versions do not know these settings, and a new deploy there opens a separated app again.
- A server that runs an older agent shows the controls as off. Update the agent first.
