//go:build integration

package dockerapi

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Plan 0043, D: what dropping NET_RAW stops, and what it costs. Needs Docker on this
// machine; the Debian and Ubuntu cases also need their package servers.

func sh(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func must(t *testing.T, args ...string) string {
	t.Helper()
	out, err := sh(args...)
	if err != nil {
		t.Fatalf("docker %v: %v: %s", args, err, out)
	}
	return out
}

// Ping keeps working where its file asks for no capability (Docker sets
// ping_group_range). Where the file carries cap_net_raw the kernel refuses to start it.
func TestRealDockerPingWithoutNetRaw(t *testing.T) {
	for _, d := range []struct{ name, base, install string }{
		{"alpine", "alpine:latest", ""},
		{"debian", "debian:stable-slim", "apt-get update -qq && apt-get install -y -qq iputils-ping libcap2-bin"},
		{"ubuntu", "ubuntu:24.04", "apt-get update -qq && apt-get install -y -qq iputils-ping libcap2-bin"},
	} {
		t.Run(d.name, func(t *testing.T) {
			image, caps := d.base, ""
			if d.install != "" {
				image = "sd-43s-ping-" + d.name
				build := exec.Command("docker", "build", "-q", "--network=host", "-t", image, "-")
				build.Stdin = strings.NewReader("FROM " + d.base + "\nRUN " + d.install + "\n")
				if out, err := build.CombinedOutput(); err != nil {
					t.Skipf("ping cannot be installed here: %s", out)
				}
				t.Cleanup(func() { _, _ = sh("rmi", image) })
				caps = must(t, "run", "--rm", image, "getcap", "/usr/bin/ping")
			}
			out, err := sh("run", "--rm", "--cap-drop", "NET_RAW", image, "ping", "-c1", "-W2", "127.0.0.1")
			asks := strings.Contains(caps, "cap_net_raw")
			t.Logf("%s: file capability %q, without NET_RAW: %v", d.name, caps, err)
			switch {
			case asks && (err == nil || !strings.Contains(out, "operation not permitted")):
				t.Errorf("a ping that asks for the capability started: %v %s", err, out)
			case !asks && err != nil:
				t.Errorf("ping does not work without NET_RAW: %v %s", err, out)
			}
		})
	}
}

// On one bridge with inter-container traffic off, a container with NET_RAW can take
// another's address over in this machine's neighbor table; without it, it cannot.
func TestRealDockerARPNeedsNetRaw(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "arpspoof")
	build := exec.Command("go", "build", "-o", bin, "./testdata/arpspoof")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %s", out)
	}
	const network, victim, attacker = "sd-43s-arp", "sd-43s-arp-victim", "sd-43s-arp-attacker"
	clean := func() {
		_, _ = sh("rm", "-f", victim, attacker)
		_, _ = sh("network", "rm", network)
	}
	clean()
	t.Cleanup(clean)
	must(t, "network", "create", "-o", "com.docker.network.bridge.enable_icc=false", network)
	must(t, "run", "-d", "--name", victim, "--network", network, "--cap-drop", "NET_RAW", "busybox:1", "sleep", "300")
	addr := must(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{.MacAddress}}{{end}}", victim)
	ip, mac, _ := strings.Cut(addr, " ")
	gateway := must(t, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Gateway}}", network)

	// neighbor is the address this machine records for the victim. It only reads: a
	// connection after the attack would make the kernel question the entry again.
	neighbor := func() string {
		table, err := os.ReadFile("/proc/net/arp")
		if err != nil {
			t.Skip("no neighbor table to read")
		}
		for _, line := range strings.Split(string(table), "\n") {
			if f := strings.Fields(line); len(f) > 3 && f[0] == ip {
				return f[3]
			}
		}
		return ""
	}
	if c, err := net.DialTimeout("tcp", ip+":9", time.Second); err == nil { // makes the entry
		c.Close()
	}
	if got := neighbor(); got != mac {
		t.Skipf("this machine does not reach the containers itself (entry %q, want %q)", got, mac)
	}
	create := func(drop ...string) {
		_, _ = sh("rm", "-f", attacker)
		args := append([]string{"create", "--name", attacker, "--network", network}, drop...)
		must(t, append(args, "busybox:1", "/arpspoof", ip, gateway)...)
		must(t, "cp", bin, attacker+":/arpspoof")
	}

	// After the drop: no raw socket, and the entry stays.
	create("--cap-drop", "NET_RAW")
	out, err := sh("start", "-a", attacker)
	if err == nil || !strings.Contains(out, "operation not permitted") {
		t.Fatalf("a raw socket was opened without NET_RAW: %v %s", err, out)
	}
	c := New(DefaultSocket)
	t.Cleanup(c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	info, err := c.ContainerInspect(ctx, attacker)
	if err != nil || !slices.ContainsFunc(info.CapDrop, func(s string) bool { return strings.HasSuffix(s, "NET_RAW") }) {
		t.Fatalf("the inspect does not report the drop: %v %v", info.CapDrop, err)
	}
	if got := neighbor(); got != mac {
		t.Fatalf("the entry moved to %s", got)
	}
	// Before the drop, as Docker makes containers: the address is taken over. The entry is
	// read while the attacker sends, because a later ARP message of the victim takes it back.
	// A spoof is a race that an attacker repeats, so this one has three tries.
	for try := 1; ; try++ {
		create()
		var runErr error
		done := make(chan struct{})
		go func() {
			defer close(done)
			out, runErr = sh("start", "-a", attacker)
		}()
		var seen []string // every address the entry showed
		for running := true; running; {
			select {
			case <-done:
				running = false
			case <-time.After(20 * time.Millisecond):
			}
			if got := neighbor(); !slices.Contains(seen, got) {
				seen = append(seen, got)
			}
		}
		_, forged, sent := strings.Cut(out, "sent ")
		if runErr != nil || !sent {
			t.Fatalf("attacker: %v %s", runErr, out)
		}
		if slices.Contains(seen, forged) {
			return
		}
		table, _ := os.ReadFile("/proc/net/arp")
		t.Logf("try %d: the entry showed %v, never the attacker's %s\n%s", try, seen, forged, table)
		if try == 3 {
			t.Fatalf("the entry never became the attacker's (victim %s): the attack this guards against did not work", mac)
		}
	}
}
