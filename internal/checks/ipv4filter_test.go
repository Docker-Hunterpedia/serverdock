package checks

import (
	"strings"
	"testing"
)

func TestIPv4Filtering(t *testing.T) {
	const unitFile = "/usr/lib/systemd/system/docker.service"
	host := func(args string, more ...string) v6files {
		f := v6files{unitFile: "[Service]\nExecStart=/usr/bin/dockerd " + args + "\n", bridgeNF4: "1\n", "/run/docker.pid": "1"}
		for i := 0; i+1 < len(more); i += 2 {
			if more[i+1] == "-" {
				delete(f, more[i])
				continue
			}
			f[more[i]] = more[i+1]
		}
		return f
	}
	for name, c := range map[string]struct {
		fs           v6files
		off, unknown string
	}{
		"normal":                  {host(""), "", ""},
		"an empty daemon.json":    {host("", daemonJSON, " "), "", ""},
		"iptables off":            {host("", daemonJSON, `{"iptables": false}`), "daemon.json", ""},
		"off, and no unit":        {host("", daemonJSON, `{"iptables": false}`, unitFile, "-"), "daemon.json", ""},
		"off in the unit":         {host("--iptables=false"), "unit", ""},
		"bridge calls off":        {host("", bridgeNF4, "0\n"), "bridge-nf-call-iptables", ""},
		"only ip6tables off":      {host("--ip6tables=false", daemonJSON, `{"ip6tables": false}`), "", ""},
		"daemon.json not JSON":    {host("", daemonJSON, `{`), "", "daemon.json"},
		"daemon.json unreadable":  {host("", daemonJSON, "!"), "", "daemon.json"},
		"no unit":                 {host("", unitFile, "-"), "", "no systemd unit"},
		"no bridge setting":       {host("", bridgeNF4, "-"), "", "bridge-nf-call-iptables"},
		"changed since the start": {host("", daemonJSON, "{}", "@"+daemonJSON, "200"), "", "changed since"},
	} {
		off, unknown := IPv4Filtering(c.fs)
		has := func(got, want string) bool { return (want == "") == (got == "") && strings.Contains(got, want) }
		if !has(off, c.off) || !has(unknown, c.unknown) {
			t.Errorf("%s: off %q, unknown %q", name, off, unknown)
		}
	}
}
