# Cloudflare Tunnel

A tunnel serves sites from a server with no public IP or no open port: `cloudflared` on the server connects out to Cloudflare. It is off until an administrator creates one.

**No real Cloudflare account has been used to test this.** The tests run against a fake Cloudflare.

## Before you start

- Add the zone of your domains in Settings > DNS ([DNS with Cloudflare](dns-cloudflare.md)). The tunnel is made in that zone's account, and only names in zones of that account can use it.
- Make a second token with **Account > Cloudflare Tunnel > Edit**. ServerDock uses it once and does not store it.
- On an enrolled server the agent has to be recent enough. ServerDock must not run as root on the server with the tunnel.

## Create it

Under **Servers**, open the server (this server included). In the **Cloudflare tunnel** card, read the warning, paste the token and create. It needs a signed-in administrator; API tokens are refused. If Cloudflare does not answer, the tunnel may have been made: the error gives its name, and the next create lists tunnels left over. ServerDock does not delete them.

![The Cloudflare tunnel card of a server with no tunnel yet and a Create a tunnel button.](images/cloudflare-tunnel-card.webp)

## What it costs

One more container, `cloudflared`, on that server, and its image to download. Its memory limit is 128 MB, a provisional figure: **memory not measured with a real account**. ServerDock does not poll it: a tunnel that lost its connection is noticed by the daily run, or when you open the card.

## Visitor addresses

Through a tunnel your app gets the address that Cloudflare names, in `X-Forwarded-For`. It is a claim, not a proof, so app protection cannot use it to allow somebody: see [App protection](app-protection.md#behind-cloudflare-or-another-proxy).

## Remove it

Move every domain out of the tunnel first: removal is refused while one uses it. Without a token, ServerDock stops `cloudflared` and forgets the tunnel, and it stays listed in your Cloudflare account. With the account token it is also deleted there, **with everything attached to it, private network routes included**. If the server cannot be reached, it stays listed as being removed, and ServerDock tries again when the server connects and once a day.

**A revoked server** is never heard from again, so ServerDock cannot stop its `cloudflared`: the tunnel keeps running and still reaches that machine and its network. Remove the tunnel with the account token, or delete it in Cloudflare (Zero Trust > Networks > Tunnels). Then remove the container on that machine if you can.

## Moving a domain into the tunnel and back

Once a server has a tunnel, a domain can be added through it, or moved (the action is `domains.set_via`). This needs a signed-in session, and the zone must be in the same Cloudflare account as the tunnel. It works the same for this server and for an enrolled one.

You move a domain on its page, under **How visitors reach it**, or choose **Through the Cloudflare tunnel** on Add domain. The panel's own domain cannot use a tunnel, and a wildcard can move only with a certificate by DNS check.

- While a domain moves, ServerDock serves it both ways, and its DNS record is replaced in one call. Resolvers can see the change at different moments, so a short gap is possible.
- The old way closes by itself once DNS answers the new one, at the earliest five minutes after the record changed. Finish closes it at once. The direct way is not closed while the tunnel is down, unless you finish with "switch now".
- Moving back to a direct record waits for a certificate. Where one can only be ordered after the record points at the server, you have to say "switch now", and visitors see a certificate error until the certificate arrives.
- A record somebody else made is never changed. Delete it in Cloudflare first.
- If a server is enrolled again, its tunnel is not given to the new machine. Move its domains back to direct, remove the old tunnel, and create a new one.

## What the tunnel's network can reach

Anyone who can manage tunnels in your Cloudflare account can add private network routes to this tunnel, and `cloudflared` then dials those addresses for them. No local setting stops that. From its container it can reach:

- every port that listens on the server itself, SSH and the panel included, on any of the server's addresses;
- ports that other containers publish;
- other machines on the server's networks;
- the cloud provider's metadata address.

The sites do not need any of this: `cloudflared` reaches ServerDock's proxy through a socket file, not over the network. It needs DNS and outgoing connections to Cloudflare.

The Cloudflare account can also read and answer the traffic of the sites that go through the tunnel. No firewall rule changes that.

## Close it with firewall rules

ServerDock does not set these rules. They are for Linux with Docker's default iptables backend. Check yours with `docker info -f '{{.FirewallBackend.Driver}}'`: with `nftables` there is no `DOCKER-USER` chain and the script below stops.

The rules apply to the tunnel's bridge only. They let it use DNS (port 53, to any address) and reach public addresses, and drop everything else: the server itself, private networks, link-local addresses and the metadata addresses. They do not stop it from reaching other machines that have public addresses, in your network too.

Docker's documentation asks for your own rules to go into the `DOCKER-USER` chain ([Docker with iptables](https://docs.docker.com/engine/network/firewall-iptables/)). That chain only sees forwarded traffic, so the rules for the server itself are in `INPUT`.

Tested on Docker 29.10 with a test network: the server, a port another container publishes, private and metadata addresses were closed, and `off` restored the rules as they were. Not tested: a public address staying reachable, DNS with the rules on, a reboot with the unit below, and a connected tunnel.

Save this as `/usr/local/sbin/serverdock-tunnel-firewall`, owned by root, mode 0755:

```sh
#!/bin/sh
# Closes the host and private networks to ServerDock's Cloudflare tunnel.
# Run with "off" to remove the rules.
set -eu
LABEL=${LABEL:-serverdock.tunnel}

# Remove what an earlier run added. Only the two SD-TUNNEL chains and the jumps to them.
for ipt in iptables ip6tables; do
    for chain in DOCKER-USER INPUT; do
        $ipt -w -S "$chain" | sed -n '/-j SD-TUNNEL-/s/^-A /-D /p' | while read -r rule; do
            $ipt -w $rule
        done
    done
    for chain in SD-TUNNEL-FWD SD-TUNNEL-IN; do
        if $ipt -w -S "$chain" >/dev/null 2>&1; then
            $ipt -w -F "$chain"
            $ipt -w -X "$chain"
        fi
    done
done
[ "${1:-}" != off ] || exit 0

backend=$(docker info -f '{{if .FirewallBackend}}{{.FirewallBackend.Driver}}{{end}}')
case $backend in
"" | iptables*) ;;
*) echo "Docker uses the $backend backend: these rules need iptables" >&2; exit 1 ;;
esac
networks=$(docker network ls -q --no-trunc --filter "label=$LABEL")
[ -n "$networks" ] || { echo "there is no tunnel network: create the tunnel first" >&2; exit 1; }

for ipt in iptables ip6tables; do
    $ipt -w -N SD-TUNNEL-FWD
    $ipt -w -N SD-TUNNEL-IN
    for proto in udp tcp; do
        $ipt -w -A SD-TUNNEL-FWD -p $proto --dport 53 -j RETURN
        $ipt -w -A SD-TUNNEL-IN -p $proto --dport 53 -j RETURN
    done
    $ipt -w -A SD-TUNNEL-IN -m conntrack --ctstate ESTABLISHED,RELATED -j RETURN
    $ipt -w -A SD-TUNNEL-IN -j DROP
done
for net in 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 169.254.0.0/16 168.63.129.16/32; do
    iptables -w -A SD-TUNNEL-FWD -d "$net" -j DROP
done
for net in fc00::/7 fe80::/10; do
    ip6tables -w -A SD-TUNNEL-FWD -d "$net" -j DROP
done

for id in $networks; do
    bridge=$(docker network inspect -f '{{index .Options "com.docker.network.bridge.name"}}' "$id")
    [ -n "$bridge" ] || bridge=br-$(printf %.12s "$id")
    for ipt in iptables ip6tables; do
        $ipt -w -I DOCKER-USER -i "$bridge" -j SD-TUNNEL-FWD
        $ipt -w -I INPUT -i "$bridge" -j SD-TUNNEL-IN
    done
    echo "closed: $bridge"
done
```

If Docker has `ip6tables` switched off, `ip6tables` has no `DOCKER-USER` chain and the script stops with an error. The tunnel's network is IPv4 only.

### Keep it after a restart

iptables rules are gone after a reboot. Save this as `/etc/systemd/system/serverdock-tunnel-firewall.service`:

```ini
[Unit]
Description=Firewall rules for ServerDock's Cloudflare tunnel
Requires=docker.service
After=docker.service
PartOf=docker.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/sbin/serverdock-tunnel-firewall

[Install]
WantedBy=multi-user.target docker.service
```

Then run `systemctl daemon-reload` and `systemctl enable --now serverdock-tunnel-firewall`.

Know these limits:

- After a reboot `cloudflared` can run for a few seconds before the rules are back.
- **Run `systemctl restart serverdock-tunnel-firewall` after you remove a tunnel and create it again.** The new network has a new bridge, and the old rules do not apply to it.
- Do the same after your firewall tool reloads (`ufw reload`, `firewall-cmd --reload`): it can remove the rules.

### Check it

Find the network, then try from a throwaway container on it. Use your server's address.

```sh
net=$(docker network ls -q --filter label=serverdock.tunnel)
docker run --rm --network "$net" busybox:1 nc -w 3 SERVER_ADDRESS 22 </dev/null && echo OPEN || echo closed
docker run --rm --network "$net" busybox:1 wget -q -T 3 -O /dev/null http://169.254.169.254/ && echo OPEN || echo closed
docker run --rm --network "$net" busybox:1 nslookup cloudflare.com
```

The first two must say `closed` and the name must resolve. `iptables -v -S SD-TUNNEL-IN` shows how many packets were dropped. Then check that the tunnel still says it is connected.

### Undo it

```sh
systemctl disable --now serverdock-tunnel-firewall
/usr/local/sbin/serverdock-tunnel-firewall off
rm /etc/systemd/system/serverdock-tunnel-firewall.service /usr/local/sbin/serverdock-tunnel-firewall
systemctl daemon-reload
```
