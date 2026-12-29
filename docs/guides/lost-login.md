# Lost login: get back in

You lost your authenticator app or forgot your password. Try these in order. Ways 1 and 3 keep your account. Way 2 removes it and invites you again. Apps and settings stay.

## 1. Use a recovery code

A lost authenticator only: sign in with your password and one of the recovery codes you saved, then add a new authenticator under **Settings, Security**. Each code works once.

## 2. Ask an administrator

An administrator can remove a member under **Settings, People**, and invite them again. This ends their API tokens and cancels their jobs. See [People](people.md).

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

1. Open ServerDock in your browser. On the sign-in page, open **Can't sign in?** and choose **I have a reset code**.

   ![The sign-in page with "Can't sign in?" open.](images/lost-login-signin.webp)

2. Paste the code.

   ![The page that asks for the reset code.](images/lost-login-code.webp)

3. Choose a new password, add an authenticator app and save the new recovery codes. Delete the old ServerDock entry in your app.

### Check what happened

A reset does **not** undo what was done with the old login. If someone else may have had it, open **Activity** and look for changes to deploy hooks, webhooks, notification channels and apps, and change the secrets they could read. See [People](people.md#change-a-role-sign-out-remove).

Every reset is written to Activity and sends an alert to your notification channels.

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
