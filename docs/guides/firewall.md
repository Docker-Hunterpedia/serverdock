# Turn on the server's firewall

A firewall says which ports of your server the internet can reach. ServerDock sets one up under **Infrastructure › Servers › This server › Firewall**: SSH, your websites and what you choose stay open, and everything else is closed. A change that would lock you out goes back by itself.

![The firewall tab: the switch, what can be reached from the internet and who may use SSH.](images/firewall-overview.webp)

You need to be an administrator, and the [server buttons](your-server.md) must be on. It works on Debian and Ubuntu with systemd, for the server ServerDock runs on. It uses nftables and runs nothing of its own.

## Turn it on

1. Look at **What can be reached from the internet**. It lists what listens on the server now. Press **Keep open** for a program that must stay reachable.
2. Press **Turn firewall on**. The window shows the rules in plain lines and names what closes. It asks for your code.
3. The new rules are in place at once and a bar appears: **Keep this change?** Check that you can still open a page, and SSH in a new window, then press **Keep**. The bar is only on the Firewall tab: to try another page, open it in a new browser tab.

If you do not press **Keep** within 60 seconds, the old rules come back. This works also when ServerDock has stopped or you cannot reach the server: a timer of the system does it. A restart of the server during the wait also brings the old rules.

![The window that shows the rules before they are applied.](images/firewall-rules.webp)

**What Keep proves.** It proves that your browser still reaches the dashboard over a new connection. It does not prove that SSH works, so try SSH yourself before you press it. Behind a tunnel or Cloudflare, ServerDock cannot see your address, and Keep proves even less.

## What is always open

- SSH, on the ports your SSH server uses.
- The ports ServerDock listens on, and the public ports of your apps.
- Containers on this server, your VPN (WireGuard, Tailscale, ZeroTier, NetBird), ping, and answers to what the server asked for.

If you change SSH's port, open the Firewall tab, then test SSH in a new window before you close the old one.

Everything going out is allowed.

A port that ServerDock opens or closes itself follows by itself. A port of SSH, your VPN or a container that goes away stays open until your next change of the firewall, because it may only be restarting. If the firewall cannot be brought up to date, you get an alert.

## Who may use SSH

Choose **Everybody** or **These addresses only** and give addresses or networks, such as `203.0.113.4, 2001:db8::/64`. A list with IPv4 addresses only closes SSH over IPv6. A list without your own address is refused. Sessions that are open stay open.

## Docker and your provider

**Containers that publish a port through Docker do not pass this firewall.** The page lists them. ServerDock did not make them; change them where they were started. Your provider may have a firewall of its own, which this page does not see.

## If the server has ufw

A packet must pass ufw and this firewall, so only one of them can be on. **Turn ufw off and use this firewall** reads your ufw rules, shows what would get wider or be lost, and asks you to tick each. ufw stays on while you try the new rules and is turned off only when you press **Keep**. If ufw guards ports that Docker publishes, or has something of its own that cannot be carried over (lines added to its files, a script of its own, a rule limited to the sender's port), ServerDock names it and leaves ufw on.

If you turn this firewall off later, ufw stays off too. To have ufw again, run on the server: `sudo ufw enable`.

## On the server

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
