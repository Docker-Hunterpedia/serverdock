# Lost login: get back in

You lost your authenticator app or forgot your password. Try these in order. Ways 1 and 3 keep your account. Way 2 removes it and invites you again. Apps and settings stay.

**You need** one of these: a saved recovery code and your password, an administrator, or a way to log in to the server (SSH or its console). It takes about 10 minutes.

## 1. Use a recovery code

For a lost authenticator only: you still need your password.

### Sign in with a recovery code

Open your panel, type your user name and password and press **Sign in**. On the code page, press **Use a recovery code instead**. Then:

1. Type one of your **Recovery codes**. Each works once.
2. Press **Verify**.

![The code page with the recovery code field marked 1 and Verify marked 2.](images/lost-login-recovery.webp)

### Add a new authenticator at once

Open **Settings > Security**, then the **Password and 2FA** tab, and press **Replace authenticator…**. Scan the new key with your app, type the code it shows and confirm. Do this within 5 minutes of signing in: after that ServerDock asks for a code from the old authenticator, so sign out and sign in again with another recovery code.

![The Password and 2FA page with the Replace authenticator button highlighted.](images/lost-login-security.webp)

Replacing the authenticator signs out all your sessions, this one too, and revokes your API tokens unless you tick **Keep API tokens**. Sign in again with the new code. On the same tab, **Make new recovery codes…** gives you a fresh set.

## 2. Ask an administrator

An administrator can remove a member under **Settings > People**, and invite them again. This ends their API tokens and cancels their jobs. See [People](people.md).

1. The administrator presses **Remove…** in your row and types your user name to confirm.
2. Then they press **Invite someone…** and send you the new link.

![The People list with Remove marked 1 and Invite someone marked 2.](images/lost-login-remove.webp)

## 3. Reset one login on the server

When nobody else can help, whoever can log in to the server makes a **reset code** for one person. Log in with SSH or the server's own console and run, with your user name:

```sh
sudo -u serverdock serverdock admin reset-login your-name
```

In a Docker install: `docker exec -it <container> serverdock admin reset-login your-name`.

It does not work from a ServerDock terminal (the reset would end it) or without a terminal (the code must not land in a log).

It shows what will end, including the **API tokens by name**, and asks you to type the user name. Then:

- The old password, authenticator, recovery codes and passkeys stop working.
- The person is signed out everywhere, their terminals close and their phone notifications end.
- Their API tokens are revoked. AI clients and CI that used them need new ones.
- Their queued and running jobs are cancelled, and open invitations they made are deleted.
- Automatic updates they turned on stop until somebody turns them on again.

The account, its role and its history stay. Nobody else is touched and no app stops. ServerDock does not need to be stopped. If it is stopped, the command works too; start it afterwards.

The command shows a code that starts with `sdreset_`. It works once, for one hour.

If it says **NOT DONE YET**, the old login still works: ServerDock carries the reset out when you use the code, within 10 minutes, or when it starts.

### Set up the new login

#### Open the sign-in page

Open ServerDock in your browser. On the sign-in page, open **Can't sign in?** and press **I have a reset code**.

![The sign-in page with the help open and I have a reset code highlighted.](images/lost-login-signin.webp)

#### Paste the code

1. Paste the code into **Reset code**.
2. Press **Continue**.

![The page Set up a new login with the reset code marked 1 and Continue marked 2. The code is an example.](images/lost-login-code.webp)

#### Choose a new password

1. A **Password** of at least 12 characters, different from your user name.
2. Press **Continue**. Nothing is saved yet. Keep the reset code until you finish: after a reload, paste it again.

![The page Choose a new password with the password marked 1 and Continue marked 2.](images/lost-login-password.webp)

#### Add your authenticator app

Delete the old ServerDock entry in your app: its codes no longer work. Scan the QR code (or type the key), type the 6-digit code and press **Save new login**.

![The authenticator page with Save new login highlighted. The code and key are examples.](images/lost-login-authenticator.webp)

#### Save the new recovery codes

1. Press **Download as text** (or **Copy all**) and keep them somewhere safe. They are shown only now.
2. Tick **I have saved these codes** and press **Continue**. You are signed in.

![The recovery codes page with Download as text marked 1 and Continue marked 2. The codes are examples.](images/lost-login-codes.webp)

### Check what happened

A reset does **not** undo what was done with the old login. If someone else may have had it, look at what changed, and change the secrets they could read. See [People](people.md#change-a-role-sign-out-remove).

In the menu press **Monitoring** and read **Recent activity**: it lists recent deploys, sign-ins and changes such as environment variables, tokens and people.

![The Recent activity card with a sign-in, a changed environment and a deploy.](images/lost-login-activity.webp)

That card is a short list and does not show everything. Also open **Settings > Notifications** and check every channel, and check the deploy webhooks and settings of your apps.

Every reset is written to the audit log and sends an alert to your notification channels.

### When it does not work

- **The code is refused.** It was used, is older than an hour, or the person was signed out, removed or changed since. Run the command again.
- **The panel says to sign in at its own domain.** It refuses sign-in on an IP address or other name: open that domain.
- **The panel refuses your address.** An allowed-addresses list shuts you out: `serverdock access reset` on the server clears the list.
- **"The reset is not carried out yet".** The server could not apply it just then and the old login still works. Try again in a moment; if it stays, see the server's log.
- **An update is in its trial.** Wait until it is done or rolled back (start ServerDock if it is stopped), then run the command again.
- **"The master key is missing or damaged".** Restore it from a backup. Without it no new authenticator can be stored.
- **After restoring a backup**, codes made before the restore may no longer work. Run the command again.

## 4. Last resort: remove every account

```sh
sudo systemctl stop serverdock
sudo -u serverdock serverdock admin reset
sudo systemctl start serverdock
```

This removes **every** account, members included, and setup starts again with the token in `/var/lib/serverdock/setup-token`. Apps and their data stay.
