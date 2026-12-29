package checks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
)

// Every input of a check goes through one of the interfaces below, so a test uses a
// fake root and never touches the machine it runs on. Nothing here runs at load.

// The file system is hostbase's, which the root helper of a connected server links without
// the rest of this package.
type (
	FileInfo = hostbase.FileInfo
	FS       = hostbase.FS
	OSFS     = hostbase.OSFS
)

// ErrTooLarge is returned by FS.ReadFile when a file is bigger than the limit.
var ErrTooLarge = hostbase.ErrTooLarge

// ErrPermission is what a Docker adapter returns when the daemon's socket may not be
// opened by this user; the check then says "unknown", not "refused".
var ErrPermission = errors.New("permission denied")

// ErrNotFound is what a Runner returns when the program is not installed.
var ErrNotFound = errors.New("program not found")

// Runner runs a program with a fixed PATH, no shell and no stdin.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// DockerFacts is what the Docker check needs from the daemon.
type DockerFacts struct {
	Version  string // the engine version, as the daemon reports it
	DataRoot string // the daemon's data root
}

// Published is a running container's published host port.
type Published struct {
	Container string
	HostPort  int
	Proto     string
}

// Docker is the daemon, reached on the default socket only.
type Docker interface {
	Facts(ctx context.Context) (DockerFacts, error)
	PublishedPorts(ctx context.Context) ([]Published, error)
}

// DBState is what a read-only look at the database found.
type DBState struct {
	Schema  string // "v6"
	Refused string // why a start would refuse this database ("" when it would not)
	Unclean bool   // the last run did not close the database (an unmerged -wal and no server): it cannot be read until the next start
}

// Env is everything a run reads. A zero field means "not available", and the checks
// that need it say so (state "unknown"), never "ok".
type Env struct {
	Mode        Mode
	FS          FS
	Run         Runner
	Docker      Docker                            // nil: not available
	DB          func(dir string) (DBState, error) // opens DATA/serverdock.db read-only
	Getenv      func(string) string
	GOOS        string
	GOARCH      string
	Data        string   // DATA, "/var/lib/serverdock"
	DockerGroup string   // --docker-group
	Skip        []string // --skip-check
	// Omit leaves whole checks out, by their ids: the dashboard's run by root leaves out those
	// that read ServerDock's data, which the service makes itself (plan 0049 D4).
	Omit []string

	// DockerWait bounds each question to Docker (0: 10 seconds).
	DockerWait time.Duration

	// The fields below are used by status, start, stop and bench only.
	Status    func(dir string, since time.Time) (StatusDB, error) // a read-only look at the database
	Lifecycle func(dir string) (LifecycleState, error)            // DATA/lifecycle.json, read-only
	Now       func() time.Time                                    // nil: the clock
	Sleep     func(ctx context.Context, d time.Duration) error    // nil: a timer that stops with ctx
	Version   string                                              // this program's version
	// ServiceGID is the service group's id, for reading root's server update files (0: not known).
	ServiceGID uint32
}

const maxFD = 200000

// fixedPath is the PATH every program run by a check gets: the caller's PATH is not read.
const fixedPath = "/usr/sbin:/usr/bin:/sbin:/bin"

// ExecRunner runs programs found in the fixed PATH, with no shell, no stdin and a
// timeout. It is the only place in this package that starts a process.
//
// NewSession starts each program in a new session with no controlling terminal and kills
// its whole process group when the time is up. The installer uses it for a program that
// the service user can replace (SEC C4): it must not reach root's terminal (TIOCSTI) and
// no child of it may outlive the limit.
//
// OwnGroup starts each program in its own process group (still in the session), so a
// Ctrl-C at the terminal reaches only the caller, which decides what to say; the program
// (for instance a blocking `systemctl stop`) is not killed under it. Its group is killed
// when the time is up.
type ExecRunner struct {
	Timeout    time.Duration
	NewSession bool
	OwnGroup   bool
}

type limitedBuffer struct {
	b   bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.b.Len(); room > 0 {
		l.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil // a longer output is cut, never an error
}

// Run implements Runner. A non-zero exit comes back as an error together with
// whatever the program printed on stdout.
func (e ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "" || strings.ContainsRune(name, '/') {
		return nil, fmt.Errorf("checks: %q is not a bare program name", name)
	}
	var path string
	for _, dir := range strings.Split(fixedPath, ":") {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			path = p
			break
		}
	}
	if path == "" {
		return nil, ErrNotFound
	}
	timeout := e.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"PATH=" + fixedPath, "LC_ALL=C"}
	out := &limitedBuffer{max: 1 << 20}
	cmd.Stdout = out
	cmd.WaitDelay = 2 * time.Second
	switch {
	case e.NewSession:
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	case e.OwnGroup:
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	err := cmd.Run()
	return out.b.Bytes(), err
}
