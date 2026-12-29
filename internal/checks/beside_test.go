package checks

import (
	"fmt"
	"strings"
	"testing"
)

const frontPath = "/var/lib/serverdock/front"

// dokploy is a host where Dokploy's proxy publishes 80 and 443 through docker-proxy.
func dokploy() (Env, *memFS, *fakeDocker, *fakeRunner) {
	env, m, d, rn := goodHost()
	d.ports = []Published{
		{Container: "dokploy-traefik", HostPort: 80, Proto: "tcp"},
		{Container: "dokploy-traefik", HostPort: 443, Proto: "tcp"},
	}
	d.containers, d.services = []string{"dokploy-traefik", "dokploy.1.abc"}, []string{"dokploy", "dokploy-postgres"}
	m.file("/proc/net/tcp", tcpHeader+tcpLine(80, 1)+tcpLine(443, 2), 0o444, 0, 0)
	for pid, inode := range map[int]int{900: 1, 901: 2} {
		p := fmt.Sprint("/proc/", pid)
		m.link(p+"/fd/3", fmt.Sprintf("socket:[%d]", inode))
		m.file(p+"/comm", "docker-proxy\n", 0o444, 0, 0)
		m.link(p+"/exe", "/usr/bin/docker-proxy")
	}
	return env, m, d, rn
}

func TestBesideKinds(t *testing.T) {
	cases := []struct {
		name                 string
		publishing           string
		containers, services []string
		want                 string
	}{
		{"dokploy", "dokploy-traefik", []string{"dokploy-traefik"}, []string{"dokploy"}, PanelDokploy},
		{"the proxy name alone is a container", "dokploy-traefik", []string{"dokploy-traefik"}, nil, PanelDocker},
		{"coolify", "coolify-proxy", []string{"coolify-proxy", "coolify"}, nil, PanelCoolify},
		{"coolify without its panel", "coolify-proxy", []string{"coolify-proxy"}, nil, PanelDocker},
		{"another proxy", "nginx", []string{"nginx"}, nil, PanelDocker},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, _, d, _ := goodHost()
			d.ports = []Published{{Container: c.publishing, HostPort: 443, Proto: "tcp"}}
			d.containers, d.services = c.containers, c.services
			r := runOK(t, env)
			expectState(t, r, IDPorts, Refuse)
			if r.Exit != ExitBeside || r.Beside == nil || r.Beside.Panel != c.want {
				t.Fatalf("exit %d, beside %+v", r.Exit, r.Beside)
			}
		})
	}
}

func TestBesideAccepted(t *testing.T) {
	env, _, _, _ := dokploy()
	env.Beside = true
	r := runOK(t, env)
	if r.Exit != 0 {
		t.Fatalf("exit %d: %v", r.Exit, ids(r))
	}
	if x := expectState(t, r, IDPorts, Ok); !strings.Contains(x.Detail, "Dokploy holds ports 80 and 443") {
		t.Errorf("%q", x.Detail)
	}
	expectState(t, r, IDPanelPort, Ok)
}

// DATA/front = guest says the same as --beside, so an upgrade of a guest works.
func TestAGuestUpgradesBesideTheHolder(t *testing.T) {
	env, m, _, _ := dokploy()
	m.file(frontPath, "guest\n", 0o600, 999, 999)
	r := runOK(t, env)
	expectState(t, r, IDPorts, Ok)
	if r.Exit != 0 {
		t.Fatalf("exit %d: %v", r.Exit, ids(r))
	}
}

// Odd content is read as "front": the ports are asked for again.
func TestOddFrontIsNotAGuest(t *testing.T) {
	env, m, _, _ := dokploy()
	m.file(frontPath, "Guest please\n", 0o600, 999, 999)
	r := runOK(t, env)
	expectState(t, r, IDPorts, Refuse)
	if _, ok := r.Result(IDPanelPort); ok {
		t.Error("a panel port line on a server that is no guest")
	}
}

// A program on the host is refused, also beside a container and also with --beside.
func TestAProgramIsNotBesidable(t *testing.T) {
	env, m, _, _ := dokploy()
	env.Beside = true
	m.file("/proc/900/comm", "nginx\n", 0o444, 0, 0)
	m.link("/proc/900/exe", "/usr/sbin/nginx")
	r := runOK(t, env)
	x := expectState(t, r, IDPorts, Refuse)
	if r.Exit != ExitRefused || r.Beside != nil || !strings.Contains(x.Detail, "nginx") {
		t.Fatalf("exit %d beside %+v %q", r.Exit, r.Beside, x.Detail)
	}
}

// A port held only by dockerd with no container behind it (a Swarm routing mesh, or
// anything else) is not something to install beside.
func TestDockerProxyWithoutAContainerIsRefused(t *testing.T) {
	env, _, d, _ := dokploy()
	d.ports = nil
	r := runOK(t, env)
	expectState(t, r, IDPorts, Refuse)
	if r.Exit != ExitRefused || r.Beside != nil {
		t.Fatalf("exit %d beside %+v", r.Exit, r.Beside)
	}
}

func TestAnotherRefusalWinsOverBeside(t *testing.T) {
	env, m, _, _ := dokploy()
	m.file("/proc/meminfo", meminfo(400, 300, 0), 0o444, 0, 0)
	r := runOK(t, env)
	if r.Exit != ExitRefused {
		t.Fatalf("exit %d", r.Exit)
	}
}

func TestBesideNeedsFreeMemory(t *testing.T) {
	env, m, _, _ := dokploy()
	env.Beside = true
	m.file("/proc/meminfo", meminfo(2048, 200, 0), 0o444, 0, 0)
	r := runOK(t, env)
	x := expectState(t, r, IDMemory, Refuse)
	if r.Exit != ExitRefused || !strings.Contains(x.Detail, "200 MiB") || !strings.Contains(x.Detail, "250 MiB") {
		t.Fatalf("exit %d %q", r.Exit, x.Detail)
	}
}

func TestSmallGuestIsToldAboutCopies(t *testing.T) {
	env, m, _, _ := dokploy()
	env.Beside = true
	m.file("/proc/meminfo", meminfo(1000, 500, 0), 0o444, 0, 0)
	if r := runOK(t, env); !strings.Contains(strings.Join(r.Notes, " "), "new server") {
		t.Errorf("notes %q", r.Notes)
	}
	m.file("/proc/meminfo", meminfo(4096, 3000, 0), 0o444, 0, 0)
	if r := runOK(t, env); strings.Contains(strings.Join(r.Notes, " "), "new server") {
		t.Errorf("notes %q", r.Notes)
	}
}

func TestPanelPortTaken(t *testing.T) {
	env, _, d, _ := dokploy()
	env.Beside = true
	d.ports = append(d.ports, Published{Container: "portainer", HostPort: 8443, Proto: "tcp"})
	r := runOK(t, env)
	x := expectState(t, r, IDPanelPort, Refuse)
	if r.Exit != ExitRefused || !strings.Contains(x.Detail, "portainer") {
		t.Fatalf("exit %d %q", r.Exit, x.Detail)
	}
}

func TestDoctorOfAGuest(t *testing.T) {
	env, m, d, rn := dokploy()
	env.Mode = ModeDoctor
	m.file(frontPath, "guest\n", 0o600, 999, 999)
	m.file("/proc/net/tcp", tcpHeader+tcpLine(80, 1)+tcpLine(443, 2)+tcpLine(8443, 3), 0o444, 0, 0)
	m.link("/proc/55/fd/3", "socket:[3]")
	m.file("/proc/55/comm", "serverdock\n", 0o444, 0, 0)
	m.link("/proc/55/exe", "/var/lib/serverdock/bin/serverdock")
	rn.out = map[string]string{"ufw": "Status: active\n\nTo                         Action      From\n--                         ------      ----\n22/tcp                     ALLOW       Anywhere\n"}
	rn.err = nil
	d.ports = append(d.ports,
		Published{Container: "umami", HostPort: 3000, Proto: "tcp"},
		Published{Container: "local", HostIP: "127.0.0.1", HostPort: 3001, Proto: "tcp"},
		Published{Container: "sd-app", HostPort: 3002, Proto: "tcp", Ours: true},
	)
	r := runOK(t, env)
	expectState(t, r, IDPorts, Ok)
	expectState(t, r, IDPanelPort, Ok)
	x := expectState(t, r, IDNeighbours, Warn)
	if !strings.Contains(x.Detail, "umami (port 3000)") || strings.Contains(x.Detail, "3001") ||
		strings.Contains(x.Detail, "3002") || !strings.Contains(x.Detail, "routing mesh") {
		t.Errorf("%q", x.Detail)
	}

	// The panel not listening is a problem.
	m.file("/proc/net/tcp", tcpHeader+tcpLine(80, 1)+tcpLine(443, 2), 0o444, 0, 0)
	expectState(t, runOK(t, env), IDPanelPort, Refuse)
}

// --https-listen in server.env wins over DATA/front, so that is the port looked at.
func TestPanelPortFollowsTheFlag(t *testing.T) {
	env, m, _, _ := dokploy()
	env.Beside = true
	m.file(serverEnvPath, "SERVERDOCK_FLAGS=--https-listen=:9443\n", 0o644, 0, 0)
	if x := expectState(t, runOK(t, env), IDPanelPort, Ok); x.Title != "Port 9443" {
		t.Errorf("%q", x.Title)
	}
}

func TestGuestFirewall(t *testing.T) {
	const head = "Status: active\n\nTo                         Action      From\n--                         ------      ----\n"
	res := Result{ID: IDFirewall}
	if x := guestFirewall(res, head+"8443/tcp                   ALLOW       Anywhere\n"); x.State != Ok {
		t.Errorf("%+v", x)
	}
	if x := guestFirewall(res, head+"443/tcp                    ALLOW       Anywhere\n"); x.State != Warn || !strings.Contains(x.Detail, "8443") {
		t.Errorf("%+v", x)
	}
}
