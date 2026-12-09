package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// procSockets returns, for one process, the inodes of its open sockets.
func procSocketInodes(t *testing.T, pid int) map[string]bool {
	t.Helper()
	ents, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, e := range ents {
		l, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%s", pid, e.Name()))
		if err == nil && strings.HasPrefix(l, "socket:[") {
			out[strings.TrimSuffix(strings.TrimPrefix(l, "socket:["), "]")] = true
		}
	}
	return out
}

// netEntries lists the rows of /proc/PID/net/NAME that belong to the given inodes: local port and state.
func netEntries(t *testing.T, pid int, name string, inodes map[string]bool) (ports []int, states []string) {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", pid, name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 10 || !inodes[f[9]] {
			continue
		}
		_, p, ok := strings.Cut(f[1], ":")
		if !ok {
			t.Fatalf("unreadable row in %s: %q", name, line)
		}
		n, err := strconv.ParseUint(p, 16, 32)
		if err != nil {
			t.Fatalf("unreadable port in %s: %q", name, line)
		}
		ports = append(ports, int(n))
		states = append(states, f[3])
	}
	return ports, states
}

// TestReleaseBinaryHoldsOnly80And443 is SEC12 (plan 0009): the server holds TCP listeners on the two
// configured ports (80 and 443 on a real host) and nothing else: no other TCP listener, no UDP socket
// (so no HTTP/3 and no debug port), no raw socket. It reads the process's own socket table in /proc.
//
//   - By default it builds the binary and uses two free high ports, so it runs anywhere on Linux.
//   - SERVERDOCK_RELEASE_BINARY=/path runs that binary instead (CI and the maintainer give it the
//     release build, dist/serverdock-linux-amd64).
//   - SERVERDOCK_SEC12_REAL_PORTS=1 uses the real ports 80 and 443 (needs root or the capability and
//     both ports free: a throwaway VM or the release preflight host).
func TestReleaseBinaryHoldsOnly80And443(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	if testing.Short() && os.Getenv("SERVERDOCK_RELEASE_BINARY") == "" {
		t.Skip("builds the binary")
	}
	bin := os.Getenv("SERVERDOCK_RELEASE_BINARY")
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "serverdock")
		buildTo(t, repoRoot(t), bin)
	}
	httpPort, httpsPort := 0, 0
	if os.Getenv("SERVERDOCK_SEC12_REAL_PORTS") == "1" {
		httpPort, httpsPort = 80, 443
	} else {
		var ls []net.Listener
		for i := 0; i < 2; i++ {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ls = append(ls, l)
		}
		httpPort, httpsPort = ls[0].Addr().(*net.TCPAddr).Port, ls[1].Addr().(*net.TCPAddr).Port
		for _, l := range ls {
			l.Close()
		}
	}
	data := t.TempDir()
	if err := os.Chmod(data, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "server", "--data", data, "--listen", fmt.Sprintf(":%d", httpPort), "--https-listen", fmt.Sprintf(":%d", httpsPort),
		"--docker-socket", "/nonexistent/serverdock-sec12.sock")
	var logs syncLog
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
	})

	listeners := func() (tcp []int, other []string) {
		in := procSocketInodes(t, cmd.Process.Pid)
		for _, name := range []string{"tcp", "tcp6"} {
			ports, states := netEntries(t, cmd.Process.Pid, name, in)
			for i, p := range ports {
				if states[i] == "0A" { // TCP_LISTEN
					tcp = append(tcp, p)
				}
			}
		}
		for _, name := range []string{"udp", "udp6", "udplite", "udplite6", "raw", "raw6"} {
			ports, _ := netEntries(t, cmd.Process.Pid, name, in)
			for _, p := range ports {
				other = append(other, fmt.Sprintf("%s:%d", name, p))
			}
		}
		sort.Ints(tcp)
		return tcp, other
	}
	want := map[int]bool{httpPort: true, httpsPort: true}
	deadline := time.Now().Add(40 * time.Second)
	for {
		select {
		case <-done:
			t.Fatalf("the server exited before it listened:\n%s", logs.String())
		default:
		}
		tcp, _ := listeners()
		got := map[int]bool{}
		for _, p := range tcp {
			got[p] = true
		}
		if got[httpPort] && got[httpsPort] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server did not listen on %d and %d (listening: %v):\n%s", httpPort, httpsPort, tcp, logs.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Let start-up finish (a late listener would show up here), then look twice.
	for i := 0; i < 2; i++ {
		time.Sleep(1500 * time.Millisecond)
		tcp, other := listeners()
		for _, p := range tcp {
			if !want[p] {
				t.Errorf("TCP listener on port %d: only %d and %d are allowed", p, httpPort, httpsPort)
			}
		}
		if len(other) > 0 {
			t.Errorf("sockets that are not TCP listeners: %v (no UDP, no raw)", other)
		}
	}
}

// syncLog collects a child's output; the test reads it while the child still writes.
type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncLog) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncLog) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
