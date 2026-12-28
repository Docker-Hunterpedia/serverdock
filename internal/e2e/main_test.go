package e2e

import (
	"bufio"
	"net"
	"os"
	"os/user"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMain also serves as a helper program: the Docker scenario "accepts but never answers" needs a root process
// that owns /run/docker.sock and never replies (SERVERDOCK_E2E_HELPER=hangsock, run as root), and the server
// buttons' scenario needs a caller of the helpers' sockets under another account (SERVERDOCK_E2E_HELPER=sockclient).
func TestMain(m *testing.M) {
	if os.Getenv("SERVERDOCK_E2E_HELPER") == "hangsock" {
		os.Exit(hangSocket(os.Getenv("SERVERDOCK_E2E_SOCKET")))
	}
	if os.Getenv("SERVERDOCK_E2E_HELPER") == "sockclient" {
		os.Exit(sockClient(os.Getenv("SERVERDOCK_E2E_SOCKET"), os.Getenv("SERVERDOCK_E2E_REQUEST")))
	}
	os.Exit(m.Run())
}

// sockClient sends one request and prints what comes back. SERVERDOCK_E2E_PAD=n adds n spaces to the request;
// SERVERDOCK_E2E_HANGUP=1 goes away after the first line.
func sockClient(path, request string) int {
	c, err := net.DialTimeout("unix", path, 30*time.Second)
	if err != nil {
		os.Stderr.WriteString("sockclient: " + err.Error() + "\n")
		return 3
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(4 * time.Minute))
	pad, _ := strconv.Atoi(os.Getenv("SERVERDOCK_E2E_PAD"))
	// A helper that refuses the caller closes without reading: that the write fails says nothing.
	_, _ = c.Write([]byte(request + strings.Repeat(" ", pad)))
	_ = c.(*net.UnixConn).CloseWrite()
	in := bufio.NewReader(c)
	for {
		line, err := in.ReadString('\n')
		os.Stdout.WriteString(line)
		if err != nil || os.Getenv("SERVERDOCK_E2E_HANGUP") == "1" {
			return 0
		}
	}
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
