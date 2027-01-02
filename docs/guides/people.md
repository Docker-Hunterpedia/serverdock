# People: inviting others

You can let other people sign in to your panel, under **Settings > People**. ServerDock has two roles. An **administrator** decides what exists and holds every setting and secret. A **member** runs the apps that already exist. The first account is an administrator; everyone you invite joins as a member.

**You need** to be signed in as an administrator, and a way to send the person a link privately. The person needs an authenticator app. It takes about 5 minutes.

## Step by step

### 1. Open People

In the menu on the left, under **Settings**, press **Account**, then **People**.

![The People page with the People entry of the menu highlighted.](images/people-1-open.webp)

### 2. Press Invite someone

Read [what a member can do](#what-a-member-can-do) before you invite somebody.

![The People card with the Invite someone button highlighted.](images/people-2-invite.webp)

### 3. Give them a user name

1. Type the **Username** they will sign in with: 1 to 64 letters, digits and `. _ - @`.
2. Press **Create link…**.

![The Invite someone dialog with the user name marked 1 and Create link marked 2.](images/people-3-name.webp)

### 4. Copy the link

1. Press **Copy link** and send the link yourself. It is shown once, works once and expires after 72 hours. Whoever opens it first becomes that member, so send it over a channel you trust.
2. Press **I have copied it**. The link cannot be shown again.

![The invitation link with Copy link marked 1 and I have copied it marked 2.](images/people-4-link.webp)

The part of the link after `#` is the key. It is not sent to the server with the page request, and the page removes it from the address bar at once; the browser's history of visited pages may still hold it until the link is used or expires.

### 5. See the open invitation

It is listed under **Open invitations** until it is used. **Cancel** stops the link from working.

![The Open invitations card with the Cancel button highlighted.](images/people-5-open-invitations.webp)

### 6. The person opens the link and chooses a password

This and the next two steps happen on their device.

1. A **Password** of at least 12 characters, different from the user name.
2. Press **Continue**.

![The Choose your password page with the password marked 1 and Continue marked 2.](images/people-6-password.webp)

### 7. They add an authenticator app

They scan the QR code with an authenticator app (or type the key), type the 6-digit code the app shows and press **Create account**. If the page is reloaded before they finish, they open the link again and delete the entry their authenticator app got the first time.

![The authenticator page with the Create account button highlighted. The code and key are examples.](images/people-7-authenticator.webp)

### 8. They save their recovery codes

1. Press **Download as text** (or **Copy all**) and keep the codes somewhere safe. They are shown only now.
2. Tick **I have saved these codes** and press **Continue**.

![The recovery codes page with Download as text marked 1 and Continue marked 2. The codes are examples.](images/people-8-codes.webp)

### 9. Check that they joined

Back on **Settings > People**, the new person is in the list as a **Member**.

![The People list with the new member sam highlighted.](images/people-9-joined.webp)

## What a member can do

- See every project and service, their logs, deploys, builds, jobs, domains and backups.
- See plain environment variables and config files, and the **names** of secret ones. A member cannot reveal a secret.
- Deploy, redeploy, roll back, restart, cancel, promote and build; run and stop existing jobs; turn a maintenance page on or off; check for a newer image.
- Manage their own password, authenticator, passkeys, sessions and API tokens (read or write scope, never admin).

Everything else needs an administrator: settings of the server and of services, variables, domains, new or deleted services and databases, restores, people.

**When a code is asked.** Every sign-in needs a second factor, and it counts for the whole session (up to 7 days, or 12 hours without use). A code is asked again to change how you sign in (password, authenticator, passkeys, recovery codes), to make a person an administrator or a member, to set or clear the panel's domain, to set the backup passphrase, and to open a [shell on the server](server-shell.md). For 5 minutes after signing in, that sign-in counts as the code (the shell always takes its own). So sign out on shared computers.

A member also [locks deploys](deploy-lock.md) and lifts a lock that a member set. What an administrator locked, only an administrator lifts, and only an administrator rolls a locked service back.

### A member can reach more than the buttons suggest

Give the role only to people you would trust with the app itself.

- **A deploy runs code with the app's secrets**, and the app can print them into logs a member reads. Whoever can push to an app's repository, or to the image tag it pulls, can read its secrets.
- **Promote carries staging into production.** Someone who can push to the branch staging builds from can get that code into production: a member promotes it. The same is true of an image tag that is pushed again.
- **Apps with a folder of the server.** A member can only redeploy and restart them, because a new image could read or change that folder. A **webhook** or an automatic update on such an app is not limited that way: everyone who can push to its repository or image has that reach.

## Change a role, sign out, remove

Nobody can change their own role or remove themselves, and the last administrator stays. Each person's row has three buttons:

1. **Make administrator…** (or **Make member…**)
2. **Sign out…**
3. **Remove…**

![One person with the role button marked 1, Sign out marked 2 and Remove marked 3.](images/people-role.webp)

Each one first says what will end, and asks you to confirm.

| | What ends |
|---|---|
| **Sign out** | Their sessions and API tokens; the jobs they queued or are running; the invitations they made. Password and authenticator stay. |
| **Change role** (either way) | Their sessions and API tokens; their queued jobs. Running jobs finish, but a build that is running will not deploy. Making someone a member also deletes their invitations and stops the automatic updates they approved. |
| **Remove** (type the name) | The account, passkeys and recovery codes; sessions, tokens, queued and running jobs, invitations; the automatic updates they approved. A one-off command that is running goes on. |

To change a role, press **Make administrator** in the dialog. ServerDock may ask for a code from your authenticator.

![The question Make alex an administrator, with the Make administrator button highlighted.](images/people-make-admin.webp)

To end their sessions only, press **Sign out everywhere**.

![The question Sign alex out everywhere, with the button Sign out everywhere highlighted.](images/people-sign-out.webp)

To remove them:

1. Type their user name.
2. Press **Remove person**.

![The Remove dialog with the typed name marked 1 and Remove person marked 2.](images/people-remove.webp)

**Removing someone does not take back what they know.** After removing a person you no longer trust, change:

- webhook addresses and secrets of the services they could see;
- secrets in environment variables and config files (and the services' own credentials);
- server enrolment tokens that are still open;
- if they were an administrator: registry, git, S3 and notification secrets too.

## If something goes wrong

| What you see | Why | What to do |
|---|---|---|
| "Use 1 to 64 letters, digits and . _ - @ only." | The user name has other characters | Choose another name |
| The name is already used or invited | There can be one of each name | Choose another, or cancel the old invitation |
| "This invitation cannot be used" | The link is wrong, used or expired (the answer is the same for each) | Cancel the invitation and make a new one |
| "Open your invitation link" | The page was opened without the key after `#` | Open the link again, in full |
| No new invitation can be made | There can be 10 open invitations and 20 people in all, invitations included | Cancel an invitation or remove a person |

## Lost access

- A lost authenticator: the person signs in with a recovery code and adds a new one under Settings, Security. Without codes, an administrator removes them and invites them again.
- A lost password, or no administrator can help: `serverdock admin reset-login <name>` on the server gives one person a new login and touches nobody else.
- The last way, `serverdock admin reset`, removes **every** account, members included, and setup starts again.

See [Lost login](lost-login.md).

## Backups

Restoring an older state backup brings back the accounts as they were then, **including people you removed since**, with their old password and authenticator. Remove them again as soon as the server starts.
