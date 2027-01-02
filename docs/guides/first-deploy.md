# Your first deploy

This guide takes a fresh server to a running app on HTTPS: a web address with a lock in the browser. You install ServerDock, sign in, deploy a container image and set up backups. A container image is a packaged app that Docker can run. In the dashboard you work under **Projects** and **Settings**.

> **Early release.** ServerDock v0.3.0 is an early release. Use it for apps whose data is disposable or backed up elsewhere.

> **Try it first.** The [live demo](https://serverdock-demo.oday-bakkour.com/) is the dashboard with sample data. It runs in your browser, needs no sign-in and installs nothing.

Git builds and Compose have their own pages: [deploy on a push](git-providers.md) and [how Compose files are applied](#how-compose-files-are-applied).

## You need

| Item | Why |
|---|---|
| A Linux VPS (a rented server) with 1 GB RAM or more (Ubuntu 24.04 or Debian 12 tested) | ServerDock idles at about 85 MB beside your apps |
| Docker Engine 25 or newer | The installer offers to install it from Docker's repository |
| Ports 80 and 443 open | HTTPS certificates and your apps |
| A terminal with SSH access, as a user who can use sudo | To run the installer |
| An authenticator app on your phone, or a password manager that makes 6-digit codes | For signing in |
| A domain name (optional, recommended) | Automatic HTTPS, passkeys and a panel without certificate warnings |

**It takes** about 20 minutes, plus the time your DNS provider needs to publish a new record.

## Install and sign in

### 1. Run the installer

Connect to the server with SSH and run:

```sh
curl -fsSL --proto '=https' https://serverdock.oday-bakkour.com/install.sh | sudo sh
```

Requirements, what the command does and what to do when it refuses are on [the install page](https://serverdock.oday-bakkour.com/install/). To check the release yourself before running anything, follow [Verify first](../install.md#verify-first-recommended).

The installer ends with three things. Keep the window open, you need them now:

- the panel address (`https://<your server>/setup`),
- the panel's **certificate fingerprint**, a long line of letters and digits that identifies your server,
- where the **setup token** is (`/var/lib/serverdock/setup-token`, valid for one hour).

### 2. Open the setup page and check the certificate

1. Open `https://<your server>/setup` in your browser. The browser warns about a self-signed certificate.
2. Open the certificate details and **compare the SHA-256 fingerprint with the one the installer printed**. If they differ, stop: someone is between you and the server.
3. Continue past the warning.

Safer still: reach the panel through an SSH tunnel. Run `ssh -L 8443:localhost:443 you@server` on your computer, then open `https://localhost:8443/setup`.

### 3. Give the setup token

On the server, read the token:

```sh
sudo cat /var/lib/serverdock/setup-token
```

Paste the whole line into **Setup token** (1). It starts with `sd_setup_`. Press **Continue** (2). If the token is too old, restart ServerDock to get a new one.

![Step 1 of 6 of the setup. Highlighted: 1, the field Setup token; 2, Continue.](images/first-deploy-1-token.webp)

### 4. Choose your user name and password

Type a **Username** (1) and a **Password** (2), then press **Continue** (3). The password has at least 12 characters and differs from the user name. Nothing is saved until the next step.

![Step 2 of 6. Highlighted: 1, Username; 2, Password; 3, Continue.](images/first-deploy-2-account.webp)

### 5. Add your authenticator app

Open the authenticator app on your phone, add an account and scan the QR code. If you cannot scan, type the key below the code into the app. Then type the 6-digit code the app shows (1) and press **Create account** (2).

![Step 3 of 6, with a QR code and a key. Highlighted: 1, Code from your authenticator; 2, Create account.](images/first-deploy-3-authenticator.webp)

### 6. Save your recovery codes

Press **Download as text** and keep the file somewhere private. Each of the ten codes signs you in once if you lose your phone. They are shown only now. Then tick **I have saved these codes** (1) and press **Continue** (2).

![Step 4 of 6, ten example recovery codes. Highlighted: 1, the tick I have saved these codes; 2, Continue.](images/first-deploy-4-codes.webp)

## Give the panel a domain (recommended)

With a domain the browser stops warning and you can sign in with a passkey. Without one, skip this part and go to [Deploy an app](#deploy-an-app).

### 7. Create the DNS record

At the company where you manage your domain, make an `A` record for a name such as `panel.example.com` that holds your server's IPv4 address. If the server has IPv6, add an `AAAA` record too. Use a name that no app uses.

### 8. Enter the name during setup

The setup asks for it in step 5 of 6. Type the name in **Panel domain** (1), press **Check DNS** (2) to see that the name points at your server, then **Save and continue** (3). ServerDock may ask for a 6-digit code. The certificate arrives a little later; the IP address keeps working until then.

![Step 5 of 6. Highlighted: 1, Panel domain; 2, Check DNS; 3, Save and continue.](images/first-deploy-5-address.webp)

The last page lists what was set up. Press **Go to your projects**. It opens **Home**, the first page of the dashboard.

### 9. Or set it later in Settings

If you pressed **Skip for now**, press the heading **Settings** (1) in the menu, then the card **Panel address** (2).

![The Settings page. Highlighted: 1, the heading Settings in the menu; 2, the card Panel address.](images/first-deploy-6-settings.webp)

Type the name in **Panel domain** (1), press **Check DNS** (2), then **Save panel domain** (3).

![The card Panel domain. Highlighted: 1, the field Panel domain; 2, Check DNS; 3, Save panel domain.](images/first-deploy-7-panel-domain.webp)

### 10. Wait for Secure and sign in on the new name

The card first says **Setting up**. When **HTTPS** says **Secure**, open `https://panel.example.com` and sign in again. From then on the IP address sends you to the name, and signing in on it is switched off, except over an SSH tunnel.

![The card Panel domain with the domain panel.example.com. Highlighted: HTTPS, Secure.](images/first-deploy-8-secure.webp)

### 11. Make your sign-in safe again

Your first sign-in went over a self-signed connection. Open **Settings**, then **Security**, on the new name, and do the four steps in **Make your sign-in safe again**.

![The card Make your sign-in safe again with its four steps highlighted.](images/first-deploy-9-checklist.webp)

### 12. Add a passkey

A passkey signs you in with your device's screen lock or a password manager such as Bitwarden, and a phishing page on another name cannot use it. It works only on the panel domain. In **Security**, open **Passkeys** and press **Add a passkey…**.

![The Passkeys tab of Security. Highlighted: Add a passkey.](images/first-deploy-10-passkey.webp)

## Deploy an app

A **project** is a group of services that belong together. A **service** is one app or database.

> **A private image.** If your image is in a private registry, first add its sign-in under **All settings**, **Registries**, **Add registry**.

### 13. Create a project

Press **Projects** (1) in the menu, then **Create project** (2).

![The page Your projects. Highlighted: 1, Projects in the menu; 2, Create project.](images/first-deploy-11-projects.webp)

Type a name such as `hello` (1) and press **Create project** (2). The project is saved with its first service, which you add next.

![The window Create project. Highlighted: 1, Project name; 2, Create project.](images/first-deploy-12-project-name.webp)

### 14. Choose Docker image

Press **Docker image**.

![The new project hello with the question What do you want to add first. Highlighted: Docker image.](images/first-deploy-13-choose.webp)

### 15. Fill in the form

- **Name** (1): what to call the service, such as `web`.
- **Image** (2): the image with its tag, such as `ghcr.io/owner/app:1.2.3`.
- **Port your app listens on** (3): the port inside the container, such as `8080`. Leave it empty for a worker with no web traffic.
- **Domain (optional)**: the address of the app, if you have one. See step 18.

![The form Image and name, filled with example values. Highlighted: 1, Name; 2, Image; 3, Port your app listens on.](images/first-deploy-14-form.webp)

### 16. Add settings if the app needs them, then create

Open **Environment variables (optional)** and write one `NAME=value` per line. Press the lock beside a line (1) to mark it as a secret. Secrets are stored encrypted, never shown in logs, and revealed only to a signed-in person, one at a time. You can also add variables later on the service's **Environment** tab.

The public port, the health check and its path are under **Advanced**. The defaults suit most apps. Then press **Create and deploy** (2).

![The lower part of the form. Highlighted: 1, the lock beside API_KEY; 2, Create and deploy.](images/first-deploy-15-create-and-deploy.webp)

### 17. Watch the deploy

The deploy page shows each stage live: it pulls the image, starts the new version, runs the health check and switches the traffic. If the health check fails, the old version keeps serving and the deploy says why. The app is ready when the result says **Live**.

![A deploy page: the result is Live and the stages are done.](images/first-deploy-16-stages.webp)

## Put it on HTTPS

Skip this if you gave the domain in step 15 and it says **Secure**.

### 18. Point a domain at the server

At your DNS provider, make an `A` record such as `app.example.com` with your server's IPv4 address, and an `AAAA` record if it has IPv6.

### 19. Open the Domains page of the service

Open the service from its project. Press its **Domains** tab (1), then **Add domain** (2).

![A service's Domains page. Highlighted: 1, Domains; 2, Add domain.](images/first-deploy-17-domains-tab.webp)

### 20. Add the domain

Type it in **Domain name** (1), press **Check DNS** (2), then **Add domain** (3). Keep **Automatic (Let's Encrypt)**; it needs ports 80 and 443 open.

![The form Add domain. Highlighted: 1, Domain name; 2, Check DNS; 3, Add domain.](images/first-deploy-18-add-domain.webp)

### 21. Wait for Secure

The domain shows **Setting up**, then **Secure** once Let's Encrypt has issued the certificate. Problems come with the cause and the next step (DNS, a closed port, a rate limit). Your app is now live at `https://app.example.com`.

![The list of domains. Highlighted: Secure for the first domain.](images/first-deploy-19-secure.webp)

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

## Back up

ServerDock can back up its own state (the database, keys and settings) every day, encrypted with a passphrase. Your apps' own data is not in that archive.

### 22. Set the backup passphrase

Open **Settings**, then **Backups**, and press **Set a passphrase…**.

![The page Backups: the passphrase is not set. Highlighted: Set a passphrase.](images/first-deploy-20-passphrase.webp)

Type the passphrase (1), type it again (2) and press **Set passphrase…** (3). At least 12 characters; several unrelated words work well. **Keep it somewhere safe: without it a backup cannot be opened.**

![The window Set a backup passphrase. Highlighted: 1, Backup passphrase; 2, Repeat the passphrase; 3, Set passphrase.](images/first-deploy-21-passphrase-window.webp)

### 23. Add a place off this server

Press the **Storage** tab, then **Add a target**, and fill in an S3 bucket (any S3-compatible storage). Database backups go there. For copies of the state backups, press **Copy state archives here** on the target, then turn off-site copies on under **Overview**. Off-site copies wait until the passphrase is strong enough.

![The Storage tab with one S3 target. Highlighted: Add a target.](images/first-deploy-22-storage.webp)

### 24. Give each database a schedule

Press **Databases** in the menu and open a database. Under **Backup schedule**, choose **When to back up** (1) and press **Save schedule** (2).

![The card Backup schedule. Highlighted: 1, When to back up; 2, Save schedule.](images/first-deploy-23-schedule.webp)

Restoring is in [State backups and restore](../install.md#state-backups-and-restore).

## If something goes wrong

| What you see | What to do |
|---|---|
| The browser warns about the certificate on the setup page | That is expected before a domain is set. Compare the fingerprint first (step 2). |
| The setup token is refused or too old | Restart ServerDock to get a new one, then read the file again. |
| **That code is wrong** | Wait for the next code. Check that your phone's clock is right. |
| The deploy fails at the health check | The old version keeps serving. Read [why a deploy failed](why-a-deploy-failed.md). |
| A domain stays **Setting up** or says **Needs action** | Read the message on the domain. Check the DNS record and that ports 80 and 443 are open. |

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
- **API and AI clients:** create a token in Settings › API tokens. Scripts use the [REST API](../api/openapi.json); AI clients use the [MCP endpoint](mcp.md): they read, and ask a person to approve a change.
- **Look inside:** a [terminal in an app's container](terminal.md), a [shell on the server](server-shell.md), and the [data explorer](databases.md#looking-at-the-data) for a database.
- **More than one server or app:** [add a server](add-a-server.md), [move an app](moving-apps.md), [build elsewhere](builds-elsewhere.md), [previews of pull requests](previews.md), [take over apps that already run](adopting.md).
- **On your phone:** [alerts as notifications](phone-app.md).
- **Updating the server:** [Safely update the server](safe-server-updates.md) (apt, Docker and restarts).
- **Updating ServerDock:** Settings › Updates › **Update now**. `sudo serverdock update` on the server shows the update state.
- **Restoring ServerDock itself:** state backups are copied to your S3 target; see [Restore ServerDock](restore-from-s3.md).
- **Lost access:** [get back in](lost-login.md) with a recovery code, or reset one login on the server.

Something unclear or wrong in this guide? Open an issue on GitHub.
