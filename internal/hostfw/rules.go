package hostfw

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// The interfaces whose traffic is let in (D1 rules 5 and 6): containers and VPNs. A default
// route that leaves by one of these refuses the firewall.
var (
	containerIfaces = []string{"docker0", "docker_gwbridge", "br-*"}
	vpnIfaces       = []string{"wg*", "tailscale0", "zt*", "wt0"}
)

type obj = map[string]any

func match(left, right any) obj {
	op := "=="
	return obj{"match": obj{"op": op, "left": left, "right": right}}
}

func meta(key string) obj { return obj{"meta": obj{"key": key}} }

func payload(protocol, field string) obj {
	return obj{"payload": obj{"protocol": protocol, "field": field}}
}

var accept = obj{"accept": nil}

// Rules is active.json: the whole table, loaded by `nft -j -f` in one transaction. "Off" is
// add and delete, so that loading it works with and without the table.
func Rules(s Settings) []byte {
	table := obj{"family": "inet", "name": Table}
	cmds := []any{
		// `nft destroy` is missing in older versions.
		obj{"add": obj{"table": table}},
		obj{"delete": obj{"table": table}},
	}
	if s.On {
		cmds = append(cmds, obj{"add": obj{"table": table}}, obj{"add": obj{"chain": obj{
			"family": "inet", "table": Table, "name": "input",
			"type": "filter", "hook": "input", "prio": -10, "policy": "accept",
		}}})
		rule := func(comment string, expr ...any) {
			cmds = append(cmds, obj{"add": obj{"rule": obj{
				"family": "inet", "table": Table, "chain": "input", "comment": comment, "expr": expr,
			}}})
		}
		rule("this server itself", match(meta("iifname"), "lo"), accept)
		rule("open connections", obj{"match": obj{"op": "in", "left": obj{"ct": obj{"key": "state"}},
			"right": []string{"established", "related"}}}, accept)
		rule("ping and IPv6", match(meta("l4proto"), obj{"set": []string{"icmp", "ipv6-icmp"}}), accept)
		rule("DHCP", match(payload("udp", "sport"), 67), match(payload("udp", "dport"), 68), accept)
		rule("DHCPv6", match(payload("udp", "sport"), 547), match(payload("udp", "dport"), 546), accept)
		for _, i := range containerIfaces {
			rule("containers", match(meta("iifname"), i), accept)
		}
		for _, i := range vpnIfaces {
			rule("VPN", match(meta("iifname"), i), accept)
		}
		if len(s.Found.SSH) > 0 {
			ssh := match(payload("tcp", "dport"), portSet(s.Found.SSH))
			if s.SSH == SSHThese {
				for _, a := range s.Addresses {
					// Checked when it was saved; a bad one gives no rule, which closes more.
					p, err := ParseAddress(a)
					if err != nil {
						continue
					}
					family := "ip"
					if p.Addr().Is6() {
						family = "ip6"
					}
					var right any = p.Addr().String()
					if !p.IsSingleIP() {
						right = obj{"prefix": obj{"addr": p.Addr().String(), "len": p.Bits()}}
					}
					rule("SSH", match(payload(family, "saddr"), right), ssh, accept)
				}
			} else {
				rule("SSH", ssh, accept)
			}
		}
		for _, g := range []struct {
			comment string
			ports   []string
		}{
			{"ServerDock", s.Found.Own},
			{"kept open", s.Keep},
			{"Docker", s.Found.Proxy},
		} {
			for _, proto := range []string{"tcp", "udp"} {
				var ports []int
				for _, name := range g.ports {
					if p, n, ok := ParsePort(name); ok && p == proto {
						ports = append(ports, n)
					}
				}
				if len(ports) > 0 {
					rule(g.comment, match(payload(proto, "dport"), portSet(ports)), accept)
				}
			}
		}
		if len(s.Found.WireGuard) > 0 {
			rule("WireGuard", match(payload("udp", "dport"), portSet(s.Found.WireGuard)), accept)
		}
		rule("everything else", obj{"drop": nil})
	}
	// Only strings, numbers and maps: it cannot fail.
	b, _ := json.Marshal(obj{"nftables": cmds})
	return append(b, '\n')
}

func portSet(ports []int) obj {
	p := slices.Clone(ports)
	slices.Sort(p)
	return obj{"set": slices.Compact(p)}
}

// Digest is the SHA-256 of a file of rules.
func Digest(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
