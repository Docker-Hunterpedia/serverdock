//go:build integration

package agentops

// IPv6 for the app network on a real Docker (plan 0043, E1). The tests need a kernel with
// IPv6; SD_IPV6_REQUIRED=1 makes a host without one fail them instead of skipping (CI sets
// it). Reaching the outside needs an IPv6 default route as well: SD_IPV6_ROUTE_REQUIRED=1.

import (
	"context"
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

func it6Get(from, addr string) error {
	return exec.Command("docker", "exec", from, "wget", "-q", "-T", "3", "-O", "/dev/null", "http://["+addr+"]:8080/cgi-bin/id").Run()
}

// Apps cannot reach each other over IPv6, and an existing IPv6 network is left alone by an
// ensure without IPv6 (what the release before plan 0043 sends).
func TestIntegrationAppNetworkIPv6Isolation(t *testing.T) {
	docker, ref := it6(t)
	ctx := context.Background()
	name := "sd-43e-" + itRandHex(4)
	spec := dockerapi.NetworkSpec{Name: name, Subnet: itSubnet(t), Subnet6: randomSubnet6(), Labels: map[string]string{LabelInstance: itRandHex(16)}}
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", name, name+"-open").Run() })
	n, err := docker.NetworkEnsure(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if !n.EnableIPv6 || n.Subnet6 != spec.Subnet6 {
		t.Fatalf("%+v", n)
	}
	if err := checks.BridgeFilter6(osFiles{}); err != nil {
		t.Error(err)
	}
	old := spec
	old.Subnet6 = ""
	if again, err := docker.NetworkEnsure(ctx, old); err != nil || again.ID != n.ID || !again.EnableIPv6 {
		t.Fatalf("an ensure without IPv6: %+v %v", again, err)
	}

	// The control: with inter-container traffic on, the same request is answered.
	itDocker(t, "network", "create", "--ipv6", "--subnet", randomSubnet6(), name+"-open")
	open := it6Start(t, ref, name+"-open", name+"-c")
	it6Start(t, ref, name+"-open", name+"-d")
	if err := it6Get(name+"-d", open); err != nil {
		t.Fatalf("the control request failed, so the test proves nothing: %v", err)
	}
	a := it6Start(t, ref, name, name+"-a")
	it6Start(t, ref, name, name+"-b")
	if err := it6Get(name+"-a", a); err != nil {
		t.Fatalf("the app does not answer itself over IPv6: %v", err)
	}
	if it6Get(name+"-b", a) == nil {
		t.Error("one app reached another over IPv6")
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
	want := checks.IPv6Host(osFiles{}, facts.Version)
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

// An app reaches the outside over IPv6.
func TestIntegrationAppNetworkIPv6Outgoing(t *testing.T) {
	docker, ref := it6(t)
	ctx := context.Background()
	facts, err := docker.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := checks.IPv6Host(osFiles{}, facts.Version); err != nil {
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
