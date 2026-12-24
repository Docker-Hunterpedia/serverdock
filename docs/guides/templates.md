# Templates

A template installs an app from a catalog that is inside ServerDock. Nothing is fetched from another catalog: the files are in [`templates/`](../../templates), under the MIT licence, and a template can do nothing a pasted Compose file cannot.

## Install

Open **Templates**, choose one, name a new project and, if you like, give a domain. Some apps need HTTPS and so need the domain. The images are deployed by the digests that were tested.

### The first account

The page says which of these applies.

- **ServerDock makes the password.** Reveal it under the variables of the service the page names.
- **The first visitor makes the account.** With a domain, ServerDock puts a site login in front, so that nobody else gets there first. Make your account, then press **The account is claimed**. Until then the project gets no open port and no domain without a login.

For **Vaultwarden** the order matters:

1. Make your account while the site login is in front. You cannot get into the vault yet: the site login and Vaultwarden use the same request header.
2. Press **The account is claimed**. This closes sign-up. Wait until the deploy it queues has succeeded.
3. Only then remove the site login, and sign in.

## Update

The project's page compares it with the template in your ServerDock. Settings you changed stay unless you choose otherwise. Back up databases first. A template never moves a database to a new major version: use [database upgrades](database-upgrades.md).

A template that leaves the catalog gets no more updates. The installed app goes on running.

## Contribute a template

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
