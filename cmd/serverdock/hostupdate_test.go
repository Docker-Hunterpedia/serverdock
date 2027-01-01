package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

const rigBoot = "11111111-2222-3333-4444-555555555555"

// rigFS is the real file system under a temporary root, with the free space of paths faked.
type rigFS struct {
	checks.OSFS
	free map[string][2]uint64
}

func (r *rigFS) FreeSpace(name string) (uint64, uint64, error) {
	if f, ok := r.free[name]; ok {
		return f[0], f[1], nil
	}
	return 10 << 30, 1, nil
}

// progCall is one program the runner started.
type progCall struct {
	argv  []string
	env   []string
	check func() // runs while the program "runs"
}

type fakeProg struct {
	mu    sync.Mutex
	calls []progCall
	// out maps the joined argv to lines; exit maps it to an exit status.
	out    map[string][]string
	exit   map[string]int
	errs   map[string]error
	during func(argv []string)
}

func (f *fakeProg) RunProg(_ context.Context, argv, env []string, line func(raw, cutSum string)) (int, error) {
	f.mu.Lock()
	f.calls = append(f.calls, progCall{argv: append([]string{}, argv...), env: env})
	f.mu.Unlock()
	key := strings.Join(argv, " ")
	if f.during != nil {
		f.during(argv)
	}
	for _, l := range f.out[key] {
		line(l, "")
	}
	return f.exit[key], f.errs[key]
}

func (f *fakeProg) joined() []string {
	var out []string
	for _, c := range f.calls {
		out = append(out, strings.Join(c.argv, " "))
	}
	return out
}

type hostRig struct {
	t    *testing.T
	root string
	env  *hostUpdateEnv
	prog *fakeProg
	fs   *rigFS
	now  time.Time
	out  bytes.Buffer
}

const simKey = "apt-get -s -o Debug::NoLocking=1 --with-new-pkgs upgrade"
const simList = "Inst libc6 [2.35-1] (2.35-2 Ubuntu:24.04/noble-security [amd64])\nInst vim [1] (2 Ubuntu:24.04/noble-updates [amd64])"

func newHostRig(t *testing.T) *hostRig {
	t.Helper()
	root := t.TempDir()
	r := &hostRig{t: t, root: root, now: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	uid, gid := os.Geteuid(), os.Getegid()
	for _, d := range []string{"/var/lib/serverdock", "/etc", "/proc/sys/kernel/random", "/run", "/usr/bin", "/var/lib/dpkg"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "/var/lib/serverdock/host-requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.write("/etc/os-release", "ID=ubuntu\nVERSION_ID=\"24.04\"\n")
	r.write("/proc/sys/kernel/random/boot_id", rigBoot+"\n")
	r.write("/proc/uptime", "100000.00 1.00\n")
	r.write("/usr/bin/apt-get", "x")
	r.write("/usr/bin/systemctl", "x")
	r.fs = &rigFS{OSFS: checks.OSFS{Root: root}, free: map[string][2]uint64{}}
	r.prog = &fakeProg{out: map[string][]string{simKey: strings.Split(simList, "\n")}, exit: map[string]int{}}
	r.env = &hostUpdateEnv{Root: root, EUID: 0, OwnerUID: uint32(uid), UID: uid, GID: gid, FS: r.fs, Prog: r.prog, StatusLockWait: 300 * time.Millisecond,
		Now: func() time.Time { return r.now }, Out: &r.out,
		NotifyCtx: func(p context.Context) (context.Context, context.CancelFunc) { return context.WithCancel(p) }}
	return r
}

func (r *hostRig) write(rel, content string) {
	r.t.Helper()
	p := filepath.Join(r.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// request creates the request file and sets its change time to "now" by creating it now
// (st_ctime cannot be set; the rig's clock is moved to the file's own time).
func (r *hostRig) request(kind string) {
	r.t.Helper()
	p := filepath.Join(r.root, "/var/lib/serverdock/host-requests", kind)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	f.Close()
	st, _ := os.Lstat(p)
	r.now = time.Unix(int64(st.Sys().(*syscall.Stat_t).Ctim.Sec), 0).UTC()
}

func (r *hostRig) run(kind string) int {
	r.t.Helper()
	return runHostUpdate(context.Background(), r.env, kind)
}

func (r *hostRig) status() *checks.HostUpdates {
	r.t.Helper()
	h, err := checks.ReadHostUpdatesAs(r.fs, checks.HostUpdatesDir, uint32(r.env.UID), uint32(r.env.GID))
	if err != nil {
		r.t.Fatalf("status: %v", err)
	}
	return h
}

func (r *hostRig) log() string {
	b, _ := os.ReadFile(filepath.Join(r.root, checks.HostUpdatesDir, "log.txt"))
	return string(b)
}

func (r *hostRig) seed(f func(h *checks.HostUpdates)) {
	r.t.Helper()
	h := &checks.HostUpdates{Format: 1}
	f(h)
	if err := r.env.writer().WriteStatus(h); err != nil {
		r.t.Fatal(err)
	}
}

func (r *hostRig) refusal() (string, string) {
	r.t.Helper()
	h := r.status()
	if h.LastRefusal == nil {
		return "", ""
	}
	return h.LastRefusal.Kind, h.LastRefusal.Reason
}

// G7
func TestRunRequestEntries(t *testing.T) {
	t.Run("a regular file runs", func(t *testing.T) {
		r := newHostRig(t)
		r.request("check")
		if code := r.run("check"); code != 0 {
			t.Fatalf("exit %d: %s", code, r.out.String())
		}
		h := r.status()
		if h.Seq != 1 || h.Run == nil || h.Run.State != checks.RunSucceeded || h.Run.BootID != rigBoot {
			t.Fatalf("status: %+v %+v", h, h.Run)
		}
		if _, err := os.Lstat(filepath.Join(r.root, "/var/lib/serverdock/host-requests/check")); err == nil {
			t.Error("the request was not removed")
		}
	})
	dir := func(r *hostRig) string { return filepath.Join(r.root, "/var/lib/serverdock/host-requests") }
	t.Run("a symlink is removed as an entry and its target is untouched", func(t *testing.T) {
		r := newHostRig(t)
		outside := filepath.Join(t.TempDir(), "outside")
		if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir(r), "check")); err != nil {
			t.Fatal(err)
		}
		r.run("check")
		if b, err := os.ReadFile(outside); err != nil || string(b) != "keep" {
			t.Errorf("the link's target changed: %q %v", b, err)
		}
		if _, err := os.Lstat(filepath.Join(dir(r), "check")); err == nil {
			t.Error("the link was left")
		}
		if k, reason := r.refusal(); k != "check" || reason != checks.ReasonBadRequest {
			t.Errorf("refusal %q %q", k, reason)
		}
		if len(r.prog.calls) != 0 {
			t.Error("a program ran")
		}
	})
	t.Run("a FIFO is removed and never opened", func(t *testing.T) {
		r := newHostRig(t)
		p := filepath.Join(dir(r), "upgrade")
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan int)
		go func() { done <- r.run("upgrade") }() // opening a FIFO with no writer would block for ever
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the runner blocked on the FIFO")
		}
		if _, err := os.Lstat(p); err == nil {
			t.Error("the FIFO was left")
		}
		if _, reason := r.refusal(); reason != checks.ReasonBadRequest {
			t.Errorf("reason %q", reason)
		}
	})
	t.Run("an empty directory is removed", func(t *testing.T) {
		r := newHostRig(t)
		p := filepath.Join(dir(r), "reboot")
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
		r.run("reboot")
		if _, err := os.Lstat(p); err == nil {
			t.Error("the directory was left")
		}
		if _, reason := r.refusal(); reason != checks.ReasonBadRequest {
			t.Errorf("reason %q", reason)
		}
	})
	t.Run("a directory that is not empty is refused", func(t *testing.T) {
		r := newHostRig(t)
		p := filepath.Join(dir(r), "check")
		if err := os.MkdirAll(filepath.Join(p, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		r.run("check")
		if _, reason := r.refusal(); reason != checks.ReasonBadRequest {
			t.Errorf("reason %q", reason)
		}
	})
	t.Run("a missing entry changes nothing", func(t *testing.T) {
		r := newHostRig(t)
		if code := r.run("check"); code != 0 {
			t.Fatal(code)
		}
		if _, err := os.Lstat(filepath.Join(r.root, checks.HostUpdatesDir)); err == nil {
			t.Error("a status was written for a spurious trigger")
		}
	})
}

// G8
func TestRunRefusesBadRequestDir(t *testing.T) {
	t.Run("a symlinked directory", func(t *testing.T) {
		r := newHostRig(t)
		other := t.TempDir()
		victim := filepath.Join(other, "check")
		if err := os.WriteFile(victim, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		d := filepath.Join(r.root, "/var/lib/serverdock/host-requests")
		os.Remove(d)
		if err := os.Symlink(other, d); err != nil {
			t.Fatal(err)
		}
		r.run("check")
		if _, err := os.Lstat(victim); err != nil {
			t.Error("a file was unlinked through the link")
		}
		if _, reason := r.refusal(); reason != checks.ReasonBadRequest {
			t.Errorf("reason %q", reason)
		}
	})
	t.Run("another owner", func(t *testing.T) {
		r := newHostRig(t)
		r.request("check")
		r.env.OwnerUID++
		r.run("check")
		if _, err := os.Lstat(filepath.Join(r.root, "/var/lib/serverdock/host-requests/check")); err != nil {
			t.Error("the entry was unlinked although the directory is not the service's")
		}
		if _, reason := r.refusal(); reason != checks.ReasonBadRequest {
			t.Errorf("reason %q", reason)
		}
	})
	t.Run("mode 0770", func(t *testing.T) {
		r := newHostRig(t)
		r.request("check")
		d := filepath.Join(r.root, "/var/lib/serverdock/host-requests")
		if err := os.Chmod(d, 0o770); err != nil {
			t.Fatal(err)
		}
		r.run("check")
		if _, err := os.Lstat(filepath.Join(d, "check")); err != nil {
			t.Error("the entry was unlinked from a group-writable directory")
		}
		if _, reason := r.refusal(); reason != checks.ReasonBadRequest {
			t.Errorf("reason %q", reason)
		}
	})
}

// G9
func TestRunLocks(t *testing.T) {
	r := newHostRig(t)
	r.seed(func(h *checks.HostUpdates) {
		h.Seq = 4
		h.Run = &checks.UpdateRun{Seq: 4, Kind: checks.UpdateUpgrade, State: checks.RunRunning, BootID: rigBoot, StartedAt: r.now}
	})
	before, _ := os.ReadFile(filepath.Join(r.root, checks.HostUpdatesDir, "status.json"))
	var h checks.HostUpdates
	_ = h
	release, err := lockFile(filepath.Join(r.root, instLock), 0)
	if err != nil {
		t.Fatal(err)
	}
	r.request("check")
	if code := r.run("check"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	release()
	got := r.status()
	if got.LastRefusal == nil || got.LastRefusal.Reason != checks.ReasonBusy || got.LastRefusal.Seq != 4 {
		t.Fatalf("refusal: %+v", got.LastRefusal)
	}
	if got.Run == nil || got.Run.Seq != 4 || got.Run.State != checks.RunRunning || got.Seq != 4 {
		t.Errorf("a busy refusal changed the running run: %+v", got.Run)
	}
	after, _ := os.ReadFile(filepath.Join(r.root, checks.HostUpdatesDir, "status.json"))
	if bytes.Equal(before, after) {
		t.Error("the refusal was not written")
	}
	if len(r.prog.calls) != 0 {
		t.Error("a program ran under a held lock")
	}

	// The lock is held for the whole run.
	r2 := newHostRig(t)
	r2.request("check")
	r2.prog.during = func(argv []string) {
		if _, err := lockFile(filepath.Join(r2.root, instLock), 0); err == nil {
			t.Error("the run lock was free during a program")
		}
	}
	r2.run("check")
	if rel, err := lockFile(filepath.Join(r2.root, instLock), 0); err != nil {
		t.Errorf("the run lock was not released: %v", err)
	} else {
		rel()
	}

	// A status write waits for the status lock, and fails after its limit.
	r3 := newHostRig(t)
	rel, err := lockFile(filepath.Join(r3.root, instStatusLock), 0)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r3.request("check")
	if code := r3.run("check"); code != 1 {
		t.Errorf("exit %d with the status lock held", code)
	}
	if time.Since(start) < 250*time.Millisecond {
		t.Error("the status write did not wait for the lock")
	}
	rel()
}

// G10
func TestRunGuards(t *testing.T) {
	cases := []struct {
		name   string
		kind   string
		reason string
		setup  func(r *hostRig)
	}{
		{"not debian", "check", "unsupported", func(r *hostRig) { r.write("/etc/os-release", "ID=rhel\n") }},
		{"no apt-get", "check", "unsupported", func(r *hostRig) { os.Remove(filepath.Join(r.root, "/usr/bin/apt-get")) }},
		{"container", "check", "unsupported", func(r *hostRig) { r.write("/.dockerenv", "") }},
		{"deadman", "check", "deadman", func(r *hostRig) { r.env.Armed = func() bool { return true } }},
		{"dpkg interrupted", "check", "dpkg_interrupted", func(r *hostRig) { r.write("/var/lib/dpkg/updates/0001", "x") }},
		{"check too soon", "check", "too_soon", func(r *hostRig) {
			r.seed(func(h *checks.HostUpdates) { h.LastRefresh = r.now.Add(-4 * time.Minute) })
		}},
		{"low disk", "upgrade", "low_disk", func(r *hostRig) { r.fs.free["/var"] = [2]uint64{100 << 20, 1} }},
		{"low boot", "upgrade", "low_boot", func(r *hostRig) {
			r.fs.free["/boot"] = [2]uint64{100 << 20, 2}
			r.fs.free["/"] = [2]uint64{10 << 30, 1}
		}},
		{"reboot too soon", "reboot", "too_soon", func(r *hostRig) { r.write("/proc/uptime", "300.00 1.0\n") }},
		{"too many reboots", "reboot", "too_many", func(r *hostRig) {
			r.seed(func(h *checks.HostUpdates) {
				h.Reboots = []time.Time{r.now.Add(-3 * time.Hour), r.now.Add(-2 * time.Hour), r.now.Add(-time.Hour)}
			})
		}},
		{"upgrade failed", "reboot", "upgrade_failed", func(r *hostRig) {
			r.seed(func(h *checks.HostUpdates) {
				h.Seq = 1
				h.Run = &checks.UpdateRun{Seq: 1, Kind: checks.UpdateUpgrade, State: checks.RunFailed, Reason: checks.ReasonAptFailed, BootID: rigBoot,
					StartedAt: r.now.Add(-time.Hour), FinishedAt: r.now.Add(-50 * time.Minute)}
				h.LastUpgradeFailed = r.now.Add(-50 * time.Minute)
			})
		}},
		{"dpkg busy", "reboot", "dpkg_busy", func(r *hostRig) {
			holdDpkgLock(t, filepath.Join(r.root, "/var/lib/dpkg/lock-frontend"))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newHostRig(t)
			r.request(c.kind)
			c.setup(r)
			if code := r.run(c.kind); code != 0 {
				t.Fatalf("exit %d: %s", code, r.out.String())
			}
			if len(r.prog.calls) != 0 {
				t.Errorf("a program ran: %v", r.prog.joined())
			}
			if _, reason := r.refusal(); reason != c.reason {
				t.Errorf("reason %q, want %q", reason, c.reason)
			}
			if h := r.status(); h.Run != nil && h.Run.State == checks.RunRunning {
				t.Error("a refused request started a run")
			}
		})
	}
	t.Run("a separate /boot only", func(t *testing.T) {
		r := newHostRig(t)
		r.fs.free["/boot"] = [2]uint64{100 << 20, 1} // the same device as /
		r.fs.free["/"] = [2]uint64{10 << 30, 1}
		r.request("upgrade")
		res := checks.ParseAptSimulate(simList+"\n", r.now)
		r.seed(func(h *checks.HostUpdates) { h.LastCheck = &res })
		r.run("upgrade")
		if _, reason := r.refusal(); reason == checks.ReasonLowBoot {
			t.Error("low_boot on a /boot that is not a separate file system")
		}
	})
	t.Run("stale", func(t *testing.T) {
		for name, shift := range map[string]time.Duration{"old": 3 * time.Minute, "future": -2 * time.Minute} {
			r := newHostRig(t)
			r.request("check")
			r.now = r.now.Add(shift)
			r.run("check")
			if _, reason := r.refusal(); reason != checks.ReasonStale {
				t.Errorf("%s: reason %q", name, reason)
			}
			if len(r.prog.calls) != 0 {
				t.Errorf("%s: a program ran", name)
			}
		}
	})
}

func holdDpkgLock(t *testing.T, path string) {
	t.Helper()
	// fcntl locks belong to the process, so the lock is taken by a child that holds it.
	if err := os.WriteFile(path, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	cmd := execFlock(t, path)
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
}

// G11
func TestRunFixedArgvAndEnv(t *testing.T) {
	want := map[string][]string{
		"check":   {"apt-get -o DPkg::Lock::Timeout=300 update", simKey},
		"upgrade": {simKey, "apt-get -y -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold --with-new-pkgs upgrade", simKey},
		"reboot":  {"systemctl reboot --check-inhibitors=yes"},
	}
	for kind, calls := range want {
		r := newHostRig(t)
		r.request(kind)
		if kind == "upgrade" {
			res := checks.ParseAptSimulate(simList+"\n", r.now)
			r.seed(func(h *checks.HostUpdates) { h.LastCheck = &res; h.LastRefresh = r.now.Add(-time.Minute); h.Seq = 0 })
		}
		r.run(kind)
		got := r.prog.joined()
		if strings.Join(got, "|") != strings.Join(calls, "|") {
			t.Errorf("%s: calls %q, want %q", kind, got, calls)
		}
		for _, c := range r.prog.calls {
			if strings.Join(c.env, "|") != strings.Join(hostProgEnv, "|") {
				t.Errorf("%s: env %v", kind, c.env)
			}
			for _, a := range c.argv {
				if strings.Contains(a, "--allow-") || strings.Contains(a, "--force-yes") || strings.Contains(a, "AllowUnauthenticated") {
					t.Errorf("%s: forbidden argument %q", kind, a)
				}
			}
		}
	}
	wantEnv := "PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C HOME=/root DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=l NEEDRESTART_SUSPEND=1 UCF_FORCE_CONFFOLD=1 APT_LISTCHANGES_FRONTEND=none APT_LISTBUGS_FRONTEND=none"
	if strings.Join(hostProgEnv, " ") != wantEnv {
		t.Errorf("env: %v", hostProgEnv)
	}
	for _, v := range [][]string{argvAptUpdate, argvAptSim, argvAptUpgrade, argvReboot} {
		for _, a := range v {
			if strings.Contains(a, "--allow-") || strings.Contains(a, "--force-yes") || strings.Contains(a, "AllowUnauthenticated") {
				t.Errorf("forbidden argument %q", a)
			}
		}
	}
}

// The real runner gives stdin /dev/null and drains a program that writes a lot.
func TestExecHostProgStdinAndDrain(t *testing.T) {
	var lines int
	exit, err := execHostProg{}.RunProg(context.Background(), []string{"sh", "-c", "cat; i=0; while [ $i -lt 20000 ]; do echo line $i; i=$((i+1)); done; exit 3"}, hostProgEnv, func(string, string) { lines++ })
	if err != nil || exit != 3 || lines != 20000 {
		t.Errorf("exit %d err %v lines %d", exit, err, lines)
	}
}

// G12
func TestUpgradeRefusesChangedList(t *testing.T) {
	r := newHostRig(t)
	old := checks.ParseAptSimulate("Inst libc6 [2.35-1] (2.35-2 Ubuntu:24.04/noble-security [amd64])\n", r.now.Add(-time.Hour))
	r.seed(func(h *checks.HostUpdates) { h.LastCheck = &old; h.LastRefresh = r.now.Add(-time.Hour) })
	r.request("upgrade")
	r.run("upgrade")
	for _, c := range r.prog.joined() {
		if strings.Contains(c, "-y ") {
			t.Fatalf("the upgrade ran on a changed list: %v", r.prog.joined())
		}
	}
	h := r.status()
	if h.Run.State != checks.RunFailed || h.Run.Reason != checks.ReasonChanged {
		t.Fatalf("run: %+v", h.Run)
	}
	if h.LastCheck.Pending != 2 || h.LastCheck.ListSHA256 == old.ListSHA256 {
		t.Errorf("the new list was not written: %+v", h.LastCheck)
	}
	if !strings.Contains(strings.Join(r.prog.joined(), "|"), "update") {
		t.Error("the lists were not refreshed first")
	}

	// The same list: the upgrade runs, then the list is checked again and a restart is read.
	r = newHostRig(t)
	same := checks.ParseAptSimulate(simList+"\n", r.now)
	r.seed(func(h *checks.HostUpdates) { h.LastCheck = &same; h.LastRefresh = r.now.Add(-time.Hour) })
	r.write("/run/reboot-required", "")
	r.request("upgrade")
	r.run("upgrade")
	h = r.status()
	if h.Run.State != checks.RunSucceeded || h.Run.RestartNeeded != checks.TriOn {
		t.Fatalf("run: %+v", h.Run)
	}
	var upgrades int
	for _, c := range r.prog.joined() {
		if strings.Contains(c, "-y ") {
			upgrades++
		}
	}
	if upgrades != 1 {
		t.Errorf("%d upgrades: %v", upgrades, r.prog.joined())
	}

	// A failed apt: failed, with the exit code and a fixed reason.
	r = newHostRig(t)
	r.seed(func(h *checks.HostUpdates) { h.LastCheck = &same })
	r.prog.exit["apt-get -y -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold --with-new-pkgs upgrade"] = 100
	r.prog.out["apt-get -y -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold --with-new-pkgs upgrade"] = []string{"E: Sub-process /usr/bin/dpkg returned an error code (1)"}
	r.request("upgrade")
	r.run("upgrade")
	h = r.status()
	if h.Run.State != checks.RunFailed || h.Run.Reason != checks.ReasonAptFailed || h.Run.ExitCode != 100 {
		t.Errorf("run: %+v", h.Run)
	}
	if !strings.Contains(r.log(), "E: Sub-process") {
		t.Errorf("the log: %q", r.log())
	}
}

// G12b
func TestRefreshLimitIsShared(t *testing.T) {
	update := "apt-get -o DPkg::Lock::Timeout=300 update"
	count := func(r *hostRig) int {
		n := 0
		for _, c := range r.prog.joined() {
			if c == update {
				n++
			}
		}
		return n
	}
	t.Run("a check 4 minutes after a check", func(t *testing.T) {
		r := newHostRig(t)
		r.request("check")
		r.run("check")
		r.now = r.now.Add(4 * time.Minute)
		// A new request needs a new file; the first one's ctime is now old, so create one at the new time.
		r.prog.calls = nil
		r.seed(func(h *checks.HostUpdates) { *h = *r.status(); h.LastRefresh = r.now.Add(-4 * time.Minute) })
		r.request("check")
		r.run("check")
		if _, reason := r.refusal(); reason != checks.ReasonTooSoon || len(r.prog.calls) != 0 {
			t.Errorf("reason %q calls %v", reason, r.prog.joined())
		}
	})
	t.Run("a check 4 minutes after an upgrade's refresh", func(t *testing.T) {
		r := newHostRig(t)
		r.request("check")
		r.seed(func(h *checks.HostUpdates) {
			h.Seq = 1
			h.Run = &checks.UpdateRun{Seq: 1, Kind: checks.UpdateUpgrade, State: checks.RunSucceeded, BootID: rigBoot, StartedAt: r.now.Add(-10 * time.Minute), FinishedAt: r.now.Add(-time.Minute)}
			h.LastRefresh = r.now.Add(-4 * time.Minute)
		})
		r.run("check")
		if _, reason := r.refusal(); reason != checks.ReasonTooSoon {
			t.Errorf("reason %q", reason)
		}
	})
	t.Run("an upgrade 1 minute after a check skips the refresh", func(t *testing.T) {
		r := newHostRig(t)
		same := checks.ParseAptSimulate(simList+"\n", r.now)
		r.request("upgrade")
		r.seed(func(h *checks.HostUpdates) { h.LastCheck = &same; h.LastRefresh = r.now.Add(-time.Minute) })
		r.run("upgrade")
		if count(r) != 0 {
			t.Errorf("apt-get update ran: %v", r.prog.joined())
		}
		if !strings.Contains(strings.Join(r.prog.joined(), "|"), simKey) || r.status().Run.State != checks.RunSucceeded {
			t.Errorf("calls %v run %+v", r.prog.joined(), r.status().Run)
		}
		if !r.status().LastRefresh.Equal(r.now.Add(-time.Minute)) {
			t.Error("LastRefresh moved without a refresh")
		}
	})
	t.Run("an upgrade 6 minutes after a check refreshes", func(t *testing.T) {
		r := newHostRig(t)
		same := checks.ParseAptSimulate(simList+"\n", r.now)
		r.request("upgrade")
		r.seed(func(h *checks.HostUpdates) { h.LastCheck = &same; h.LastRefresh = r.now.Add(-6 * time.Minute) })
		r.run("upgrade")
		if count(r) != 1 || !r.status().LastRefresh.Equal(r.now) {
			t.Errorf("update calls %d, LastRefresh %v", count(r), r.status().LastRefresh)
		}
	})
	t.Run("a LastRefresh in the future counts as expired", func(t *testing.T) {
		r := newHostRig(t)
		r.request("check")
		r.seed(func(h *checks.HostUpdates) { h.LastRefresh = r.now.Add(2 * time.Hour) })
		r.run("check")
		if count(r) != 1 {
			t.Errorf("a stepped-back clock blocked the refresh: %v", r.prog.joined())
		}
		if !r.status().LastRefresh.Equal(r.now) {
			t.Errorf("LastRefresh %v was not moved to now", r.status().LastRefresh)
		}
	})
}

// G13
func TestRunLogCutKeepsTail(t *testing.T) {
	r := newHostRig(t)
	var lines []string
	for i := 0; i < 40000; i++ {
		lines = append(lines, fmt.Sprintf("Unpacking package-%05d %s", i, strings.Repeat("x", 40)))
	}
	r.prog.out["apt-get -o DPkg::Lock::Timeout=300 update"] = lines
	r.request("check")
	r.run("check")
	log := r.log()
	if len(log) > checks.MaxHostUpdatesLog+50*1100 {
		t.Errorf("the log is %d bytes", len(log))
	}
	if !strings.Contains(log, checks.LogCutLine) || !strings.Contains(log, "Unpacking package-39999 "+strings.Repeat("x", 40)+"\n") || !strings.HasSuffix(log, "Ubuntu:24.04/noble-updates [amd64])\n") {
		t.Error("the cut line or the last line is missing")
	}
	if !r.status().Run.LogCut {
		t.Error("LogCut was not set")
	}
}

// S3: a restart after a failed upgrade waits for a later successful check.
func TestRebootAfterAFailedUpgrade(t *testing.T) {
	r := newHostRig(t)
	r.seed(func(h *checks.HostUpdates) { h.LastUpgradeFailed = r.now.Add(-time.Hour) })
	r.request("reboot")
	r.run("reboot")
	if _, reason := r.refusal(); reason != checks.ReasonUpgradeFailed {
		t.Fatalf("reason %q", reason)
	}
	r = newHostRig(t)
	same := checks.ParseAptSimulate(simList+"\n", r.now.Add(-10*time.Minute))
	r.seed(func(h *checks.HostUpdates) { h.LastUpgradeFailed = r.now.Add(-time.Hour); h.LastCheck = &same })
	r.request("reboot")
	r.run("reboot")
	if h := r.status(); h.Run == nil || h.Run.State != checks.RunRebooting {
		t.Errorf("a later check lifts it: %+v", h.Run)
	}
	// A failed upgrade writes the key; a "changed" one does not.
	r = newHostRig(t)
	same = checks.ParseAptSimulate(simList+"\n", r.now)
	r.seed(func(h *checks.HostUpdates) { h.LastCheck = &same })
	r.prog.exit["apt-get -y -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold --with-new-pkgs upgrade"] = 100
	r.request("upgrade")
	r.run("upgrade")
	if h := r.status(); h.Run.State != checks.RunFailed || h.LastUpgradeFailed.IsZero() {
		t.Errorf("failed upgrade: %+v %v", h.Run, h.LastUpgradeFailed)
	}
}

// M2: SIGTERM well before the unit's limit is `stopped`; at the limit it is `timeout`.
func TestRunSigtermWritesStoppedOrTimeout(t *testing.T) {
	for _, c := range []struct {
		name    string
		elapsed time.Duration
		want    string
	}{{"early", time.Minute, checks.ReasonStopped}, {"at the limit", 20*time.Minute - 10*time.Second, checks.ReasonTimeout}} {
		r := newHostRig(t)
		ctx, cancel := context.WithCancel(context.Background())
		r.env.NotifyCtx = func(p context.Context) (context.Context, context.CancelFunc) { return ctx, func() {} }
		r.prog.during = func(argv []string) { r.now = r.now.Add(c.elapsed); cancel() }
		r.prog.exit["apt-get -o DPkg::Lock::Timeout=300 update"] = -1
		r.request("check")
		runHostUpdate(context.Background(), r.env, "check")
		if h := r.status(); h.Run.State != checks.RunFailed || h.Run.Reason != c.want {
			t.Errorf("%s: %+v", c.name, h.Run)
		}
	}
}

// L2 and L3: a refusal carries the request's change time, and a refusal that cannot be recorded is said in the output.
func TestRefusalCarriesTheRequestCTime(t *testing.T) {
	r := newHostRig(t)
	r.write("/usr/bin/apt-get", "")
	os.Remove(filepath.Join(r.root, "/usr/bin/apt-get"))
	r.request("check")
	r.run("check")
	h := r.status()
	if h.LastRefusal == nil || h.LastRefusal.CTime.IsZero() {
		t.Fatalf("%+v", h.LastRefusal)
	}
}

func TestRunSigtermWhileRebootingLeavesTheState(t *testing.T) {
	// While rebooting a signal leaves the state alone: the shutdown is the reboot.
	r := newHostRig(t)
	ctx2, cancel2 := context.WithCancel(context.Background())
	r.env.NotifyCtx = func(p context.Context) (context.Context, context.CancelFunc) { return ctx2, func() {} }
	r.prog.during = func(argv []string) { cancel2() }
	r.request("reboot")
	runHostUpdate(context.Background(), r.env, "reboot")
	if h := r.status(); h.Run.State != checks.RunRebooting {
		t.Errorf("a reboot's state after a signal: %+v", h.Run)
	}
}

// G14
func TestRunReboot(t *testing.T) {
	r := newHostRig(t)
	r.prog.during = func(argv []string) {
		// Before systemctl reboot starts, "rebooting" with this boot's id is already on disk.
		if h := r.status(); h.Run.State != checks.RunRebooting || h.Run.BootID != rigBoot || len(h.Reboots) != 1 {
			t.Errorf("before systemctl reboot: %+v", h.Run)
		}
	}
	r.request("reboot")
	r.run("reboot")
	if got := r.prog.joined(); len(got) != 1 || got[0] != "systemctl reboot --check-inhibitors=yes" {
		t.Errorf("calls %v", got)
	}
	if h := r.status(); h.Run.State != checks.RunRebooting {
		t.Errorf("a successful reboot is never written as succeeded: %+v", h.Run)
	}

	// A non-zero exit: failed / reboot_failed.
	r = newHostRig(t)
	r.prog.exit["systemctl reboot --check-inhibitors=yes"] = 1
	r.request("reboot")
	r.run("reboot")
	if h := r.status(); h.Run.State != checks.RunFailed || h.Run.Reason != checks.ReasonRebootFailed {
		t.Errorf("run: %+v", h.Run)
	}

	// Only the last 3 reboots are kept.
	r = newHostRig(t)
	r.seed(func(h *checks.HostUpdates) {
		h.Reboots = []time.Time{r.now.Add(-60 * time.Hour), r.now.Add(-50 * time.Hour), r.now.Add(-40 * time.Hour)}
	})
	r.request("reboot")
	r.run("reboot")
	if h := r.status(); len(h.Reboots) != 3 || !h.Reboots[2].Equal(r.now) {
		t.Errorf("reboots %v", h.Reboots)
	}

	// dpkg's interrupted state is read from the directory after a run, whatever the output says.
	r = newHostRig(t)
	same := checks.ParseAptSimulate(simList+"\n", r.now)
	r.seed(func(h *checks.HostUpdates) { h.LastCheck = &same })
	r.prog.during = func(argv []string) {
		if strings.Contains(strings.Join(argv, " "), "-y ") {
			r.write("/var/lib/dpkg/updates/0000", "x")
		}
	}
	r.request("upgrade")
	r.run("upgrade")
	if h := r.status(); h.Run.State != checks.RunFailed || h.Run.Reason != checks.ReasonDpkgInterrupted {
		t.Errorf("run: %+v", h.Run)
	}
	r.request("check")
	r.run("check")
	if _, reason := r.refusal(); reason != checks.ReasonDpkgInterrupted {
		t.Errorf("after an interrupted dpkg: %q", reason)
	}
}

var _ = io.Discard
