# Your first deploy

This guide takes a fresh server to a running app on HTTPS. It covers what ServerDock can do today: deploying a container image. Git builds (M5) and Compose (M6) get their own sections when they ship.

> [!note] Early release
> ServerDock v0.3.0 is an early release. Use it for apps whose data is disposable or backed up elsewhere.

## What you need

| Item | Why |
|---|---|
| A Linux VPS with 1 GB RAM or more (Ubuntu 24.04 or Debian 12 tested) | ServerDock idles at about 85 MB beside your apps |
| Docker Engine 25 or newer | The installer offers to install it from Docker's repository |
| Ports 80 and 443 open | HTTPS certificates and your apps |
| A domain name (optional, recommended) | Automatic HTTPS, passkeys and a panel without certificate warnings |

## 1. Install

On the server, as a user who can use sudo:

```sh
curl -fsSL --proto '=https' https://serverdock.oday-bakkour.com/install.sh | sudo sh
```

Requirements, what the command does and what to do when it refuses are on [the install page](https://serverdock.oday-bakkour.com/install/). To check the release yourself before running anything, follow [Verify first](../install.md#verify-first-recommended).

The installer ends with the panel address (`https://<your server>/setup`), the panel's **certificate fingerprint**, and where the **setup token** is (`/var/lib/serverdock/setup-token`, valid for one hour).

## 2. First sign-in

1. Open `https://<your server>/setup`. The browser warns about a self-signed certificate.
2. Open the certificate details and **compare the SHA-256 fingerprint with the one the installer printed**. If they differ, stop: someone is between you and the server.
3. Paste the setup token (`sudo cat /var/lib/serverdock/setup-token`), choose a user name and a password (12 characters or more).
4. Scan the QR code with an authenticator app and enter a code.
5. **Save the ten recovery codes** somewhere private. Each signs you in once if you lose your phone.

Safer still: reach the panel through an SSH tunnel (`ssh -L 8443:localhost:443 you@server`, then `https://localhost:8443/setup`).

## 3. Give the panel a domain (recommended)

1. Point a DNS `A` (and `AAAA`, if you have IPv6) record such as `panel.example.com` at the server.
2. In **Settings › Panel address**, enter the name and press **Check DNS**, then **Save panel domain**.

   ![The Panel domain card in Settings, showing panel.example.com with HTTPS marked Secure and buttons to change or clear the domain.](images/first-deploy-panel-address.webp)

3. When the state says **Secure**, open `https://panel.example.com`. The IP address now redirects there.
4. Do the steps in the **Make your sign-in safe again** checklist in Settings › Security: your first sign-in happened over a self-signed connection.
5. Add a **passkey** in Settings › Security › Passkeys. On the panel domain you can then sign in with your device's screen lock or a password manager such as Bitwarden, and a phishing page on another name cannot use it.

## 4. Deploy an app

1. Go to **Services › New service** and pick **Docker image**.
2. Enter a project and a name (for example `web` / `hello`), and an image such as `ghcr.io/owner/app:1.2.3`. A private registry needs its credentials in **Settings › Registries** first.
3. Set **Port your app listens on**, and a domain if you have one (step 5). The public port, the health check and its path are under **Advanced**; the defaults suit most apps.

   ![The new service form for a Docker image, with fields for project, name, server, image, port and domain.](images/first-deploy-new-service.webp)

4. If the app needs settings, open **Environment variables** in the form (or the service's **Environment** tab later) and add them; mark secrets as secret (they are stored encrypted, never shown in logs, and revealed only to a signed-in person, one at a time).
5. Deploy. The deploy page shows each stage live: pull, start, health check, switch. If the health check fails, the old version keeps serving and the deploy says why.

## 5. Put it on HTTPS

1. Point a DNS record such as `app.example.com` at the server.
2. On the service, open **Domains › Add domain**, enter the name, press **Check DNS**, then **Add**.

   ![The Add domain form, with the domain name, the choice between an automatic certificate and your own, and the Check DNS and Add domain buttons.](images/first-deploy-add-domain.webp)

3. The domain shows **Setting up**, then **Secure** once Let's Encrypt has issued the certificate. Problems come with the cause and the next step (DNS, a closed port, a rate limit).

Your app is live at `https://app.example.com`.

With a Cloudflare zone, ServerDock can make the record for you, and get wildcard certificates: [DNS with Cloudflare](dns-cloudflare.md). A server with no public IP can use a [Cloudflare Tunnel](cloudflare-tunnel.md).

For a name only your own network knows, such as `wiki.corp.internal`, no public authority issues a certificate: see [the internal CA](internal-ca.md).

### Visitor addresses and IPv6

Visitors can reach your sites over IPv6: ServerDock's proxy listens on IPv4 and IPv6, so add an `AAAA` record if your server has an IPv6 address. **The containers themselves are IPv4 only**; IPv6 for container networks is not built yet. Your app gets the visitor's address, IPv6 included, in `X-Forwarded-For`.

Behind a proxy, that header holds:

| The visitor comes | The app gets |
|---|---|
| directly | the visitor's address |
| through Cloudflare, on a domain marked as proxied | the address Cloudflare names |
| through the server's own Cloudflare tunnel | the address Cloudflare names |
| through your own proxy, named under **The way in** on the app's **Domains > Protection** page | the address your proxy names |
| through Cloudflare on a domain that is not marked | Cloudflare's address |

An address that Cloudflare names is a claim: anyone with a Cloudflare account can send any address. Do not grant rights because of it. Cloudflare's own headers, such as `CF-Connecting-IP`, are removed from direct connections from public addresses. If you switched on "Remove visitor IP headers" at Cloudflare, ServerDock cannot tell visitors apart.

## 6. Back up

1. In **Settings › Backups**, set a **backup passphrase**. ServerDock then backs up its own state (the database, keys and settings) every day, encrypted with it. Keep the passphrase somewhere safe: without it a backup cannot be opened.
2. In **Settings › Backups**, add an **S3 target** (any S3-compatible bucket). Database backups and copies of the state backups go there.
3. On each database, set a backup schedule.

Restoring is in [State backups and restore](../install.md#state-backups-and-restore).

## How Compose files are applied

ServerDock does not run `docker compose`. It reads the Compose file with its own reader and makes each Compose service an ordinary ServerDock service in one project, with its own deploys, containers and routes. The containers are named `sd-<project>-<service>-d<deploy id>-a<try>`.

- `docker compose -p <project> ps` finds nothing, because Docker Compose never created these containers.
- Running `docker compose up` by hand would start a second copy of every service that ServerDock does not manage.
- To see everything a project runs, use `docker ps --filter 'name=^sd-<project>-'` (on the service's General tab, Runtime › Commands for the server has it ready to copy).

### Applying a file again

A second apply of a stack first compares. **Check the file** lists, for every service, each setting where the app and the file differ, and what becomes of it:

- **The file's value is used** when only the file changed it since it was last applied.
- **It stays as it is** when you changed it on the service page and the file still says what it said before.
- **You choose** when both changed it, or when ServerDock does not know what the file said before. Nothing is applied until every such question has an answer.

A variable the file uses and you do not give is listed. The app keeps its own value unless you choose to leave it empty. Secret values are never shown. A file never deletes a service, a volume or data.

### Put your folder's data into the new volume

A Compose file that mounts a folder of your project (`./data:/data`) gets a new volume here. ServerDock reads nothing from your folder, so the volume starts with what the image has at that path. To copy your data in, deploy the stack, then run these on the server, in the folder that holds your Compose file. The example is the service `web` of the project `shop`.

1. Find the container: `sudo docker ps --filter 'name=^sd-shop-web-' --format '{{.Names}}'`
2. Stop it, so that nothing writes while you copy: `sudo docker stop <name>`. The app is down from here.
3. Copy the folder's content to the path the volume is mounted at: `sudo docker cp -a ./data/. <name>:/data`
4. Start it again with **Restart** on the service page.

- Files with the same name are replaced. Others that the app wrote on its first start stay.
- The files keep the owner numbers they have on the server. An app that runs as another user may not be able to write them.
- Do not copy the files of a database that is still running somewhere else: stop it first, or use its own dump and restore.

What a file may hold is on [the support page](../compose-support.md). The rules are in [ADR 0014](../decisions/0014-compose.md) and [ADR 0041](../decisions/0041-compose-what-wins.md).

## Next steps

- **Roll back:** every deploy is a snapshot; **Roll back to #N** runs an earlier one again.
- **API and AI clients:** create a token in Settings › Security › API tokens. Scripts use the [REST API](../api/openapi.json); AI clients use the [MCP endpoint](mcp.md): they read, and ask a person to approve a change.
- **Look inside:** a [terminal in an app's container](terminal.md), a [shell on the server](server-shell.md), and the [data explorer](databases.md#looking-at-the-data) for a database.
- **More than one server or app:** [add a server](add-a-server.md), [move an app](moving-apps.md), [build elsewhere](builds-elsewhere.md), [previews of pull requests](previews.md), [take over apps that already run](adopting.md).
- **On your phone:** [alerts as notifications](phone-app.md).
- **Updating the server:** [Safely update the server](safe-server-updates.md) (apt, Docker and restarts).
- **Updating ServerDock:** Settings › Updates › **Update now**. `sudo serverdock update` on the server shows the update state.
- **Restoring ServerDock itself:** state backups are copied to your S3 target; see [Restore ServerDock](restore-from-s3.md).
- **Lost access:** [get back in](lost-login.md) with a recovery code, or reset one login on the server.

Something unclear or wrong in this guide? Open an issue on GitHub.
