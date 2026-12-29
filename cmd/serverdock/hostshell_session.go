package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// The session process: one per connection, started by systemd as root. It checks the caller
// and the account, starts the shell, and gives up root before it reads the first byte the
// panel sends. The frames are those of the app terminal (agentops TTY*). A refusal is one
// JSON line instead of frames. Nothing that is typed or shown is kept or logged.

// Why no shell was opened: the value of "refused".
const (
	shellRefusedOff     = "not_enabled"
	shellRefusedAccount = "account_not_usable"
	shellRefusedRoot    = "account_can_become_root"
	shellRefusedFailed  = "failed"
)

// ptyShell is one running shell and its pseudo-terminal.
type ptyShell interface {
	io.ReadWriteCloser
	Resize(cols, rows int) error
	// Exited is closed when the shell itself has ended.
	Exited() <-chan struct{}
	// Kill ends the shell's process group: HUP, then KILL.
	Kill()
}

// sessionSys is what the session needs of the system; a test fakes it.
type sessionSys struct {
	PeerUID func() (int, error)
	Start   func(a shellAccount) (ptyShell, error)
	Drop    func(a shellAccount) error
}

// shellQueue is how much input the shell may not have taken yet; more is dropped, and said,
// so that the reader never waits for the shell.
const shellQueue = 64 << 10

var (
	// shellDrain is how long output is still read after the shell has ended: a program left
	// in the background holds the terminal open.
	shellDrain = time.Second
	// shellPeerWait is how long the session waits for the panel's end frame after its own.
	shellPeerWait = 5 * time.Second
)

// runHostSession serves one connection. log goes to the journal.
func runHostSession(ctx context.Context, e *installEnv, conn io.ReadWriteCloser, sys sessionSys, log func(string, ...any)) int {
	defer conn.Close()
	if e.EUID != e.RootUID {
		log("host-shell-session: it must be started by systemd as root")
		return 1
	}
	svc, ok, err := e.LookupUser(serviceUser)
	peer, perr := sys.PeerUID()
	if err != nil || !ok || perr != nil || peer != svc.UID {
		// Not the panel: not a byte goes back, and none is read.
		log("host-shell-session: refused a caller that is not the user %s (uid %d)", serviceUser, peer)
		return 1
	}
	refuse := func(code string, err error) int {
		log("host-shell-session: no shell was opened: %s: %v", code, err)
		b, _ := json.Marshal(map[string]string{"refused": code})
		_, _ = conn.Write(append(b, '\n'))
		return 1
	}
	cfg, err := e.readHostShellConfig()
	if err != nil {
		return refuse(shellRefusedOff, err)
	}
	acct, err := e.shellAccountFor(cfg.User)
	if err != nil {
		return refuse(shellRefusedAccount, err)
	}
	if why := e.canBecomeRoot(ctx, acct); len(why) > 0 && !cfg.AllowRoot {
		return refuse(shellRefusedRoot, errorString(strings.Join(why, "; ")))
	}
	sh, err := sys.Start(acct)
	if err != nil {
		return refuse(shellRefusedFailed, err)
	}
	// Before the first read: no root process parses what the panel sends, unless root was
	// the account chosen.
	if err := sys.Drop(acct); err != nil {
		sh.Kill()
		_ = sh.Close()
		return refuse(shellRefusedFailed, err)
	}
	log("host-shell: a shell was opened as %s", acct.Name)
	pumpShell(conn, sh)
	log("host-shell: the shell of %s ended", acct.Name)
	return 0
}

type errorString string

func (s errorString) Error() string { return string(s) }

// pumpShell passes the bytes between the connection and the shell until either ends, then
// ends the other.
func pumpShell(conn io.ReadWriteCloser, sh ptyShell) {
	var mu sync.Mutex // conn has two writers: output and notices
	write := func(typ byte, p []byte) error {
		mu.Lock()
		defer mu.Unlock()
		return agentops.WriteTTYFrame(conn, typ, p)
	}
	_ = write(agentops.TTYStarted, nil)

	panelDone := make(chan struct{}) // the panel's frames have ended
	go func() {
		defer close(panelDone)
		feedShell(conn, sh, write)
	}()
	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		buf := make([]byte, agentops.TTYMaxPayload)
		for {
			n, err := sh.Read(buf)
			if n > 0 && write(agentops.TTYData, buf[:n]) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}()

	select {
	case <-panelDone: // End, or the connection is gone
	case <-outputDone:
	case <-sh.Exited():
		select {
		case <-outputDone:
		case <-panelDone:
		case <-time.After(shellDrain):
		}
	}
	sh.Kill()
	_ = sh.Close()
	select {
	case <-outputDone:
	case <-time.After(shellPeerWait):
		_ = conn.Close() // a write that nobody reads
		<-outputDone
	}
	_ = write(agentops.TTYEnd, nil)
	select {
	case <-panelDone:
	case <-time.After(shellPeerWait):
		_ = conn.Close()
		<-panelDone
	}
}

// feedShell reads the panel's frames and gives input and sizes, in order, to the shell. It
// returns at the end frame or when the connection ends.
func feedShell(conn io.Reader, sh ptyShell, write func(byte, []byte) error) {
	type item struct {
		p    []byte
		size agentops.TTYSize // when p is nil
	}
	queue := make(chan item, 1024)
	var queued atomic.Int64
	go func() {
		for i := range queue {
			if i.p == nil {
				_ = sh.Resize(i.size.Cols, i.size.Rows)
				continue
			}
			_, _ = sh.Write(i.p) // after an error the rest goes nowhere either
			queued.Add(-int64(len(i.p)))
		}
	}()
	defer close(queue) // the writer ends when the shell is closed; nothing waits for it
	dropping := false
	buf := make([]byte, agentops.TTYMaxPayload)
	for {
		typ, p, err := agentops.ReadTTYFrame(conn, buf)
		if err != nil {
			return
		}
		switch typ {
		case agentops.TTYData, agentops.TTYAnswer:
			if len(p) == 0 {
				continue
			}
			fits := queued.Load()+int64(len(p)) <= shellQueue
			if fits {
				queued.Add(int64(len(p)))
				select {
				case queue <- item{p: bytes.Clone(p)}:
				default:
					queued.Add(-int64(len(p)))
					fits = false
				}
			}
			if !fits && !dropping {
				// Not from this goroutine: a panel that does not read must not stop it.
				go func() { _ = write(agentops.TTYNotice, nil) }()
			}
			dropping = !fits
		case agentops.TTYResize:
			if s, err := agentops.ParseTTYSize(p); err == nil {
				select {
				case queue <- item{size: s}:
				default: // the next one says the size again
				}
			}
		case agentops.TTYEnd:
			return
		}
	}
}

// shellEnv is the shell's whole environment: nothing of the service's or the wrapper's.
func shellEnv(a shellAccount) []string {
	p := "/usr/local/bin:/usr/bin:/bin:/usr/local/games:/usr/games"
	if a.UID == 0 {
		p = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	return []string{"HOME=" + a.Home, "USER=" + a.Name, "LOGNAME=" + a.Name, "SHELL=" + a.Shell,
		"PATH=" + p, "TERM=xterm-256color", "LANG=C.UTF-8",
		// `admin reset-login` refuses in here: the reset would end this terminal.
		serverTerminalEnv + "=1"}
}

// killGroup ends a process group, HUP first as a lost terminal does.
func killGroup(pid int, exited <-chan struct{}) {
	_ = syscall.Kill(-pid, syscall.SIGHUP)
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

// stdinConn is the connection systemd passed as standard input.
func stdinSocket() *os.File { return os.NewFile(0, "host-shell socket") }
