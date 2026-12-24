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
	"strings"
	"testing"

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
	out, err := exec.Command("docker", "exec", from, "wget", "-q", "-T", "3", "-O", "/dev/null", "http://["+addr+"]:8080/cgi-bin/id").CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return 1
	}
	t.Fatalf("docker exec %s wget: %v %s", from, err, out)
	return -1
}

// it6LinkLocal is the link-local address of the container's eth0, with the zone to ask it by.
func it6LinkLocal(t *testing.T, name string) string {
	t.Helper()
	f := strings.Fields(itDocker(t, "exec", name, "ip", "-6", "-o", "addr", "show", "dev", "eth0", "scope", "link"))
	for i := range f {
		if f[i] == "inet6" && i+1 < len(f) {
			addr, _, _ := strings.Cut(f[i+1], "/")
			return addr + "%25eth0"
		}
	}
	t.Fatalf("%s has no link-local address: %q", name, f)
	return ""
}

// Apps cannot reach each other over IPv6, by their global or link-local address, also on a
// network made again; an existing IPv6 network is left alone by an ensure without IPv6 (what
// the release before plan 0043 sends). It needs only the kernel's IPv6 and Docker.
func TestIntegrationAppNetworkIPv6Isolation(t *testing.T) {
	docker, ref := it6(t)
	ctx := context.Background()
	name := "sd-43e-" + itRandHex(4)
	spec := dockerapi.NetworkSpec{Name: name, Subnet: itSubnet(t), Subnet6: randomSubnet6(), Labels: map[string]string{LabelInstance: itRandHex(16)}}
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", name, name+"-open").Run() })

	// The control: with inter-container traffic on, the same requests are answered.
	itDocker(t, "network", "create", "--ipv6", "--subnet", randomSubnet6(), name+"-open")
	open := it6Start(t, ref, name+"-open", name+"-c")
	it6Start(t, ref, name+"-open", name+"-d")
	if it6Get(t, name+"-d", open) != 0 {
		t.Fatal("the control request failed, so the test proves nothing")
	}
	linkLocal := it6Get(t, name+"-d", it6LinkLocal(t, name+"-c")) == 0
	if !linkLocal {
		t.Error("the link-local control request failed, so link-local isolation is NOT PROVEN")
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
			t.Error(err)
		}
		old := spec
		old.Subnet6 = ""
		if again, err := docker.NetworkEnsure(ctx, old); err != nil || again.ID != n.ID || !again.EnableIPv6 {
			t.Fatalf("an ensure without IPv6: %+v %v", again, err)
		}
		a := it6Start(t, ref, name, name+"-a")
		b := it6Start(t, ref, name, name+"-b")
		if it6Get(t, name+"-a", a) != 0 || it6Get(t, name+"-b", b) != 0 {
			t.Fatalf("%s: an app does not answer itself over IPv6", round)
		}
		if it6Get(t, name+"-b", a) == 0 {
			t.Errorf("%s: one app reached another over IPv6", round)
		}
		if linkLocal && it6Get(t, name+"-b", it6LinkLocal(t, name+"-a")) == 0 {
			t.Errorf("%s: one app reached another over its link-local address", round)
		}
		// b still asks and answers: the refusals above were not a broken container.
		if it6Get(t, name+"-b", b) != 0 {
			t.Fatalf("%s: the asking app stopped answering", round)
		}
		itDocker(t, "rm", "-f", "-v", name+"-a", name+"-b")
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
	h := &handlers{Deps: Deps{Docker: docker, Instance: instance, AppIPv6: true, Log: quiet}, network: NetworkName(instance)}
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
