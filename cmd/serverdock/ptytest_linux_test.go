//go:build linux

package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

// A pseudo-terminal for the sshd container tests (plan 0034 D4): ssh -t needs a terminal on its
// standard input, and sudo asks for the password through it. The helper uses /dev/ptmx and ioctls
// from golang.org/x/sys/unix (already a dependency); it adds no module.

// testPTY is one master/slave pair. The slave goes to ssh as its standard input.
type testPTY struct {
	master, slave *os.File
}

func newTestPTY(t *testing.T) *testPTY {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open /dev/ptmx: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(m.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		m.Close()
		t.Fatalf("unlock the pseudo-terminal: %v", err)
	}
	n, err := unix.IoctlGetInt(int(m.Fd()), unix.TIOCGPTN)
	if err != nil {
		m.Close()
		t.Fatalf("pseudo-terminal number: %v", err)
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		m.Close()
		t.Fatalf("open the pseudo-terminal slave: %v", err)
	}
	p := &testPTY{master: m, slave: s}
	// Whatever the terminal itself echoes is read and dropped, so a full buffer never blocks.
	go io.Copy(io.Discard, m)
	t.Cleanup(func() { s.Close(); m.Close() })
	return p
}

// promptWriter is the standard output of stage B. It keeps what the command printed and, the first
// time the exact sudo prompt for the user appears, types the password once into the terminal. A
// second prompt (a wrong password) is counted, never answered. With an empty password no prompt is
// expected at all (a NOPASSWD user must not be asked).
type promptWriter struct {
	mu       sync.Mutex
	pty      *testPTY
	prompt   string
	password string
	buf      strings.Builder
	sent     bool
	prompts  int
	writeErr error
}

func newPromptWriter(p *testPTY, user, password string) *promptWriter {
	return &promptWriter{pty: p, prompt: "[sudo] password for " + user, password: password}
}

func (w *promptWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(b)
	w.prompts = strings.Count(w.buf.String(), w.prompt)
	if w.prompts > 0 && !w.sent && w.password != "" {
		w.sent = true
		if _, err := w.pty.master.WriteString(w.password + "\n"); err != nil {
			w.writeErr = err
		}
	}
	return len(b), nil
}

func (w *promptWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// check fails the test unless sudo asked exactly once (wantPrompt) or never.
func (w *promptWriter) check(t *testing.T, wantPrompt bool) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.writeErr != nil {
		t.Errorf("typing into the pseudo-terminal failed: %v", w.writeErr)
	}
	switch {
	case wantPrompt && w.prompts != 1:
		t.Errorf("sudo asked for the password %d times, want exactly 1", w.prompts)
	case !wantPrompt && w.prompts != 0:
		t.Errorf("sudo asked for a password %d times, want never", w.prompts)
	}
}
