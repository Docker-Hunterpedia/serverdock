# Move an app to another server

A move makes a new app on the other server, stops the old one, copies its volumes (the folders where it keeps its data) and switches to the new one. The old app and its volumes are kept until you delete them, so that you can go back. You start it from the app's page; the page **Moves of apps**, reached from **Servers**, lists every move.

**You need:** to be an administrator, and a second server that is connected ([Add a server](add-a-server.md)). The app must be deployed, with no saved changes waiting.

**It takes** a few minutes to set up. How long the copy takes depends on the data.

A move is always planned first: the plan lists what goes along, what stays behind and what blocks it, before anything changes.

## Move it, step by step

### 1. Open the project

In the menu, press **Projects** (1), then the name on the card of your project (2), here **shop**. Then press your app.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/moving-apps-1-open.webp)

### 2. Find the card Another server

On the app's **General** tab, scroll down to the card **Another server** and press **Move to another server…**. The card shows only when there is another server.

![The card Another server with the button Move to another server highlighted.](images/moving-apps-2-card.webp)

### 3. Fill in where to

Leave **Move the app there** chosen. Choose the **Server** (1). Then:

- **New project name (optional):** the app gets a new project on that server. Leave it empty and ServerDock chooses a name.
- **Give up after (minutes of outage):** 1 to 360, 30 at the start. After that the app is started where it was.

Press **Show the plan** (2). Nothing changes yet.

![The card Where to. Highlighted: 1, the server web1; 2, Show the plan.](images/moving-apps-3-form.webp)

### 4. Read the plan

- **What goes along:** the new app's name, the variables and config files, the image, the volumes and their size, and the free disk on the new server.
- **Domains:** what happens to each one, see [below](#domains).
- **Stays behind:** for example the deploy history, logs and old backups.
- **Outage:** when the app is down.
- **Blocks the move:** appears when something stops it. Remove that, then press **Show the plan** again.

![The card Plan: this server to web1, with what goes along, what stays behind and the outage.](images/moving-apps-4-plan.webp)

### 5. Say yes

Tick each line under **Say yes to these** (1). Then press **Move the app…** (2). If the plan can keep the old project name for the new project, a tick box **Keep the name** appears above.

![The foot of the plan. Highlighted: 1, the tick box; 2, Move the app.](images/moving-apps-5-yes.webp)

### 6. Confirm by typing the name

Type the app's name as `project/app` (1), then press **Move** (2). If the plan changed in the meantime, nothing is moved and ServerDock shows the new plan.

![The window Move shop/worker to web1. Highlighted: 1, the name typed in; 2, Move.](images/moving-apps-6-confirm.webp)

### 7. Watch it

The page **Move of an app** says where it stands, for example **Moving: the app is down**. You can leave the page: the move goes on. To end it, press **Stop the move…**: nothing is switched, and an app that was stopped is started on the old server again once that server is connected.

![The page of the move while it runs, with the button Stop the move highlighted.](images/moving-apps-7-running.webp)

### 8. Check that it is moved

The page says **Moved**, and how long the app was down. The old server keeps its data, variables and files. The button below starts the way back, if you ever need it.

![The page of the finished move, with the button Show what going back would do highlighted.](images/moving-apps-8-moved.webp)

### 9. Find your moves later

In the menu, press **Servers** (1), then **Moves of apps** (2) under the heading. Each line there says what happened and why. Press a move to open it. Only the 50 newest are shown.

![The page Servers. Highlighted: 1, Servers in the menu; 2, Moves of apps.](images/moving-apps-9-list.webp)

## Go back

**Go back** deploys the old version again on its kept data and takes the domains back the same way, under the same rules.

1. Open the move and press **Show what going back would do**. The plan lists each name, what blocks it and what to know before. Then press **Go back…**.

   ![The card Go back with its plan and the button Go back highlighted.](images/moving-apps-10-back.webp)

2. Type the app's name (1) and press **Go back** (2).

   ![The window Give shop/worker back to this server. Highlighted: 1, the name; 2, Go back.](images/moving-apps-11-back-confirm.webp)

- If the projects cannot get their names back, the domains go back all the same.
- What was changed on the new server since the move stays there.
- A volume you removed by hand on the old server stops it. ServerDock does not put an empty one in its place.
- **Limit:** Go back needs the old server to be the same enrollment as when you moved. If that machine was enrolled again, also the same machine, Go back is refused: there is no way yet to confirm it anew. Its volumes stay on it.

## Copy instead of move

A copy leaves the original running and gets no domain.

1. In step 3, choose **Copy it there; this one keeps running** (1).
2. Under **Secret variables and files** (2), choose **Copy them too** or **Leave them out, and list their names**.
3. Press **Show the plan** (3), tick the lines, and press **Copy the app…**.

![The card Where to for a copy. Highlighted: 1, Copy it there; 2, the choice for secrets; 3, Show the plan.](images/moving-apps-12-copy.webp)

The copy runs beside the original. From its first start, its processes and workers can work the same queues and send the same mail and webhooks a second time. Its volumes are copied while the original runs, so files that change meanwhile may not fit together.

## Domains

The app's domains go with it. Before anything stops, the new server answers them with the maintenance page. After the switch the old server does the same until ServerDock sees that DNS (the record that says which server a name leads to) has changed. No domain is called moved before that.

| The name | What happens | Visitors wait |
|---|---|---|
| Certificate proved over DNS | ordered on the new server before the switch | until DNS has changed |
| Automatic certificate over HTTP | can only be ordered once the name points to the new server | until DNS has changed and the certificate is there |
| Certificate you uploaded, moving to the hub (this server) | the stored one is used | until DNS has changed |
| Certificate you uploaded, moving to a connected server | the move is refused (see below) | |
| Private name, or a certificate made on the server | the move is refused (see below) | |
| Name behind a tunnel | the new server needs a tunnel in the same Cloudflare account | until the record has changed |

A wildcard cannot be moved yet.

**Certificates that stay.** A key never leaves the server it was made on, and ServerDock signs nothing on a server before the app is there. So a move to another server is refused for:

- a **private name** ([internal CA](internal-ca.md)), and a name with a **certificate made on the server** from your own authority's request: remove the name, move the app, add it again and sign it there;
- a name with a **certificate you uploaded**, moving to a connected server: switch it to an automatic certificate first, or remove the name, move the app and add it again.

The exception is a server that still holds a usable certificate for the name, as the old server does when you go back: not ended, installed since that server was enrolled, and, from the internal CA, of the authority that signs now and not waiting for your confirmation after a restore. Its agent has to be current: otherwise the plan says to upgrade it.

**DNS check on a connected server.** It lets that server get certificates for every name below the checked one, and a server keeps a certificate even if the move fails. The plan lists the names of apps on other servers that this covers, and you tick that you accept it.

**DNS records.** ServerDock changes a record it made itself, after the new server answers the name. Enter the new server's public address first, on that server's page, in the card **Public address** (for this server also under **Settings › DNS**). A record you made yourself is never touched: change it after the switch, then press Check on the domain. The old server answers such a name until ServerDock sees the change, at most 48 hours; its page is taken down at the next look after that, at the latest with the daily run. A name behind Cloudflare whose record is yours keeps the full 48 hours, because nothing shows when it changed.

ServerDock looks at the records after the move, after a restart of its own server's apps, once a day, and when you check the domain. It has no timer of its own for this. The move's page lists the names that are still open under **Still open: DNS**.

While a record it made does not point at the new server, the old server keeps answering, and neither of the two apps can be deleted. The moved app cannot be deleted while it has the domains and the old one is kept.

## If something goes wrong

| What you see | What to do |
|---|---|
| **Blocks the move** in the plan | Each line says why. For example, a managed database cannot be moved; neither can an app of a Compose project, a preview or a stopped app. An app with a public port, a mounted folder of the server or a static site cannot move to a connected server. |
| **Not moved** | The app was not switched. If it was stopped, ServerDock starts it on the old server again once that server is connected. |
| **A move of this app is not over** | Press **Follow it** and wait, or stop it. |
| **There is no other server to move or copy to** | [Add a server](add-a-server.md) first. |
