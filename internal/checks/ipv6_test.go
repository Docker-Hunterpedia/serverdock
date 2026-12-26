package checks

import (
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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

// Changed: "@name" says when in seconds; else a file or directory that exists is at 0, and
// Docker's pid file at 100.
func (f v6files) Changed(name string) (time.Time, error) {
	if v, ok := f["@"+name]; ok {
		n, err := strconv.Atoi(v)
		return time.Unix(int64(n), 0), err
	}
	if name == "/run/docker.pid" {
		if _, ok := f[name]; ok {
			return time.Unix(100, 0), nil
		}
	}
	for n := range f {
		if n == name || strings.HasPrefix(n, name+"/") {
			return time.Unix(0, 0), nil
		}
	}
	return time.Time{}, fs.ErrNotExist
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
		"/run/docker.pid":                               "4242",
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
		err := IPv6Host(host, engineV(engine))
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

// Setups the files do not make plain are refused.
func TestIPv6FirewallRefusesWhatItCannotRead(t *testing.T) {
	const dropIn, defaults = "/etc/systemd/system/docker.service.d/a.conf", "/etc/default/docker"
	exec := func(line string) v6files { return v6files{dropIn: "[Service]\nExecStart=\nExecStart=" + line + "\n"} }
	env := func(line string) v6files { return v6files{dropIn: "[Service]\n" + line + "\n"} }
	for name, set := range map[string]v6files{
		"ip6tables=0":                 exec("/usr/bin/dockerd --ip6tables=0"),
		"ip6tables=False":             exec("/usr/bin/dockerd --ip6tables=False"),
		"iptables=f":                  exec("/usr/bin/dockerd --iptables=f"),
		"ip6tables and a word":        exec("/usr/bin/dockerd --ip6tables false"),
		"through a shell":             exec(`/bin/sh -c "exec dockerd --ip6tables=false"`),
		"through a wrapper":           exec("/usr/local/bin/dockerd-wrapper.sh"),
		"comment in a continuation":   exec("/usr/bin/dockerd \\\n# why\n --ip6tables=false"),
		"comment ending in backslash": exec("/usr/bin/dockerd \\\n# why \\\n --ip6tables=false"),
		"an environment file glob":    env("EnvironmentFile=-/etc/default/docker*"),
		"a specifier":                 env("EnvironmentFile=-/etc/default/%p"),
		"relative config file":        exec("/usr/bin/dockerd --config-file=d.json"),
		"backend variable":            {dropIn: "[Service]\nEnvironment=DOCKER_FIREWALL_BACKEND=nftables\n"},
		"backend variable in a file":  {dropIn: "[Service]\nEnvironmentFile=" + defaults + "\n", defaults: "DOCKER_FIREWALL_BACKEND=nftables\n"},
		"env file with continuation":  {dropIn: "[Service]\nEnvironmentFile=" + defaults + "\n", defaults: "A=1 \\\n# x\nDOCKER_FIREWALL_BACKEND=nftables\n"},
		"daemon.json other case":      {"/etc/docker/daemon.json": `{"IP6Tables": false}`},
	} {
		host := goodV6Host()
		maps.Copy(host, set)
		if err := IPv6Firewall(host, engineV("28.0.1")); err == nil {
			t.Errorf("%s: allowed", name)
		}
	}
	for name, set := range map[string]v6files{
		"the flag on":           exec("/usr/bin/dockerd --ip6tables --iptables=true -H fd://"),
		"backend iptables":      env("Environment=DOCKER_FIREWALL_BACKEND=iptables"),
		"a comment in the unit": env("# Environment=DOCKER_FIREWALL_BACKEND=nftables"),
		"a plain continuation":  exec("/usr/bin/dockerd \\\n -H fd://"),
	} {
		host := goodV6Host()
		maps.Copy(host, set)
		if err := IPv6Firewall(host, engineV("28.0.1")); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// engineV is a Docker of this version: API 1.47, or 1.49 with its firewall named from 28.
func engineV(version string) Engine {
	if strings.HasPrefix(version, "28.") {
		return Engine{Version: version, API: "1.49", Firewall: "iptables"}
	}
	return Engine{Version: version, API: "1.47"}
}

// From API 1.49 the running daemon says which firewall it uses, also after an edit of its files.
func TestIPv6FirewallBackendOfTheRunningDaemon(t *testing.T) {
	for _, tc := range []struct {
		api, backend string
		ok           bool
	}{
		{"1.47", "", true},
		{"1.49", "iptables", true},
		{"1.52", "iptables+firewalld", true},
		{"1.49", "", false},
		{"1.52", "nftables", false},
		{"1.52", "nftables+firewalld", false},
		{"", "iptables", false},
		{"2", "iptables", false},
	} {
		if err := IPv6Firewall(goodV6Host(), Engine{Version: "28.3.0", API: tc.api, Firewall: tc.backend}); (err == nil) != tc.ok {
			t.Errorf("API %q backend %q: %v", tc.api, tc.backend, err)
		}
	}
}

// The files are judged as the running Docker read them only if none changed since it started.
func TestIPv6FirewallSettingsChangedAfterDockerStarted(t *testing.T) {
	const unit, daemon = "/usr/lib/systemd/system/docker.service", "/etc/docker/daemon.json"
	const dropIn, envFile = "/etc/systemd/system/docker.service.d/a.conf", "/etc/default/docker"
	env := "[Service]\nEnvironmentFile=-" + envFile + "\n"
	for name, tc := range map[string]struct {
		set v6files
		ok  bool
	}{
		"all older":                             {set: v6files{daemon: "{}", "@" + daemon: "99", "@" + unit: "99"}, ok: true},
		"daemon.json changed":                   {set: v6files{daemon: "{}", "@" + daemon: "101"}},
		"daemon.json in the same second":        {set: v6files{daemon: "{}", "@" + daemon: "100"}},
		"unit changed":                          {set: v6files{"@" + unit: "101"}},
		"drop-in changed":                       {set: v6files{dropIn: "[Service]\n", "@" + dropIn: "101"}},
		"a service.d drop-in removed":           {set: v6files{"/etc/systemd/system/service.d/a.conf": "[Service]\n", "@/etc/systemd/system/service.d": "101"}},
		"a drop-in removed":                     {set: v6files{dropIn: "[Service]\n", "@" + path.Dir(dropIn): "101"}},
		"environment file changed":              {set: v6files{dropIn: env, envFile: "A=1\n", "@" + envFile: "101"}},
		"environment file removed":              {set: v6files{dropIn: env, "/etc/default/x": "", "@/etc/default": "101"}},
		"its directory changed, the file stays": {set: v6files{dropIn: env, envFile: "A=1\n", "@/etc/default": "101"}, ok: true},
		"daemon.json removed":                   {set: v6files{"/etc/docker/x": "", "@/etc/docker": "101"}},
		"daemon.json there, its directory new":  {set: v6files{daemon: "{}", "@/etc/docker": "101"}, ok: true},
		"no pid file":                           {set: v6files{"/run/docker.pid": "-"}},
		"pid file unreadable":                   {set: v6files{"/run/docker.pid": "!"}},
	} {
		host := goodV6Host()
		maps.Copy(host, tc.set)
		if host["/run/docker.pid"] == "-" {
			delete(host, "/run/docker.pid")
		}
		err := IPv6Firewall(host, engineV("28.0.1"))
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && (len(err.Error()) > 110 || !strings.Contains(err.Error(), "restart Docker")) {
			t.Errorf("%s: not a text to show: %q", name, err)
		}
	}
	for _, set := range []v6files{{daemon: `{"ip6tables":false}`}, {dropIn: "[Service]\nExecStart=\nExecStart=/usr/bin/dockerd --ip6tables=false\n"}} {
		host := goodV6Host()
		maps.Copy(host, set)
		want := "restart Docker"
		if set[daemon] == "" {
			want = "change it, then restart the server"
		}
		if err := IPv6Firewall(host, engineV("28.0.1")); err == nil || !strings.Contains(err.Error(), want) || len(err.Error()) > 110 {
			t.Errorf("turned off: %v", err)
		}
	}
}

// Drop-ins for all services count, and a backslash before a space continues no line.
func TestIPv6FirewallServiceDropInsAndTrailingSpace(t *testing.T) {
	const all, dropIn = "/etc/systemd/system/service.d/z.conf", "/etc/systemd/system/docker.service.d/a.conf"
	off := "[Service]\nExecStart=\nExecStart=/usr/bin/dockerd --ip6tables=false\n"
	for name, set := range map[string]v6files{
		"service.d":      {all: off},
		"trailing space": {dropIn: "[Service]\nEnvironment=A=1 \\ \nExecStart=/usr/bin/dockerd --ip6tables=false\n"},
	} {
		host := goodV6Host()
		maps.Copy(host, set)
		if err := IPv6Firewall(host, engineV("28.0.1")); err == nil || !strings.Contains(err.Error(), "ip6tables off") {
			t.Errorf("%s: %v", name, err)
		}
	}
	host := goodV6Host()
	host[all] = off
	host["/etc/systemd/system/docker.service.d/z.conf"] = "[Service]\n" // the unit's own of that name wins
	if err := IPv6Firewall(host, engineV("28.0.1")); err != nil {
		t.Errorf("shadowed: %v", err)
	}
}
