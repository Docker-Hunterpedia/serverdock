# Install ServerDock beside Dokploy or Coolify

You can try ServerDock on a server where another panel, or your own proxy container, already holds ports 80 and 443. The other panel is not changed and keeps serving your sites.

Moving apps over is **not built yet**. For now this is a second panel on the same server, for new apps and for looking around.

## Before you start

- ServerDock needs 250 MB of free memory. Running two panels on a small server leaves little for your apps.
- Only containers may hold ports 80 and 443. A program installed on the server itself (nginx, Apache) is refused, as in a normal install.
- Port 8443 must be free. If your provider has a firewall, you may need to open it there, or use the SSH tunnel below.
- **On the Docker page, do not tick things of the other panel for clean-up.** It can offer its stopped containers and unused images, and a removal cannot be undone. ServerDock's daily clean-up never touches what ServerDock did not create.

## Install

On a terminal the installer asks before it installs beside the other panel. Without a terminal, add `--beside`:

```sh
curl -fsSL --proto '=https' https://serverdock.oday-bakkour.com/install.sh | sudo sh -s -- --beside
```

## Open the panel through an SSH tunnel

On your own computer:

```sh
ssh -L 8443:127.0.0.1:8443 you@your-server
```

Then open `https://localhost:8443/setup`. The browser warns about the certificate, which ServerDock made itself. Compare its fingerprint with the one the installer printed.

`https://your-server:8443` works too, but the other apps on this server share that address. Browsers share sign-in cookies between the ports of one address, so **do not open those apps at the server's address while you are signed in to ServerDock there**. Use their domain names, or use the tunnel.

## What works differently

| Thing | Beside another panel |
|---|---|
| A domain you add | It shows "Waits for ports 80 and 443". No certificate is asked for |
| Domains through a [Cloudflare tunnel](cloudflare-tunnel.md) | They work |
| A domain for the panel itself | Not possible yet |
| Deploys on a Git push | A Git host does not accept the panel's certificate. Start deploys by hand |
| Public app ports, backups, updates, alerts | As always |

![A domain that waits for ports 80 and 443](images/beside-another-panel-domain.webp)

![The webhook card says that Git hosts cannot reach the panel yet](images/beside-another-panel-webhook.webp)

## What is kept of the other panel

Looking at the other panel and reading its records are API calls for a signed-in administrator; there is no page yet. Reading Dokploy's records asks for your code again and sends an alert. Login passwords become hashes, and those and the scheduled commands are kept encrypted. They are forgotten when you say so, or after 30 days without use.

A state backup made after a read and before you forget still holds them, encrypted.

## Check it

```sh
sudo serverdock doctor
```

It says who holds ports 80 and 443 and which other containers publish ports.

## Remove it

[Uninstall ServerDock](../install.md#uninstall) as usual. The other panel was never changed.
