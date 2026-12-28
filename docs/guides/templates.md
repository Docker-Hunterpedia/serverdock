# Templates

A template installs an app from a catalog that is inside ServerDock. Nothing is fetched from another catalog: the files are in [`templates/`](../../templates), under the MIT licence, and a template can do nothing a pasted Compose file cannot.

## Two kinds

- **ServerDock templates.** Written by us from each app's documentation. CI installs, checks and updates each with its real images.
- **Community templates.** Imported from the [Dokploy templates](https://github.com/Dokploy/templates) (MIT, see `NOTICE`; [ADR 0051](../decisions/0051-community-templates.md)). ServerDock does not test them. Their images are not pinned, many use `latest`, and nobody has checked their first accounts or default passwords. Each starts behind a site login and takes no domain or port until you press **The account is claimed**. An app that signs in with the `Authorization` request header cannot be used while the site login is there. The import adds a health check to a database that has none, so that the app waits for it.

What follows about digests, tested updates and the first account is about ServerDock templates.

## Install

Open **Templates**, choose one, name a new project and, if you like, give a domain. Some apps need HTTPS and so need the domain. The domain's DNS record must point at this server. When the domain is in a stored [Cloudflare zone](dns-cloudflare.md) and the server's public address is entered in **Settings > DNS**, **Create the DNS record for me** makes the record (API: `create_dns`). If Cloudflare does not make it, the app is installed all the same, the page says so, and **Create record** on the domain's page tries again.

![The template catalog with search, categories and app cards.](images/templates-catalog.webp)

![The install page of the Ghost template: project name, domain, site login, and a list of what you get.](images/templates-install.webp)

Install and update deploy the images by the digests that were tested. A later **Deploy** pulls the tag, as for every app, and so does the first deploy when you install with "Deploy now" off or try again after a failed one. An update also deploys a tag that was built again since your app ran it.

Plan the memory before you choose: WordPress with its MySQL used about 520 MB in our test, half of a 1 GB server.

If an install stops half way, the project's page says what is missing. Pressing Install again does not finish it: delete the project and install again.

### The first account

The page says which of these applies.

- **ServerDock makes the password.** Reveal it under the variables of the service the page names.
- **The first visitor makes the account.** With a domain, ServerDock puts a site login in front, so that nobody else gets there first. Make your account, then press **The account is claimed**. The button is there once the app runs and has a domain. Until then the project gets no open port and no domain without a login.
- **The app starts with a published password** (Umami). Install it without a domain. After its first healthy deploy ServerDock changes the password, straight to the app, to the value of `SERVERDOCK_ADMIN_PASSWORD`, and checks that the published one is refused. Only then does the project take a domain or a port. If it did not work, the project's page says why and offers **Try again**.

For **Vaultwarden** the order matters:

1. Make your account while the site login is in front. You cannot get into the vault yet: the site login and Vaultwarden use the same request header.
2. Press **The account is claimed**. This closes sign-up. The project stays as it was until the deploy it queues has succeeded; if it fails, press again.
3. Only then remove the site login, and sign in.

A copy of a project starts over: sign-up is open in it again and nothing is claimed.

**Restores.** An older copy of a volume or a database can bring back an app that has no account yet. After a restore, check that sign-up is closed and your account is there. For Umami, a restore is refused while the project has a domain or a port; ServerDock changes the password again afterwards, and after every deploy. Other volumes (the service's Volumes card) can start an app over: ServerDock asks for a site login first and for the account to be claimed again.

After a **restore of the whole server** the volumes are not there. Every app from a template whose first account was claimed counts as not claimed again, and those with a domain or a public port and no site login are in maintenance. For each: add a site login, deploy, end maintenance, check your account, claim it, remove the login.

Applying a Compose file of your own to a template's project (`compose.deploy`) makes it an ordinary stack: none of these protections apply to it any more.

## Update

The project's page compares it with the template in your ServerDock. Settings you changed stay unless you choose otherwise. Back up databases first. A template never moves a database to a new major version: use [database upgrades](database-upgrades.md).

A template that leaves the catalog gets no more updates. The installed app goes on running; you can still claim its first account, and you check yourself that sign-up is closed.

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
