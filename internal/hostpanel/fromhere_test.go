package hostpanel

import (
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

// Keep's sign-in is one from "a new window on your computer": not from this server or from a
// container on it, as a panel that signs in to its own host with a key does.
func TestSSHSignInFromThisServer(t *testing.T) {
	own := []netip.Prefix{netip.MustParsePrefix("203.0.113.5/32"), netip.MustParsePrefix("2001:db8::5/128"),
		netip.MustParsePrefix("172.17.0.0/16"), netip.MustParsePrefix("10.0.1.0/24")}
	for addr, want := range map[string]bool{
		"127.0.0.1": true, "::1": true, "::ffff:127.0.0.1": true, "203.0.113.5": true, "2001:db8::5": true,
		"172.17.0.3": true, "::ffff:172.17.0.3": true, "10.0.1.9": true, "fe80::1%eth0": false,
		"198.51.100.7": false, "203.0.113.6": false, "10.0.2.9": false, "not an address": true,
	} {
		if got := addressAmong(addr, own); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
	c := SSHChange{BootID: "a", LoadNS: 1000, Provers: []SSHProver{{Account: "root", Fingerprints: []string{"SHA256:x"}}}}
	k := func(mono int64, addr string) KeySignIn {
		return KeySignIn{Boot: "a", Mono: mono, PID: 2, Account: "root", Address: addr, Fingerprint: "SHA256:x"}
	}
	here := func(a string) bool { return addressAmong(a, own) }
	if proof, other := newSignIns(c, []KeySignIn{k(5, "172.17.0.3")}, here); proof != nil || other == nil {
		t.Errorf("a container's sign-in: proof %v, other %v", proof, other)
	}
	if proof, _ := newSignIns(c, []KeySignIn{k(5, "198.51.100.7"), k(6, "172.17.0.3")}, here); proof == nil || proof.Address != "198.51.100.7" {
		t.Errorf("the owner's sign-in: %v", proof)
	}
}

// A bridge with a network card among its ports carries other machines, not this server's
// containers: their sign-ins count.
func TestContainerBridge(t *testing.T) {
	sys := t.TempDir()
	for _, d := range []string{"br-apps/bridge", "br-apps/brif/veth1a", "br-apps/brif/veth2b", "docker0/bridge", "docker0/brif",
		"br0/bridge", "br0/brif/eth0", "br0/brif/veth9", "eth0"} {
		if err := os.MkdirAll(filepath.Join(sys, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]bool{"br-apps": true, "docker0": true, "br0": false, "eth0": false, "gone": false} {
		if got := containerBridge(sys, name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
