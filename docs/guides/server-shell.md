# The shell on the server

An administrator can get a command line (a "shell") on the server itself from the dashboard, under **Servers › This server › Terminal**. It is **off** until an administrator turns it on, in the dashboard or at the server itself. When it was turned off at the server, only the server turns it on again.

**You need:** to be signed in as an administrator, your authenticator app, and the server buttons turned on; see [Manage your server](your-server.md). Everybody who gets alerts is told when it is turned on. A shell in one app's container is a different thing: see [The web terminal](terminal.md).

**It takes** two minutes.

## Turn it on, step by step

### 1. Open the Terminal tab

In the menu, press **Servers** (1), then **This server**, then the tab **Terminal** (2).

![The page of this server. Highlighted: 1, Servers in the menu; 2, the tab Terminal.](images/server-shell-1-open.webp)

### 2. Choose the Linux user

Under **Linux user it runs as** (1), choose the user the shell will run as. A user that cannot become root is offered first; a user with root rights has **(root)** after its name. Then press **Turn on terminal** (2).

![The card Terminal on the server. Highlighted: 1, the list Linux user it runs as; 2, Turn on terminal.](images/server-shell-2-turn-on.webp)

### 3. Confirm with a new code

Type the 6-digit code of your authenticator app. It always asks for a new code. Press **Turn terminal on**.

![The window Turn the terminal on on this server, with its button highlighted.](images/server-shell-3-confirm.webp)

For a user who is root in practice, the window warns you, and you also type the server's name.

![The same window for the user root, with the field for the server's name highlighted.](images/server-shell-4-root.webp)

### 4. Open a shell

Type the server's name (1) and a code (2), then press **Open shell** (3). Each shell takes its own code: a confirmation you gave a minute ago does not count.

![The card with the shell turned on. Highlighted: 1, the server name field; 2, the code; 3, Open shell.](images/server-shell-5-name-code.webp)

### 5. Work, then end it

Type your commands in the black area. Press **End terminal** when you are done.

![An open shell on the server with example output. The button End terminal is highlighted.](images/server-shell-6-shell.webp)

One shell is open at a time. It ends after 10 minutes without typing, after 30 minutes at the latest, when you leave the page, sign out or lose your role, and when ServerDock restarts.

## See the open terminals

Below the card is the list of open terminals, those in apps too, each with **End**.

![The list of open terminals with the button End highlighted.](images/server-shell-7-list.webp)

## Turn it off

Press **Turn off** on the same tab. It ends every open shell.

![The card of the shell with the button Turn off highlighted.](images/server-shell-8-turn-off.webp)

You can also turn the shell on and off under the tab **Settings** (1) of the server, in the card **Terminal on the server** (2).

![The Settings tab of this server. Highlighted: 1, the tab Settings; 2, the Turn on button of the terminal.](images/server-shell-10-settings.webp)

## At the server itself

Turn it on:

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

`serverdock doctor` says whether the shell is on.

See its state, or turn it off:

```sh
sudo serverdock host-shell status
sudo serverdock host-shell disable
```

`disable` ends every running shell, also when the unit files are gone. It does not find work that somebody handed to `cron`, `systemd-run` or another login, or a shell started with `sudo -i` or `su -`.

When it was turned off at the server, the tab shows the command instead of the button:

![The card says the terminal is off and gives the command to run at the server, highlighted.](images/server-shell-9-console.webp)

## If something goes wrong

| What you see | What to do |
|---|---|
| No **Turn on terminal** button, only a command | It was turned off at the server, or the server buttons are off. Run the command at the server. |
| **A shell on the server is open already** | End it in the list below before you open another. |
| **That code is wrong.** | Type the newest code from your authenticator. After too many wrong codes you are signed out. |
| A new shell does not open and the disk is full | The dashboard cannot record it. Use SSH. |

## What to know

- What you start in this shell ends with it, except work handed to `cron`, `systemd-run` or another login, and shells started with `sudo -i` or `su -`. It lasts at most 30 minutes. For system updates use the **Updates** tab.
- **A command that must not be cut off** (a package update, a long copy) does not belong in this shell: it dies with the shell, and a killed package update leaves packages half configured. Use SSH, or, if the shell's account may use `sudo`, `sudo systemd-run --unit=NAME COMMAND`, which runs it outside the shell (`journalctl -u NAME` shows it). A `sudo` that asks for a password asks for it here, through the dashboard.
- **With a full disk no new shell opens,** because the dashboard cannot record it: use SSH.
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
