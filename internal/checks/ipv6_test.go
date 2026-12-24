package checks

import (
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
)

// v6files is a host as the IPv6 checks see it: file -> content; a content of "!" cannot be read.
type v6files map[string]string

func (f v6files) ReadFile(name string, _ int) ([]byte, error) {
	switch v, ok := f[name]; {
	case !ok:
		return nil, fs.ErrNotExist
	case v == "!":
		return nil, fs.ErrPermission
	default:
		return []byte(v), nil
	}
}

func (f v6files) ReadDir(name string) ([]string, error) {
	var out []string
	for n := range f {
		if path.Dir(n) == name {
			out = append(out, path.Base(n))
		}
	}
	if out == nil {
		return nil, fs.ErrNotExist
	}
	slices.Sort(out)
	return out, nil
}

// Lines as /proc/net/ipv6_route prints them: a default route from router advertisements on
// eth0, a link route, and the reject route of the loopback.
const (
	v6Default = "00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000400 00000001 00000000 00450003     eth0\n"
	v6Link    = "fe800000000000000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001     eth0\n"
	v6Reject  = "00000000000000000000000000000000 00 00000000000000000000000000000000 00 00000000000000000000000000000000 ffffffff 00000001 00000000 00200200       lo\n"
)

const dockerUnit = `[Unit]
Description=Docker Application Container Engine
[Service]
Type=notify
ExecStart=/usr/bin/dockerd -H fd:// --containerd=/run/containerd/containerd.sock
`

func goodV6Host() v6files {
	return v6files{
		"/proc/net/ipv6_route":                          v6Link + v6Default + v6Reject,
		"/proc/sys/net/ipv6/conf/all/forwarding":        "0\n",
		"/proc/sys/net/ipv6/conf/eth0/accept_ra":        "2\n",
		"/usr/lib/systemd/system/docker.service":        dockerUnit,
		"/proc/sys/net/bridge/bridge-nf-call-ip6tables": "1\n",
	}
}

func TestIPv6Host(t *testing.T) {
	const unit, dropIn = "/usr/lib/systemd/system/docker.service", "/etc/systemd/system/docker.service.d/a.conf"
	const eth0 = "/proc/sys/net/ipv6/conf/eth0/accept_ra"
	drop := func(line string) v6files { return v6files{dropIn: "[Service]\n" + line + "\n"} }
	override := func(args string) v6files { return drop("ExecStart=\nExecStart=/usr/bin/dockerd " + args) }
	for name, tc := range map[string]struct {
		engine string
		set    v6files
		del    []string
		want   string // part of the refusal; "": allowed
	}{
		"a good server":                  {},
		"no IPv6 in the kernel":          {del: []string{"/proc/net/ipv6_route"}, want: "no IPv6 default route"},
		"only link and reject routes":    {set: v6files{"/proc/net/ipv6_route": v6Link + v6Reject}, want: "no IPv6 default route"},
		"routes unreadable":              {set: v6files{"/proc/net/ipv6_route": "!"}, want: "routes cannot be read"},
		"Docker 26":                      {engine: "26.1.4", want: "27 or later"},
		"a version that says nothing":    {engine: "dev", want: "27 or later"},
		"router advertisements":          {set: v6files{eth0: "1\n"}, want: "accept_ra=2"},
		"accept_ra 1 with forwarding on": {set: v6files{eth0: "1", "/proc/sys/net/ipv6/conf/all/forwarding": "1"}},
		"accept_ra 0, a static address":  {set: v6files{eth0: "0"}},
		"accept_ra unreadable":           {del: []string{eth0}, want: "cannot be read"},
		"daemon.json ip6tables off":      {set: v6files{daemonJSON: `{"ip6tables": false}`}, want: "ip6tables off"},
		"daemon.json iptables off":       {set: v6files{daemonJSON: `{"iptables": false}`}, want: "iptables off"},
		"daemon.json nftables":           {set: v6files{daemonJSON: `{"firewall-backend": "nftables"}`}, want: "nftables"},
		"daemon.json that changes other": {set: v6files{daemonJSON: `{"ip6tables": true, "log-driver": "local"}`}},
		"daemon.json empty":              {set: v6files{daemonJSON: " \n"}},
		"daemon.json broken":             {set: v6files{daemonJSON: `{`}, want: "daemon.json cannot be read"},
		"daemon.json unreadable":         {set: v6files{daemonJSON: "!"}, want: "daemon.json cannot be read"},
		"no unit":                        {del: []string{unit}, want: "unit cannot be read"},
		"unit unreadable":                {set: v6files{unit: "!"}, want: "unit cannot be read"},
		"drop-in unreadable":             {set: v6files{dropIn: "!"}, want: "unit cannot be read"},
		"drop-in ip6tables off":          {set: override("-H fd:// --ip6tables=false"), want: "ip6tables off"},
		"drop-in iptables as two words":  {set: override("--iptables false"), want: "iptables off"},
		"drop-in nftables":               {set: override("--firewall-backend=nftables"), want: "nftables"},
		"another config file":            {set: merge(override("--config-file=/opt/d.json"), v6files{"/opt/d.json": `{"ip6tables":false}`}), want: "ip6tables off"},
		"flag from Environment":          {set: drop("Environment=\"OPTS=--ip6tables=false -D\"\nExecStart=\nExecStart=/usr/bin/dockerd $OPTS"), want: "ip6tables off"},
		"flag from the Debian defaults file": {set: merge(drop("EnvironmentFile=-/etc/default/docker\nExecStart=\nExecStart=/usr/sbin/dockerd $DOCKER_OPTS"),
			v6files{"/etc/default/docker": "# defaults\nDOCKER_OPTS=\"--iptables=false\"\n"}), want: "iptables off"},
		"a variable nobody sets":        {set: override("-H fd:// $DOCKER_OPTS")},
		"an environment file that must": {set: drop("EnvironmentFile=/etc/default/docker"), want: "unit cannot be read"},
	} {
		host := goodV6Host()
		maps.Copy(host, tc.set)
		for _, d := range tc.del {
			delete(host, d)
		}
		engine := tc.engine
		if engine == "" {
			engine = "27.0.1"
		}
		err := IPv6Host(host, engine)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		case err != nil && len(err.Error()) > 200:
			t.Errorf("%s: the reason is too long for the wire: %v", name, err)
		}
	}
}

func merge(a, b v6files) v6files { maps.Copy(a, b); return a }

func TestBridgeFilter6(t *testing.T) {
	host := goodV6Host()
	if err := BridgeFilter6(host); err != nil {
		t.Fatal(err)
	}
	host[bridgeNF6] = "0\n"
	if BridgeFilter6(host) == nil {
		t.Error("0 is accepted")
	}
	delete(host, bridgeNF6)
	if BridgeFilter6(host) == nil {
		t.Error("a missing setting is accepted")
	}
}
