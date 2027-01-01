package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

func jobUnit(name string) string { return checks.HostJobsUnitPath(name) }

// jobCalls are the calls about the server buttons that change something.
func (h *fakeHost) jobCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, c := range h.calls {
		if strings.Contains(c, "is-active") {
			continue
		}
		if strings.Contains(c, "serverdock-host-read") || strings.Contains(c, "serverdock-host-job") || strings.Contains(c, checks.JournalUser) {
			out = append(out, c)
		}
	}
	return out
}

func (h *fakeHost) noJobUnits() bool {
	for name := range hostJobUnits() {
		if h.exists(jobUnit(name)) {
			return false
		}
	}
	return true
}

func TestHostJobUnitsText(t *testing.T) {
	u := hostJobUnits()
	if len(u) != 4 {
		t.Fatalf("%d files", len(u))
	}
	for name, text := range u {
		if !strings.HasPrefix(text, unitHeader+"\n") {
			t.Errorf("%s: the header is not first", name)
		}
		if len(text) > 4<<10 {
			t.Errorf("%s: too long to be recognised as ours", name)
		}
	}
	has := func(name string, lines ...string) {
		for _, l := range lines {
			if !strings.Contains(u[name], l+"\n") {
				t.Errorf("%s lacks %q", name, l)
			}
		}
	}
	for name, v := range map[string][2]string{checks.HostReadSocketName: {checks.HostReadSocket, "4"}, checks.HostJobSocketName: {checks.HostJobSocket, "8"}} {
		has(name, "ListenStream="+v[0], "MaxConnections="+v[1], "Accept=yes", "SocketUser=root", "SocketGroup=serverdock", "SocketMode=0660", "RemoveOnStop=yes", "WantedBy=sockets.target")
	}
	has(hostReadService, "ExecStart=/usr/local/bin/serverdock host-read", "StandardInput=socket", "CollectMode=inactive-or-failed", "RuntimeMaxSec=1min", "MemoryMax=128M")
	has(hostJobService, "ExecStart=/usr/local/bin/serverdock host-job", "StandardInput=socket", "CollectMode=inactive-or-failed", "RuntimeMaxSec=2h", "PrivateTmp=yes", "UMask=0077")
	if strings.Contains(u[hostJobService], "Memory") {
		t.Error("the job has a memory limit")
	}
}

func TestInstallSetsUpTheServerButtons(t *testing.T) {
	h := newHost(t)
	h.debian()
	if code, out := h.run(h.release("0.1.0", "0.1.0")); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	for name, text := range hostJobUnits() {
		if h.read(jobUnit(name)) != text {
			t.Errorf("%s differs", name)
		}
	}
	want := []string{
		"useradd --system --gid systemd-journal --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin --comment " + journalComment + " " + checks.JournalUser,
		"systemctl enable serverdock-host-read.socket serverdock-host-job.socket",
		"systemctl reset-failed serverdock-host-read.socket serverdock-host-job.socket",
		"systemctl restart serverdock-host-read.socket serverdock-host-job.socket",
	}
	if got := h.jobCalls(); !slices.Equal(got, want) {
		t.Errorf("calls %q", got)
	}
	h.mu.Lock()
	reload, enable := slices.Index(h.calls, "systemctl daemon-reload"), slices.Index(h.calls, want[1])
	h.mu.Unlock()
	if reload < 0 || enable < reload {
		t.Error("enabled before the daemon-reload")
	}
	// Not on another system.
	h = newHost(t)
	if code, out := h.run(h.release("0.1.0", "0.1.0")); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if !h.noJobUnits() || len(h.jobCalls()) != 0 {
		t.Error("set up without a supported system")
	}
}

func TestNoHostJobsIsRemembered(t *testing.T) {
	h := newHost(t)
	h.debian()
	o := h.release("0.1.0", "0.1.0")
	o.NoHostJobs = true
	if code, out := h.run(o); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if !h.noJobUnits() || !h.exists(checks.HostJobsOffMarker) || len(h.jobCalls()) != 0 {
		t.Errorf("%v", h.jobCalls())
	}
	// A later run, without the flag, leaves it off. The server has run: its database exists.
	if err := os.WriteFile(h.p(instData+"/serverdock.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := h.run(h.release("0.1.1", "0.1.0")); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if !h.noJobUnits() || len(h.jobCalls()) != 0 {
		t.Errorf("turned on again: %v", h.jobCalls())
	}
}

func TestInstallLeavesAForeignUnitAlone(t *testing.T) {
	h := newHost(t)
	h.debian()
	mine := "[Socket]\nListenStream=/run/mine\n"
	if err := os.WriteFile(h.p(jobUnit(checks.HostJobSocketName)), []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "is not written by ServerDock") {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.read(jobUnit(checks.HostJobSocketName)) != mine || h.exists(jobUnit(hostJobService)) || len(h.jobCalls()) != 0 {
		t.Errorf("%v", h.jobCalls())
	}
	// Nor does uninstall touch it.
	if err := h.env.removeHostJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.read(jobUnit(checks.HostJobSocketName)) != mine || len(h.jobCalls()) != 0 {
		t.Errorf("%v", h.jobCalls())
	}
}

func TestHostJobsCommand(t *testing.T) {
	h := newHost(t)
	h.debian()
	if code, out := h.run(h.release("0.1.0", "0.1.0")); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if err := os.MkdirAll(h.p("/run/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	h.out.Reset()
	if code := runHostJobsCmd(ctx, h.env, "disable"); code != 0 || !h.noJobUnits() || !h.exists(checks.HostJobsOffMarker) {
		t.Fatalf("disable: %d\n%s", code, h.out.String())
	}
	if !slices.Contains(h.jobCalls(), "systemctl disable --now "+checks.HostJobSocketName) {
		t.Errorf("%v", h.jobCalls())
	}
	// What the console turned off, the panel does not turn on.
	h.env.hostJobsFromPanel(ctx)
	if !h.noJobUnits() {
		t.Error("the panel turned them on over the console's marker")
	}
	h.wantSetup(hostjob.SetupFailed, hostjob.SetupConsoleOff)
	h.out.Reset()
	if code := runHostJobsCmd(ctx, h.env, "enable"); code != 0 || h.noJobUnits() || h.exists(checks.HostJobsOffMarker) {
		t.Fatalf("enable: %d\n%s", code, h.out.String())
	}
	h.env.EUID = h.env.RootUID + 1
	if code := runHostJobsCmd(ctx, h.env, "disable"); code == 0 || h.noJobUnits() {
		t.Error("ran without root")
	}
}

// wantSetup checks what root recorded for the panel.
func (h *fakeHost) wantSetup(state, reason string) {
	h.t.Helper()
	s, err := hostjob.ReadSetup(checks.OSFS{Root: h.root}, checks.HostJobsDir, uint32(os.Geteuid()), uint32(h.users[serviceUser].GID))
	if err != nil || s.State != state || s.Reason != reason {
		h.t.Errorf("setup %+v (%v), want %s %s", s, err, state, reason)
	}
}

// D13: a server installed before this gets the units from root's check, without SSH.
func TestHostJobsFromThePanel(t *testing.T) {
	old := func(t *testing.T) *fakeHost {
		h := newHost(t)
		h.debian()
		h.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getegid()}
		if err := os.MkdirAll(h.p(instData), 0o700); err != nil {
			t.Fatal(err)
		}
		return h
	}
	ctx := context.Background()
	h := old(t)
	h.env.hostJobsFromPanel(ctx)
	if h.noJobUnits() || !slices.Contains(h.jobCalls(), "systemctl restart serverdock-host-read.socket serverdock-host-job.socket") {
		t.Fatalf("%v\n%s", h.jobCalls(), h.out.String())
	}
	h.wantSetup(hostjob.SetupOn, "")

	h = old(t)
	_ = os.WriteFile(h.p(jobUnit(hostJobService)), []byte("[Service]\n"), 0o644)
	h.env.hostJobsFromPanel(ctx)
	if h.exists(jobUnit(checks.HostJobSocketName)) || len(h.jobCalls()) != 0 {
		t.Errorf("foreign: %v", h.jobCalls())
	}
	h.wantSetup(hostjob.SetupFailed, hostjob.SetupForeign)

	// A self-update still on trial, or a file that cannot be read as one.
	for _, content := range []string{"{", `{"format":1,"phase":"trial"}`, "link"} {
		h = old(t)
		p := filepath.Join(h.p(instData), "update.json")
		if content == "link" {
			if err := os.Symlink("/etc/hostname", p); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		h.env.hostJobsFromPanel(ctx)
		if !h.noJobUnits() {
			t.Errorf("%s: set up", content)
		}
		h.wantSetup(hostjob.SetupFailed, hostjob.SetupSelfUpdate)
	}

	h = old(t)
	h.failCalls = []string{"systemctl daemon-reload"}
	h.env.hostJobsFromPanel(ctx)
	h.wantSetup(hostjob.SetupFailed, hostjob.SetupError)
}

// Once the units exist, a root run writes them again when this version's text differs.
func TestRefreshHostJobUnits(t *testing.T) {
	setup := func(t *testing.T) *fakeHost {
		h := newHost(t)
		h.debian()
		if code, out := h.run(h.release("0.1.0", "0.1.0")); code != 0 {
			t.Fatalf("%d\n%s", code, out)
		}
		h.mu.Lock()
		h.calls = nil
		h.mu.Unlock()
		return h
	}
	ctx := context.Background()
	older := unitHeader + "\n[Service]\nExecStart=/old\n"
	h := setup(t)
	if err := h.env.refreshHostJobUnits(ctx); err != nil || len(h.calls) != 0 {
		t.Errorf("unchanged: %v %v", err, h.calls)
	}
	_ = os.WriteFile(h.p(jobUnit(hostJobService)), []byte(older), 0o644)
	if err := h.env.refreshHostJobUnits(ctx); err != nil || h.read(jobUnit(hostJobService)) != hostJobUnits()[hostJobService] {
		t.Fatalf("%v", err)
	}
	if !slices.Equal(h.calls, []string{"systemctl daemon-reload"}) {
		t.Errorf("a changed service restarts no socket: %v", h.calls)
	}
	_ = os.WriteFile(h.p(jobUnit(checks.HostReadSocketName)), []byte(older), 0o644)
	if err := h.env.refreshHostJobUnits(ctx); err != nil || !slices.Contains(h.calls, "systemctl restart serverdock-host-read.socket serverdock-host-job.socket") {
		t.Errorf("%v %v", err, h.calls)
	}
	// A marker or a foreign file: nothing is written.
	for name, spoil := range map[string]func(h *fakeHost){
		"marker": func(h *fakeHost) {
			_ = os.MkdirAll(h.p(instEtc), 0o755)
			_ = os.WriteFile(h.p(checks.HostJobsOffMarker), nil, 0o644)
		},
		"foreign": func(h *fakeHost) { _ = os.WriteFile(h.p(jobUnit(hostReadService)), []byte("mine"), 0o644) },
		"never set up": func(h *fakeHost) {
			for n := range hostJobUnits() {
				_ = os.Remove(h.p(jobUnit(n)))
			}
		},
	} {
		h := setup(t)
		_ = os.WriteFile(h.p(jobUnit(hostJobService)), []byte(older), 0o644)
		spoil(h)
		before := h.snapshot()
		if err := h.env.refreshHostJobUnits(ctx); err != nil || len(h.calls) != 0 || h.snapshot() != before {
			t.Errorf("%s: %v %v", name, err, h.calls)
		}
	}
}

func TestUninstallRemovesTheServerButtons(t *testing.T) {
	h := newHost(t)
	h.debian()
	h.uninstallSetup()
	if h.noJobUnits() {
		t.Fatal("not set up")
	}
	if err := h.env.writeMarker(checks.HostShellOffMarker, hostShellOffText); err != nil {
		t.Fatal(err)
	}
	code, out := h.uninstall(uninstallOpts{Yes: true})
	if code != 0 || !strings.Contains(out, "the server buttons") {
		t.Fatalf("%d\n%s", code, out)
	}
	if !h.noJobUnits() || h.exists(checks.HostShellOffMarker) || !slices.Contains(h.jobCalls(), "userdel "+checks.JournalUser) {
		t.Errorf("%v", h.jobCalls())
	}
}

// D13 in root's check: the request is taken only by a check, only when fresh, before apt.
func TestHostUpdateTakesTheEnableRequest(t *testing.T) {
	for name, c := range map[string]struct {
		kind    string
		request bool
		set     func(r *hostRig)
		want    int
		left    bool
	}{
		"asked":           {checks.UpdateCheck, true, func(*hostRig) {}, 1, false},
		"a plain check":   {checks.UpdateCheck, false, func(*hostRig) {}, 0, false},
		"a refused check": {checks.UpdateCheck, true, func(r *hostRig) { r.seed(func(h *checks.HostUpdates) { h.LastRefresh = r.now }) }, 1, false},
		"an old request":  {checks.UpdateCheck, true, func(r *hostRig) { r.now = r.now.Add(hostStaleAge + hostStaleAge) }, 0, false},
		"an upgrade":      {checks.UpdateUpgrade, true, func(*hostRig) {}, 0, true},
	} {
		r := newHostRig(t)
		if c.request {
			r.request("enable-jobs")
		}
		r.request(c.kind)
		c.set(r)
		enabled, refreshed := 0, 0
		r.env.EnableJobs = func(context.Context) {
			enabled++
			if len(r.prog.calls) != 0 {
				t.Errorf("%s: after apt", name)
			}
		}
		r.env.RefreshJobUnits = func(context.Context) { refreshed++ }
		r.run(c.kind)
		if enabled != c.want || refreshed != 1 {
			t.Errorf("%s: enabled %d, refreshed %d", name, enabled, refreshed)
		}
		_, err := os.Lstat(filepath.Join(r.root, checks.HostRequestsDir, "enable-jobs"))
		if (err == nil) != c.left {
			t.Errorf("%s: the request is there: %v", name, err == nil)
		}
	}
}

func TestUpgradePassesNoHostJobsOn(t *testing.T) {
	for _, off := range []bool{false, true} {
		h := newHost(t)
		h.completeAt("0.1.0", "0.1.0")
		f := newUpFix(t, h)
		f.publish("0.2.0", "0.1.0", h.key)
		code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true, NoHostJobs: off})
		if code != 0 || len(f.ran) != 1 {
			t.Fatalf("%d\n%s", code, out)
		}
		if got := slices.Contains(f.ran[0], "--no-host-jobs"); got != off {
			t.Errorf("off %v: %v", off, f.ran[0])
		}
	}
}

// installed is a Debian host with the server buttons set up and an empty call list.
func installedWithButtons(t *testing.T) *fakeHost {
	t.Helper()
	h := newHost(t)
	h.debian()
	h.completeAt("0.1.0", "0.1.0")
	if err := os.MkdirAll(h.p("/run/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	if h.noJobUnits() {
		t.Fatal("not set up")
	}
	return h
}

func (h *fakeHost) availability() string {
	return checks.HostJobsAvailability(checks.OSFS{Root: h.root})
}

// "Turned off" is never said while a socket may still be open.
func TestHostJobsDisableThatCannotClose(t *testing.T) {
	sock := checks.HostJobSocketName
	for name, spoil := range map[string]func(h *fakeHost){
		"disable fails": func(h *fakeHost) { h.failCalls = []string{"systemctl disable --now " + sock} },
		"still active":  func(h *fakeHost) { h.openSockets = []string{sock} },
		"a foreign socket is active": func(h *fakeHost) {
			_ = os.WriteFile(h.p(jobUnit(sock)), []byte("[Socket]\n"), 0o644)
			h.openSockets = []string{sock}
		},
	} {
		h := installedWithButtons(t)
		spoil(h)
		h.out.Reset()
		code := runHostJobsCmd(context.Background(), h.env, "disable")
		out := h.out.String()
		if code != 1 || strings.Contains(out, "are turned off") || !strings.Contains(out, "NOT fully off") || !strings.Contains(out, sock) {
			t.Errorf("%s: %d\n%s", name, code, out)
		}
		if !h.exists(checks.HostJobsOffMarker) {
			t.Errorf("%s: no marker", name)
		}
		if name == "disable fails" && !h.exists(jobUnit(sock)) {
			t.Errorf("%s: the file was removed, so nothing would try again", name)
		}
		// The marker path of an install says the same and ends with status 1.
		h.mu.Lock()
		h.active, h.enabled = false, false
		h.mu.Unlock()
		if code, out := h.run(h.release("0.1.0", "0.1.0")); code != 1 || !strings.Contains(out, "NOT fully off") {
			t.Errorf("%s: install: %d\n%s", name, code, out)
		}
	}
}

// A "turn on" that fails half way leaves "not set up", so it can be asked for again.
func TestHostJobsHalfFailedTurnOn(t *testing.T) {
	for _, from := range []string{"panel", "console"} {
		for _, call := range []string{"systemctl daemon-reload", "systemctl enable " + checks.HostReadSocketName, "systemctl restart " + checks.HostReadSocketName} {
			h := installedWithButtons(t)
			ctx := context.Background()
			if code := runHostJobsCmd(ctx, h.env, "disable"); code != 0 {
				t.Fatal(h.out.String())
			}
			if err := os.Remove(h.p(checks.HostJobsOffMarker)); err != nil {
				t.Fatal(err)
			}
			h.failCalls = []string{call}
			if from == "panel" {
				h.env.hostJobsFromPanel(ctx)
				h.wantSetup(hostjob.SetupFailed, hostjob.SetupError)
			} else if code := runHostJobsCmd(ctx, h.env, "enable"); code != 1 {
				t.Errorf("%s %s: enable said %d", from, call, code)
			}
			if got := h.availability(); got != checks.HostJobsNotSetUp || !h.noJobUnits() {
				t.Errorf("%s %s: %s", from, call, got)
			}
		}
	}
}

// What systemd did not take is put back, so the next root run tries again.
func TestRefreshPutsTheOldUnitBackWhenSystemdFails(t *testing.T) {
	older := unitHeader + "\n[Socket]\n# older\n"
	for _, call := range []string{"systemctl daemon-reload", "systemctl restart " + checks.HostReadSocketName} {
		h := installedWithButtons(t)
		p := h.p(jobUnit(checks.HostReadSocketName))
		if err := os.WriteFile(p, []byte(older), 0o644); err != nil {
			t.Fatal(err)
		}
		h.failCalls = []string{call}
		if err := h.env.refreshHostJobUnits(context.Background()); err == nil {
			t.Errorf("%s: no error", call)
		}
		if h.read(jobUnit(checks.HostReadSocketName)) != older {
			t.Errorf("%s: the old text is not back", call)
		}
		h.failCalls = nil
		if err := h.env.refreshHostJobUnits(context.Background()); err != nil || !h.env.hostJobUnitsCurrent() {
			t.Errorf("%s: the next run: %v", call, err)
		}
	}
}

// `upgrade` of the same version: no download and no restart, but the units are dealt with.
func TestUpgradeOfACompleteInstallDealsWithTheUnits(t *testing.T) {
	for name, c := range map[string]struct {
		before  func(h *fakeHost)
		o       upgradeOpts
		check   func(h *fakeHost) bool
		changed bool
	}{
		"nothing to do": {func(*fakeHost) {}, upgradeOpts{}, func(h *fakeHost) bool { return h.env.hostJobUnitsCurrent() }, false},
		"--no-host-jobs": {func(*fakeHost) {}, upgradeOpts{NoHostJobs: true},
			func(h *fakeHost) bool { return h.noJobUnits() && h.exists(checks.HostJobsOffMarker) }, true},
		"--no-host-updates": {func(*fakeHost) {}, upgradeOpts{NoHostUpdates: true},
			func(h *fakeHost) bool {
				return h.exists(checks.HostUpdatesOffMarker) && !h.exists(checks.UnitPath("check", "path"))
			}, true},
		"units missing": {func(h *fakeHost) {
			for n := range hostJobUnits() {
				_ = os.Remove(h.p(jobUnit(n)))
			}
		}, upgradeOpts{}, func(h *fakeHost) bool { return h.env.hostJobUnitsCurrent() }, true},
		"a unit differs": {func(h *fakeHost) {
			_ = os.WriteFile(h.p(jobUnit(hostJobService)), []byte(unitHeader+"\n"), 0o644)
		}, upgradeOpts{}, func(h *fakeHost) bool { return h.env.hostJobUnitsCurrent() }, true},
		"missing with a marker": {func(h *fakeHost) {
			for n := range hostJobUnits() {
				_ = os.Remove(h.p(jobUnit(n)))
			}
			_ = os.WriteFile(h.p(checks.HostJobsOffMarker), nil, 0o644)
		}, upgradeOpts{}, func(h *fakeHost) bool { return h.noJobUnits() }, false},
		"a foreign file": {func(h *fakeHost) {
			_ = os.WriteFile(h.p(jobUnit(hostJobService)), []byte("mine"), 0o644)
		}, upgradeOpts{}, func(h *fakeHost) bool { return h.read(jobUnit(hostJobService)) == "mine" }, false},
	} {
		h := installedWithButtons(t)
		c.before(h)
		f := newUpFix(t, h)
		f.publish("0.1.0", "0.1.0", h.key)
		c.o.BaseURL, c.o.Yes = f.base, true
		code, out := h.upgrade(c.o)
		if code != 0 || len(f.ran) != 0 || f.requested(release.NameAMD64) != 0 || !strings.Contains(out, "already installed") {
			t.Errorf("%s: %d\n%s", name, code, out)
		}
		if !c.check(h) || c.changed == strings.Contains(out, "Nothing was changed") {
			t.Errorf("%s: not as wanted\n%s", name, out)
		}
		h.mu.Lock()
		for _, call := range h.calls {
			if strings.HasSuffix(call, " serverdock") && strings.Contains(call, "restart") {
				t.Errorf("%s: ServerDock was restarted: %s", name, call)
			}
		}
		h.mu.Unlock()
	}
}
