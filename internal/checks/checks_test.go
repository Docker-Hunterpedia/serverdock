package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func TestGoodHostPassesEveryCheck(t *testing.T) {
	env, _, _, _ := goodHost()
	r := runOK(t, env)
	for _, x := range r.Results {
		if x.State != Ok {
			t.Errorf("%s: %s: %s", x.ID, x.State, x.Detail)
		}
	}
	if r.Exit != 0 || r.DockerGroup != "docker" {
		t.Errorf("exit %d group %q", r.Exit, r.DockerGroup)
	}
	// Docker and ServerDock share one file system here: one disk line, not two.
	if _, ok := r.Result(IDDiskDocker); ok {
		t.Error("two disk lines for one file system")
	}
}

func TestPlatformChecksTable(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Env, *memFS)
		id     string
		want   State
		exit   int
	}{
		{"not linux", func(e *Env, m *memFS) { e.GOOS = "darwin" }, IDLinux, Refuse, 1},
		{"pid 1 is not systemd", func(e *Env, m *memFS) { m.file("/proc/1/comm", "sh\n", 0o444, 0, 0) }, IDLinux, Refuse, 1},
		{"pid 1 unreadable", func(e *Env, m *memFS) { delete(m.nodes, "/proc/1/comm") }, IDLinux, Unknown, 0},
		{"x86_64", func(e *Env, m *memFS) {}, IDArch, Ok, 0},
		{"aarch64", func(e *Env, m *memFS) { e.GOARCH = "arm64" }, IDArch, Ok, 0},
		{"riscv", func(e *Env, m *memFS) { e.GOARCH = "riscv64" }, IDArch, Refuse, 1},
		{"kernel 5.12 is enough", func(e *Env, m *memFS) { m.file("/proc/sys/kernel/osrelease", "5.12.0\n", 0o444, 0, 0) }, IDKernel, Ok, 0},
		{"kernel 5.11 warns", func(e *Env, m *memFS) { m.file("/proc/sys/kernel/osrelease", "5.11.22-generic\n", 0o444, 0, 0) }, IDKernel, Warn, 0},
		{"kernel 4.19 warns", func(e *Env, m *memFS) { m.file("/proc/sys/kernel/osrelease", "4.19.0-25\n", 0o444, 0, 0) }, IDKernel, Warn, 0},
		{"kernel garbage is unknown", func(e *Env, m *memFS) { m.file("/proc/sys/kernel/osrelease", "banana\n", 0o444, 0, 0) }, IDKernel, Unknown, 0},
		{"cgroup v2", func(e *Env, m *memFS) {}, IDCgroup, Ok, 0},
		{"cgroup v1 warns", func(e *Env, m *memFS) {
			delete(m.nodes, "/sys/fs/cgroup/cgroup.controllers")
			m.dir("/sys/fs/cgroup/memory", 0o755, 0, 0)
		}, IDCgroup, Warn, 0},
		{"cgroup unknown", func(e *Env, m *memFS) { delete(m.nodes, "/sys/fs/cgroup/cgroup.controllers") }, IDCgroup, Unknown, 0},
		{"clock synchronised", func(e *Env, m *memFS) {}, IDClock, Ok, 0},
		{"clock file absent is unknown, not ok", func(e *Env, m *memFS) { delete(m.nodes, "/run/systemd/timesync/synchronized") }, IDClock, Unknown, 0},
		{"default route", func(e *Env, m *memFS) {}, IDRoute, Ok, 0},
		{"no default route warns", func(e *Env, m *memFS) {
			m.file("/proc/net/route", "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\nens3\t0000000A\t00000000\t0001\t0\t0\t0\t000000FF\n", 0o444, 0, 0)
		}, IDRoute, Warn, 0},
		{"a down default route does not count", func(e *Env, m *memFS) {
			m.file("/proc/net/route", "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\nens3\t00000000\t0100000A\t0002\t0\t0\t0\t00000000\n", 0o444, 0, 0)
		}, IDRoute, Warn, 0},
		{"route unreadable", func(e *Env, m *memFS) { delete(m.nodes, "/proc/net/route") }, IDRoute, Unknown, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, m, _, _ := goodHost()
			c.mutate(&env, m)
			r := runOK(t, env)
			expectState(t, r, c.id, c.want)
			if r.Exit != c.exit {
				t.Errorf("exit %d, want %d", r.Exit, c.exit)
			}
		})
	}
}

func TestFirewallTable(t *testing.T) {
	cases := []struct {
		name string
		out  string
		err  error
		want State
	}{
		{"not installed", "", ErrNotFound, Ok},
		{"cannot run", "", errors.New("permission denied"), Unknown},
		{"inactive", "Status: inactive\n", nil, Ok},
		{"active, both open", "Status: active\n\nTo                         Action      From\n--                         ------      ----\n80/tcp                     ALLOW       Anywhere\n443                        ALLOW       Anywhere\n22/tcp (v6)                ALLOW       Anywhere (v6)\n", nil, Ok},
		{"active, one list", "Status: active\n\nTo Action From\n-- ------ ----\n80,443/tcp ALLOW Anywhere\n", nil, Ok},
		{"active, a range", "Status: active\n\nTo Action From\n-- ------ ----\n80:500/tcp ALLOW Anywhere\n", nil, Ok},
		{"active, only 443", "Status: active\n\nTo Action From\n-- ------ ----\n443/tcp ALLOW Anywhere\n22 ALLOW Anywhere\n", nil, Warn},
		{"active, nothing", "Status: active\n\nTo Action From\n-- ------ ----\n22/tcp ALLOW Anywhere\n", nil, Warn},
		{"a deny is not an allow", "Status: active\n\nTo Action From\n-- ------ ----\n80/tcp DENY Anywhere\n443/tcp DENY Anywhere\n", nil, Warn},
		{"active, profile rules cannot be read", "Status: active\n\nTo Action From\n-- ------ ----\nNginx Full ALLOW Anywhere\n", nil, Unknown},
		{"udp is not tcp", "Status: active\n\nTo Action From\n-- ------ ----\n80/udp ALLOW Anywhere\n443/udp ALLOW Anywhere\n", nil, Warn},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, _, _, rn := goodHost()
			rn.out = map[string]string{}
			rn.err = map[string]error{}
			if c.out != "" {
				rn.out["ufw status"] = c.out
			}
			if c.err != nil {
				rn.err["ufw status"] = c.err
			}
			expectState(t, runOK(t, env), IDFirewall, c.want)
		})
	}
	// ufw must not decide whether the install proceeds.
	env, _, _, rn := goodHost()
	rn.out = map[string]string{"ufw status": "Status: active\n\nTo Action From\n-- ------ ----\n22 ALLOW Anywhere\n"}
	if r := runOK(t, env); r.Exit != 0 {
		t.Errorf("a ufw warning changed the exit code to %d", r.Exit)
	}
}

func TestMemoryAndSwapThresholds(t *testing.T) {
	const mib = 1
	cases := []struct {
		name        string
		total, swap int // MiB
		mem, swapSt State
		memExit     int
	}{
		{"511 MiB is refused", 511, 0, Refuse, Warn, 1},
		{"512 MiB is a warning", 512, 0, Warn, Warn, 0},
		{"799 MiB is a warning", 799, 1024, Warn, Ok, 0},
		{"800 MiB is fine", 800, 1024, Ok, Ok, 0},
		{"1 GiB with no swap warns about swap", 1024, 0, Ok, Warn, 0},
		{"1535 MiB with no swap warns", 1535, 0, Ok, Warn, 0},
		{"1.5 GiB with no swap is fine", 1536, 0, Ok, Ok, 0},
		{"4 GiB with no swap is fine", 4096, 0, Ok, Ok, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, m, _, _ := goodHost()
			m.file("/proc/meminfo", meminfo(c.total, c.total/2, c.swap), 0o444, 0, 0)
			r := runOK(t, env)
			x := expectState(t, r, IDMemory, c.mem)
			expectState(t, r, IDSwap, c.swapSt)
			if r.Exit != c.memExit {
				t.Errorf("exit %d", r.Exit)
			}
			if c.mem != Unknown && !strings.Contains(x.Detail, "available") {
				t.Errorf("MemAvailable is not shown: %q", x.Detail)
			}
		})
	}
	// Unreadable is unknown, never ok.
	env, m, _, _ := goodHost()
	delete(m.nodes, "/proc/meminfo")
	r := runOK(t, env)
	expectState(t, r, IDMemory, Unknown)
	expectState(t, r, IDSwap, Unknown)
	// A meminfo without MemAvailable still checks the total.
	m.file("/proc/meminfo", "MemTotal: 1048576 kB\nSwapTotal: 0 kB\n", 0o444, 0, 0)
	x := expectState(t, runOK(t, env), IDMemory, Ok)
	if !strings.Contains(x.Detail, "could not be read") {
		t.Errorf("a missing MemAvailable must be said: %q", x.Detail)
	}
}

func TestDiskThresholdsSharedWithOverview(t *testing.T) {
	// One table. The refusal level is the number image pulls already use, so there is one
	// "1 GiB" in the code; the Overview's low-disk line (step 12) calls DataDiskState.
	if DataRefuseBytes != policy.MinFreeBytes {
		t.Errorf("the refusal level %d is not policy.MinFreeBytes %d", DataRefuseBytes, policy.MinFreeBytes)
	}
	if DataRefuseBytes != 1<<30 {
		t.Errorf("the refusal level is %d, plan 0009 D11 says 1 GiB", DataRefuseBytes)
	}
	if DataWarnBytes != 3<<30 || DockerRootWarnBytes != 5<<30 {
		t.Errorf("the table changed: %d %d", DataWarnBytes, DockerRootWarnBytes)
	}
	const g = uint64(1 << 30)
	table := []struct {
		free uint64
		data State
		dock State
	}{
		{0, Refuse, Warn}, {g - 1, Refuse, Warn}, {g, Warn, Warn}, {3*g - 1, Warn, Warn},
		{3 * g, Ok, Warn}, {5*g - 1, Ok, Warn}, {5 * g, Ok, Ok}, {500 * g, Ok, Ok},
	}
	for _, c := range table {
		if got := DataDiskState(c.free); got != c.data {
			t.Errorf("DataDiskState(%d) = %s, want %s", c.free, got, c.data)
		}
		if got := DockerRootDiskState(c.free); got != c.dock {
			t.Errorf("DockerRootDiskState(%d) = %s, want %s", c.free, got, c.dock)
		}
		// The install check gives the very same answer: it calls the same functions.
		env, m, _, _ := goodHost()
		m.setFree("/var/lib", c.free, 1)
		m.setFree("/var/lib/docker", c.free, 2) // another file system, so each is judged alone
		r := runOK(t, env)
		expectState(t, r, IDDiskData, c.data)
		expectState(t, r, IDDiskDocker, c.dock)
	}
	// Docker's root can only warn: low space there never stops an install.
	env, m, _, _ := goodHost()
	m.setFree("/var/lib/docker", 0, 2)
	if r := runOK(t, env); r.Exit != 0 {
		t.Errorf("a full Docker root refused the install (exit %d)", r.Exit)
	}
}

func TestSameFilesystemReportedOnce(t *testing.T) {
	// DATA does not exist yet: the nearest directory that does is asked.
	env, m, _, _ := goodHost()
	m.setFree("/var/lib", 4<<30, 7)
	m.setFree("/var/lib/docker", 4<<30, 7)
	r := runOK(t, env)
	n := 0
	for _, x := range r.Results {
		if x.ID == IDDiskData || x.ID == IDDiskDocker {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d disk lines for one file system: %v", n, ids(r))
	}
	x := expectState(t, r, IDDiskData, Warn) // 4 GiB is under Docker's 5 GiB level
	if !strings.Contains(x.Detail, "/var/lib/docker") || !strings.Contains(x.Title, "one file system") {
		t.Errorf("the line must name both: %+v", x)
	}
	// The stricter DATA rule still applies to the shared file system.
	m.setFree("/var/lib", 1<<29, 7)
	m.setFree("/var/lib/docker", 1<<29, 7)
	if r := runOK(t, env); mustResult(t, r, IDDiskData).State != Refuse || r.Exit != 1 {
		t.Errorf("half a GiB on the shared file system must refuse: %v", ids(r))
	}
	// Two file systems: two lines.
	m.setFree("/var/lib", 50<<30, 7)
	m.setFree("/var/lib/docker", 50<<30, 8)
	r = runOK(t, env)
	expectState(t, r, IDDiskData, Ok)
	expectState(t, r, IDDiskDocker, Ok)
	// Docker's data root not known: its line is unknown, DATA's still checked.
	d := env.Docker.(*fakeDocker)
	d.factsErr = errors.New("down")
	r = runOK(t, env)
	expectState(t, r, IDDiskData, Ok)
	expectState(t, r, IDDiskDocker, Unknown)
	// No file system answered: unknown, never ok.
	m.free = map[string][2]uint64{}
	expectState(t, runOK(t, env), IDDiskData, Unknown)
}

func TestUnsupportedOSRefusedUnlessSkipped(t *testing.T) {
	osr := func(id, ver, pretty string) string {
		s := "ID=" + id + "\n"
		if ver != "" {
			s += "VERSION_ID=\"" + ver + "\"\n"
		}
		return s + "PRETTY_NAME=\"" + pretty + "\"\n"
	}
	cases := []struct {
		name, content string
		ok            bool
	}{
		{"debian 12", osr("debian", "12", "Debian GNU/Linux 12 (bookworm)"), true},
		{"debian 13", osr("debian", "13", "Debian GNU/Linux 13 (trixie)"), true},
		{"ubuntu 22.04", osr("ubuntu", "22.04", "Ubuntu 22.04.5 LTS"), true},
		{"ubuntu 24.04", ubuntu2404, true},
		{"ubuntu 26.04", osr("ubuntu", "26.04", "Ubuntu 26.04 LTS"), true},
		{"debian 11", osr("debian", "11", "Debian GNU/Linux 11 (bullseye)"), false},
		{"debian sid has no version", osr("debian", "", "Debian GNU/Linux sid"), false},
		{"ubuntu 20.04", osr("ubuntu", "20.04", "Ubuntu 20.04 LTS"), false},
		{"ubuntu 25.10 (not LTS)", osr("ubuntu", "25.10", "Ubuntu 25.10"), false},
		{"alpine", osr("alpine", "3.20.0", "Alpine Linux v3.20"), false},
		{"fedora", osr("fedora", "41", "Fedora Linux 41"), false},
		{"a derivative that says it is like ubuntu", "ID=linuxmint\nID_LIKE=\"ubuntu debian\"\nVERSION_ID=\"22\"\n", false},
		{"empty file", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, m, _, _ := goodHost()
			m.file(osReleasePath, c.content, 0o644, 0, 0)
			r := runOK(t, env)
			if c.ok {
				expectState(t, r, IDOS, Ok)
				return
			}
			expectState(t, r, IDOS, Refuse)
			if r.Exit != 1 {
				t.Errorf("exit %d, want 1", r.Exit)
			}
			// With --skip-check os the same host passes, and the skip is on the report.
			env.Skip = []string{IDOS}
			r = runOK(t, env)
			expectState(t, r, IDOS, Skipped)
			if r.Exit != 0 || len(r.Skipped) != 1 || r.Skipped[0] != IDOS {
				t.Errorf("skip: exit %d skipped %v", r.Exit, r.Skipped)
			}
		})
	}
	// The distribution file is a link on a real host (/etc/os-release -> /usr/lib/os-release).
	env, m, _, _ := goodHost()
	delete(m.nodes, osReleasePath)
	m.link(osReleasePath, "/usr/lib/os-release")
	m.file("/usr/lib/os-release", ubuntu2404, 0o644, 0, 0)
	expectState(t, runOK(t, env), IDOS, Ok)
	// Unreadable is unknown.
	delete(m.nodes, osReleasePath)
	expectState(t, runOK(t, env), IDOS, Unknown)
}

func TestSkipCheckRecorded(t *testing.T) {
	env, m, _, _ := goodHost()
	m.file(osReleasePath, "ID=fedora\nVERSION_ID=41\n", 0o644, 0, 0)
	m.file("/proc/meminfo", meminfo(300, 100, 0), 0o444, 0, 0)
	r := runOK(t, env)
	if r.Exit != 1 {
		t.Fatalf("exit %d", r.Exit)
	}
	env.Skip = []string{IDOS, IDMemory, IDOS}
	r = runOK(t, env)
	if r.Exit != 0 {
		t.Fatalf("a skipped refusal still refused: %v", ids(r))
	}
	if got := strings.Join(r.Skipped, ","); got != "memory,os" {
		t.Errorf("recorded %q, want sorted and unique: memory,os", got)
	}
	x := expectState(t, r, IDOS, Skipped)
	if !strings.Contains(x.Detail, "recorded") {
		t.Errorf("the line must say it is recorded: %q", x.Detail)
	}
	var out strings.Builder
	r.WriteText(&out)
	if !strings.Contains(out.String(), "Skipped on request (this is recorded): memory, os.") {
		t.Errorf("text:\n%s", out.String())
	}
	var js map[string]any
	var jb strings.Builder
	if err := r.WriteJSON(&jb); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(jb.String()), &js); err != nil {
		t.Fatal(err)
	}
	if sk, _ := js["skipped"].([]any); len(sk) != 2 {
		t.Errorf("json skipped: %v", js["skipped"])
	}
	// A skipped check is not run: no read of the file it would have read.
	m.log = nil
	env.Skip = []string{IDOS, IDKernel}
	runOK(t, env)
	for _, p := range m.log {
		if p == osReleasePath || p == "/proc/sys/kernel/osrelease" {
			t.Errorf("a skipped check read %s", p)
		}
	}
	// Names that are not checks, and the Docker socket checks, cannot be skipped.
	for _, bad := range []string{"bogus", IDDockerSocket, IDDockerGroup, "", "os,memory", IDBinaryHash} {
		if err := ValidateSkip([]string{bad}); err == nil {
			t.Errorf("%q was accepted as a name to skip", bad)
		}
	}
	if err := ValidateSkip(SkippableNames()); err != nil {
		t.Error(err)
	}
	// An event name must fit the lifecycle file's rule (lower case, digits, dash).
	for _, n := range SkippableNames() {
		for _, c := range n {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				t.Errorf("%q cannot be recorded in lifecycle.json", n)
			}
		}
	}
}

func dockerSocketHost(mut func(e *Env, m *memFS)) (*Report, Result, Result) {
	env, m, _, _ := goodHost()
	mut(&env, m)
	r := Run(context.Background(), env)
	s, _ := r.Result(IDDockerSocket)
	g, _ := r.Result(IDDockerGroup)
	return r, s, g
}

func TestDockerSocketRefusals(t *testing.T) {
	setEnv := func(k, v string) func(*Env, *memFS) {
		return func(e *Env, m *memFS) {
			e.Getenv = func(name string) string {
				if name == k {
					return v
				}
				return ""
			}
		}
	}
	cases := []struct {
		name     string
		mutate   func(*Env, *memFS)
		sock     State
		group    State
		contains string
	}{
		{"the default DOCKER_HOST is fine", setEnv("DOCKER_HOST", "unix:///var/run/docker.sock"), Ok, Ok, ""},
		{"a non-default DOCKER_HOST", setEnv("DOCKER_HOST", "unix:///srv/other.sock"), Refuse, Unknown, "other than"},
		{"tcp://", setEnv("DOCKER_HOST", "tcp://10.0.0.5:2375"), Refuse, Unknown, "network address"},
		{"tcp:// with a password", setEnv("DOCKER_HOST", "tcp://admin:hunter2@10.0.0.5:2375"), Refuse, Unknown, "network address"},
		{"ssh://", setEnv("DOCKER_HOST", "ssh://root@box"), Refuse, Unknown, "network address"},
		{"rootless", setEnv("DOCKER_HOST", "unix:///run/user/1000/docker.sock"), Refuse, Unknown, "rootless"},
		{"a socket owned by another user", func(e *Env, m *memFS) { m.sock(dockerSocket, 0o660, 1000, 999) }, Refuse, Unknown, "owned by user id 1000"},
		{"mode 0666", func(e *Env, m *memFS) { m.sock(dockerSocket, 0o666, 0, 999) }, Refuse, Unknown, "0666"},
		{"mode 0600", func(e *Env, m *memFS) { m.sock(dockerSocket, 0o600, 0, 999) }, Refuse, Unknown, "0600"},
		{"mode 0664", func(e *Env, m *memFS) { m.sock(dockerSocket, 0o664, 0, 999) }, Refuse, Unknown, "0664"},
		{"mode 0770", func(e *Env, m *memFS) { m.sock(dockerSocket, 0o770, 0, 999) }, Refuse, Unknown, "0770"},
		{"a regular file instead of the socket", func(e *Env, m *memFS) { m.file(dockerSocket, "", 0o660, 0, 999) }, Refuse, Unknown, "not a socket"},
		{"a link instead of the socket", func(e *Env, m *memFS) { m.link(dockerSocket, "/run/docker.sock") }, Refuse, Unknown, "not a socket"},
		{"gid 0", func(e *Env, m *memFS) { m.sock(dockerSocket, 0o660, 0, 0) }, Ok, Refuse, "gid 0"},
		{"group sudo", func(e *Env, m *memFS) {
			m.sock(dockerSocket, 0o660, 0, 27)
			m.file("/etc/group", "sudo:x:27:alice\n", 0o644, 0, 0)
		}, Ok, Refuse, "sudo"},
		{"group wheel", func(e *Env, m *memFS) {
			m.sock(dockerSocket, 0o660, 0, 10)
			m.file("/etc/group", "wheel:x:10:\n", 0o644, 0, 0)
		}, Ok, Refuse, "wheel"},
		{"group adm", func(e *Env, m *memFS) {
			m.sock(dockerSocket, 0o660, 0, 4)
			m.file("/etc/group", "adm:x:4:\n", 0o644, 0, 0)
		}, Ok, Refuse, "adm"},
		{"a group named root that is not gid 0", func(e *Env, m *memFS) {
			m.sock(dockerSocket, 0o660, 0, 998)
			m.file("/etc/group", "root:x:998:\n", 0o644, 0, 0)
		}, Ok, Refuse, "root"},
		{"sudo is refused even when --docker-group names it", func(e *Env, m *memFS) {
			m.sock(dockerSocket, 0o660, 0, 27)
			m.file("/etc/group", "sudo:x:27:\n", 0o644, 0, 0)
			e.DockerGroup = "sudo"
		}, Ok, Refuse, "sudo"},
		{"a group not named docker, without --docker-group", func(e *Env, m *memFS) {
			m.sock(dockerSocket, 0o660, 0, 1500)
			m.file("/etc/group", "deploy:x:1500:\n", 0o644, 0, 0)
		}, Ok, Refuse, "--docker-group deploy"},
		{"a group not named docker, named with --docker-group", func(e *Env, m *memFS) {
			m.sock(dockerSocket, 0o660, 0, 1500)
			m.file("/etc/group", "deploy:x:1500:\n", 0o644, 0, 0)
			e.DockerGroup = "deploy"
		}, Ok, Ok, "deploy"},
		{"--docker-group names another group than the socket's", func(e *Env, m *memFS) {
			e.DockerGroup = "deploy"
		}, Ok, Refuse, "but --docker-group says deploy"},
		{"--docker-group with a newline in it", func(e *Env, m *memFS) {
			e.DockerGroup = "docker\nExecStartPre=/bin/sh"
		}, Ok, Refuse, "plain group name"},
		{"--docker-group with a space", func(e *Env, m *memFS) { e.DockerGroup = "docker root" }, Ok, Refuse, "plain group name"},
		{"the socket's group has no name", func(e *Env, m *memFS) { m.sock(dockerSocket, 0o660, 0, 4242) }, Ok, Refuse, "no name"},
		{"the group file cannot be read", func(e *Env, m *memFS) { delete(m.nodes, "/etc/group") }, Ok, Unknown, "/etc/group"},
		{"no socket at all", func(e *Env, m *memFS) { delete(m.nodes, dockerSocket) }, Unknown, Unknown, "no Docker socket"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, s, g := dockerSocketHost(c.mutate)
			if s.State != c.sock || g.State != c.group {
				t.Fatalf("socket %s (%s); group %s (%s); want %s and %s", s.State, s.Detail, g.State, g.Detail, c.sock, c.group)
			}
			joined := s.Detail + " " + g.Detail + " " + s.Fix + " " + g.Fix
			if !strings.Contains(joined, c.contains) {
				t.Errorf("the message must say %q: %q", c.contains, joined)
			}
			if strings.Contains(joined, "hunter2") || strings.Contains(joined, "admin:") {
				t.Errorf("DOCKER_HOST's value leaked into the report: %q", joined)
			}
			refused := s.State == Refuse || g.State == Refuse
			switch {
			case refused && r.Exit != 1:
				t.Errorf("a socket or group refusal must exit 1, got %d", r.Exit)
			case refused && r.DockerGroup != "":
				t.Errorf("a refused group was still reported as the group to use: %q", r.DockerGroup)
			}
			if g.State == Ok && r.DockerGroup == "" {
				t.Error("an accepted group must be reported for the unit")
			}
		})
	}
}

func TestDockerSocketRefusalCannotBeSkipped(t *testing.T) {
	// A skipped group check would let the unit carry whatever group the socket has.
	env, m, _, _ := goodHost()
	m.sock(dockerSocket, 0o660, 0, 27)
	m.file("/etc/group", "sudo:x:27:\n", 0o644, 0, 0)
	env.Skip = []string{IDDocker, IDOS} // everything that may be skipped
	if r := runOK(t, env); r.Exit != 1 || mustResult(t, r, IDDockerGroup).State != Refuse {
		t.Errorf("the group refusal was skipped: %v", ids(r))
	}
}

func TestPortOwnerFromProcNetAndFd(t *testing.T) {
	withListener := func(m *memFS, port, inode, pid int, comm, exe string) {
		m.file("/proc/net/tcp", tcpHeader+tcpLine(port, inode), 0o444, 0, 0)
		if pid > 0 {
			p := fmt.Sprint("/proc/", pid)
			m.link(p+"/fd/3", "anon_inode:[eventpoll]")
			m.link(p+"/fd/7", fmt.Sprintf("socket:[%d]", inode))
			m.file(p+"/comm", comm+"\n", 0o444, 0, 0)
			if exe != "" {
				m.link(p+"/exe", exe)
			}
		}
	}
	t.Run("nginx on 80 is refused and named", func(t *testing.T) {
		env, m, _, _ := goodHost()
		withListener(m, 80, 4242, 812, "nginx", "/usr/sbin/nginx")
		r := runOK(t, env)
		x := expectState(t, r, IDPorts, Refuse)
		if !strings.Contains(x.Detail, "port 80 is held by nginx (process 812)") {
			t.Errorf("%q", x.Detail)
		}
		if r.Exit != 1 {
			t.Errorf("exit %d", r.Exit)
		}
	})
	t.Run("ServerDock on 443 is fine", func(t *testing.T) {
		env, m, _, _ := goodHost()
		withListener(m, 443, 99, 55, "serverdock", "/var/lib/serverdock/bin/serverdock")
		x := expectState(t, runOK(t, env), IDPorts, Ok)
		if !strings.Contains(x.Detail, "held by ServerDock") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("a program that only calls itself serverdock is not", func(t *testing.T) {
		env, m, _, _ := goodHost()
		withListener(m, 443, 99, 55, "serverdock", "/tmp/evil")
		expectState(t, runOK(t, env), IDPorts, Refuse)
	})
	t.Run("a program called serverdock in /tmp is another program", func(t *testing.T) {
		env, m, _, _ := goodHost()
		withListener(m, 443, 99, 55, "serverdock", "/tmp/serverdock")
		x := expectState(t, runOK(t, env), IDPorts, Refuse)
		if strings.Contains(x.Detail, "held by ServerDock") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("a serverdock whose file was replaced since it started is still ServerDock", func(t *testing.T) {
		env, m, _, _ := goodHost()
		withListener(m, 443, 99, 55, "serverdock", "/var/lib/serverdock/bin/serverdock (deleted)")
		expectState(t, runOK(t, env), IDPorts, Ok)
	})
	t.Run("the unit's main process is ServerDock even when its exe cannot be read", func(t *testing.T) {
		env, m, _, rn := goodHost()
		env.Mode = ModeDoctor
		withListener(m, 443, 99, 55, "x", "")
		withListener2 := tcpHeader + tcpLine(443, 99) + tcpLine(80, 98)
		m.file("/proc/net/tcp", withListener2, 0o444, 0, 0)
		m.link("/proc/55/fd/8", "socket:[98]")
		rn.out = map[string]string{"systemctl show": "LoadState=loaded\nMainPID=55\n"}
		expectState(t, runOK(t, env), IDPorts, Ok)
		// Another pid is not, whatever it calls itself.
		rn.out = map[string]string{"systemctl show": "LoadState=loaded\nMainPID=56\n"}
		expectState(t, runOK(t, env), IDPorts, Refuse)
	})
	t.Run("a listener on an IPv6 socket is found", func(t *testing.T) {
		env, m, _, _ := goodHost()
		m.file("/proc/net/tcp6", tcpHeader+"   0: 00000000000000000000000000000000:01BB 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 777 1 0000000000000000 100 0 0 10 0\n", 0o444, 0, 0)
		m.link("/proc/300/fd/4", "socket:[777]")
		m.file("/proc/300/comm", "caddy\n", 0o444, 0, 0)
		x := expectState(t, runOK(t, env), IDPorts, Refuse)
		if !strings.Contains(x.Detail, "port 443 is held by caddy") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("a port that is not 80 or 443 is ignored", func(t *testing.T) {
		env, m, _, _ := goodHost()
		withListener(m, 8080, 5, 400, "java", "")
		expectState(t, runOK(t, env), IDPorts, Ok)
	})
	t.Run("a listener whose owner cannot be seen is unknown, not ok", func(t *testing.T) {
		env, m, _, _ := goodHost()
		withListener(m, 80, 4242, 0, "", "")
		x := expectState(t, runOK(t, env), IDPorts, Unknown)
		if !strings.Contains(x.Detail, "Run as root") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("an unreadable /proc/net/tcp is unknown", func(t *testing.T) {
		env, m, _, _ := goodHost()
		delete(m.nodes, "/proc/net/tcp")
		delete(m.nodes, "/proc/net/tcp6")
		expectState(t, runOK(t, env), IDPorts, Unknown)
	})
	t.Run("only a numeric /proc entry is a process", func(t *testing.T) {
		env, m, _, _ := goodHost()
		m.file("/proc/net/tcp", tcpHeader+tcpLine(80, 4242), 0o444, 0, 0)
		m.link("/proc/self/fd/7", "socket:[4242]")
		m.link("/proc/0812/fd/7", "socket:[4242]")
		expectState(t, runOK(t, env), IDPorts, Unknown)
	})
	t.Run("in doctor, nothing on 443 is a warning", func(t *testing.T) {
		env, m, _, _ := goodHost()
		env.Mode = ModeDoctor
		withListener(m, 80, 1, 55, "serverdock", "/var/lib/serverdock/bin/serverdock")
		x := expectState(t, runOK(t, env), IDPorts, Warn)
		if !strings.Contains(x.Detail, "443") {
			t.Errorf("%q", x.Detail)
		}
	})
}

func TestPublishedContainerPortRefused(t *testing.T) {
	cases := []struct {
		name  string
		ports []Published
		err   error
		want  State
	}{
		{"a container publishing 80", []Published{{Container: "/web", HostPort: 80, Proto: "tcp"}}, nil, Refuse},
		{"a container publishing 443", []Published{{Container: "/web", HostPort: 443, Proto: "tcp"}}, nil, Refuse},
		{"another port", []Published{{Container: "/web", HostPort: 8080, Proto: "tcp"}}, nil, Ok},
		{"udp 443 (HTTP/3) does not hold the TCP port", []Published{{Container: "/web", HostPort: 443, Proto: "udp"}}, nil, Ok},
		{"Docker cannot be asked: unknown, not ok", nil, errors.New("down"), Unknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, _, d, _ := goodHost()
			d.ports, d.portsErr = c.ports, c.err
			r := runOK(t, env)
			x := expectState(t, r, IDPorts, c.want)
			if c.want == Refuse {
				// On an install only containers hold the port: the installer may ask to go beside.
				if !strings.Contains(x.Detail, "container /web publishes port") || r.Exit != ExitBeside {
					t.Errorf("%q exit %d", x.Detail, r.Exit)
				}
			}
		})
	}
	// With no Docker client at all the ports line is unknown, never ok.
	env, _, _, _ := goodHost()
	env.Docker = nil
	expectState(t, runOK(t, env), IDPorts, Unknown)
	// Control characters in a container name do not reach the report.
	env, _, d, _ := goodHost()
	d.ports = []Published{{Container: "/we\x1b[31mb\nINJECT", HostPort: 80, Proto: "tcp"}}
	x := expectState(t, runOK(t, env), IDPorts, Refuse)
	if strings.ContainsAny(x.Detail, "\x1b\n") {
		t.Errorf("control characters in %q", x.Detail)
	}
}

func TestSnapDockerRefused(t *testing.T) {
	for _, p := range []string{"/var/snap/docker", "/snap/docker"} {
		env, m, _, _ := goodHost()
		m.dir(p, 0o755, 0, 0)
		r := runOK(t, env)
		x := expectState(t, r, IDDocker, Refuse)
		if !strings.Contains(x.Detail, "snap") {
			t.Errorf("%q", x.Detail)
		}
		if r.Exit != 1 {
			t.Errorf("snap Docker is not 'missing or too old', so not exit 10: %d", r.Exit)
		}
	}
	// A data root under snap.
	env, _, d, _ := goodHost()
	d.facts.DataRoot = "/var/snap/docker/common/var-lib-docker"
	r := runOK(t, env)
	expectState(t, r, IDDocker, Refuse)
	if r.Exit != 1 {
		t.Errorf("exit %d", r.Exit)
	}
}

func TestDockerBelow25ExitCode10(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Env, *memFS, *fakeDocker)
		want   State
		exit   int
	}{
		{"24.0.9", func(e *Env, m *memFS, d *fakeDocker) { d.facts.Version = "24.0.9" }, Refuse, 10},
		{"20.10.24 (Debian 12's docker.io)", func(e *Env, m *memFS, d *fakeDocker) { d.facts.Version = "20.10.24+dfsg1" }, Refuse, 10},
		{"25.0.0", func(e *Env, m *memFS, d *fakeDocker) { d.facts.Version = "25.0.0" }, Warn, 0},
		{"not installed (no socket)", func(e *Env, m *memFS, d *fakeDocker) { delete(m.nodes, dockerSocket) }, Refuse, 10},
		{"installed but not answering: installing Docker would not help", func(e *Env, m *memFS, d *fakeDocker) { d.factsErr = errors.New("dockerapi: connection refused") }, Refuse, 1},
		{"installed but timing out", func(e *Env, m *memFS, d *fakeDocker) { d.factsErr = context.DeadlineExceeded }, Refuse, 1},
		{"a version nobody can read is unknown", func(e *Env, m *memFS, d *fakeDocker) { d.facts.Version = "banana" }, Unknown, 0},
		{"this user may not open the socket", func(e *Env, m *memFS, d *fakeDocker) { d.factsErr = ErrPermission }, Unknown, 0},
		{"no Docker client", func(e *Env, m *memFS, d *fakeDocker) { e.Docker = nil }, Unknown, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, m, d, _ := goodHost()
			c.mutate(&env, m, d)
			r := runOK(t, env)
			expectState(t, r, IDDocker, c.want)
			if r.Exit != c.exit {
				t.Errorf("exit %d, want %d (%v)", r.Exit, c.exit, ids(r))
			}
		})
	}
	// Docker too old together with another refusal: exit 1, since installing Docker would not clear it.
	env, m, d, _ := goodHost()
	d.facts.Version = "24.0.9"
	m.file(osReleasePath, "ID=fedora\nVERSION_ID=41\n", 0o644, 0, 0)
	if r := runOK(t, env); r.Exit != 1 {
		t.Errorf("exit %d, want 1", r.Exit)
	}
	// ...and skipping the other refusal leaves exit 10.
	env.Skip = []string{IDOS}
	if r := runOK(t, env); r.Exit != 10 {
		t.Errorf("exit %d, want 10", r.Exit)
	}
	// In doctor there is no exit 10.
	env.Mode = ModeDoctor
	if r := runOK(t, env); r.Exit != 1 {
		t.Errorf("doctor exit %d, want 1", r.Exit)
	}
}

func TestDocker25To27WarnsN13(t *testing.T) {
	for _, v := range []string{"25.0.0", "25.0.5", "26.1.5", "27.5.1", "27.99.0+azure"} {
		env, _, d, _ := goodHost()
		d.facts.Version = v
		r := runOK(t, env)
		x := expectState(t, r, IDDocker, Warn)
		if !strings.Contains(x.Detail, "N13") || !strings.Contains(x.Detail, v) {
			t.Errorf("%s: %q", v, x.Detail)
		}
		if r.Exit != 0 {
			t.Errorf("%s: a warning must not stop the install (exit %d)", v, r.Exit)
		}
	}
	for _, v := range []string{"28.0.0", "28.3.3", "29.1.3"} {
		env, _, d, _ := goodHost()
		d.facts.Version = v
		expectState(t, runOK(t, env), IDDocker, Ok)
	}
}

func TestNonDefaultDockerHostNeverReachesDocker(t *testing.T) {
	env, _, d, _ := goodHost()
	env.Getenv = func(k string) string {
		if k == "DOCKER_HOST" {
			return "tcp://10.1.1.1:2375"
		}
		return ""
	}
	r := runOK(t, env)
	if d.calls != 0 {
		t.Error("Docker was queried although DOCKER_HOST points elsewhere")
	}
	expectState(t, r, IDDocker, Unknown)
	expectState(t, r, IDDockerSocket, Refuse)
}

func TestParsersTable(t *testing.T) {
	t.Run("os-release", func(t *testing.T) {
		o := ParseOSRelease([]byte("# c\nID=Ubuntu\nVERSION_ID='24.04'\nPRETTY_NAME=\"Ubuntu \\\"LTS\\\"\"\nID=debian\nbroken\n\n"))
		if o.ID != "debian" || o.VersionID != "24.04" || o.Pretty != `Ubuntu "LTS"` {
			t.Errorf("%+v", o)
		}
		if o := ParseOSRelease([]byte("ID=\"abc")); o.ID != "abc" {
			t.Errorf("unterminated quote: %+v", o)
		}
	})
	t.Run("kernel", func(t *testing.T) {
		for in, want := range map[string][2]int{"6.8.0-45-generic": {6, 8}, "5.12": {5, 12}, "5.15.0": {5, 15}, "4.19.0-25-amd64": {4, 19}} {
			if a, b, ok := ParseKernel(in); !ok || a != want[0] || b != want[1] {
				t.Errorf("%s: %d %d %v", in, a, b, ok)
			}
		}
		for _, in := range []string{"", "6", "x.y", "-1.2", "6.-2", "99999.1"} {
			if _, _, ok := ParseKernel(in); ok {
				t.Errorf("%q parsed", in)
			}
		}
	})
	t.Run("meminfo", func(t *testing.T) {
		m := ParseMeminfo([]byte("MemTotal: 1024 kB\nMemAvailable: abc kB\nSwapTotal: 2 MB\n"))
		if !m.HasMemTotal || m.MemTotal != 1<<20 || m.HasMemAvailable || m.HasSwapTotal {
			t.Errorf("%+v", m)
		}
	})
	t.Run("proc net tcp", func(t *testing.T) {
		in := tcpHeader + tcpLine(80, 11) +
			"   1: 0100007F:1F90 00000000:0000 01 00000000:00000000 00:00000000 00000000     0        0 12 1 0\n" + // ESTABLISHED
			"   2: 00000000:0000 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 13 1 0\n" + // port 0
			"   3: 00000000:01BB 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 -5 1 0\n" + // bad inode
			"   4: 00000000:01BB 00000000:0000 0A short\n"
		got := ParseProcNetTCP([]byte(in))
		if len(got) != 1 || got[0].Port != 80 || got[0].Inode != 11 {
			t.Errorf("%+v", got)
		}
	})
	t.Run("systemctl show", func(t *testing.T) {
		m := ParseShow([]byte("A=1\nB=x=y\nA=2\nnoequals\n=empty\n"))
		if m["A"] != "1" || m["B"] != "x=y" || len(m) != 2 {
			t.Errorf("%v", m)
		}
	})
	t.Run("bind roots in server.env", func(t *testing.T) {
		cases := map[string][]string{
			"SERVERDOCK_FLAGS=--bind-root /srv/a --bind-root=/srv/b --panel-host x\n": {"/srv/a", "/srv/b"},
			"# c\nSERVERDOCK_FLAGS=\"-bind-root /srv/a\"\n":                           {"/srv/a"},
			"SERVERDOCK_FLAGS=--bind-root /old\nSERVERDOCK_FLAGS=--bind-root /new\n":  {"/new"},
			"SERVERDOCK_FLAGS=\n":                                nil,
			"SERVERDOCK_FLAGS=--bind-root\n":                     nil,
			"SERVERDOCK_FLAGS=---bind-root /x --bind-roots /y\n": nil,
			"OTHER=--bind-root /x\n":                             nil,
		}
		for in, want := range cases {
			got := bindRootsFromEnvFile([]byte(in))
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("%q: %v, want %v", in, got, want)
			}
		}
	})
}

func TestUnitChecksOnlyForNonFreshInstalls(t *testing.T) {
	env, m, _, rn := goodHost()
	rn.out = map[string]string{"systemctl show": ""}
	if _, ok := runOK(t, env).Result(IDUnit); ok {
		t.Error("the unit check ran on a fresh host")
	}
	m.file(unitPath, "# Written by `serverdock install`\n", 0o644, 0, 0)
	if _, ok := runOK(t, env).Result(IDUnit); !ok {
		t.Error("the unit check did not run although a unit exists")
	}
	_ = fs.ErrNotExist
}
