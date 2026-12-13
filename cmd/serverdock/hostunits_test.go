package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/installsteps"
)

func (h *fakeHost) debian() {
	h.t.Helper()
	if err := os.WriteFile(h.p("/etc/os-release"), []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func (h *fakeHost) hostUnitCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, c := range h.calls {
		if strings.Contains(c, "serverdock-host-update") || c == "systemctl daemon-reload" {
			out = append(out, c)
		}
	}
	return out
}

// G15
func TestHostUnitsText(t *testing.T) {
	if unitHeader != checks.UnitHeader {
		t.Fatal("the unit header of checks and of the installer differ")
	}
	for _, k := range checks.UpdateKinds {
		p, s := hostPathUnitText(k), hostServiceUnitText(k)
		for _, txt := range []string{p, s} {
			if !strings.HasPrefix(txt, unitHeader+"\n") {
				t.Errorf("%s: the header is not first", k)
			}
		}
		for _, want := range []string{
			"PathExists=/var/lib/serverdock/host-requests/" + k + "\n",
			"Unit=serverdock-host-update-" + k + ".service\n",
			"TriggerLimitIntervalSec=60s\n", "TriggerLimitBurst=5\n", "WantedBy=paths.target\n",
		} {
			if !strings.Contains(p, want) {
				t.Errorf("%s path unit lacks %q", k, want)
			}
		}
		for _, want := range []string{
			"ExecStart=/usr/local/bin/serverdock host-update run " + k + "\n", "WorkingDirectory=/\n", "PrivateTmp=yes\n",
			"StartLimitIntervalSec=0\n", "Type=oneshot\n", "TimeoutStartSec=" + hostUnitTimeouts[k] + "\n",
		} {
			if !strings.Contains(s, want) {
				t.Errorf("%s service unit lacks %q", k, want)
			}
		}
		if strings.Contains(s, "Restart=") {
			t.Errorf("%s: the service must have no Restart=", k)
		}
	}
	if hostUnitTimeouts["check"] != "20min" || hostUnitTimeouts["upgrade"] != "2h" || hostUnitTimeouts["reboot"] != "2min" {
		t.Errorf("timeouts %v", hostUnitTimeouts)
	}
	if len(hostUnitFiles()) != 6 {
		t.Errorf("%d files", len(hostUnitFiles()))
	}
}

// G16
func TestInstallHostUnitsOrder(t *testing.T) {
	// The harness cuts the run at host-units: the files are there, nothing is enabled.
	h := newHost(t)
	h.debian()
	o := h.release("0.1.0", "0.1.0")
	h.env.Hook = func(step string) error {
		if step == "host-units" {
			return killedError{step}
		}
		return nil
	}
	h.run(o)
	for _, k := range checks.UpdateKinds {
		for _, suf := range []string{"path", "service"} {
			if got := h.read(checks.UnitPath(k, suf)); !strings.HasPrefix(got, unitHeader) {
				t.Errorf("%s.%s: %q", k, suf, got)
			}
		}
	}
	if len(h.hostUnitCalls()) != 0 {
		t.Errorf("a cut at host-units already called systemctl: %v", h.hostUnitCalls())
	}
	if st, err := os.Stat(h.p(checks.HostRequestsDir)); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("request dir: %v %v", st, err)
	}
	// A full run: daemon-reload, then enable --now and reset-failed of the .path units only.
	h = newHost(t)
	h.debian()
	if code, out := h.run(h.release("0.1.0", "0.1.0")); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	calls := h.hostUnitCalls()
	var reload, enable, reset int = -1, -1, -1
	for i, c := range calls {
		switch {
		case c == "systemctl daemon-reload" && reload < 0:
			reload = i
		case strings.HasPrefix(c, "systemctl enable --now serverdock-host-update-"):
			enable = i
		case strings.HasPrefix(c, "systemctl reset-failed serverdock-host-update-"):
			reset = i
		}
	}
	if !(reload >= 0 && enable > reload && reset > enable) {
		t.Fatalf("order: %v", calls)
	}
	for _, c := range calls {
		if strings.Contains(c, ".service") {
			t.Errorf("a .service unit was touched: %s", c)
		}
	}
	// The marker skips the step, and the units are turned off.
	h = newHost(t)
	h.debian()
	os.MkdirAll(h.p(instEtc), 0o755)
	os.WriteFile(h.p(checks.HostUpdatesOffMarker), []byte(hostOffText), 0o644)
	if code, out := h.run(h.release("0.1.0", "0.1.0")); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.exists(checks.UnitPath("check", "path")) {
		t.Error("the units were written despite the marker")
	}
	// --no-host-updates writes the marker, and a later run respects it.
	h = newHost(t)
	h.debian()
	o = h.release("0.1.0", "0.1.0")
	o.NoHostUpdates = true
	if code, out := h.run(o); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if !h.exists(checks.HostUpdatesOffMarker) || h.exists(checks.UnitPath("check", "path")) {
		t.Error("--no-host-updates did not leave the marker and no units")
	}
	for _, c := range h.hostUnitCalls() {
		if strings.Contains(c, "enable --now") {
			t.Errorf("enabled with the marker: %s", c)
		}
	}
	// A foreign unit file is kept.
	h = newHost(t)
	h.debian()
	os.MkdirAll(h.p("/etc/systemd/system"), 0o755)
	foreign := "[Path]\n# the admin's own\n"
	os.WriteFile(h.p(checks.UnitPath("upgrade", "path")), []byte(foreign), 0o644)
	if code, out := h.run(h.release("0.1.0", "0.1.0")); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.read(checks.UnitPath("upgrade", "path")) != foreign {
		t.Error("a foreign unit file was replaced")
	}
	for _, c := range h.hostUnitCalls() {
		if strings.Contains(c, "enable --now") {
			t.Errorf("enabled with a foreign unit: %s", c)
		}
	}
	// A container and a non-Debian host get nothing.
	for name, setup := range map[string]func(h *fakeHost){
		"container": func(h *fakeHost) { h.debian(); os.WriteFile(h.p("/.dockerenv"), nil, 0o644) },
		"rhel":      func(h *fakeHost) { os.WriteFile(h.p("/etc/os-release"), []byte("ID=rhel\n"), 0o644) },
	} {
		h = newHost(t)
		setup(h)
		if code, out := h.run(h.release("0.1.0", "0.1.0")); code != 0 {
			t.Fatalf("%s: %d\n%s", name, code, out)
		}
		if h.exists(checks.UnitPath("check", "path")) || h.exists(checks.HostRequestsDir) || len(h.hostUnitCalls()) > 1 {
			t.Errorf("%s: units or calls: %v", name, h.hostUnitCalls())
		}
	}
	// The step is in the shared list, after the wrapper.
	var i, j int
	for n, s := range installsteps.Place {
		switch s {
		case "wrapper":
			i = n
		case "host-units":
			j = n
		}
	}
	if j != i+1 {
		t.Errorf("host-units is at %d, the wrapper at %d", j, i)
	}
}

func installedDebian(t *testing.T) *fakeHost {
	t.Helper()
	h := newHost(t)
	h.debian()
	h.installed("0.1.0", "0.1.0")
	return h
}

// G17
func TestHostUpdatesEnableDisable(t *testing.T) {
	h := installedDebian(t)
	h.mu.Lock()
	h.calls = nil
	h.mu.Unlock()
	if code := runHostUpdatesCmd(context.Background(), h.env, "disable"); code != 0 {
		t.Fatalf("disable: %d\n%s", code, h.out.String())
	}
	for _, k := range checks.UpdateKinds {
		for _, suf := range []string{"path", "service"} {
			if h.exists(checks.UnitPath(k, suf)) {
				t.Errorf("%s.%s remains", k, suf)
			}
		}
	}
	if !h.exists(checks.HostUpdatesOffMarker) {
		t.Error("no marker")
	}
	calls := h.hostUnitCalls()
	if len(calls) == 0 || !strings.HasPrefix(calls[0], "systemctl disable --now serverdock-host-update-check.path serverdock-host-update-upgrade.path serverdock-host-update-reboot.path") {
		t.Fatalf("calls %v", calls)
	}
	for _, c := range calls {
		if strings.Contains(c, ".service") || strings.HasPrefix(c, "systemctl stop") {
			t.Errorf("a service was stopped: %s", c)
		}
	}
	if got := checks.HostUpdatesAvailability(checks.OSFS{Root: h.root}); got != checks.HostUpdatesOff {
		t.Errorf("availability %s", got)
	}
	// enable again.
	h.mu.Lock()
	h.calls = nil
	h.mu.Unlock()
	if code := runHostUpdatesCmd(context.Background(), h.env, "enable"); code != 0 {
		t.Fatalf("enable: %d\n%s", code, h.out.String())
	}
	if h.exists(checks.HostUpdatesOffMarker) || !h.exists(checks.UnitPath("reboot", "service")) {
		t.Error("enable left the marker or no units")
	}
	calls = h.hostUnitCalls()
	if len(calls) < 3 || calls[0] != "systemctl daemon-reload" || !strings.HasPrefix(calls[1], "systemctl enable --now") || !strings.HasPrefix(calls[2], "systemctl reset-failed") {
		t.Errorf("calls %v", calls)
	}
	// Both locks are taken: a held run lock refuses with the message that names a panel update.
	unlock, ref := h.env.acquireLock()
	if ref != nil {
		t.Fatal(ref.Msg)
	}
	h.out.Reset()
	if code := runHostUpdatesCmd(context.Background(), h.env, "disable"); code != 1 || !strings.Contains(h.out.String(), "a server update started from the panel") ||
		!strings.Contains(h.out.String(), "systemctl status 'serverdock-host-update-*'") {
		t.Errorf("run lock held: %d %q", code, h.out.String())
	}
	unlock()
	// L4: a held status lock does not matter: enable and disable never write the status.
	rel, err := lockFile(h.p(instStatusLock), 0)
	if err != nil {
		t.Fatal(err)
	}
	if code := runHostUpdatesCmd(context.Background(), h.env, "disable"); code != 0 {
		t.Errorf("status lock held: %d", code)
	}
	rel()
	// The run lock is also what install takes: a host run holding it refuses install with the same words.
	rl, err := lockFile(h.p(instLock), 0)
	if err != nil {
		t.Fatal(err)
	}
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	rl()
	if code == 0 || !strings.Contains(out, "a server update started from the panel") {
		t.Errorf("install with a host run: %d %s", code, out)
	}
	// Not available and not set up.
	h2 := newHost(t)
	os.WriteFile(h2.p("/etc/os-release"), []byte("ID=rhel\n"), 0o644)
	if code := runHostUpdatesCmd(context.Background(), h2.env, "enable"); code != 1 || !strings.Contains(h2.out.String(), "Not available on this system") {
		t.Errorf("rhel: %d %s", code, h2.out.String())
	}
	h3 := newHost(t)
	h3.debian()
	if code := runHostUpdatesCmd(context.Background(), h3.env, "enable"); code != 1 || !strings.Contains(h3.out.String(), "Not set up: run sudo serverdock upgrade") {
		t.Errorf("no user: %d %s", code, h3.out.String())
	}
}

// G18
func TestUninstallHostUnits(t *testing.T) {
	h := newHost(t)
	h.debian()
	h.uninstallSetup()
	if !h.exists(checks.UnitPath("check", "path")) {
		t.Fatal("the install did not write the units")
	}
	os.MkdirAll(h.p(checks.HostUpdatesDir), 0o750)
	h.mu.Lock()
	h.calls = nil
	h.mu.Unlock()
	code, out := h.uninstall(uninstallOpts{Yes: true})
	if code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	for _, k := range checks.UpdateKinds {
		for _, suf := range []string{"path", "service"} {
			if h.exists(checks.UnitPath(k, suf)) {
				t.Errorf("%s.%s remains", k, suf)
			}
		}
	}
	if h.exists(checks.HostUpdatesOffMarker) {
		t.Error("the marker remains")
	}
	calls := h.hostUnitCalls()
	if len(calls) == 0 || !strings.HasPrefix(calls[0], "systemctl disable --now serverdock-host-update-check.path") {
		t.Errorf("calls %v", calls)
	}
	for _, c := range calls {
		if strings.Contains(c, ".service") {
			t.Errorf("a .service unit was stopped: %s", c)
		}
	}
	if !h.exists(checks.HostUpdatesDir) {
		t.Error("the updates directory is outside what uninstall removes")
	}
	if !strings.Contains(out, "serverdock-host-update-*") || !strings.Contains(out, "rm -rf -- '"+checks.HostUpdatesDir+"'") {
		t.Errorf("the output does not list the units and the kept directory:\n%s", out)
	}
	_ = filepath.Join
}

// L5 and M1: a unit file that is not ours stops "enable" with an error that names it, and the
// services never trip the unit start limit.
func TestHostUpdatesEnableRefusesAForeignUnit(t *testing.T) {
	h := newHost(t)
	h.debian()
	if code, out := h.run(h.release("0.1.0", "0.1.0")); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	foreign := checks.UnitPath(checks.UpdateCheck, "path")
	os.WriteFile(h.p(foreign), []byte("[Unit]\nDescription=mine\n"), 0o644)
	h.out.Reset()
	before := len(h.hostUnitCalls())
	if code := runHostUpdatesCmd(context.Background(), h.env, "enable"); code != 1 || !strings.Contains(h.out.String(), foreign) || strings.Contains(h.out.String(), "panel are turned on") {
		t.Errorf("enable with a foreign unit: %d %q", code, h.out.String())
	}
	for _, c := range h.hostUnitCalls()[before:] {
		if strings.HasPrefix(c, "systemctl enable") {
			t.Errorf("enabled anyway: %s", c)
		}
	}
	for _, k := range checks.UpdateKinds {
		if got := hostServiceUnitText(k); !strings.Contains(got, "StartLimitIntervalSec=0\n") || strings.Contains(got, "StartLimitBurst") {
			t.Errorf("%s service: %q", k, got)
		}
		if got := hostPathUnitText(k); !strings.Contains(got, "TriggerLimitBurst=5") {
			t.Errorf("%s path lost its trigger limit", k)
		}
	}
}
