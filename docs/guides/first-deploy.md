# Your first deploy

This guide takes a fresh server to a running app on HTTPS. It covers what ServerDock can do today: deploying a container image. Git builds (M5) and Compose (M6) get their own sections when they ship.

> [!note] Pre-release
> ServerDock is in Phase 1. Use it for apps whose data is disposable or backed up elsewhere until app-data backups (M6) ship.

## What you need

| Item | Why |
|---|---|
| A Linux VPS with 1 GB RAM or more (Ubuntu 24.04 or Debian 12 tested) | ServerDock idles at about 55 MB beside your apps |
| Docker Engine 25 or newer | The installer offers to install it from Docker's repository |
| Ports 80 and 443 open | HTTPS certificates and your apps |
| A domain name (optional, recommended) | Automatic HTTPS, passkeys and a panel without certificate warnings |

## 1. Install

Read the script first if you like (it is short, and it checks a signed manifest before it runs anything):

```sh
curl --proto '=https' --tlsv1.2 -fsSL https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh -o install.sh
less install.sh
sudo sh install.sh
```

The installer runs pre-flight checks, installs a hardened systemd service and prints:

- the panel address, `https://<server IP>`;
- the **certificate fingerprint** of the panel;
- where the **setup token** is (`/var/lib/serverdock/data/setup-token`, valid for one hour).

## 2. First sign-in

1. Open `https://<server IP>`. The browser warns about a self-signed certificate.
2. Open the certificate details and **compare the SHA-256 fingerprint with the one the installer printed**. If they differ, stop: someone is between you and the server.
3. Paste the setup token, choose a user name and a password (12 characters or more).
4. Scan the QR code with an authenticator app and enter a code.
5. **Save the ten recovery codes** somewhere private. Each signs you in once if you lose your phone.

Safer still: reach the panel through an SSH tunnel (`ssh -L 8443:localhost:443 you@server`, then `https://localhost:8443`).

## 3. Give the panel a domain (recommended)

1. Point a DNS `A` (and `AAAA`, if you have IPv6) record such as `panel.example.com` at the server.
2. In **Settings › Panel address**, enter the name and press **Check DNS**, then **Save panel domain**.
3. When the state says **Secure**, open `https://panel.example.com`. The IP address now redirects there.
4. Do the steps in the **Make your sign-in safe again** checklist in Settings › Security: your first sign-in happened over a self-signed connection.
5. Add a **passkey** in Settings › Security › Passkeys. On the panel domain you can then sign in with your device's screen lock, and a phishing page on another name cannot use it.

## 4. Deploy an app

1. Go to **Services › New service**.
2. Enter a project and a name (for example `web` / `hello`), and an image such as `ghcr.io/owner/app:1.2.3`. A private registry needs its credentials in **Settings › Registries** first.
3. Set **Port your app listens on**, and a **Health check path** if the app has one. You can also give it a domain here (step 5).
4. If the app needs settings, open the service's **Environment** page and add variables; mark secrets as secret (they are stored encrypted, never shown in logs, and revealed only with a fresh code).
5. Deploy. The deploy page shows each stage live: pull, start, health check, switch. If the health check fails, the old version keeps serving and the deploy says why.

## 5. Put it on HTTPS

1. Point a DNS record such as `app.example.com` at the server.
2. On the service, open **Domains › Add domain**, enter the name, press **Check DNS**, then **Add**.
3. The domain shows **Setting up**, then **Secure** once Let's Encrypt has issued the certificate. Problems come with the cause and the next step (DNS, a closed port, a rate limit).

Your app is live at `https://app.example.com`.

## How Compose files are applied

ServerDock does not run `docker compose`. It reads the Compose file with its own reader and makes each Compose service an ordinary ServerDock service in one project, with its own deploys, containers and routes. The containers are named `sd-<project>-<service>-d<deploy id>-a<try>`.

- `docker compose -p <project> ps` finds nothing, because Docker Compose never created these containers.
- Running `docker compose up` by hand would start a second copy of every service that ServerDock does not manage.
- To see everything a project runs, use `docker ps --filter 'name=^sd-<project>-'` (the service page's Runtime card has it ready to copy).

The rules the reader enforces are in [ADR 0014](../decisions/0014-compose.md).

## Next steps

- **Roll back:** every deploy is a snapshot; **Roll back to #N** runs an earlier one again.
- **API and AI clients:** create a token in Settings › Security › API tokens. Scripts use the [REST API](../api/openapi.json); AI clients use the read-only [MCP endpoint](mcp.md).
- **Updating the server:** [Safely update the server](safe-server-updates.md) (apt, Docker and restarts).
- **Updating ServerDock:** `sudo serverdock upgrade`.
- **Restoring ServerDock itself:** state backups are copied to your S3 target; see [Restore from S3](restore-from-s3.md).
- **Lost access:** `sudo serverdock admin reset` on the server, with the service stopped.

Something unclear or wrong in this guide? Open an issue on GitHub.
