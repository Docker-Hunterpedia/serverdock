# Protect SSH sign-in

**ShieldDock > SSH protection** says who can sign in to your server over SSH, and lets you make it stricter. It works for the server ServerDock runs on. A stricter change goes back by itself unless you keep it.

**You need:** to be an administrator, the [server buttons](your-server.md) turned on, a way in that does not use SSH (your provider's console, sometimes called VNC, serial console or recovery console; sign in to it once, so you know it works), and your SSH key added under **Infrastructure › Servers › This server › Settings** and used once to sign in.

**It takes** about 5 minutes. Have a terminal ready.

## Turn password sign-in off, step by step

### 1. Open SSH protection

In the menu, press **ShieldDock** (1), then the tab **SSH** (2).

![ShieldDock. Highlighted: 1, ShieldDock in the menu; 2, the tab SSH.](images/ssh-protection-1-open.webp)

### 2. Check your key

The card **Keys on this server** lists who has a key. One of these keys must be on **your** computer. To add one, press **Add or remove keys**, then sign in with it once over SSH and come back.

![The card Keys on this server, with the link Add or remove keys highlighted.](images/ssh-protection-keys.webp)

### 3. Press Turn password sign-in off

The button is on the card **Password sign-in**.

![The SSH protection page: password sign-in is on, with the button Turn password sign-in off highlighted.](images/ssh-protection-page.webp)

If ServerDock cannot be sure that you can still get in, the button is grey and a line under it says why. This happens for example when no account that can act as root has a working key, when `sshd_config` has `Match` or `AllowUsers` rules, or when SSH's files were changed and not loaded.

### 4. Read the question and confirm

The window names the accounts and keys that passed the check. Make sure one of those keys is on your computer: a key of a deploy tool passes the check and does not let you in. It also names who signed in with a password lately, because they lose that way in. Copy the command it shows and keep it for your provider's console. Then press **Turn password sign-in off**. ServerDock may ask for the 6-digit code of your authenticator app.

![The question before the change, with the button Turn password sign-in off highlighted.](images/ssh-protection-confirm.webp)

It turns off both `PasswordAuthentication` and `KbdInteractiveAuthentication`, so SSH does not ask for the password another way.

### 5. Test in a new terminal window

The bar **Keep this change?** appears. The change goes back by itself after **3 minutes** unless you keep it. Your browser cannot prove that SSH still works, so:

1. Leave your open terminal open.
2. Open a **new** terminal window on your computer and connect with your key. The bar shows the command (1); put your server's address in place of `<server address>`. A window that shares an earlier connection (`ControlMaster` in your SSH settings) makes no new sign-in.

**Keep** stays grey until ServerDock has seen that sign-in. If you do not use SSH, tick **Keep without testing** (2) instead. The activity log keeps which of the two it was.

![The bar before a sign-in was seen. Highlighted: 1, the command to connect; 2, the box Keep without testing.](images/ssh-protection-test.webp)

### 6. Press Keep

When the bar says that a sign-in with a key was seen, and it was you, press **Keep** (1). If you cannot get in, or it was not you, press **Go back** (2).

![The bar after a sign-in was seen. Highlighted: 1, Keep; 2, Go back.](images/ssh-protection-keep.webp)

A sign-in from the server itself or from one of its containers does not count: some panels sign in to their own server with a key all the time, and that says nothing about your computer. Only the session that made the change can keep it; any administrator can press **Go back**. When no answer comes from ServerDock, the page says so: it is not known then whether the change was kept, and if it was not, it goes back by itself. Sessions that are already open stay open.

### 7. Check that it says Off

The card **Password sign-in** now says **Off**. You are done.

![The card Password sign-in: Off, SSH takes no password from anyone.](images/ssh-protection-done.webp)

## Turn password sign-in on again

1. On the card **Password sign-in**, press **Use the server's own setting**. The text beside the button says what that setting is now.

   ![The card Password sign-in with the button Use the server's own setting highlighted.](images/ssh-protection-undo.webp)

2. Press **Use the server's setting**. It is applied at once; there is nothing to keep.

   ![The window Use the server's own password setting again, with its button highlighted.](images/ssh-protection-undo-confirm.webp)

## Root sign-in

Root is the account that may do everything. The card **Root sign-in** says how it signs in over SSH.

### Allow root with a key only

1. Press **Root with a key only**.

   ![The card Root sign-in: On, with the button Root with a key only highlighted.](images/ssh-protection-root-keys.webp)

2. Read the question and confirm.
3. Test and press **Keep**, as in steps 5 and 6 above.

### Turn root sign-in off

1. Press **Turn root sign-in off**. It is offered only when another account that can use `sudo` has a working key.

   ![The card Root sign-in with the button Turn root sign-in off highlighted.](images/ssh-protection-root.webp)

2. Read which accounts you sign in with afterwards, and press **Turn root sign-in off**.

   ![The question Turn root sign-in off, with its button highlighted.](images/ssh-protection-root-confirm.webp)

3. Sign in with one of those accounts in a new terminal window and use `sudo`. Then press **Keep**.

### Go back to the server's own setting

Press **Use the server's own setting** on the card **Root sign-in**, and confirm. ServerDock takes its line away, and the server's own files count again. It is applied at once. To go from "off" to "with a key only", choose this first: ServerDock never loosens a `no` of your own.

## When the page says Unknown

**Password sign-in** shows **Off** only when SSH takes a password from no account at all. It shows **Unknown** when ServerDock cannot tell, for example with `Match` rules, or when a second SSH server listens on this server. ServerDock changes only the first one, `ssh.service`.

## Failed sign-ins

The card **Failed sign-ins, last 24 hours** counts connections that did not get in and shows the busiest addresses, at most ten. Every server on the internet gets these. The names that were tried are never shown, because people type passwords there by mistake.

![The card Failed sign-ins: 214 connections did not get in, and the addresses with the most failures.](images/ssh-protection-failed.webp)

Two alerts exist. **Somebody may have guessed an SSH password**: an address failed many times and then signed in with a password. **Many failed SSH sign-ins**: over 500 in a day while passwords are not off. ServerDock looks once a day and when the page is opened, so an alert can come up to a day late.

## If you are locked out

The card **If you are locked out** shows the two commands. Copy them now and keep them where you can read them without the server. [On the server](#on-the-server) says what each does.

![The card If you are locked out with its two commands.](images/ssh-protection-locked-out.webp)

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
