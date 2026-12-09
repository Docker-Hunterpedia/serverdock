package e2e

import (
	"net"
	"os"
	"os/user"
	"strconv"
	"testing"
	"time"
)

// TestMain also serves as a helper program: the Docker scenario "accepts but never answers" needs a root process
// that owns /run/docker.sock and never replies. The test binary is run as root with SERVERDOCK_E2E_HELPER=hangsock.
func TestMain(m *testing.M) {
	if os.Getenv("SERVERDOCK_E2E_HELPER") == "hangsock" {
		os.Exit(hangSocket(os.Getenv("SERVERDOCK_E2E_SOCKET")))
	}
	os.Exit(m.Run())
}

// hangSocket listens on a unix socket (mode 0660, group docker), accepts every connection and says nothing, until killed.
func hangSocket(path string) int {
	if path == "" {
		path = "/run/docker.sock"
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		os.Stderr.WriteString("hangsock: " + err.Error() + "\n")
		return 1
	}
	defer os.Remove(path)
	_ = os.Chmod(path, 0o660)
	if g, err := user.LookupGroup("docker"); err == nil {
		if gid, err := strconv.Atoi(g.Gid); err == nil {
			_ = os.Chown(path, 0, gid)
		}
	}
	// Every accepted connection is kept in this slice: a connection nothing refers to is closed when the garbage
	// collector finalizes it, and the server would then see an answer (an end of file) instead of silence.
	var held []net.Conn
	for {
		c, err := ln.Accept()
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		held = append(held, c) // held open and never read from or written to
	}
}
