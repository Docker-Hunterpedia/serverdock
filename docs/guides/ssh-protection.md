# Protect SSH sign-in

**ShieldDock > SSH protection** says who can sign in to your server over SSH, and lets you make it stricter. It works for the server ServerDock runs on. You need to be an administrator, and the [server buttons](your-server.md) must be on.

![The SSH protection page: password sign-in, root sign-in, the keys and the failed sign-ins.](images/ssh-protection-page.webp)

## Before you begin

- Have a way in that does not use SSH: your provider's console (sometimes called VNC, serial console or recovery console). Sign in to it once, so you know it works.
- Add your SSH key under **Infrastructure > Servers > This server > Settings**, and sign in with it once.

## Turn password sign-in off

Press **Turn password sign-in off**. ServerDock refuses, and says why, when it cannot be sure you can still get in: for example when no account that can act as root has a working key, when `sshd_config` has `Match` or `AllowUsers` rules, or when SSH's files were changed and not loaded.

![The question before a change, with the command to keep for your provider's console.](images/ssh-protection-confirm.webp)

Before you confirm, the question names the accounts and keys that passed the check. Make sure one of those keys is on **your** computer: a key of a deploy tool passes the check and does not let you in. It also names who signed in with a password lately, because they lose that way in.

It turns off both `PasswordAuthentication` and `KbdInteractiveAuthentication`, so SSH does not ask for the password another way.

## Keep the change

A stricter change goes back by itself after **3 minutes** unless you keep it. Your browser cannot prove that SSH still works, so:

1. Open a **new** terminal window and sign in with your key. A window that shares an earlier connection (`ControlMaster` in your SSH settings) makes no new sign-in.
2. When the page says it saw the sign-in, press **Keep**.

A sign-in from the server itself or from one of its containers does not count: some panels sign in to their own server with a key all the time, and that says nothing about your computer.

If you do not use SSH, tick **I did not test SSH** and press **Keep**. The activity log keeps which of the two it was. Only the session that made the change can keep it; any administrator can press **Go back**.

When no answer comes from ServerDock, the page says so: it is not known then whether the change was kept, and if it was not, it goes back by itself.

Sessions that are already open stay open.

## Root sign-in

- **Root with a key only:** root cannot sign in with a password.
- **Turn root sign-in off:** sign in with another account and use `sudo`. It is offered only when such an account has a working key.
- **Use the server's own setting:** ServerDock takes its line away, and the server's own files count again. From "off" to "with a key only", choose this first: ServerDock never loosens a `no` of your own.

## When the page says Unknown

**Password sign-in** shows **Off** only when SSH takes a password from no account at all. It shows **Unknown** when ServerDock cannot tell, for example with `Match` rules, or when a second SSH server listens on this server. ServerDock changes only the first one, `ssh.service`.

## Failed sign-ins

The page counts connections that did not get in during the last 24 hours and shows the ten busiest addresses. Every server on the internet gets these. The names that were tried are never shown, because people type passwords there by mistake.

Two alerts exist. **Somebody may have guessed an SSH password**: an address failed many times and then signed in with a password. **Many failed SSH sign-ins**: over 500 in a day while passwords are not off. ServerDock looks once a day and when the page is opened, so an alert can come up to a day late.

## If you are locked out

From your provider's console:

```sh
sudo serverdock ssh reset
```

It takes ServerDock's settings away, has SSH load what is left, and keeps the buttons from setting them again until you run `sudo serverdock ssh enable`. When SSH does not load it or does not answer, the command says so and gives the next one to type: run it before you close the console. An SSH that you turned off (`systemctl disable`) stays off.

Without ServerDock, and only when no change is waiting for Keep:

```sh
sudo rm /etc/ssh/sshd_config.d/00-serverdock.conf && sudo systemctl try-reload-or-restart ssh
```

## What it changes on the server

One file, `/etc/ssh/sshd_config.d/00-serverdock.conf`. Uninstalling ServerDock removes it. `sudo serverdock host-jobs disable` stops the buttons and leaves SSH as it is. While a change waits, every other server button (the firewall too), updates of the server and of ServerDock, a restore, upgrade and uninstall are refused.

ServerDock does not block addresses that keep failing (no fail2ban or CrowdSec).
