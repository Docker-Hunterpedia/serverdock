package agentcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentupgrade"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

const testFP = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const testToken = "sde_Zq7-Xw2_Lm9KpR4tVb8NcY1HdJ5sFg3AeUo6iTxWz0Q"

type fakeHost struct {
	*Host
	mu        sync.Mutex
	cmds      [][]string
	chowns    map[string][2]int
	fchowns   map[string][2]int
	enrollEnv [][]string // argv of enroll runs
	out       bytes.Buffer
	connectOn int // the journalctl call (1-based) that shows the connected line; 0 never
	jcalls    int
	users     map[string][2]int
	dockerErr error
	ports     map[int]string
	active    bool
	enrollErr error
	clock     time.Time
	enrolled  bool
	ours      map[int]bool // the ports whose holder runs in our own unit
	keys      *release.KeySet
	keyPEM    []byte
}

func newFake(t *testing.T) *fakeHost {
	t.Helper()
	root := t.TempDir()
	self := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(self, []byte("the verified program"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fakeHost{chowns: map[string][2]int{}, fchowns: map[string][2]int{}, users: map[string][2]int{}, connectOn: 1, clock: time.Unix(1_800_000_000, 0)}
	k := releasetest.NewKey(t)
	ks, err := release.NewKeySet(k.PublicPEM, []byte(release.PlaceholderMarker))
	if err != nil {
		t.Fatal(err)
	}
	f.keys, f.keyPEM = ks, k.PublicPEM
	f.Host = &Host{
		Root: root, Euid: 0, Self: self, Out: &f.out,
		Exec: func(_ context.Context, name string, args ...string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.cmds = append(f.cmds, append([]string{name}, args...))
			switch name {
			case "useradd":
				f.users[InstallUser] = [2]int{990, 990}
			case "journalctl":
				f.jcalls++
				if f.connectOn > 0 && f.jcalls >= f.connectOn {
					return []byte("level=INFO msg=\"connected to hub\" server=web1\n"), nil
				}
				return []byte("starting\n"), nil
			case "systemctl":
				if len(args) > 0 && args[0] == "is-active" && !f.active {
					return nil, errors.New("inactive")
				}
			}
			return nil, nil
		},
		LookupUser: func(name string) (int, int, error) {
			if u, ok := f.users[name]; ok {
				return u[0], u[1], nil
			}
			return 0, 0, os.ErrNotExist
		},
		DockerSocketGroup: func(string) (int, error) { return 998, nil },
		Chown: func(p string, uid, gid int) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.chowns[strings.TrimPrefix(p, root)] = [2]int{uid, gid}
			return nil
		},
		Fchown: func(file *os.File, uid, gid int) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.fchowns[strings.TrimPrefix(file.Name(), root)] = [2]int{uid, gid}
			return nil
		},
		EnrollAs: func(_ context.Context, uid, gid int, bin string, args []string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.enrollEnv = append(f.enrollEnv, append([]string{bin}, args...))
			if f.enrollErr != nil {
				return []byte("enroll refused: bad token"), f.enrollErr
			}
			dir := filepath.Join(root, DataDir, agent.IdentityDir)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, err
			}
			f.enrolled = true
			return nil, os.WriteFile(filepath.Join(dir, "agent.crt"), []byte("cert"), 0o600)
		},
		DockerOK:   func(context.Context) error { return f.dockerErr },
		PortHolder: func(p int) string { return f.ports[p] },
		PortIsOurs: func(p int) bool { return f.ours[p] },
		Keys:       func() (*release.KeySet, error) { return f.keys, nil },
		Now:        func() time.Time { return f.clock },
		Sleep:      func(d time.Duration) { f.clock = f.clock.Add(d) },
	}
	return f
}

// allChowns is every ownership change, by path or by descriptor.
func (f *fakeHost) allChowns() map[string][2]int {
	m := map[string][2]int{}
	for p, o := range f.chowns {
		m[p] = o
	}
	for p, o := range f.fchowns {
		m[p] = o
	}
	return m
}

func (f *fakeHost) tokenFile(t *testing.T) (path string) {
	t.Helper()
	dir := filepath.Join(f.Root, "tmp", "serverdock-root.AbCdEfGh12")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "install.sh"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return "/tmp/serverdock-root.AbCdEfGh12/token"
}

func (f *fakeHost) opts(t *testing.T, edge bool) InstallOptions {
	t.Helper()
	return InstallOptions{Server: "wss://hub.example:7443/agent/connect", CAFingerprint: testFP, TokenFile: f.tokenFile(t),
		CleanupDir: "/tmp/serverdock-root.AbCdEfGh12", Proxy: edge}
}

func (f *fakeHost) read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.Root, p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (f *fakeHost) has(p string) bool {
	_, err := os.Lstat(filepath.Join(f.Root, p))
	return err == nil
}

func (f *fakeHost) ran(name string, first string) bool {
	for _, c := range f.cmds {
		if c[0] == name && len(c) > 1 && c[1] == first {
			return true
		}
	}
	return false
}

func TestInstallFreshWorker(t *testing.T) {
	f := newFake(t)
	o := f.opts(t, false)
	if code := RunInstall(context.Background(), f.Host, Shape{}, o); code != 0 {
		t.Fatalf("exit %d\n%s", code, f.out.String())
	}
	out := f.out.String()
	if !strings.Contains(out, "connected: serverdock-agent is installed as a worker") {
		t.Errorf("the success line: %s", out)
	}
	for _, p := range []string{BinDir + "/serverdock-agent", EnvFile, UnitFile} {
		if !f.has(p) {
			t.Errorf("%s is missing", p)
		}
	}
	if got := f.read(t, BinDir+"/serverdock-agent"); got != "the verified program" {
		t.Errorf("binary %q", got)
	}
	env := f.read(t, EnvFile)
	wantFlags := "--server wss://hub.example:7443/agent/connect --ca-fingerprint " + testFP
	if flags, base := ParseEnv(env); flags != wantFlags || base != "https://github.com/Docker-Hunterpedia/serverdock/releases" {
		t.Errorf("agent.env: %q", env)
	}
	if got := f.fchowns[DataDir+"/"+agentupgrade.LockFile]; got != [2]int{990, 990} {
		t.Errorf("upgrade.lock was given to %v by descriptor, want the agent user", got)
	}
	if _, ok := f.chowns[DataDir+"/"+agentupgrade.LockFile]; ok {
		t.Error("upgrade.lock was chowned by path")
	}
	// The lock is released once the install is done.
	l := agentupgrade.Layout{Binary: filepath.Join(f.Root, BinDir, "serverdock-agent"), Data: filepath.Join(f.Root, DataDir)}
	if unlock, err := l.Lock(); err != nil {
		t.Errorf("the lock is still held after the install: %v", err)
	} else {
		unlock()
	}
	if st, _ := os.Stat(filepath.Join(f.Root, EnvFile)); st.Mode().Perm() != 0o600 {
		t.Errorf("agent.env mode %v", st.Mode())
	}
	if st, _ := os.Stat(filepath.Join(f.Root, DataDir)); st.Mode().Perm() != 0o700 {
		t.Errorf("data mode %v", st.Mode())
	}
	owned := func(prefix string, want [2]int) bool {
		for p, o := range f.allChowns() {
			if strings.HasPrefix(p, prefix) && o == want {
				return true
			}
		}
		return false
	}
	// The binary is written under a temp name and renamed, owned by the agent user; agent.env and the unit are root's.
	if f.chowns[DataDir] != [2]int{990, 990} || f.chowns[BinDir] != [2]int{990, 990} || !owned(BinDir+"/.serverdock-agent.tmp", [2]int{990, 990}) ||
		!owned(EtcDir+"/.agent.env.tmp", [2]int{0, 0}) || !owned("/etc/systemd/system/.serverdock-agent.service.tmp", [2]int{0, 0}) {
		t.Errorf("owners: %v", f.chowns)
	}
	if !f.ran("useradd", "--system") || !f.ran("systemctl", "daemon-reload") || !f.ran("systemctl", "enable") || !f.ran("systemctl", "restart") {
		t.Errorf("commands: %v", f.cmds)
	}
	// Enrolled as the agent user, with the token only in a file the agent owns; both files are gone.
	if len(f.enrollEnv) != 1 || f.enrollEnv[0][0] != BinDir+"/serverdock-agent" || f.enrollEnv[0][1] != "enroll" {
		t.Errorf("enroll: %v", f.enrollEnv)
	}
	if f.has(DataDir+"/.enroll-token") || f.has("/tmp/serverdock-root.AbCdEfGh12/token") || f.has("/tmp/serverdock-root.AbCdEfGh12/install.sh") || f.has("/tmp/serverdock-root.AbCdEfGh12") {
		t.Error("a token file or the staging directory is left")
	}
	unit := f.read(t, UnitFile)
	if !strings.Contains(unit, "ExecStart="+BinDir+"/serverdock-agent run --data "+DataDir+" $SERVERDOCK_AGENT_FLAGS") ||
		!strings.Contains(unit, "SupplementaryGroups=998") || !strings.Contains(unit, "CapabilityBoundingSet=\n") || strings.Contains(unit, "AmbientCapabilities") {
		t.Errorf("worker unit:\n%s", unit)
	}
}

func TestInstallFreshEdge(t *testing.T) {
	f := newFake(t)
	if code := RunInstall(context.Background(), f.Host, Shape{Edge: true}, f.opts(t, true)); code != 0 {
		t.Fatalf("exit %d\n%s", code, f.out.String())
	}
	if !f.has(BinDir + "/serverdock") {
		t.Error("no serverdock binary")
	}
	flags, _ := ParseEnv(f.read(t, EnvFile))
	if !strings.HasSuffix(flags, " --proxy") {
		t.Errorf("flags %q", flags)
	}
	unit := f.read(t, UnitFile)
	for _, want := range []string{"ExecStart=" + BinDir + "/serverdock agent --data", "AmbientCapabilities=CAP_NET_BIND_SERVICE", "MemoryHigh=128M", "MemoryMax=192M",
		"ExecStartPre=-" + BinDir + "/serverdock.prev agent upgrade-guard"} {
		if !strings.Contains(unit, want) {
			t.Errorf("edge unit lacks %q", want)
		}
	}
	if f.enrollEnv[0][1] != "agent" || f.enrollEnv[0][2] != "enroll" {
		t.Errorf("edge enrolls through `serverdock agent enroll`: %v", f.enrollEnv)
	}
}

// TestAgentUnitLines pins the lines plan 0032 D3 names, including the restart and start-limit
// numbers the upgrade guard's arithmetic depends on (X0032-2).
func TestAgentUnitLines(t *testing.T) {
	worker, edge := UnitText(Shape{}, 998), UnitText(Shape{Edge: true}, 998)
	common := []string{
		"Type=notify", "User=serverdock-agent", "NoNewPrivileges=yes", "ProtectSystem=strict", "ReadWritePaths=/var/lib/serverdock-agent",
		"NoExecPaths=/", "ExecPaths=/var/lib/serverdock-agent/bin/", "PrivateTmp=yes", "ProtectHome=yes",
		"RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK", "Environment=GODEBUG=disablethp=1", "TimeoutStartSec=120",
		"Restart=always", "RestartSec=2", "RestartPreventExitStatus=78", "StartLimitIntervalSec=60", "StartLimitBurst=6",
		"EnvironmentFile=/etc/serverdock-agent/agent.env", "SupplementaryGroups=998", "WantedBy=multi-user.target",
	}
	for _, u := range []string{worker, edge} {
		for _, l := range common {
			if !hasLine(u, l) {
				t.Errorf("missing line %q", l)
			}
		}
	}
	for _, l := range []string{"MemoryHigh=48M", "MemoryMax=96M", "CapabilityBoundingSet=", "ExecStartPre=-/var/lib/serverdock-agent/bin/serverdock-agent.prev upgrade-guard"} {
		if !hasLine(worker, l) {
			t.Errorf("worker lacks %q", l)
		}
	}
	if strings.Contains(worker, "AmbientCapabilities") || strings.Contains(worker, "CAP_NET_BIND_SERVICE") {
		t.Error("a worker may not bind low ports")
	}
	for _, l := range []string{"MemoryHigh=128M", "MemoryMax=192M", "AmbientCapabilities=CAP_NET_BIND_SERVICE"} {
		if !hasLine(edge, l) {
			t.Errorf("edge lacks %q", l)
		}
	}
	// The start-limit arithmetic: 4 starts of RestartSec=2 fit well inside the 60 s window, and
	// the burst (6) is above the 4 starts a crash loop needs before the guard rolls back.
	if !(2*4 < 60 && 6 > 4) {
		t.Fatal("arithmetic")
	}
	// The StartLimit lines belong to [Unit], not [Service].
	unitSec := worker[strings.Index(worker, "[Unit]"):strings.Index(worker, "[Service]")]
	if !strings.Contains(unitSec, "StartLimitIntervalSec=60") || !strings.Contains(unitSec, "StartLimitBurst=6") {
		t.Error("the start limits must be in [Unit]")
	}
	if !strings.HasPrefix(worker, UnitHeader+"\n") {
		t.Error("header")
	}
}

func hasLine(text, line string) bool {
	for _, l := range strings.Split(text, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

// What root chose for the Docker page (plan 0046 C) is in the unit's flags, stays over a
// re-run that does not name it, and goes back with own.
func TestInstallKeepsTheDockerPage(t *testing.T) {
	f := newFake(t)
	o := f.opts(t, false)
	run := func(page, want string) {
		t.Helper()
		o.DockerPage = page
		if code := RunInstall(context.Background(), f.Host, Shape{}, o); code != 0 {
			t.Fatalf("%q: %d %s", page, code, f.out.String())
		}
		flags, _ := ParseEnv(f.read(t, EnvFile))
		if got := flagOf(flags, "docker-page"); got != want || strings.Count(flags, "--docker-page") > 1 {
			t.Fatalf("%q: %q", page, flags)
		}
		o.TokenFile, f.jcalls = "", 0
	}
	run("", "")
	run("view", "view")
	run("", "view")
	run("own", "")
	if got := flagOf("--server x --docker-page clean", "docker-page"); got != "clean" {
		t.Errorf("by hand: %q", got)
	}
	// Another hub's certificate authority: what was allowed for the old one does not carry over.
	for _, was := range []string{"view", "clean"} {
		run(was, was)
		if !strings.Contains(f.out.String(), "Docker page: "+was+" (as asked)") {
			t.Errorf("not said: %s", f.out.String())
		}
		f.out.Reset()
		run("", was)
		if !strings.Contains(f.out.String(), "Docker page: "+was+" (kept from the last install)") {
			t.Errorf("not said: %s", f.out.String())
		}
		f.out.Reset()
		same := o.CAFingerprint
		o.CAFingerprint = "sha256:" + strings.Repeat("cd", 32)
		run("", "")
		if !strings.Contains(f.out.String(), "Docker page: own. The last install allowed "+was) {
			t.Errorf("not said: %s", f.out.String())
		}
		f.out.Reset()
		o.CAFingerprint = same
	}
	o.DockerPage = "all"
	if err := o.Validate(Shape{}); err == nil {
		t.Error("an odd value was accepted")
	}
}

func TestInstallRerunKeepsIdentityAndBaseURL(t *testing.T) {
	f := newFake(t)
	o := f.opts(t, false)
	o.BaseURL = "https://mirror.example/releases"
	if code := RunInstall(context.Background(), f.Host, Shape{}, o); code != 0 {
		t.Fatalf("first: %d %s", code, f.out.String())
	}
	if _, base := ParseEnv(f.read(t, EnvFile)); base != "https://mirror.example/releases" {
		t.Fatalf("base %q", base)
	}
	// Mark some identity-side state that must survive.
	if err := os.WriteFile(filepath.Join(f.Root, DataDir, "instance"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.cmds, f.enrollEnv, f.jcalls = nil, nil, 0
	// A re-run with no token and no base URL: identity, instance and the recorded base URL stay.
	again := InstallOptions{Server: o.Server, CAFingerprint: testFP}
	if code := RunInstall(context.Background(), f.Host, Shape{}, again); code != 0 {
		t.Fatalf("re-run: %d %s", code, f.out.String())
	}
	if len(f.enrollEnv) != 0 {
		t.Error("a re-run enrolled again")
	}
	if _, base := ParseEnv(f.read(t, EnvFile)); base != "https://mirror.example/releases" {
		t.Errorf("the recorded base URL was lost: %q", base)
	}
	if f.read(t, DataDir+"/instance") != "keep" || !f.has(DataDir+"/identity/agent.crt") {
		t.Error("identity or instance changed")
	}
	if f.ran("useradd", "--system") {
		t.Error("the user was created twice")
	}
	// A token without --force is not used (the identity stays), and is still deleted.
	o3 := f.opts(t, false)
	f.enrollEnv = nil
	if code := RunInstall(context.Background(), f.Host, Shape{}, o3); code != 0 || len(f.enrollEnv) != 0 {
		t.Fatalf("token without force: %d %v", code, f.enrollEnv)
	}
	if f.has(o3.TokenFile) {
		t.Error("the unused token file was left")
	}
	// With --force it enrolls again.
	o4 := f.opts(t, false)
	o4.Force = true
	if code := RunInstall(context.Background(), f.Host, Shape{}, o4); code != 0 || len(f.enrollEnv) != 1 || f.enrollEnv[0][len(f.enrollEnv[0])-1] != "--force" {
		t.Fatalf("force: %d %v", code, f.enrollEnv)
	}
	// A new base URL given again wins.
	o5 := InstallOptions{Server: o.Server, CAFingerprint: testFP, BaseURL: "https://other.example/r"}
	RunInstall(context.Background(), f.Host, Shape{}, o5)
	if _, base := ParseEnv(f.read(t, EnvFile)); base != "https://other.example/r" {
		t.Errorf("base %q", base)
	}
}

func TestInstallTokenDeletedOnFailureAndRefusals(t *testing.T) {
	f := newFake(t)
	f.enrollErr = errors.New("exit status 1")
	o := f.opts(t, false)
	if code := RunInstall(context.Background(), f.Host, Shape{}, o); code == 0 {
		t.Fatal("a failed enrollment passed")
	}
	if f.has(DataDir+"/.enroll-token") || f.has(o.TokenFile) || f.has(o.CleanupDir) {
		t.Error("the token or the staging directory survived a failed enrollment")
	}
	out := f.out.String()
	if !strings.Contains(out, "The token may still be unused") || strings.Contains(out, "connected") {
		t.Errorf("honest failure output: %s", out)
	}
	if f.ran("systemctl", "restart") || f.ran("systemctl", "enable") {
		t.Error("the unit was started after a failed enrollment")
	}

	// A bad token file content.
	g := newFake(t)
	o = g.opts(t, false)
	if err := os.WriteFile(filepath.Join(g.Root, o.TokenFile), []byte("not-a-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := RunInstall(context.Background(), g.Host, Shape{}, o); code != 2 || len(g.enrollEnv) != 0 {
		t.Errorf("bad token: %d", code)
	}
	if g.has(o.TokenFile) {
		t.Error("a bad token file was left")
	}

	// No identity and no token.
	h := newFake(t)
	if code := RunInstall(context.Background(), h.Host, Shape{}, InstallOptions{Server: "wss://hub.example:7443/agent/connect", CAFingerprint: testFP}); code != 2 {
		t.Errorf("no token: %d", code)
	}
	if h.has(UnitFile) {
		t.Error("a unit was written for an install that cannot enroll")
	}
}

func TestInstallNotConnectedIsSaidHonestly(t *testing.T) {
	f := newFake(t)
	f.connectOn = 0
	code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false))
	out := f.out.String()
	if code == 0 || strings.Contains(out, "connected:") || !strings.Contains(out, "started but not connected yet (see: journalctl -u serverdock-agent)") {
		t.Fatalf("%d %s", code, out)
	}
	if f.jcalls < 20 {
		t.Errorf("waited for only %d polls", f.jcalls)
	}
}

func TestInstallPortsTakenWithProxyAndDockerMissing(t *testing.T) {
	f := newFake(t)
	f.ports = map[int]string{443: "the program nginx"}
	o := f.opts(t, true)
	code := RunInstall(context.Background(), f.Host, Shape{Edge: true}, o)
	if code == 0 || !strings.Contains(f.out.String(), "port 443 is already in use by the program nginx") {
		t.Fatalf("%d %s", code, f.out.String())
	}
	if f.has(UnitFile) || f.has(DataDir) || len(f.enrollEnv) != 0 {
		t.Error("something was written before the port check")
	}
	// Our own running unit holding the ports is a re-run, not a conflict.
	f2 := newFake(t)
	f2.ports = map[int]string{80: "the program serverdock", 443: "the program serverdock"}
	f2.active = true
	if err := os.MkdirAll(filepath.Join(f2.Root, filepath.Dir(UnitFile)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f2.Root, UnitFile), []byte(UnitText(Shape{Edge: true}, 998)), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := RunInstall(context.Background(), f2.Host, Shape{Edge: true}, f2.opts(t, true)); code != 0 {
		t.Errorf("re-run with our own unit active: %d %s", code, f2.out.String())
	}
	// V11: an active WORKER unit does not own 80 and 443: turning it into an edge server finds them taken.
	w := newFake(t)
	w.ports = map[int]string{80: "the program serverdock-agent"}
	w.active = true
	os.MkdirAll(filepath.Join(w.Root, filepath.Dir(UnitFile)), 0o755)
	os.WriteFile(filepath.Join(w.Root, UnitFile), []byte(UnitText(Shape{}, 998)), 0o644)
	if code := RunInstall(context.Background(), w.Host, Shape{Edge: true}, w.opts(t, true)); code == 0 {
		t.Error("a worker unit being replaced by an edge one skipped the port check")
	}
	// A worker never checks the ports.
	f3 := newFake(t)
	f3.ports = map[int]string{80: "x", 443: "y"}
	if code := RunInstall(context.Background(), f3.Host, Shape{}, f3.opts(t, false)); code != 0 {
		t.Errorf("worker: %d", code)
	}
	// Docker missing: exit 10, and --check says the same without writing anything.
	f4 := newFake(t)
	f4.dockerErr = fmt.Errorf("%w (found 24.0.1)", ErrNoDocker)
	o4 := f4.opts(t, false)
	o4.Check = true
	if code := RunInstall(context.Background(), f4.Host, Shape{}, o4); code != ExitDockerMissing {
		t.Errorf("docker: %d", code)
	}
	if f4.has(DataDir) || f4.has(UnitFile) {
		t.Error("--check wrote something")
	}
	f5 := newFake(t)
	f5.dockerErr = errors.New("permission denied")
	if code := RunInstall(context.Background(), f5.Host, Shape{}, f5.opts(t, false)); code != 1 {
		t.Errorf("docker error: %d", code)
	}
}

// TestInstallerNeverEchoesToken: the token is in no output, no command line, no environment of
// any command, no unit, no agent.env and no file that remains (plan 0032 security notes).
func TestInstallerNeverEchoesToken(t *testing.T) {
	f := newFake(t)
	f.enrollErr = errors.New("exit status 1")
	o := f.opts(t, false)
	RunInstall(context.Background(), f.Host, Shape{}, o)
	g := newFake(t)
	RunInstall(context.Background(), g.Host, Shape{}, g.opts(t, false))
	for _, h := range []*fakeHost{f, g} {
		if strings.Contains(h.out.String(), testToken) {
			t.Error("the token is in the output")
		}
		for _, c := range h.cmds {
			if strings.Contains(strings.Join(c, " "), testToken) {
				t.Errorf("the token is in a command: %v", c)
			}
		}
		for _, c := range h.enrollEnv {
			if strings.Contains(strings.Join(c, " "), testToken) {
				t.Errorf("the token is on the enroll command line: %v", c)
			}
		}
		_ = filepath.Walk(h.Root, func(p string, info os.FileInfo, err error) error {
			if err == nil && info.Mode().IsRegular() {
				if b, _ := os.ReadFile(p); strings.Contains(string(b), testToken) {
					t.Errorf("the token is in %s", p)
				}
			}
			return nil
		})
	}
	// No shell: no command is sh -c.
	for _, c := range g.cmds {
		if c[0] == "sh" || c[0] == "bash" {
			t.Errorf("a shell was used: %v", c)
		}
	}
}

func TestInstallValidation(t *testing.T) {
	good := InstallOptions{Server: "wss://hub.example:7443/agent/connect", CAFingerprint: testFP}
	if err := good.Validate(Shape{}); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(o *InstallOptions){
		"cleartext":      func(o *InstallOptions) { o.Server = "ws://hub.example/agent/connect" },
		"space in url":   func(o *InstallOptions) { o.Server = "wss://hub.example:7443/agent/connect x" },
		"percent":        func(o *InstallOptions) { o.Server = "wss://hub.example:7443/agent/connect%20" },
		"fingerprint":    func(o *InstallOptions) { o.CAFingerprint = "sha256:xyz" },
		"token path":     func(o *InstallOptions) { o.TokenFile = "tmp/rel; rm -rf /" },
		"cleanup path":   func(o *InstallOptions) { o.CleanupDir = "/tmp/other" },
		"cleanup dotdot": func(o *InstallOptions) { o.CleanupDir = "/tmp/serverdock-root.../x" },
		"group":          func(o *InstallOptions) { o.DockerGroup = "a b" },
		"base http":      func(o *InstallOptions) { o.BaseURL = "http://mirror.example/r" },
		"base quote":     func(o *InstallOptions) { o.BaseURL = "https://mirror.example/r'x" },
		"shape":          func(o *InstallOptions) { o.Proxy = true },
	}
	for name, mut := range bad {
		o := good
		mut(&o)
		if err := o.Validate(Shape{}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestInstallRefusesWithoutRoot(t *testing.T) {
	f := newFake(t)
	f.Euid = 1000
	if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code == 0 || f.has(UnitFile) {
		t.Fatalf("%d", code)
	}
}

func TestFullBinaryInstallNeedsProxy(t *testing.T) {
	var errb bytes.Buffer
	a := Agent{Prog: "serverdock agent", Version: "9", StartEdge: func(Config, *slog.Logger) (*Edge, func(), error) { return nil, nil, nil }}
	if code := a.Main([]string{"install", "--server", "wss://hub.example:7443/agent/connect", "--ca-fingerprint", testFP}, &errb); code != 2 || !strings.Contains(errb.String(), "add --proxy") {
		t.Fatalf("%d %s", code, errb.String())
	}
	errb.Reset()
	if code := slim().Main([]string{"install", "--proxy"}, &errb); code != 2 {
		t.Errorf("the worker agent has no --proxy: %d", code)
	}
}

func TestInstallRemovesTheStageOnlyWhenItIsInstallShsDirectory(t *testing.T) {
	f := newFake(t)
	stage := "/var/lib/.serverdock-install.Ab12Cd"
	if err := os.MkdirAll(filepath.Join(f.Root, stage), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(f.Root, stage, "serverdock-agent"), []byte("x"), 0o700)
	o := f.opts(t, false)
	o.Stage = stage
	if code := RunInstall(context.Background(), f.Host, Shape{}, o); code != 0 {
		t.Fatalf("%d %s", code, f.out.String())
	}
	if f.has(stage) {
		t.Error("the stage was left")
	}
	// Anything else is refused up front, before a thing is touched.
	for _, bad := range []string{"/var/lib/serverdock", "/var/lib/.serverdock-install.", "/var/lib/.serverdock-install.Ab12Cd/..", "/tmp/.serverdock-install.Ab12Cd", "/var/lib/.serverdock-install.Ab12Cd/x"} {
		o := InstallOptions{Server: "wss://hub.example:7443/agent/connect", CAFingerprint: testFP, Stage: bad}
		if err := o.Validate(Shape{}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// K3/K4: a path that is not a token file is never deleted, a token file that is loose is refused,
// and a directory the installer needs must be a real one.
func TestInstallDeletesOnlyAValidatedTokenFile(t *testing.T) {
	f := newFake(t)
	o := f.opts(t, false)
	other := filepath.Join(f.Root, "tmp", "notes.txt")
	if err := os.WriteFile(other, []byte("my notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.TokenFile = "/tmp/notes.txt"
	RunInstall(context.Background(), f.Host, Shape{}, o)
	if !f.has("/tmp/notes.txt") {
		t.Error("a file that is not a token was deleted")
	}
	// A group-readable token file is refused (the same rule as every token file).
	g := newFake(t)
	o = g.opts(t, false)
	if err := os.Chmod(filepath.Join(g.Root, o.TokenFile), 0o640); err != nil {
		t.Fatal(err)
	}
	if code := RunInstall(context.Background(), g.Host, Shape{}, o); code == 0 || len(g.enrollEnv) != 0 {
		t.Errorf("a loose token file: %d", code)
	}
}

func TestInstallRefusesALinkedBinDir(t *testing.T) {
	f := newFake(t)
	o := f.opts(t, false)
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Join(f.Root, DataDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(f.Root, BinDir)); err != nil {
		t.Fatal(err)
	}
	if code := RunInstall(context.Background(), f.Host, Shape{}, o); code == 0 {
		t.Error("a linked bin directory was used")
	}
	if ents, _ := os.ReadDir(elsewhere); len(ents) != 0 {
		t.Error("files were written through the link")
	}
}

// P1: the installer writes the root-owned key set the agent's upgrades check, and a retired id is
// never put back, whichever binary (one that still embeds the retired key, a downgrade) runs it.
func TestInstallWritesRootKeySetAndNeverReaddsRetiredKey(t *testing.T) {
	f := newFake(t)
	id := f.keys.Keys[0].ID
	if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code != 0 {
		t.Fatalf("%d %s", code, f.out.String())
	}
	if got := f.read(t, KeysDir+"/"+id+".pem"); got != string(f.keyPEM) {
		t.Errorf("key file %q", got)
	}
	if st, _ := os.Stat(filepath.Join(f.Root, KeysDir, id+".pem")); st.Mode().Perm() != 0o644 {
		t.Errorf("mode %v", st.Mode())
	}
	if err := agentupgrade.RootTrusts(filepath.Join(f.Root, KeysDir), id); err != nil {
		t.Errorf("the written set is not trusted by the upgrade check: %v", err)
	}
	// The key is retired by hand; a re-run by a binary that still embeds it removes the file and says so.
	if err := os.WriteFile(filepath.Join(f.Root, KeysDir, "retired"), []byte(" "+id+"\t\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.out.Reset()
	if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code != 0 {
		t.Fatalf("%d %s", code, f.out.String())
	}
	if f.has(KeysDir + "/" + id + ".pem") {
		t.Error("a retired key's file was kept or put back")
	}
	if !strings.Contains(f.out.String(), "retired and is not added") {
		t.Errorf("the output does not say so: %s", f.out.String())
	}
	if err := agentupgrade.RootTrusts(filepath.Join(f.Root, KeysDir), id); err == nil {
		t.Error("a retired key is trusted")
	}
}

// The key directories are 0755 even when root's umask is 077 (hardened hosts): the agent user must
// reach keys/ for its own upgrades. A re-run repairs directories an older installer left at 0700.
func TestInstallKeyDirsAreReadableWhateverTheUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	f := newFake(t)
	check := func(when string) {
		t.Helper()
		for _, d := range []string{EtcDir, KeysDir} {
			st, err := os.Stat(filepath.Join(f.Root, d))
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode().Perm() != 0o755 {
				t.Errorf("%s: %s is %v, want 0755", when, d, st.Mode().Perm())
			}
		}
	}
	if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code != 0 {
		t.Fatalf("%d %s", code, f.out.String())
	}
	check("fresh install under umask 077")
	for _, d := range []string{KeysDir, EtcDir} {
		if err := os.Chmod(filepath.Join(f.Root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.out.Reset()
	if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code != 0 {
		t.Fatalf("%d %s", code, f.out.String())
	}
	check("re-run over 0700 directories")
}

// Q2: a re-run during or after a cut-off upgrade removes the leftovers of both names and the other
// shape's program, and settles upgrade.json; a finished upgrade's record stays.
func TestInstallRerunSettlesALeftoverUpgrade(t *testing.T) {
	f := newFake(t)
	put := func(p, c string) {
		full := filepath.Join(f.Root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"serverdock-agent.prev", "serverdock-agent.new", "serverdock-agent.prev.tmp", "serverdock", "serverdock.prev", "serverdock.new"} {
		put(BinDir+"/"+p, "x")
	}
	put(DataDir+"/"+agentupgrade.ProxyStatePrev, "{}")
	put(DataDir+"/"+agentupgrade.StateFile, `{"from":"0.1.0","to":"0.2.0","floor":"","phase":"trial","attempts":1,"started_at":"2026-01-01T00:00:00Z"}`)
	if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code != 0 {
		t.Fatalf("%d %s", code, f.out.String())
	}
	for _, p := range []string{"serverdock-agent.prev", "serverdock-agent.new", "serverdock-agent.prev.tmp", "serverdock", "serverdock.prev", "serverdock.new"} {
		if f.has(BinDir + "/" + p) {
			t.Errorf("%s was left", p)
		}
	}
	if !f.has(BinDir + "/serverdock-agent") {
		t.Error("the program is gone")
	}
	if f.has(DataDir+"/"+agentupgrade.ProxyStatePrev) || f.has(DataDir+"/"+agentupgrade.StateFile) {
		t.Error("the proxy-state copy or the trial record was left")
	}
	// A finished upgrade's record is history, not a leftover.
	g := newFake(t)
	os.MkdirAll(filepath.Join(g.Root, DataDir), 0o700)
	os.WriteFile(filepath.Join(g.Root, DataDir, agentupgrade.StateFile), []byte(`{"from":"0.1.0","to":"0.2.0","floor":"","phase":"done","attempts":0,"started_at":"2026-01-01T00:00:00Z"}`), 0o600)
	if code := RunInstall(context.Background(), g.Host, Shape{}, g.opts(t, false)); code != 0 {
		t.Fatalf("%d %s", code, g.out.String())
	}
	if !g.has(DataDir + "/" + agentupgrade.StateFile) {
		t.Error("a finished upgrade's record was removed")
	}
}

// Q6: the unit's failed state (start limit hit) is reset before the start.
func TestInstallResetsAFailedUnitBeforeTheStart(t *testing.T) {
	f := newFake(t)
	if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code != 0 {
		t.Fatal(f.out.String())
	}
	reset, restart := -1, -1
	for i, c := range f.cmds {
		if c[0] == "systemctl" && len(c) > 1 {
			switch c[1] {
			case "reset-failed":
				reset = i
			case "restart":
				restart = i
			}
		}
	}
	if reset < 0 || restart < 0 || reset > restart {
		t.Errorf("reset-failed at %d, restart at %d: %v", reset, restart, f.cmds)
	}
}

// Q7: a holder of port 80 or 443 that runs in our own unit is ours, even when the unit is not
// "active" at this instant (it is restarting).
func TestInstallPortHeldByOurOwnUnitIsNotAConflict(t *testing.T) {
	f := newFake(t)
	f.ports = map[int]string{80: "the program serverdock", 443: "the program serverdock"}
	f.ours = map[int]bool{80: true, 443: true}
	if code := RunInstall(context.Background(), f.Host, Shape{Edge: true}, f.opts(t, true)); code != 0 {
		t.Fatalf("%d %s", code, f.out.String())
	}
	g := newFake(t)
	g.ports = map[int]string{80: "the program serverdock", 443: "the program nginx"}
	g.ours = map[int]bool{80: true}
	if code := RunInstall(context.Background(), g.Host, Shape{Edge: true}, g.opts(t, true)); code == 0 || !strings.Contains(g.out.String(), "port 443") {
		t.Fatalf("a stranger on 443 was ignored: %d %s", code, g.out.String())
	}
}

// P4: the owner is set on the open file, so the real host has an Fchown.
func TestRealHostChownsTheOpenFile(t *testing.T) {
	h, err := NewHost(&bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if h.Fchown == nil || h.Keys == nil || h.PortIsOurs == nil {
		t.Error("the real host lacks Fchown, Keys or PortIsOurs")
	}
}

// The other shape's program goes only after daemon-reload succeeded: until then the unit on disk
// may still name it.
func TestInstallKeepsTheOtherShapeUntilDaemonReloadSucceeds(t *testing.T) {
	f := newFake(t)
	full := filepath.Join(f.Root, BinDir, "serverdock")
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("other"), 0o755); err != nil {
		t.Fatal(err)
	}
	inner := f.Host.Exec
	f.Host.Exec = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "systemctl" && len(args) > 0 && args[0] == "daemon-reload" {
			return nil, errors.New("reload failed")
		}
		return inner(ctx, name, args...)
	}
	if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code == 0 {
		t.Fatal("the install went on after a failed daemon-reload")
	}
	if !f.has(BinDir + "/serverdock") {
		t.Error("the other shape's program was removed before daemon-reload succeeded")
	}
	f.Host.Exec = inner
	if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code != 0 {
		t.Fatal(f.out.String())
	}
	if f.has(BinDir + "/serverdock") {
		t.Error("the other shape's program was kept")
	}
}

// An upgrade that holds the upgrade lock is not disturbed: the install refuses, and touches nothing.
func TestInstallRefusesWhileAnUpgradeHoldsTheLock(t *testing.T) {
	f := newFake(t)
	if err := os.MkdirAll(filepath.Join(f.Root, DataDir), 0o700); err != nil {
		t.Fatal(err)
	}
	l := agentupgrade.Layout{Binary: filepath.Join(f.Root, BinDir, "serverdock-agent"), Data: filepath.Join(f.Root, DataDir)}
	unlock, err := l.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code == 0 {
		t.Fatal("the install ran during an upgrade")
	}
	if !strings.Contains(f.out.String(), "systemctl stop serverdock-agent") {
		t.Errorf("no way out in %q", f.out.String())
	}
	if !strings.Contains(f.out.String(), "upgrade of the agent is running") || f.has(BinDir+"/serverdock-agent") {
		t.Errorf("out %q; program placed: %v", f.out.String(), f.has(BinDir+"/serverdock-agent"))
	}
}

// A lock file that is a second name for another file, or not a regular file, is refused before any
// ownership change.
func TestInstallRefusesAnOddLockFile(t *testing.T) {
	for _, kind := range []string{"hardlink", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			f := newFake(t)
			data := filepath.Join(f.Root, DataDir)
			if err := os.MkdirAll(data, 0o700); err != nil {
				t.Fatal(err)
			}
			lock := filepath.Join(data, agentupgrade.LockFile)
			if kind == "hardlink" {
				other := filepath.Join(data, "other")
				if err := os.WriteFile(other, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(other, lock); err != nil {
					t.Fatal(err)
				}
			} else if err := syscall.Mkfifo(lock, 0o600); err != nil {
				t.Fatal(err)
			}
			if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code == 0 {
				t.Fatal("the install ran on an odd lock file")
			}
			if len(f.fchowns) != 0 || f.has(BinDir+"/serverdock-agent") {
				t.Errorf("fchowns %v; program placed %v", f.fchowns, f.has(BinDir+"/serverdock-agent"))
			}
		})
	}
}

// A lock file left by an earlier install (root's) is given to the agent user through its descriptor.
func TestInstallFixesAnOldRootLock(t *testing.T) {
	f := newFake(t)
	if err := os.MkdirAll(filepath.Join(f.Root, DataDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.Root, DataDir, agentupgrade.LockFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := RunInstall(context.Background(), f.Host, Shape{}, f.opts(t, false)); code != 0 {
		t.Fatalf("exit %d\n%s", code, f.out.String())
	}
	if got := f.fchowns[DataDir+"/"+agentupgrade.LockFile]; got != [2]int{990, 990} {
		t.Errorf("fchown %v", got)
	}
}

// A level of the root helper given to one panel does not wait for it while the server is
// with another: coming back, nobody was asked (plan 0062 D4).
func TestInstallDropsTheHelperLevelOfAnotherPanel(t *testing.T) {
	f := newFake(t)
	o := f.opts(t, false)
	level := f.Host.path(HostLevelFile)
	install := func() {
		t.Helper()
		if code := RunInstall(context.Background(), f.Host, Shape{}, o); code != 0 {
			t.Fatalf("%d %s", code, f.out.String())
		}
		o.TokenFile, f.jcalls = "", 0
	}
	install()
	given := "care " + o.CAFingerprint + "\n"
	if err := os.WriteFile(level, []byte(given), 0o644); err != nil {
		t.Fatal(err)
	}
	install()
	if b, err := os.ReadFile(level); err != nil || string(b) != given {
		t.Fatalf("the same panel: %q %v", b, err)
	}
	o.CAFingerprint = "sha256:" + strings.Repeat("cd", 32)
	f.out.Reset()
	install()
	if _, err := os.Lstat(level); err == nil || !strings.Contains(f.out.String(), "root helper was turned off") {
		t.Errorf("another panel: %v %s", err, f.out.String())
	}
}
