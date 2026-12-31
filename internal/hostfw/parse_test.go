package hostfw

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestCheckRule(t *testing.T) {
	for _, bad := range [][]string{{"0.0.0.0/0"}, {"::/0"}, {"::ffff:0.0.0.0/96"}, {"host"}, {"1.2.3.4/33"}, {"fe80::1%eth0"}, {""}} {
		if _, err := CheckRule(true, SSHThese, bad, nil); err == nil {
			t.Error("accepted", bad)
		}
	}
	if _, err := CheckRule(true, SSHThese, nil, nil); err == nil {
		t.Error("an empty list")
	}
	if _, err := CheckRule(true, "nobody", nil, nil); err == nil {
		t.Error("another word")
	}
	for _, k := range []string{"tcp/0", "tcp/65536", "sctp/1", "tcp/01", "tcp/+1", "80"} {
		if _, err := CheckRule(true, SSHEverybody, nil, []string{k}); err == nil {
			t.Error("accepted", k)
		}
	}
	r, err := CheckRule(true, SSHThese, []string{"10.1.2.3/8", "::ffff:192.0.2.1", "2001:db8::1", "10.0.0.0/8"}, []string{"tcp/25", "tcp/25"})
	if err != nil || !slices.Equal(r.Addresses, []string{"10.0.0.0/8", "192.0.2.1", "2001:db8::1"}) || len(r.Keep) != 1 {
		t.Fatal(r, err)
	}
}

func TestRules(t *testing.T) {
	s := DefaultSettings()
	if got := string(Rules(s)); got != `{"nftables":[{"add":{"table":{"family":"inet","name":"serverdock"}}},{"delete":{"table":{"family":"inet","name":"serverdock"}}}]}`+"\n" {
		t.Fatal(got)
	}
	s.On, s.SSH, s.Addresses = true, SSHThese, []string{"203.0.113.7", "2001:db8::/32"}
	s.Found = Found{SSH: []int{2222, 22}, Own: []string{"tcp/80", "tcp/443"}, Proxy: []string{"tcp/5000"}, WireGuard: []int{51820}}
	s.Keep = []string{"tcp/25", "udp/53"}
	got := string(Rules(s))
	var v struct {
		Nftables []map[string]map[string]map[string]any
	}
	if err := json.Unmarshal([]byte(got), &v); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"prio":-10`, `"policy":"accept"`, `"right":"lo"`, `"br-*"`, `"wg*"`, `"203.0.113.7"`,
		`"prefix":{"addr":"2001:db8::","len":32}`, `"set":[22,2222]`, `"set":[80,443]`, `"set":[25]`, `"set":[53]`, `"set":[5000]`, `"set":[51820]`} {
		if !strings.Contains(got, want) {
			t.Error("missing", want)
		}
	}
	if !strings.HasSuffix(got, `{"drop":null}],"family":"inet","table":"serverdock"}}}]}`+"\n") {
		t.Error("the last rule does not drop: ", got[len(got)-200:])
	}
	// With "these" nobody else reaches SSH.
	if strings.Contains(got, `"comment":"SSH","expr":[{"match":{"left":{"payload":{"field":"dport"`) {
		t.Error("SSH is open to everybody")
	}
}

func FuzzCheckRule(f *testing.F) {
	f.Add("10.0.0.0/8", "tcp/25")
	f.Add("::1", "udp/53")
	f.Fuzz(func(t *testing.T, addr, keep string) {
		r, err := CheckRule(true, SSHThese, []string{addr}, []string{keep})
		if err != nil {
			return
		}
		s := DefaultSettings()
		s.On, s.SSH, s.Addresses, s.Keep, s.Found.SSH = true, r.SSH, r.Addresses, r.Keep, []int{22}
		if !json.Valid(Rules(s)) {
			t.Fatal("not JSON")
		}
		// What is saved reads the same again.
		if again, err := CheckRule(true, SSHThese, r.Addresses, r.Keep); err != nil || !slices.Equal(again.Addresses, r.Addresses) {
			t.Fatal(r, again, err)
		}
	})
}

func FuzzParsers(f *testing.F) {
	f.Add([]byte("   0: 0100007F:0016 00000000:0000 0A 0:0 0:0 0 0 0 1 1\nport 22\nufw allow from 1.2.3.4 to any port 22\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		ParseProcNet("tcp", b)
		ParseProcNet("udp", b)
		ParseSSHD(b)
		ParseSocketListen(b)
		ParseWG(b)
		ParseDockerPS(b)
		ParseUFWAdded(b)
		_, _ = DefaultRouteTrusted(b)
	})
}

func TestParsers(t *testing.T) {
	if got := ParseSocketListen([]byte("ActiveState=active\nListen=[::]:22 (Stream)\nListen=0.0.0.0:2222 (Stream)\n")); !slices.Equal(got, []int{22, 2222}) {
		t.Fatal(got)
	}
	if got := ParseSocketListen([]byte("ActiveState=inactive\nListen=[::]:22 (Stream)\n")); got != nil {
		t.Fatal(got)
	}
	d := ParseDockerPS([]byte("web\t0.0.0.0:8080->80/tcp, [::]:8080->80/tcp, 127.0.0.1:5432->5432/tcp, 9/tcp\nr\t0.0.0.0:6000-6001->6000-6001/udp\n"))
	if len(d) != 3 || d[0] != (DockerPort{"web", "tcp", 8080}) || d[2].Port != 6001 {
		t.Fatal(d)
	}
	if dev, err := DefaultRouteTrusted([]byte(`[{"dst":"default","nexthops":[{"dev":"eth0"},{"dev":"tailscale0"}]}]`)); dev != "tailscale0" || err != nil {
		t.Fatal(dev, err)
	}
	if dev, _ := DefaultRouteTrusted([]byte(`[{"dst":"default","dev":"wg0","type":"unreachable"},{"dst":"10.0.0.0/8","dev":"wg0"}]`)); dev != "" {
		t.Fatal(dev)
	}
}

// A name proves nothing: a user's own sshd or docker-proxy and `ssh -R` open nothing.
func TestOnlyThePackagedPrograms(t *testing.T) {
	f := newFake(t)
	f.listen("sshd", "/home/u/sshd", 900, 2200, 1000, "0.0.0.0")
	f.listen("docker-proxy", "/home/u/docker-proxy", 901, 2201, 1000, "0.0.0.0")
	// Root's socket with another program of the same name.
	f.listen("docker-proxy", "/tmp/docker-proxy", 902, 2202, 0, "0.0.0.0")
	// A session of ssh -R: the packaged program, not the unit's main process.
	f.listen("sshd", "/usr/sbin/sshd", 903, 2203, 0, "0.0.0.0")
	// Only for the server itself.
	f.listen("serverdock", "/var/lib/serverdock/bin/serverdock", 800, 2204, 998, "127.0.0.1")
	f.listen("docker-proxy", "/usr/bin/docker-proxy", 904, 5000, 0, "0.0.0.0")
	f.listen("serverdock", "/var/lib/serverdock/bin/serverdock", 800, 9000, 998, "203.0.113.5")
	scan, err := f.h.Sys.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(scan.Found.SSH, []int{22}) {
		t.Error("ssh", scan.Found.SSH)
	}
	if !slices.Equal(scan.Found.Own, []string{"tcp/80", "tcp/443", "tcp/8443", "tcp/9000"}) {
		t.Error("own", scan.Found.Own)
	}
	if !slices.Equal(scan.Found.Proxy, []string{"tcp/5000"}) {
		t.Error("proxy", scan.Found.Proxy)
	}
	for _, l := range scan.Listens {
		if l.Port == 9000 && !l.OneAddress || l.Port == 2204 {
			t.Error(l)
		}
	}
}

// Two halves of the internet through a VPN are its default route too.
func TestSplitDefaultRoute(t *testing.T) {
	for _, dst := range []string{"0.0.0.0/1", "128.0.0.0/1", "::/1", "8000::/1", "2000::/3"} {
		if dev, err := DefaultRouteTrusted([]byte(`[{"dst":"` + dst + `","dev":"wg0"}]`)); dev != "wg0" || err != nil {
			t.Errorf("%s: %q %v", dst, dev, err)
		}
	}
}
