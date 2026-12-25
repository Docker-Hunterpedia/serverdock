# The shell on the server

An admin can get a shell on the server from the panel. It is **off** until root turns it on at the server itself. The panel cannot turn it on.

## Turn it on

```sh
sudo serverdock host-shell enable --user NAME
```

`NAME` is an account in `/etc/passwd` with a login shell. ServerDock's own account is refused. The command says what the shell does and does not protect against, and asks you to type `yes`.

If the account can become root without a password, add `--allow-root`. That is so for a user with id 0, a `NOPASSWD` sudo rule, or a member of `docker`, `lxd`, `incus` or `disk`. **The default accounts of cloud images usually are such accounts.** If you do not want the panel to reach root, make an account without these rights.

The account is checked again each time a shell opens. To shut an account that has no password, expire it: `sudo usermod --expiredate 1 NAME`.

## See and turn off

```sh
sudo serverdock host-shell status
sudo serverdock host-shell disable
```

`disable` ends every running shell. It does not find work that somebody handed to `cron`, `systemd-run` or another login, or a shell started with `sudo -i` or `su -`.

## What to know

- Everything you start in this shell ends with it. It lasts at most 30 minutes. For system updates use **Settings › Updates**.
- `serverdock install`, `upgrade`, `uninstall`, `stop`, `state restore` and `host-shell` refuse inside it. Run them over SSH.
- No PAM session is opened, so PAM limits and rules do not apply.
- The journal holds each start and end: `journalctl -u 'serverdock-host-shell@*'`. What is typed or shown is not recorded by ServerDock.

## After going back to an older version

The older program cannot open this shell, but the two units stay. Remove them:

```sh
sudo systemctl disable --now serverdock-host-shell.socket
sudo systemctl stop 'serverdock-host-shell@*.service'
sudo rm /etc/systemd/system/serverdock-host-shell.socket /etc/systemd/system/serverdock-host-shell@.service /etc/serverdock/host-shell.conf && sudo systemctl daemon-reload
```
