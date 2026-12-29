# The shell on the server

An admin can get a shell on the server from the panel. It is **off** until an administrator turns it on, in the panel or at the server itself. When it was turned off at the server, only the server turns it on again.

## Turn it on

**In the panel:** go to **Servers › This server › Terminal**, choose the Linux user it runs as, and choose **Turn on terminal**. It always asks for a new code. For a user who is root in practice you also type the server's name. Everybody who gets alerts is told. The server buttons must be on; see [Manage your server](your-server.md).

**At the server:**

```sh
sudo serverdock host-shell enable --user NAME
```

`NAME` is an account in `/etc/passwd` with a login shell. ServerDock's own account is refused. The command says this and asks you to type `yes`:

- An admin of the panel who enters the server's name and a one-time code gets a shell as `NAME`.
- The code protects against a stolen browser session. It does **not** protect against a panel that has been taken over: such a panel can use the shell's socket without any code. It can already become root through Docker, so this adds no new kind of power.
- Everything typed here passes through the panel: a taken-over panel, or a script in its page, can read it. **Do not type passwords here that you would not give to the panel.**
- The journal holds each start and end. A taken-over panel can delete that too.

If the account can become root without a password, add `--allow-root`. That is so for:

- a user with id 0, or an account with an empty password;
- a `NOPASSWD` sudo rule, `!authenticate`, an `exempt_group` the account is in, or `timestamp_type=global`;
- a member of `docker`, `lxd`, `incus-admin`, `incus`, `libvirt`, `microk8s` or `disk`, or of the group that may use the Docker socket.

**The default accounts of cloud images usually are such accounts.** An account without these rights gives an admin no root through this shell; a panel that has been taken over can still reach root through Docker.

The account is checked again each time a shell opens. To shut an account that has no password, expire it: `sudo usermod --expiredate 1 NAME`.

## Open it in the panel

Go to **Servers › This server › Terminal**. Type the server's name and the code from your authenticator, then **Open shell**. Each shell takes its own code: a confirmation you gave a minute ago does not count.

![The Terminal tab while the terminal is off, with the Linux user to choose and the button that turns it on.](images/server-shell-card.webp)

One shell is open at a time. It ends after 10 minutes without typing, after 30 minutes at the latest, when you leave the page, sign out or lose your role, and when ServerDock restarts. Below the card is the list of open terminals, those in apps too, each with **End**. `serverdock doctor` says whether the shell is on.

## See and turn off

In the panel: **Turn off** on the same tab. It ends every open shell. At the server:

```sh
sudo serverdock host-shell status
sudo serverdock host-shell disable
```

`disable` ends every running shell, also when the unit files are gone. It does not find work that somebody handed to `cron`, `systemd-run` or another login, or a shell started with `sudo -i` or `su -`.

## What to know

- What you start in this shell ends with it, except work handed to `cron`, `systemd-run` or another login, and shells started with `sudo -i` or `su -`. It lasts at most 30 minutes. For system updates use the **Updates** tab.
- **A command that must not be cut off** (a package update, a long copy) does not belong in this shell: it dies with the shell, and a killed package update leaves packages half configured. Use SSH, or, if the shell's account may use `sudo`, `sudo systemd-run --unit=NAME COMMAND`, which runs it outside the shell (`journalctl -u NAME` shows it). A `sudo` that asks for a password asks for it here, through the panel.
- **With a full disk no new shell opens,** because the panel cannot record it: use SSH.
- `serverdock install`, `upgrade`, `uninstall`, `stop`, `state restore` and `host-shell` refuse inside it. Run them over SSH.
- No PAM session is opened, so PAM limits and rules (`pam_nologin` and `pam_access` too) do not apply.
- The journal holds each start and end: `journalctl -u 'serverdock-host-shell@*'`. The session process runs as the shell's account, so the shell can kill it; ServerDock's own "ended" line is then missing. What is typed or shown is not recorded by ServerDock.

## After going back to an older version

The older program cannot open this shell, but the two units stay. Remove them:

```sh
sudo systemctl disable --now serverdock-host-shell.socket
sudo systemctl stop 'serverdock-host-shell@*.service'
sudo rm /etc/systemd/system/serverdock-host-shell.socket /etc/systemd/system/serverdock-host-shell@.service /etc/serverdock/host-shell.conf && sudo systemctl daemon-reload
```
