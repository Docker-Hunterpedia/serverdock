# Templates

A template installs an app from a catalog that is inside ServerDock, with its database if it needs one. Nothing is fetched from another catalog: the files are in [`templates/`](../../templates), under the MIT licence, and a template can do nothing a pasted Compose file cannot. You find it under **Templates** in the menu.

**You need:** to be an administrator, and enough memory for the app: WordPress with its MySQL used about 520 MB in our test, half of a 1 GB server. Plan the memory before you choose. Some apps need a domain.

**It takes** about 5 minutes.

## Two kinds

- **ServerDock templates.** Written by us from each app's documentation. CI installs, checks and updates each with its real images. Their cards say **Tested**.
- **Community templates.** Imported from the [Dokploy templates](https://github.com/Dokploy/templates) (MIT, see `NOTICE`; [ADR 0051](../decisions/0051-community-templates.md)). ServerDock does not test them. Their images are not pinned, many use `latest`, and nobody has checked their first accounts or default passwords. Each starts behind a site login and takes no domain or port until you press **The account is claimed**. An app that signs in with the `Authorization` request header cannot be used while the site login is there. The import adds a health check to a database that has none, so that the app waits for it.

What follows about digests, tested updates and the first account is about ServerDock templates.

## Install, step by step

The pictures install Uptime Kuma, which checks that your sites answer.

### 1. Open Templates

In the menu, press **Templates** (1). The search box (2) and the categories under it narrow the list.

![The template catalog. Highlighted: 1, Templates in the menu; 2, the search box.](images/templates-1-menu.webp)

### 2. Find the app

Type a part of its name (1) and press its card (2).

![A search for uptime. Highlighted: 1, the search box; 2, the card of Uptime Kuma.](images/templates-2-search.webp)

### 3. Name the project and the domain

Give the **New project's name** (1). The **Domain** (2) is needed when the app needs HTTPS, and otherwise you may leave it empty. Its DNS record must point at this server.

![The card Your new project with example values. Highlighted: 1, New project's name; 2, Domain.](images/templates-3-project.webp)

### 4. Set the site login

With a domain, an app whose first visitor makes the account gets a site login in front, so that nobody else gets there first. Give a **Login name** and press **Generate a password** (1). Then press **Copy the password** (2) and keep it: it is not shown again after you leave.

![The site login of the install form. Highlighted: 1, Generate a password; 2, Copy the password.](images/templates-4-login.webp)

### 5. Install

When the domain is in a stored [Cloudflare zone](dns-cloudflare.md) and the server's public address is entered in **All settings > DNS**, **Create the DNS record for me** (1) makes the record (API: `create_dns`). If Cloudflare does not make it, the app is installed all the same, the page says so, and **Create record** on the domain's page tries again. Leave **Deploy now** (2) ticked and press **Install Uptime Kuma** (3).

![The end of the install form. Highlighted: 1, Create the DNS record for me; 2, Deploy now; 3, Install Uptime Kuma.](images/templates-5-install.webp)

Install and update deploy the images by the digests that were tested. A later **Deploy** pulls the tag, as for every app, and so does the first deploy when you install with **Deploy now** off or try again after a failed one. An update also deploys a tag that was built again since your app ran it.

### 6. Make the first account

The project's page of the template opens. Follow the steps on the card **The first account**: open the address, sign in to the site login, make your account. Then come back and press **The account is claimed**. The button is there once the app runs and has a domain. Until then the project gets no open port and no domain without a login.

![The page of the installed template. Highlighted: The account is claimed.](images/templates-6-claim.webp)

### 7. Confirm

Press **Claim status** only when your account really is there.

![The window that asks to claim the account. Highlighted: Claim status.](images/templates-7-confirm.webp)

### 8. Done

The card says **Claimed**. The site login stays until you remove it on the service's page, under **Domains**.

![The claimed account. Highlighted: the line that says Claimed.](images/templates-8-claimed.webp)

## The first account: which kind

The page says which of these applies.

- **ServerDock makes the password.** Reveal it under the variables of the service the page names.
- **The first visitor makes the account.** Steps 4 and 6 to 8 above.
- **The app starts with a published password** (Umami). Install it without a domain. After its first healthy deploy ServerDock changes the password, straight to the app, to the value of `SERVERDOCK_ADMIN_PASSWORD`, and checks that the published one is refused. Only then does the project take a domain or a port. If it did not work, the project's page says why and offers **Try again**.

A community template says that ServerDock has not checked the app:

![The card The first account of the community template Ghost.](images/templates-community.webp)

For **Vaultwarden** the order matters:

1. Make your account while the site login is in front. You cannot get into the vault yet: the site login and Vaultwarden use the same request header.
2. Press **The account is claimed**. This closes sign-up. The project stays as it was until the deploy it queues has succeeded; if it fails, press again.
3. Only then remove the site login, and sign in.

A copy of a project starts over: sign-up is open in it again and nothing is claimed.

## Restores

An older copy of a volume or a database can bring back an app that has no account yet. After a restore, check that sign-up is closed and your account is there. For Umami, a restore is refused while the project has a domain or a port; ServerDock changes the password again afterwards, and after every deploy. Other volumes (the service's **Volumes** card) can start an app over: ServerDock asks for a site login first and for the account to be claimed again.

After a **restore of the whole server** the volumes are not there. Every app from a template whose first account was claimed counts as not claimed again, and those with a domain or a public port and no site login are in maintenance. For each: add a site login, deploy, end maintenance, check your account, claim it, remove the login.

## Update

The page of an installed template compares the project with the template in your ServerDock. Open it under **Templates**, then **Installed**.

1. On the card **Update**, press **Check for changes**.

   ![The card Update. Highlighted: Check for changes.](images/templates-update-1.webp)

2. Read **What the update changes**. Settings you changed stay unless you choose otherwise. Back up databases first: the card offers **Back up now** for each. Then press **Update**.

   ![The list of changes. Highlighted: Update.](images/templates-update-2.webp)

A template never moves a database to a new major version: use [database upgrades](database-upgrades.md). A template that leaves the catalog gets no more updates. The installed app goes on running; you can still claim its first account, and you check yourself that sign-up is closed.

## If something goes wrong

| What you see | What to do |
|---|---|
| The install stopped half way (**Not finished**) | Pressing Install again does not finish it: delete the project and install again. |
| No button **The account is claimed** | The app must run and have a domain first. |
| The deploy failed | Open the service's deploys. See [why a deploy failed](why-a-deploy-failed.md). |
| Umami: the password was not changed | Read the reason on the project's page and press **Try again**. |

Applying a Compose file of your own to a template's project (`compose.deploy`) makes it an ordinary stack: none of these protections apply to it any more.

## Contribute a template

The community templates are not edited by hand: the import tool writes them (ADR 0051).

A template is one folder, `templates/<name>/`:

- `compose.yaml`: an ordinary Compose file that also runs with `docker compose`.
- `template.toml`: the description. [The format](../plans/0044-config-file-adopt-up-and-templates.md#format) lists every key; `templates/listmonk` is a short example.

What is needed:

- Written from the project's own documentation, Compose file and licence, not from another product's catalog. `docs` links the source of every setting.
- The licence of the app, in `licence`.
- An exact tag, never `latest`, with images for amd64 and arm64.
- `[first_account]`. If the documentation does not say how the first account is made, use `setup`.
- `[[database]]` for every database, and a `[[variable]]` for every password. A generated value is stored as a secret.
- `[check]`, and `[test] from` with an older tag that the update is tested from.
- The digest of every tag in `templates/images.lock`. `python3 .github/scripts/templates-check.py digests` prints the missing lines. Never write one by hand.
- The folder listed in `templates/embed.go`. Without that line the template is not in ServerDock.
- A green run of the `templates` workflow.

A template that stays red for 30 days, or whose project is abandoned or changes to a closed licence, leaves the catalog.
