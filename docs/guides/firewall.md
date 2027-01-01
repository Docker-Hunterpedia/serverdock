# Turn on the server's firewall

A firewall says which ports of your server the internet can reach. ServerDock sets one up under **Infrastructure › Servers › This server › Firewall**: SSH, your websites and what you choose stay open, and everything else is closed. A change that would lock you out goes back by itself.

**You need:** to be an administrator, the [server buttons](your-server.md) turned on, and Debian or Ubuntu with systemd. This is for the server ServerDock runs on. The firewall uses nftables and runs nothing of its own.

**It takes** about 5 minutes. Have a terminal ready that can connect to the server with SSH.

## Turn it on, step by step

### 1. Open your server

In the menu, press **Servers** (1), then **This server** (2).

![The Servers page. Highlighted: 1, Servers in the menu; 2, This server in the list.](images/firewall-1-open.webp)

### 2. Open the Firewall tab

Press **Firewall**. At the top you see whether it is on. **Off** means that every open port can be reached from the internet.

![The page of this server with the Firewall tab highlighted. The firewall is off.](images/firewall-2-tab.webp)

### 3. Look at what is open now

**What can be reached from the internet** lists every port a program listens on, and which program it is:

| You see | What it means | What to do |
|---|---|---|
| **SSH**, **Websites** | Your way in, and your sites | Nothing: they stay open |
| The name of an app | A public port you opened for that app | Nothing, or **Close** if you no longer need it |
| **Another program** | Something ServerDock did not install, such as a mail server or a Redis of its own | It closes, unless you keep it |
| **Published by Docker** | A container somebody started outside ServerDock | This firewall does not reach it: [see below](#docker-and-your-provider) |

If a program must stay reachable, press **Keep open when on** beside it. A database such as Redis should almost never be open to the internet, so leave it unless you are sure.

![The list of open ports. Highlighted: Keep open when on, beside port 6379 of redis-server.](images/firewall-3-ports.webp)

### 4. Turn the firewall on

Press **Turn firewall on**. Nothing changes yet: a window opens first.

![The Firewall card with the button Turn firewall on highlighted.](images/firewall-4-turn-on.webp)

### 5. Read the rules and confirm

The window lists every rule in plain lines. Read the line with the warning sign (1): it names what closes. If something there must stay open, press **Cancel** and go back to step 3.

Then press **Turn firewall on** (2). ServerDock may ask for the 6-digit code of your authenticator app.

![The window before the change. Highlighted: 1, the line that says port 6379 closes; 2, Turn firewall on.](images/firewall-5-confirm.webp)

### 6. Test, then press Keep

The new rules are in place at once, and you have **60 seconds** to say that all is well:

1. Open a **new** terminal window and connect with SSH. Leave the one you have open.
2. Open one of your websites in a new browser tab.
3. If both work, press **Keep** (1). If not, press **Go back** (2).

![The bar that asks Keep this change, with 51 seconds left. Highlighted: 1, Keep; 2, Go back.](images/firewall-6-keep.webp)

If you press nothing, the old rules come back by themselves. This also works when you can no longer reach the server or ServerDock has stopped, because a timer of the system does it. A restart during the wait brings the old rules back too.

**What Keep proves.** Your browser still reaches the dashboard over a new connection. It does not prove that SSH works, so always try SSH yourself. Behind a tunnel or Cloudflare, ServerDock cannot see your address, and Keep proves even less.

### 7. Check that it is on

The card now says **On**. You are done.

![The Firewall card: On, only the ports listed below get in.](images/firewall-7-on.webp)

## Open or close a port later

1. In **What can be reached from the internet**, find the port. A closed one says **Closed**.
2. Press **Keep open** to open it, or **Close** to close it.

   ![The list while the firewall is on. Highlighted: Keep open, beside port 6379.](images/firewall-open-port.webp)

3. Read the rules and press **Open port** with its number.

   ![The window Open port 6379, with its button highlighted.](images/firewall-open-port-confirm.webp)

4. Test and press **Keep**, as in step 6 above.

To give one of your apps a public port, do it from the app instead: [Open a public port](public-ports.md). The firewall follows by itself.

## What is always open

- SSH, on the ports your SSH server uses.
- The ports ServerDock listens on, and the public ports of your apps.
- Containers on this server, your VPN (WireGuard, Tailscale, ZeroTier, NetBird), ping, and answers to what the server asked for.

If you change SSH's port, open the Firewall tab, then test SSH in a new window before you close the old one.

Everything going out is allowed.

A port that ServerDock opens or closes itself follows by itself. A port of SSH, your VPN or a container that goes away stays open until your next change of the firewall, because it may only be restarting. If the firewall cannot be brought up to date, you get an alert.

## Allow SSH only from your address

Do this if you always connect from the same address, such as an office or a VPN. If your address at home changes from time to time, leave it on **Everybody**, or you lock yourself out later.

1. In **Who may use SSH**, choose **These addresses only** (1).
2. Give the addresses or networks (2), separated by commas, such as `203.0.113.4, 2001:db8::/64`. The one you are connected from is filled in.
3. Press **Save** (3).

   ![The card Who may use SSH. Highlighted: 1, These addresses only; 2, the field Addresses; 3, Save.](images/firewall-ssh.webp)

4. Read the rules and press **Change SSH access**. A warning says so if SSH closes over IPv6, because your list has IPv4 addresses only.

   ![The window Change who may use SSH, with its button highlighted.](images/firewall-ssh-confirm.webp)

5. Connect with SSH in a new terminal window, then press **Keep**.

A list without your own address is refused. Sessions that are open stay open.

## Docker and your provider

**Containers that publish a port through Docker do not pass this firewall.** The page lists them. ServerDock did not make them; change them where they were started. Your provider may have a firewall of its own, which this page does not see.

## If the server has ufw

A packet must pass ufw and this firewall, so only one of them can be on. ServerDock reads your ufw rules and takes over what it can:

1. Under **Keep open**, tick the programs that must stay reachable.
2. Give the addresses that may use SSH, or leave the field empty for everybody.
3. Read **These get wider** and **These ufw rules are lost**, and tick each line to say that it is fine.
4. Press **Turn ufw off and use this firewall**, then test and press **Keep**.

![The card ufw is on, with the button Turn ufw off and use this firewall highlighted.](images/firewall-ufw.webp)

ufw stays on while you try the new rules, and is turned off only when you press **Keep**. If ufw guards ports that Docker publishes, or has something of its own that cannot be carried over (lines added to its files, a script of its own, a rule limited to the sender's port), ServerDock names it and leaves ufw on.

If you turn this firewall off later, ufw stays off too. To have ufw again, run on the server: `sudo ufw enable`.

## If something goes wrong

| What you see | What to do |
|---|---|
| The dashboard or SSH no longer answers | Wait one minute without pressing anything. The old rules come back by themselves. |
| You pressed **Keep** and are locked out | Open the console of your provider and run `sudo serverdock firewall off` |
| An app's port does not answer | Look whether it is **Open** in the list. Then look for a firewall at your provider. |
| **Turn firewall on** cannot be pressed | The line below the button says why, such as another firewall that is on |
| The card says **Off: rules removed** | Something on the server removed the rules. Turn the firewall on again, and look for another firewall program. |

## On the server

These commands do the same from a terminal:

```sh
sudo serverdock firewall status
sudo serverdock firewall off
sudo serverdock firewall enable
```

`off` removes ServerDock's rules at once and keeps the dashboard from turning the firewall on again, until you run `enable`. Use it if you are locked out and have the provider's console.

If the `serverdock` command itself does not work, this turns the firewall off without it:

```sh
sudo touch /etc/serverdock/firewall.off
sudo systemctl stop serverdock-firewall-undo.timer
sudo nft delete table inet serverdock
sudo systemctl disable serverdock-firewall
```

The first line keeps the dashboard from turning the firewall on, also if a later line fails. The second stops a waiting change from loading the old rules again. As soon as the command works again, run `sudo serverdock firewall off` once, so that ServerDock also remembers the firewall as off.

**Before you install an older version**, run `sudo serverdock firewall off`. An older ServerDock does not know these rules.

## Good to know

- An API token or AI client cannot change the firewall, but one that may give an app a public port opens that port through it.
- If a change goes back while ServerDock is not running, the activity log still ends with the change. The Firewall tab shows what is true now.
- Somebody who takes over ServerDock can open any port ServerDock itself listens on, and turn the firewall off.
- A port you keep open stays open for whatever listens there later.
- Containers and members of your VPN reach every port of the server.
- Connections that are already open stay open, also an SSH session you did not want.
- If the old rules cannot be loaded, the server is left open, not locked.
- `sudo serverdock host-jobs disable` keeps the rules as they are. Turn the firewall off with `sudo serverdock firewall off`.
