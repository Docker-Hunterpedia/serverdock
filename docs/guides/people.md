# People: inviting others

ServerDock has two roles. An **administrator** decides what exists and holds every setting and secret. A **member** runs the apps that already exist. The first account is an administrator; everyone you invite joins as a member.

![The People page with an administrator, a member and one open invitation.](images/people-list.webp)

## What a member can do

- See every project and service, their logs, deploys, builds, jobs, domains and backups.
- See plain environment variables and config files, and the **names** of secret ones. A member cannot reveal a secret.
- Deploy, redeploy, roll back, restart, cancel, promote and build; run and stop existing jobs; turn a maintenance page on or off; check for a newer image.
- Manage their own password, authenticator, passkeys, sessions and API tokens (read or write scope, never admin).

Everything else needs an administrator: settings of the server and of services, variables, domains, new or deleted services and databases, restores, people.

**When a code is asked.** Every sign-in needs a second factor, and it counts for the whole session (up to 7 days, or 12 hours without use). A code is asked again to change how you sign in (password, authenticator, passkeys, recovery codes), to make a person an administrator or a member, to set or clear the panel's domain, to set the backup passphrase, and to open a [shell on the server](server-shell.md). For 5 minutes after signing in, that sign-in counts as the code (the shell always takes its own). So sign out on shared computers.

### A member can reach more than the buttons suggest

Give the role only to people you would trust with the app itself.

- **A deploy runs code with the app's secrets**, and the app can print them into logs a member reads. Whoever can push to an app's repository, or to the image tag it pulls, can read its secrets.
- **Promote carries staging into production.** Someone who can push to the branch staging builds from can get that code into production: a member promotes it. The same is true of an image tag that is pushed again.
- **Apps with a folder of the server.** A member can only redeploy and restart them, because a new image could read or change that folder. A **webhook** or an automatic update on such an app is not limited that way: everyone who can push to its repository or image has that reach.

## Invite someone

1. Settings, People, **Invite someone…**, and enter a user name.

   ![The Invite someone dialog, which says what a member can do and asks for a user name.](images/people-invite.webp)

2. Copy the link and send it yourself. It is shown once, works once and expires after 72 hours. Whoever opens it first becomes that member, so send it over a channel you trust.
3. They open it, choose a password, add an authenticator app and save their recovery codes.

The part of the link after `#` is the key. It is not sent to the server with the page request, and the page removes it from the address bar at once; the browser's history of visited pages may still hold it until the link is used or expires. If the page is reloaded before they finish, they open the link again and delete the entry their authenticator app got the first time.

A wrong, used or expired link gives the same answer. Cancel an invitation and make a new one. There can be 10 open invitations and 20 people in all, invitations included.

## Change a role, sign out, remove

Nobody can change their own role or remove themselves, and the last administrator stays.

| | What ends |
|---|---|
| **Sign out** | Their sessions and API tokens; the jobs they queued or are running; the invitations they made. Password and authenticator stay. |
| **Change role** (either way) | Their sessions and API tokens; their queued jobs. Running jobs finish, but a build that is running will not deploy. Making someone a member also deletes their invitations and stops the automatic updates they approved. |
| **Remove** (type the name) | The account, passkeys and recovery codes; sessions, tokens, queued and running jobs, invitations; the automatic updates they approved. A one-off command that is running goes on. |

**Removing someone does not take back what they know.** After removing a person you no longer trust, change:

- webhook addresses and secrets of the services they could see;
- secrets in environment variables and config files (and the services' own credentials);
- server enrolment tokens that are still open;
- if they were an administrator: registry, git, S3 and notification secrets too.

## Lost access

- A lost authenticator: the person signs in with a recovery code and adds a new one under Settings, Security. Without codes, an administrator removes them and invites them again.
- A lost password, or no administrator can help: `serverdock admin reset-login <name>` on the server gives one person a new login and touches nobody else.
- The last way, `serverdock admin reset`, removes **every** account, members included, and setup starts again.

See [Lost login](lost-login.md).

## Backups

Restoring an older state backup brings back the accounts as they were then, **including people you removed since**, with their old password and authenticator. Remove them again as soon as the server starts.
