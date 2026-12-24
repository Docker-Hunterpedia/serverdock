package forward

import (
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A peer whose packets no longer arrive is found: an idle one by keepalive, on both sides,
// one with data or window probes under way by the kernel's own limit. Packets are dropped
// in a network namespace of the test's own, so this needs the right to make one (root) and
// iptables; without them it is skipped.
func TestDeadPeers(t *testing.T) {
	const inside = "FORWARD_TEST_NETNS"
	if os.Getenv(inside) == "" {
		if _, err := exec.LookPath("iptables"); err != nil || os.Getuid() != 0 {
			t.Skip("needs root and iptables")
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestDeadPeers$", "-test.v")
		cmd.Env = append(os.Environ(), inside+"=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNET}
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil {
			t.Skip("no network namespace:", err)
		}
		for line := range strings.Lines(string(out)) {
			if strings.Contains(line, "ended after") || strings.Contains(line, "SKIP") {
				t.Log(strings.TrimSpace(line))
			}
		}
		if err != nil || !strings.Contains(string(out), "PASS") {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	loopbackUp(t)
	// The kernel gives up after 3 unanswered retransmissions or probes here, not 15.
	if err := os.WriteFile("/proc/sys/net/ipv4/tcp_retries2", []byte("3"), 0o600); err != nil {
		t.Skip("the kernel's limit cannot be set here:", err)
	}
	drop := func(port int) {
		for _, side := range []string{"--sport", "--dport"} {
			if out, err := exec.Command("iptables", "-A", "INPUT", "-p", "tcp", side, strconv.Itoa(port), "-j", "DROP").CombinedOutput(); err != nil {
				t.Fatalf("iptables: %v %s", err, out)
			}
		}
	}
	for name, c := range map[string]struct {
		// idle leaves nothing under way; reads is whether the client takes what is sent.
		idle, reads, targetDies bool
	}{
		"an idle client":                {idle: true},
		"an idle target":                {idle: true, targetDies: true},
		"a client with data under way":  {reads: true},
		"a client with a closed window": {},
	} {
		t.Run(name, func(t *testing.T) {
			start := make(chan struct{})
			from := make(chan int, 1)
			g := newTarget(t, func(s *net.TCPConn) {
				from <- s.RemoteAddr().(*net.TCPAddr).Port
				if c.idle {
					echo(s)
					return
				}
				b := make([]byte, 64<<10)
				<-start
				for {
					if _, err := s.Write(b); err != nil {
						return
					}
					if c.reads {
						time.Sleep(10 * time.Millisecond)
					}
				}
			})
			m, port := rig(t, Options{}), freePort(t)
			if c.idle { // the others must be found without it
				m.t.keepalive = quickKeepalive
			}
			apply(t, m, Config{Forwards: []Forward{{Proto: TCP, Port: port, Target: g.addr, Allow: []netip.Prefix{local}}}})
			client := open(t, port)
			dialled := <-from
			if c.idle && !works(client) {
				t.Fatal("not forwarded")
			}
			if c.reads {
				go func() { _, _ = io.Copy(io.Discard, client) }()
			}
			if !c.idle {
				close(start)
				time.Sleep(time.Second) // data flows, or the window closes
			}
			if m.Stats()[0].Active != 1 {
				t.Fatal("not held")
			}
			began := time.Now()
			if c.targetDies {
				drop(dialled)
			} else {
				drop(client.LocalAddr().(*net.TCPAddr).Port)
			}
			for m.Stats()[0].Active != 0 {
				if time.Since(began) > 90*time.Second {
					t.Fatal("a dead peer is still held")
				}
				time.Sleep(100 * time.Millisecond)
			}
			t.Logf("ended after %s", time.Since(began).Round(time.Second))
		})
	}
}

func loopbackUp(t *testing.T) {
	t.Helper()
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		t.Fatal(err)
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr); err != nil {
		t.Fatal(err)
	}
}
