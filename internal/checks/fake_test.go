package checks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"testing"
)

// memFS is a fake file system: paths map to entries. It records every path asked about.
type memFS struct {
	nodes map[string]*memNode
	free  map[string][2]uint64 // path -> free bytes, st_dev
	log   []string
}

type memNode struct {
	fi   FileInfo
	data []byte
	link string
}

func newMemFS() *memFS {
	return &memFS{nodes: map[string]*memNode{}, free: map[string][2]uint64{}}
}

func (m *memFS) file(p, content string, perm fs.FileMode, uid, gid uint32) *memFS {
	m.nodes[p] = &memNode{fi: FileInfo{Mode: perm, UID: uid, GID: gid, Size: int64(len(content))}, data: []byte(content)}
	return m
}

func (m *memFS) dir(p string, perm fs.FileMode, uid, gid uint32) *memFS {
	m.nodes[p] = &memNode{fi: FileInfo{Mode: fs.ModeDir | perm, UID: uid, GID: gid}}
	return m
}

func (m *memFS) link(p, target string) *memFS {
	m.nodes[p] = &memNode{fi: FileInfo{Mode: fs.ModeSymlink | 0o777}, link: target}
	return m
}

func (m *memFS) sock(p string, perm fs.FileMode, uid, gid uint32) *memFS {
	m.nodes[p] = &memNode{fi: FileInfo{Mode: fs.ModeSocket | perm, UID: uid, GID: gid}}
	return m
}

func (m *memFS) setFree(p string, free, dev uint64) *memFS {
	m.free[p] = [2]uint64{free, dev}
	return m
}

func (m *memFS) saw(p string) { m.log = append(m.log, p) }

func (m *memFS) read(name string, limit int, follow bool) ([]byte, error) {
	m.saw(name)
	n, ok := m.nodes[name]
	for follow && ok && n.link != "" {
		name = n.link
		n, ok = m.nodes[name]
	}
	switch {
	case !ok:
		return nil, fs.ErrNotExist
	case n.link != "":
		return nil, errors.New("is a link")
	case !n.fi.IsRegular():
		return nil, errors.New("not a regular file")
	case len(n.data) > limit:
		return nil, ErrTooLarge
	}
	return n.data, nil
}

func (m *memFS) ReadFile(name string, limit int) ([]byte, error) { return m.read(name, limit, true) }
func (m *memFS) ReadFileNoFollow(name string, limit int) ([]byte, error) {
	return m.read(name, limit, false)
}

func (m *memFS) ReadTailNoFollow(name string, max int) ([]byte, error) {
	b, err := m.read(name, 1<<30, false)
	if err != nil {
		return nil, err
	}
	if len(b) > max {
		b = b[len(b)-max:]
	}
	return b, nil
}

func (m *memFS) HashFile(name string, limit int64) (string, error) {
	m.saw(name)
	n, ok := m.nodes[name]
	switch {
	case !ok:
		return "", fs.ErrNotExist
	case !n.fi.IsRegular():
		return "", errors.New("not a regular file")
	case int64(len(n.data)) > limit:
		return "", ErrTooLarge
	}
	h := sha256.Sum256(n.data)
	return hex.EncodeToString(h[:]), nil
}

func (m *memFS) Lstat(name string) (FileInfo, error) {
	m.saw(name)
	if n, ok := m.nodes[name]; ok {
		return n.fi, nil
	}
	// A directory exists when something is under it.
	for p := range m.nodes {
		if strings.HasPrefix(p, strings.TrimSuffix(name, "/")+"/") {
			return FileInfo{Mode: fs.ModeDir | 0o755}, nil
		}
	}
	return FileInfo{}, fs.ErrNotExist
}

func (m *memFS) ReadDir(name string) ([]string, error) {
	m.saw(name)
	prefix := strings.TrimSuffix(name, "/") + "/"
	set := map[string]bool{}
	for p := range m.nodes {
		if rest, ok := strings.CutPrefix(p, prefix); ok && rest != "" {
			set[strings.SplitN(rest, "/", 2)[0]] = true
		}
	}
	if len(set) == 0 {
		if _, ok := m.nodes[name]; !ok {
			return nil, fs.ErrNotExist
		}
	}
	var out []string
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

func (m *memFS) Readlink(name string) (string, error) {
	m.saw(name)
	if n, ok := m.nodes[name]; ok && n.link != "" {
		return n.link, nil
	}
	return "", fs.ErrNotExist
}

func (m *memFS) EvalSymlinks(name string) (string, error) {
	m.saw(name)
	for i := 0; i < 8; i++ {
		n, ok := m.nodes[name]
		if !ok || n.link == "" {
			return name, nil
		}
		name = n.link
	}
	return "", errors.New("too many links")
}

func (m *memFS) FreeSpace(name string) (uint64, uint64, error) {
	m.saw(name)
	if f, ok := m.free[name]; ok {
		return f[0], f[1], nil
	}
	return 0, 0, fs.ErrNotExist
}

func (m *memFS) DiskSize(name string) (uint64, uint64, error) {
	m.saw(name)
	return 0, 0, fs.ErrNotExist
}

// fakeRunner answers programs by "name arg arg" key.
type fakeRunner struct {
	out   map[string]string
	err   map[string]error
	calls []string
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	key := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, key)
	// Match by program name and first argument, as the full property list is long.
	for k, v := range f.out {
		if strings.HasPrefix(key, k) {
			return []byte(v), f.err[k]
		}
	}
	for k, e := range f.err {
		if strings.HasPrefix(key, k) {
			return nil, e
		}
	}
	return nil, ErrNotFound
}

type fakeDocker struct {
	facts    DockerFacts
	factsErr error
	ports    []Published
	portsErr error
	calls    int

	containers, services []string
	namesErr             error
}

func (d *fakeDocker) Names(context.Context) ([]string, []string, error) {
	return d.containers, d.services, d.namesErr
}

func (d *fakeDocker) Facts(context.Context) (DockerFacts, error) {
	d.calls++
	return d.facts, d.factsErr
}

func (d *fakeDocker) PublishedPorts(context.Context) ([]Published, error) {
	return d.ports, d.portsErr
}

func tcpLine(port, inode int) string {
	return fmt.Sprintf("   0: 00000000:%04X 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 %d 1 0000000000000000 100 0 0 10 0\n", port, inode)
}

const tcpHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

const ubuntu2404 = "PRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\nNAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\nID=ubuntu\nID_LIKE=debian\n"

func meminfo(totalMiB, availMiB, swapMiB int) string {
	return fmt.Sprintf("MemTotal:       %d kB\nMemFree:        1 kB\nMemAvailable:   %d kB\nSwapTotal:      %d kB\n", totalMiB*1024, availMiB*1024, swapMiB*1024)
}

// goodHost is a supported, empty host that passes every install check.
func goodHost() (Env, *memFS, *fakeDocker, *fakeRunner) {
	m := newMemFS()
	m.file("/proc/1/comm", "systemd\n", 0o444, 0, 0)
	m.file(osReleasePath, ubuntu2404, 0o644, 0, 0)
	m.file("/proc/sys/kernel/osrelease", "6.8.0-45-generic\n", 0o444, 0, 0)
	m.file("/sys/fs/cgroup/cgroup.controllers", "cpu memory\n", 0o444, 0, 0)
	m.file("/proc/meminfo", meminfo(4096, 3000, 0), 0o444, 0, 0)
	m.setFree("/var/lib", 20<<30, 1)
	m.setFree("/var/lib/docker", 20<<30, 1)
	m.sock(dockerSocket, 0o660, 0, 999)
	m.file("/etc/group", "root:x:0:\ndocker:x:999:\n", 0o644, 0, 0)
	m.file("/proc/net/tcp", tcpHeader, 0o444, 0, 0)
	m.file("/proc/net/tcp6", tcpHeader, 0o444, 0, 0)
	m.file("/proc/net/route", "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\nens3\t00000000\t0100000A\t0003\t0\t0\t0\t00000000\n", 0o444, 0, 0)
	m.file("/run/systemd/timesync/synchronized", "", 0o644, 0, 0)
	d := &fakeDocker{facts: DockerFacts{Version: "28.1.0", DataRoot: "/var/lib/docker"}}
	rn := &fakeRunner{err: map[string]error{"ufw": ErrNotFound}}
	return Env{
		Mode: ModeInstall, FS: m, Run: rn, Docker: d, Getenv: func(string) string { return "" },
		GOOS: "linux", GOARCH: "amd64", Data: "/var/lib/serverdock",
	}, m, d, rn
}

func runOK(t *testing.T, env Env) *Report {
	t.Helper()
	return Run(context.Background(), env)
}

func mustResult(t *testing.T, r *Report, id string) Result {
	t.Helper()
	x, ok := r.Result(id)
	if !ok {
		t.Fatalf("no result %q in %v", id, ids(r))
	}
	return x
}

func ids(r *Report) []string {
	var out []string
	for _, x := range r.Results {
		out = append(out, x.ID+"="+string(x.State))
	}
	return out
}

func expectState(t *testing.T, r *Report, id string, want State) Result {
	t.Helper()
	x := mustResult(t, r, id)
	if x.State != want {
		t.Fatalf("%s: state %s, want %s (%s)", id, x.State, want, x.Detail)
	}
	return x
}

var _ = path.Base
