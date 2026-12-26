//go:build integration

package agentops

// IPv6 for the app network on a real Docker (plan 0043, E1). The tests need a kernel with
// IPv6; SD_IPV6_REQUIRED=1 makes a host without one fail them instead of skipping (CI sets
// it). Reaching the outside needs an IPv6 default route as well: SD_IPV6_ROUTE_REQUIRED=1.

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

func missing6(t *testing.T, variable, what string) {
	t.Helper()
	if os.Getenv(variable) == "1" {
		t.Fatalf("%s is set and %s", variable, what)
	}
	t.Skipf("NOT TESTED: %s (%s=1 makes this a failure)", what, variable)
}

func it6(t *testing.T) (*dockerapi.Client, string) {
	t.Helper()
	ref := os.Getenv("SD_TEST_APP_IMAGE")
	if ref == "" {
		missing6(t, "SD_IPV6_REQUIRED", "SD_TEST_APP_IMAGE is not set")
	}
	if _, err := os.Stat("/proc/net/if_inet6"); err != nil {
		missing6(t, "SD_IPV6_REQUIRED", "this host's kernel has no IPv6")
	}
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	return docker, ref
}

// it6Start runs an app container on network and returns its global IPv6 address.
func it6Start(t *testing.T, ref, network, name string) string {
	t.Helper()
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	itDocker(t, "run", "-d", "--name", name, "--network", network, ref)
	addr := itDocker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.GlobalIPv6Address}}{{end}}", name)
	if addr == "" {
		t.Fatalf("%s got no IPv6 address", name)
	}
	return addr
}

// it6Get asks the app at addr from the container from: wget's exit code, 0 for an answer.
// Anything else that goes wrong (no container, no wget) fails the test: it is not isolation.
func it6Get(t *testing.T, from, addr string) int {
	t.Helper()
	out, err := it6Ask(from, addr)
	return it6Judge(t, from, addr, out, err)
}

func it6Ask(from, addr string) ([]byte, error) {
	return exec.Command("docker", "exec", from, "wget", "-q", "-T", "3", "-O", "/dev/null", "http://["+addr+"]:8080/cgi-bin/id").CombinedOutput()
}

func it6Judge(t *testing.T, from, addr string, out []byte, err error) int {
	t.Helper()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case strings.Contains(string(out), "bad address"): // never sent, so it says nothing about isolation
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		t.Logf("%s asks %s: %s", from, addr, strings.TrimSpace(string(out)))
		return 1
	}
	t.Fatalf("docker exec %s wget: %v %s", from, err, out)
	return -1
}

// it6Must is for a request that has to be answered: it is tried for about ten seconds, as an
// address can be unusable for a moment after a container starts. A request that must fail is
// never tried again.
func it6Must(t *testing.T, from, addr string) bool {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		if it6Get(t, from, addr) == 0 {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// it6LinkLocal is the link-local address of the container's eth0, with the zone to ask it by
// ("%eth0": BusyBox's wget does not take the "%25" of a URL).
func it6LinkLocal(t *testing.T, name string) string {
	t.Helper()
	out := ""
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		out = itDocker(t, "exec", name, "ip", "-6", "-o", "addr", "show", "dev", "eth0", "scope", "link")
		f := strings.Fields(out)
		for i := range f {
			if f[i] == "inet6" && i+1 < len(f) {
				addr, _, _ := strings.Cut(f[i+1], "/")
				return addr + "%eth0"
			}
		}
	}
	t.Fatalf("%s has no link-local address: %q", name, out)
	return ""
}

func it6Addr(t *testing.T, name string) string {
	t.Helper()
	addr := itDocker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.GlobalIPv6Address}}{{end}}", name)
	if addr == "" {
		t.Fatalf("%s has no IPv6 address", name)
	}
	return addr
}

// it6RestartDocker restarts the Docker the test runs against, when that Docker is a container
// of the machine's own one (the CI's Docker 27 leg), and waits until it answers again.
func it6RestartDocker(t *testing.T, container string) {
	t.Helper()
	outer := func(args ...string) ([]byte, error) {
		cmd := exec.Command("docker", args...)
		cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "DOCKER_HOST=") })
		return cmd.CombinedOutput()
	}
	// Docker gives its containers 10 seconds to stop. The usual limit of a restart is 10 seconds
	// as well: it killed that Docker halfway, which then found its old pid file and did not start.
	if out, err := outer("restart", "-t", "60", container); err != nil {
		t.Fatalf("docker restart %s: %v %s", container, err, out)
	}
	var out []byte
	var err error
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		// The new socket is root's again.
		if out, err = outer("exec", container, "chmod", "0666", "/run/sd/docker.sock"); err == nil {
			if out, err = exec.Command("docker", "version").CombinedOutput(); err == nil {
				return
			}
		}
	}
	logs, _ := outer("logs", "--tail", "20", container)
	t.Fatalf("Docker did not come back: %v %s\n%s", err, out, logs)
}

// Apps cannot reach each other over IPv6, by their global or link-local address, and an app of
// another network cannot reach them; also on a network made again, and after a restart of
// Docker when SD_IPV6_DOCKER_CONTAINER names the container Docker runs in. An existing IPv6
// network is left alone by an ensure without IPv6 (what the release before plan 0043 sends).
// It needs only the kernel's IPv6 and Docker.
func TestIntegrationAppNetworkIPv6Isolation(t *testing.T) {
	docker, ref := it6(t)
	ctx := context.Background()
	name := "sd-43e-" + itRandHex(4)
	spec := dockerapi.NetworkSpec{Name: name, Subnet: itSubnet(t), Subnet6: randomSubnet6(), Labels: map[string]string{LabelInstance: itRandHex(16)}}
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", name, name+"-open").Run() })
	a, b, c, d := name+"-a", name+"-b", name+"-c", name+"-d"

	// Another network, with inter-container traffic on: it is the control for every probe.
	itDocker(t, "network", "create", "--ipv6", "--subnet", randomSubnet6(), name+"-open")
	it6Start(t, ref, name+"-open", c)
	it6Start(t, ref, name+"-open", d)

	probe := func(round string) {
		t.Helper()
		open, addrA, addrB := it6Addr(t, c), it6Addr(t, a), it6Addr(t, b)
		for _, addr := range []string{open, it6LinkLocal(t, c)} {
			if !it6Must(t, d, addr) {
				t.Fatalf("%s: the control request to %s failed, so the test proves nothing", round, addr)
			}
		}
		llA, llB := it6LinkLocal(t, a), it6LinkLocal(t, b)
		if !it6Must(t, a, addrA) || !it6Must(t, a, llA) || !it6Must(t, b, addrB) || !it6Must(t, b, llB) {
			t.Fatalf("%s: an app does not answer itself over IPv6", round)
		}
		// Each of these waits out its three seconds, so they are asked at the same time.
		refused := []struct{ from, addr, what string }{
			{b, addrA, "one app reached another over IPv6"},
			{b, llA, "one app reached another over its link-local address"},
			{d, addrA, "an app of another network reached the app over IPv6"},
		}
		out, errs := make([][]byte, len(refused)), make([]error, len(refused))
		var wg sync.WaitGroup
		for i, r := range refused {
			wg.Go(func() { out[i], errs[i] = it6Ask(r.from, r.addr) })
		}
		wg.Wait()
		for i, r := range refused {
			if it6Judge(t, r.from, r.addr, out[i], errs[i]) == 0 {
				t.Errorf("%s: %s", round, r.what)
			}
		}
		// The askers still ask and answer: the refusals above were not a broken container.
		if !it6Must(t, b, addrB) || !it6Must(t, d, open) {
			t.Fatalf("%s: an asking app stopped answering", round)
		}
	}

	for _, round := range []string{"new", "made again"} {
		n, err := docker.NetworkEnsure(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		if !n.Created || !n.EnableIPv6 || n.Subnet6 != spec.Subnet6 {
			t.Fatalf("%s: %+v", round, n)
		}
		if err := checks.BridgeFilter6(osFiles{}); err != nil {
			t.Error(err) // of this machine, also when Docker runs in a container on it
		}
		old := spec
		old.Subnet6 = ""
		if again, err := docker.NetworkEnsure(ctx, old); err != nil || again.ID != n.ID || !again.EnableIPv6 {
			t.Fatalf("an ensure without IPv6: %+v %v", again, err)
		}
		it6Start(t, ref, name, a)
		it6Start(t, ref, name, b)
		probe(round)
		if dind := os.Getenv("SD_IPV6_DOCKER_CONTAINER"); dind != "" && round == "made again" {
			it6RestartDocker(t, dind)
			itDocker(t, "start", c, d, a, b)
			probe("after a restart of Docker")
		}
		itDocker(t, "rm", "-f", "-v", a, b)
		itDocker(t, "network", "rm", name)
	}
	t.Log("NOT PROVEN by this test: outgoing IPv6, and what other hosts or the host's own programs can reach")
}

// An app's IPv6 traffic is forwarded and takes the server's address, shown with an "outside"
// of the test's own: a network namespace on a veth pair that knows no route back to the apps.
// It needs root or sudo for ip(8). It does not show that the internet is reachable.
func TestIntegrationAppNetworkIPv6OutgoingOwnOutside(t *testing.T) {
	docker, ref := it6(t)
	ctx := context.Background()
	ip := func(args ...string) ([]byte, error) {
		if os.Geteuid() == 0 {
			return exec.Command("ip", args...).CombinedOutput()
		}
		return exec.Command("sudo", append([]string{"-n", "ip"}, args...)...).CombinedOutput()
	}
	id := itRandHex(3)
	ns, near, far := "sd-43e-"+id, "sd43e"+id+"a", "sd43e"+id+"b"
	t.Cleanup(func() { _, _ = ip("netns", "del", ns) }) // takes the pair with it
	if out, err := ip("netns", "add", ns); err != nil {
		missing6(t, "SD_IPV6_REQUIRED", "a network namespace cannot be made here: "+strings.TrimSpace(string(out)))
	}
	t.Cleanup(func() { _, _ = ip("link", "del", near) })
	prefix := netip.MustParsePrefix(randomSubnet6()).Addr().String() // ends in ::
	for _, args := range [][]string{
		{"link", "add", near, "type", "veth", "peer", "name", far},
		{"link", "set", far, "netns", ns},
		{"-6", "addr", "add", prefix + "1/64", "dev", near, "nodad"},
		{"link", "set", near, "up"},
		{"-n", ns, "-6", "addr", "add", prefix + "2/64", "dev", far, "nodad"},
		{"-n", ns, "link", "set", far, "up"},
	} {
		if out, err := ip(args...); err != nil {
			t.Fatalf("ip %v: %v %s", args, err, out)
		}
	}
	name := "sd-43e-out-" + itRandHex(4)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", name).Run() })
	if _, err := docker.NetworkEnsure(ctx, dockerapi.NetworkSpec{Name: name, Subnet: itSubnet(t), Subnet6: randomSubnet6(),
		Labels: map[string]string{LabelInstance: itRandHex(16)}}); err != nil {
		t.Fatal(err)
	}
	it6Start(t, ref, name, name+"-a")
	// An answer arrives only if the request left with an address of the server's side.
	if out, err := exec.Command("docker", "exec", name+"-a", "ping6", "-c", "3", "-W", "3", prefix+"2").CombinedOutput(); err != nil {
		t.Errorf("the app did not reach the test's outside over IPv6: %v %s", err, out)
	}
}

// routeFile is this machine's files with an IPv6 default route on iface added.
type routeFile struct {
	osFiles
	iface string
}

// defaultIface is the interface of this machine's IPv4 default route. CI runners differ in its name.
func defaultIface(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("/proc/net/route")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > 7 && f[1] == "00000000" && f[7] == "00000000" {
			return f[0]
		}
	}
	t.Fatalf("no IPv4 default route:\n%s", b)
	return ""
}

func (r routeFile) ReadFile(name string, limit int) ([]byte, error) {
	if name == "/proc/net/ipv6_route" {
		return []byte(strings.Repeat("0", 32) + " 00 " + strings.Repeat("0", 32) + " 00 fe800000000000000000000000000001 00000400 00000001 00000000 00000003 " + r.iface + "\n"), nil
	}
	return r.osFiles.ReadFile(name, limit)
}

// The real decision ends in a network with IPv6: this machine's own units, daemon.json, pid
// file and kernel settings, and Docker's answers. Only the default route is made up, as a CI
// runner has none.
func TestIntegrationAppNetworkIPv6RealDecision(t *testing.T) {
	docker, _ := it6(t)
	old := hostFS
	hostFS = routeFile{iface: defaultIface(t)}
	t.Cleanup(func() { hostFS = old })
	instance := itRandHex(16)
	h := &handlers{Deps: Deps{Docker: docker, Instance: instance, AppIPv6: true, Data: t.TempDir(), Log: quiet}, network: NetworkName(instance)}
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", h.network).Run() })
	h.initIPv6()
	n, err := h.ensureAppNetwork(context.Background(), dockerapi.NetworkSpec{Name: h.network, Subnet: itSubnet(t), Labels: map[string]string{LabelInstance: instance}})
	if err != nil {
		t.Fatal(err)
	}
	if st := h.ipv6Status(); !n.EnableIPv6 || !st.On || st.Reason != "" {
		t.Errorf("network %+v, status %+v", n, st)
	}
}

// The decision on this host is what its files say: IPv6 when every check passes, else IPv4
// with the reason. This one runs also without IPv6.
func TestIntegrationAppNetworkIPv6Decision(t *testing.T) {
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	ctx := context.Background()
	facts, err := docker.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := checks.IPv6Host(osFiles{}, checks.Engine{Version: facts.Version, API: facts.DaemonAPIVersion, Firewall: facts.FirewallBackend})
	t.Logf("Docker %s; this host: %v", facts.Version, want)
	instance := itRandHex(16)
	h := &handlers{Deps: Deps{Docker: docker, Instance: instance, AppIPv6: true, Data: t.TempDir(), Log: quiet}, network: NetworkName(instance)}
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", h.network).Run() })
	h.initIPv6()
	n, err := h.ensureAppNetwork(ctx, dockerapi.NetworkSpec{Name: h.network, Subnet: itSubnet(t), Labels: map[string]string{LabelInstance: instance}})
	if err != nil {
		t.Fatal(err)
	}
	st := h.ipv6Status()
	if n.EnableIPv6 != st.On || (want != nil) == st.On {
		t.Errorf("network %+v, status %+v, the host: %v", n, st, want)
	}
	if want != nil && !strings.Contains(strings.ToLower(st.Reason), strings.ToLower(want.Error())) {
		t.Errorf("reason %q, want %q", st.Reason, want)
	}
}

// An app reaches the internet over IPv6.
func TestIntegrationAppNetworkIPv6Outgoing(t *testing.T) {
	docker, ref := it6(t)
	ctx := context.Background()
	facts, err := docker.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := checks.IPv6Host(osFiles{}, checks.Engine{Version: facts.Version, API: facts.DaemonAPIVersion, Firewall: facts.FirewallBackend}); err != nil {
		missing6(t, "SD_IPV6_ROUTE_REQUIRED", "this host cannot give apps IPv6: "+err.Error())
	}
	name := "sd-43e-out-" + itRandHex(4)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", name).Run() })
	if _, err := docker.NetworkEnsure(ctx, dockerapi.NetworkSpec{Name: name, Subnet: itSubnet(t), Subnet6: randomSubnet6(),
		Labels: map[string]string{LabelInstance: itRandHex(16)}}); err != nil {
		t.Fatal(err)
	}
	it6Start(t, ref, name, name+"-a")
	// Cloudflare's resolver answers on port 80 by address, so no name is looked up.
	out, err := exec.Command("docker", "exec", name+"-a", "wget", "-S", "-T", "5", "-O", "/dev/null", "http://[2606:4700:4700::1111]/").CombinedOutput()
	if err != nil && !strings.Contains(string(out), "HTTP/") {
		t.Errorf("nothing outside answered over IPv6: %v %s", err, out)
	}
}
