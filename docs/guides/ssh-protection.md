# Protect SSH sign-in

**ShieldDock > SSH protection** says who can sign in to your server over SSH, and lets you make it stricter. It works for the server ServerDock runs on. A stricter change goes back by itself unless you keep it.

**You need:** to be an administrator, the [server buttons](your-server.md) turned on, a way in that does not use SSH (your provider's console, sometimes called VNC, serial console or recovery console; sign in to it once, so you know it works), and your SSH key added under **Infrastructure › Servers › This server › Settings** and used once to sign in.

**It takes** about 5 minutes. Have a terminal ready.

## Turn password sign-in off, step by step

### 1. Open SSH protection

In the menu, press **ShieldDock** (1), then **SSH protection** (2).

![ShieldDock. Highlighted: 1, ShieldDock in the menu; 2, the tab SSH protection.](images/ssh-protection-1-open.webp)

### 2. Press Turn password sign-in off

ServerDock refuses, and says why, when it cannot be sure you can still get in: for example when no account that can act as root has a working key, when `sshd_config` has `Match` or `AllowUsers` rules, or when SSH's files were changed and not loaded.

![The SSH protection page: password sign-in is on, with the button Turn password sign-in off highlighted.](images/ssh-protection-page.webp)

### 3. Read the question and confirm

The window names the accounts and keys that passed the check. Make sure one of those keys is on **your** computer: a key of a deploy tool passes the check and does not let you in. It also names who signed in with a password lately, because they lose that way in. Keep the command it shows for your provider's console. Then press **Turn password sign-in off**.

![The question before the change, with the button Turn password sign-in off highlighted.](images/ssh-protection-confirm.webp)

It turns off both `PasswordAuthentication` and `KbdInteractiveAuthentication`, so SSH does not ask for the password another way.

### 4. Test, then press Keep

The change goes back by itself after **3 minutes** unless you keep it. Your browser cannot prove that SSH still works, so:

1. Open a **new** terminal window and sign in with your key. A window that shares an earlier connection (`ControlMaster` in your SSH settings) makes no new sign-in.
2. When the page says it saw the sign-in, press **Keep** (1). If you cannot get in, press **Go back** (2).

![The bar that asks Keep this change. Highlighted: 1, Keep; 2, Go back.](images/ssh-protection-keep.webp)

A sign-in from the server itself or from one of its containers does not count: some panels sign in to their own server with a key all the time, and that says nothing about your computer. If you do not use SSH, tick **I did not test SSH** and press **Keep**. The activity log keeps which of the two it was. Only the session that made the change can keep it; any administrator can press **Go back**. When no answer comes from ServerDock, the page says so: it is not known then whether the change was kept, and if it was not, it goes back by itself. Sessions that are already open stay open.

## Root sign-in

![The card Root sign-in with the button Turn root sign-in off highlighted.](images/ssh-protection-root.webp)

1. **Root with a key only:** root cannot sign in with a password.
2. **Turn root sign-in off:** sign in with another account and use `sudo`. It is offered only when such an account has a working key.
3. **Use the server's own setting:** ServerDock takes its line away, and the server's own files count again. From "off" to "with a key only", choose this first: ServerDock never loosens a `no` of your own.

Confirm, then test and press **Keep** as in step 4 above.

## When the page says Unknown

**Password sign-in** shows **Off** only when SSH takes a password from no account at all. It shows **Unknown** when ServerDock cannot tell, for example with `Match` rules, or when a second SSH server listens on this server. ServerDock changes only the first one, `ssh.service`.

## Failed sign-ins

The page counts connections that did not get in during the last 24 hours and shows the ten busiest addresses. Every server on the internet gets these. The names that were tried are never shown, because people type passwords there by mistake.

Two alerts exist. **Somebody may have guessed an SSH password**: an address failed many times and then signed in with a password. **Many failed SSH sign-ins**: over 500 in a day while passwords are not off. ServerDock looks once a day and when the page is opened, so an alert can come up to a day late.

## If something goes wrong

| What you see | What to do |
|---|---|
| A button is grey and a line says why | Do what the line says, such as adding a key and signing in with it once |
| You cannot sign in any more | Wait 3 minutes without pressing Keep, or use the command below |
| The page says **Unknown** | See [When the page says Unknown](#when-the-page-says-unknown) |

## On the server

From your provider's console:

```sh
sudo serverdock ssh reset
```

It takes ServerDock's settings away, has SSH load what is left, and keeps the buttons from setting them again until you run `sudo serverdock ssh enable`. When SSH does not load it or does not answer, the command says so and gives the next one to type: run it before you close the console. An SSH that you turned off (`systemctl disable`) stays off.

Without ServerDock, and only when no change is waiting for Keep:

```sh
sudo rm /etc/ssh/sshd_config.d/00-serverdock.conf && sudo systemctl try-reload-or-restart ssh
```

## Good to know

One file, `/etc/ssh/sshd_config.d/00-serverdock.conf`. Uninstalling ServerDock removes it. Before going back to v0.3.0, run `sudo serverdock ssh reset`, because v0.3.0's uninstall does not know the files of SSH protection. `sudo serverdock host-jobs disable` stops the buttons and leaves SSH as it is. While a change waits, every other server button (the firewall too), updates of the server and of ServerDock, a restore, upgrade and uninstall are refused.

ServerDock does not block addresses that keep failing (no fail2ban or CrowdSec).
