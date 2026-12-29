package checks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Every input of a check goes through one of the interfaces below, so a test uses a
// fake root and never touches the machine it runs on. Nothing here runs at load.

// ErrTooLarge is returned by FS.ReadFile when a file is bigger than the limit.
var ErrTooLarge = errors.New("file is larger than its limit")

// ErrPermission is what a Docker adapter returns when the daemon's socket may not be
// opened by this user; the check then says "unknown", not "refused".
var ErrPermission = errors.New("permission denied")

// ErrNotFound is what a Runner returns when the program is not installed.
var ErrNotFound = errors.New("program not found")

// FileInfo is what a check needs to know about a file.
type FileInfo struct {
	Mode fs.FileMode // type and permission bits, as os.FileMode
	UID  uint32
	GID  uint32
	Dev  uint64 // st_dev
	Size int64
	Ino  uint64 // st_ino
	// ModTimeNS is the modification time in nanoseconds since the epoch.
	ModTimeNS int64
	// CtimeNS is the inode change time in nanoseconds (st_ctim): a package that replaces a file moves it.
	CtimeNS int64
}

// IsDir reports whether the entry is a directory (not a link to one).
func (f FileInfo) IsDir() bool { return f.Mode.IsDir() }

// IsRegular reports whether the entry is a regular file (not a link).
func (f FileInfo) IsRegular() bool { return f.Mode.IsRegular() }

// FS is the file system as the checks see it.
type FS interface {
	// ReadFile reads a regular file of at most limit bytes (links are followed, as the
	// system's own files such as /etc/os-release are links). A larger file is ErrTooLarge.
	ReadFile(name string, limit int) ([]byte, error)
	// ReadFileNoFollow is ReadFile for a path the service user can write (inside DATA):
	// a link in the last position is refused.
	ReadFileNoFollow(name string, limit int) ([]byte, error)
	// ReadTailNoFollow returns the last max bytes of a regular file (a link in the last
	// position is refused); a shorter file is returned whole.
	ReadTailNoFollow(name string, max int) ([]byte, error)
	// HashFile returns the lower-case hex SHA-256 of a regular file (a link is refused),
	// reading at most limit bytes; a larger file is ErrTooLarge.
	HashFile(name string, limit int64) (string, error)
	// Lstat does not follow a link in the last position.
	Lstat(name string) (FileInfo, error)
	// ReadDir returns the entry names, sorted, at most 100,000.
	ReadDir(name string) ([]string, error)
	Readlink(name string) (string, error)
	EvalSymlinks(name string) (string, error)
	// FreeSpace is the space an unprivileged writer may use (statfs f_bavail times
	// f_bsize) and the file system's st_dev.
	FreeSpace(name string) (free uint64, dev uint64, err error)
	// DiskSize is the size of the file system holding name (statfs f_blocks times
	// f_bsize) and the space an unprivileged writer may use (as FreeSpace).
	DiskSize(name string) (total uint64, free uint64, err error)
}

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
	HostIP    string
	HostPort  int
	Proto     string
	Ours      bool // the container carries an instance label of ServerDock
}

// Docker is the daemon, reached on the default socket only.
type Docker interface {
	Facts(ctx context.Context) (DockerFacts, error)
	PublishedPorts(ctx context.Context) ([]Published, error)
	// Names are the running containers and, on a Swarm manager, the services.
	Names(ctx context.Context) (containers, services []string, err error)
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
	Mode   Mode
	FS     FS
	Run    Runner
	Docker Docker                            // nil: not available
	DB     func(dir string) (DBState, error) // opens DATA/serverdock.db read-only
	Getenv func(string) string
	GOOS   string
	GOARCH string
	// Beside says that the install may go beside whoever holds ports 80 and 443 (--beside,
	// or the answer at the terminal). DATA/front = guest says the same.
	Beside      bool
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

const (
	maxDirEntries = 100000
	maxFD         = 200000
)

// OSFS is the real file system, optionally under a root directory (tests use a
// temporary directory; production uses "").
type OSFS struct{ Root string }

func (o OSFS) path(name string) string {
	if o.Root == "" {
		return name
	}
	return filepath.Join(o.Root, name)
}

func (o OSFS) read(name string, limit int, follow bool) ([]byte, error) {
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if !follow {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(o.path(name), flags, 0)
	if err != nil {
		return nil, unwrapPathError(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, ErrTooLarge
	}
	return b, nil
}

func unwrapPathError(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// ReadFile implements FS.
func (o OSFS) ReadFile(name string, limit int) ([]byte, error) { return o.read(name, limit, true) }

// ReadFileNoFollow implements FS.
func (o OSFS) ReadFileNoFollow(name string, limit int) ([]byte, error) {
	return o.read(name, limit, false)
}

// ReadTailNoFollow implements FS.
func (o OSFS) ReadTailNoFollow(name string, max int) ([]byte, error) {
	f, err := os.OpenFile(o.path(name), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, unwrapPathError(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if max < 0 {
		max = 0
	}
	if st.Size() > int64(max) {
		if _, err := f.Seek(st.Size()-int64(max), io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, int64(max)))
}

// HashFile implements FS.
func (o OSFS) HashFile(name string, limit int64) (string, error) {
	f, err := os.OpenFile(o.path(name), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", unwrapPathError(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", name)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, limit+1))
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", ErrTooLarge
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Lstat implements FS.
func (o OSFS) Lstat(name string) (FileInfo, error) {
	st, err := os.Lstat(o.path(name))
	if err != nil {
		return FileInfo{}, unwrapPathError(err)
	}
	fi := FileInfo{Mode: st.Mode(), Size: st.Size(), ModTimeNS: st.ModTime().UnixNano()}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		fi.UID, fi.GID, fi.Dev = sys.Uid, sys.Gid, uint64(sys.Dev) //nolint:unconvert // field types differ per OS
		fi.CtimeNS = ctimeNS(sys)
		fi.Ino = uint64(sys.Ino) //nolint:unconvert // field types differ per OS
	}
	return fi, nil
}

// ReadDir implements FS.
func (o OSFS) ReadDir(name string) ([]string, error) {
	ents, err := os.ReadDir(o.path(name))
	if err != nil {
		return nil, unwrapPathError(err)
	}
	if len(ents) > maxDirEntries {
		ents = ents[:maxDirEntries]
	}
	out := make([]string, len(ents))
	for i, e := range ents {
		out[i] = e.Name()
	}
	return out, nil
}

// ReadDirPrefix reads a directory in chunks of 64 entries and keeps only the names that
// start with prefix, so a big directory is never held whole (at most maxDirEntries are looked at).
func (o OSFS) ReadDirPrefix(name, prefix string) ([]string, error) {
	f, err := os.Open(o.path(name))
	if err != nil {
		return nil, unwrapPathError(err)
	}
	defer f.Close()
	var out []string
	for seen := 0; seen < maxDirEntries; {
		ents, err := f.ReadDir(64)
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), prefix) {
				out = append(out, e.Name())
			}
		}
		seen += len(ents)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, unwrapPathError(err)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Readlink implements FS.
func (o OSFS) Readlink(name string) (string, error) {
	s, err := os.Readlink(o.path(name))
	return s, unwrapPathError(err)
}

// EvalSymlinks implements FS.
func (o OSFS) EvalSymlinks(name string) (string, error) {
	s, err := filepath.EvalSymlinks(o.path(name))
	if err != nil {
		return "", unwrapPathError(err)
	}
	if o.Root != "" {
		root, rerr := filepath.EvalSymlinks(o.Root)
		if rerr != nil {
			return "", rerr
		}
		s = "/" + strings.TrimPrefix(strings.TrimPrefix(s, root), "/")
	}
	return s, nil
}

// FreeSpace implements FS.
func (o OSFS) FreeSpace(name string) (uint64, uint64, error) {
	p := o.path(name)
	var sfs syscall.Statfs_t
	if err := syscall.Statfs(p, &sfs); err != nil {
		return 0, 0, err
	}
	st, err := os.Stat(p)
	if err != nil {
		return 0, 0, unwrapPathError(err)
	}
	var dev uint64
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		dev = uint64(sys.Dev) //nolint:unconvert // field types differ per OS
	}
	return uint64(sfs.Bavail) * uint64(sfs.Bsize), dev, nil //nolint:unconvert // field types differ per OS
}

// DiskSize implements FS.
func (o OSFS) DiskSize(name string) (uint64, uint64, error) {
	var sfs syscall.Statfs_t
	if err := syscall.Statfs(o.path(name), &sfs); err != nil {
		return 0, 0, err
	}
	// The block counts are in units of the fragment size (f_frsize), not f_bsize: on a file
	// system where they differ, f_bsize would misread the size (plan 0019 R7d, so the Overview and
	// Housekeeping agree).
	bs := fragmentSize(&sfs)
	return uint64(sfs.Blocks) * bs, uint64(sfs.Bavail) * bs, nil //nolint:unconvert,gosec // field types differ per OS
}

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
