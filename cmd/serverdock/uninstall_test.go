package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// uninstallRunner adds userdel to the fake host's programs.
type uninstallRunner struct{ h *fakeHost }

func (u uninstallRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "userdel" {
		u.h.mu.Lock()
		u.h.calls = append(u.h.calls, "userdel "+strings.Join(args, " "))
		delete(u.h.users, args[0])
		u.h.mu.Unlock()
		return nil, nil
	}
	return u.h.Run(ctx, name, args...)
}

const testInstance = "0123456789abcdef0123456789abcdef"

func (h *fakeHost) uninstallSetup() {
	h.t.Helper()
	h.completeAt("0.1.0", "0.1.0")
	h.env.Run = uninstallRunner{h}
	h.env.Life.Hostname = func() (string, error) { return "myhost", nil }
	h.env.Life.InstallID = func(string) string { return testInstance }
	h.env.Life.Containers = func(context.Context, string) ([]string, error) {
		return []string{"sd-shop-web-d1-a1 (running)"}, nil
	}
	os.WriteFile(h.p(instRetired), []byte("deadbeefdeadbeef\n"), 0o644)
	h.mu.Lock()
	h.calls, h.log = nil, nil
	h.mu.Unlock()
}

func (h *fakeHost) uninstall(o uninstallOpts) (int, string) {
	h.t.Helper()
	h.out.Reset()
	code := runUninstall(context.Background(), h.env, o)
	return code, h.out.String()
}

func TestUninstallTakesTheInstallLock(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	unlock, ref := h.env.acquireLock()
	if ref != nil {
		t.Fatal(ref.Msg)
	}
	defer unlock()
	before := h.snapshot()
	code, out := h.uninstall(uninstallOpts{Yes: true})
	if code != 1 || !strings.Contains(out, instLock) || h.snapshot() != before {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUninstallJobsPromptFirst(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	h.statusJSON = `{"format":1,"exit":0,"jobs":{"known":true,"running":1,"queued":0,"stale":false,"list":[{"id":42,"kind":"deploy"}],"meaning":""}}`
	h.answers = []string{"y", "y"}
	code, out := h.uninstall(uninstallOpts{})
	if code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if len(h.asked) != 2 || !strings.Contains(h.asked[0], "interrupting these jobs") || !strings.Contains(h.asked[1], "Remove ServerDock") {
		t.Fatalf("questions: %v", h.asked)
	}
	if i, j := strings.Index(out, "deploy, job 42"), strings.Index(out, "This will remove"); i < 0 || j < 0 || i > j {
		t.Fatalf("the jobs come before the plan:\n%s", out)
	}
	// An answer of no changes nothing.
	h2 := newHost(t)
	h2.uninstallSetup()
	h2.statusJSON = h.statusJSON
	h2.answers = []string{"n"}
	before := h2.snapshot()
	if code, out := h2.uninstall(uninstallOpts{}); code != 1 || h2.snapshot() != before || !strings.Contains(out, "Nothing was changed") {
		t.Fatalf("%d\n%s", code, out)
	}
	// No terminal: refused unless --yes.
	h3 := newHost(t)
	h3.uninstallSetup()
	h3.noTTY = true
	if code, _ := h3.uninstall(uninstallOpts{}); code != 1 {
		t.Fatal("no terminal must refuse")
	}
}

func TestUninstallDryRunChangesNothing(t *testing.T) {
	for _, purge := range []bool{false, true} {
		h := newHost(t)
		h.uninstallSetup()
		before := h.snapshot()
		code, out := h.uninstall(uninstallOpts{DryRun: true, Purge: purge})
		if code != 0 || !strings.Contains(out, "Dry run: nothing was changed") || h.snapshot() != before {
			t.Fatalf("%d\n%s", code, out)
		}
		for _, c := range h.calls {
			if strings.Contains(c, "stop") || strings.Contains(c, "disable") || strings.Contains(c, "userdel") || strings.Contains(c, "daemon-reload") {
				t.Fatalf("a dry run ran %q", c)
			}
		}
		if len(h.asked) != 0 {
			t.Fatalf("a dry run asked: %v", h.asked)
		}
		if !strings.Contains(out, instUnit) || !strings.Contains(out, "This will keep") {
			t.Fatalf("the plan is printed:\n%s", out)
		}
	}
}

func TestUninstallKeepsDataEnvAndUser(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	os.MkdirAll(h.p(instDropIns), 0o755)
	os.WriteFile(h.p(instDropIns+"/override.conf"), []byte("[Service]\nRestartSec=9\n"), 0o644)
	h.answers = []string{"y"}
	code, out := h.uninstall(uninstallOpts{})
	if code != 0 || !strings.Contains(out, "is uninstalled") {
		t.Fatalf("%d\n%s", code, out)
	}
	for _, gone := range []string{instUnit, instWrapper, instCLI, instData + "/bin/serverdock", instData + "/bin/serverdock-release-0.1.0.txt", instData + "/bin/serverdock-release-0.1.0.txt.sig"} {
		if h.exists(gone) {
			t.Errorf("%s was not removed", gone)
		}
	}
	for _, kept := range []string{instData, instData + "/serverdock.db", instData + "/lifecycle.json", instServerEnv, instRetired, instFloor, instDropIns + "/override.conf"} {
		if !h.exists(kept) && kept != instData+"/lifecycle.json" {
			t.Errorf("%s was removed", kept)
		}
	}
	ents, _ := os.ReadDir(h.p(instKeys))
	for _, e := range ents {
		if e.Name() != "retired" {
			t.Errorf("key file left: %s", e.Name())
		}
	}
	if _, ok := h.users[serviceUser]; !ok {
		t.Error("the user was removed")
	}
	idx := func(s string) int {
		for i, c := range h.calls {
			if strings.HasPrefix(c, s) {
				return i
			}
		}
		return -1
	}
	if !(idx("systemctl stop") >= 0 && idx("systemctl stop") < idx("systemctl disable") && idx("systemctl disable") < idx("systemctl daemon-reload")) {
		t.Fatalf("order: %v", h.calls)
	}
	if !strings.Contains(out, "still in Docker") {
		t.Fatalf("the output must say that the apps stay:\n%s", out)
	}
	// A second run finds nothing to do and says so.
	if code, out := h.uninstall(uninstallOpts{Yes: true}); code != 0 || !strings.Contains(out, "Nothing to do") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUninstallListsAppResourcesQuoted(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	_, out := h.uninstall(uninstallOpts{DryRun: true})
	for _, want := range []string{
		"docker ps -a --filter 'label=serverdock.instance=" + testInstance + "'",
		"docker network ls --filter 'label=serverdock.instance=" + testInstance + "'",
		"docker volume ls --filter 'label=serverdock.instance=" + testInstance + "'",
		"docker volume rm $(docker volume ls -q --filter 'label=serverdock.instance=" + testInstance + "')",
		"sd-shop-web-d1-a1 (running)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// Without an install id the filter is the managed label, and it says so.
	h.env.Life.InstallID = func(string) string { return "" }
	_, out = h.uninstall(uninstallOpts{DryRun: true})
	if !strings.Contains(out, "--filter 'label=serverdock.managed=1'") || !strings.Contains(out, "every ServerDock install") {
		t.Errorf("%s", out)
	}
	if got := shQuote("a'b c"); got != `'a'\''b c'` {
		t.Errorf("shQuote: %s", got)
	}
}

func TestUninstallRefusesAForeignUnit(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	os.WriteFile(h.p(instUnit), []byte("[Unit]\nDescription=mine\n"), 0o644)
	before := h.snapshot()
	if code, out := h.uninstall(uninstallOpts{Yes: true}); code != 1 || !strings.Contains(out, "was not written by ServerDock") || h.snapshot() != before {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUninstallRerunFinishes(t *testing.T) {
	steps := []string{"stop", "disable", "unit", "daemon-reload", "bin", "keys", "cache", "wrapper"}
	ref := newHost(t)
	ref.uninstallSetup()
	if code, out := ref.uninstall(uninstallOpts{Yes: true}); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	want := ref.snapshot()
	for _, killAfter := range steps {
		t.Run(killAfter, func(t *testing.T) {
			h := newHost(t)
			h.uninstallSetup()
			h.env.Hook = func(step string) error {
				if step == killAfter {
					return killedError{step}
				}
				return nil
			}
			if code, _ := h.uninstall(uninstallOpts{Yes: true}); code != 1 {
				t.Fatalf("killed after %s: exit %d", killAfter, code)
			}
			h.env.Hook = nil
			code, out := h.uninstall(uninstallOpts{Yes: true})
			if code != 0 {
				t.Fatalf("re-run: %d\n%s", code, out)
			}
			if got := h.snapshot(); got != want {
				t.Fatalf("after the re-run the host differs:\n%s\n--- want\n%s", got, want)
			}
		})
	}
}

func TestPurgeNeedsHostName(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers []string
		noTTY   bool
		yes     bool
		ok      bool
	}{
		{"wrong name", []string{"other", "y"}, false, false, false},
		{"no terminal", nil, true, false, false},
		{"--yes does not answer it", nil, true, true, false},
		{"right name", []string{"myhost", "y"}, false, false, true},
		{"right name with --yes", []string{"myhost"}, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			h.uninstallSetup()
			h.answers, h.noTTY = tc.answers, tc.noTTY
			before := h.snapshot()
			code, out := h.uninstall(uninstallOpts{Purge: true, Yes: tc.yes})
			if tc.ok {
				if code != 0 || h.exists(instData) || h.exists(instEtc) || len(h.users) != 0 {
					t.Fatalf("%d\n%s", code, out)
				}
				return
			}
			if code != 1 || h.snapshot() != before || !strings.Contains(out, "Nothing was changed") {
				t.Fatalf("%d\n%s", code, out)
			}
		})
	}
}

func TestPurgeStopsServiceFirst(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	h.answers = []string{"myhost", "y"}
	var dataAtStop bool
	h.onStop = func() { dataAtStop = h.exists(instData + "/serverdock.db") }
	if code, out := h.uninstall(uninstallOpts{Purge: true}); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if !dataAtStop {
		t.Fatal("DATA was already gone when the service was stopped")
	}
	if i, j := h.logIndex("systemctl stop"), h.logIndex("purge "); i < 0 || j < 0 || i > j {
		t.Fatalf("the stop must come before any removal: %v", h.log)
	}
	if !strings.Contains(strings.Join(h.calls, "\n"), "userdel serverdock") {
		t.Fatalf("calls: %v", h.calls)
	}
}

func TestPurgeNeverLeavesDataThroughLinks(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "precious"), []byte("keep"), 0o600)
	os.MkdirAll(filepath.Join(outside, "dir"), 0o755)
	os.WriteFile(filepath.Join(outside, "dir", "inner"), []byte("keep"), 0o600)
	data := h.p(instData)
	os.Symlink(outside, filepath.Join(data, "evil"))
	os.Symlink(filepath.Join(outside, "precious"), filepath.Join(data, "evilfile"))
	os.MkdirAll(filepath.Join(data, "sub"), 0o700)
	os.Symlink(outside, filepath.Join(data, "sub", "deeper"))
	os.Symlink("../../../..", filepath.Join(data, "sub", "up"))
	os.Symlink(filepath.Join(outside, "dir"), filepath.Join(data, "bin", "x"))
	h.answers = []string{"myhost", "y"}
	if code, out := h.uninstall(uninstallOpts{Purge: true}); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.exists(instData) {
		t.Fatal("DATA is still there")
	}
	for _, p := range []string{"precious", "dir/inner"} {
		if b, err := os.ReadFile(filepath.Join(outside, p)); err != nil || string(b) != "keep" {
			t.Fatalf("%s outside DATA was touched: %v", p, err)
		}
	}
	// DATA itself being a link is refused, and nothing is followed.
	h2 := newHost(t)
	h2.uninstallSetup()
	real := t.TempDir()
	os.WriteFile(filepath.Join(real, "f"), []byte("x"), 0o600)
	os.RemoveAll(h2.p(instData))
	os.Symlink(real, h2.p(instData))
	h2.answers = []string{"myhost", "y"}
	if code, out := h2.uninstall(uninstallOpts{Purge: true}); code != 1 || !strings.Contains(out, "a link") {
		t.Fatalf("%d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(real, "f")); err != nil {
		t.Fatal("a file behind the link was removed")
	}
}

func TestUninstallNothingInstalled(t *testing.T) {
	h := newHost(t)
	code, out := h.uninstall(uninstallOpts{Yes: true})
	if code != 0 || !strings.Contains(out, "not installed") {
		t.Fatalf("%d\n%s", code, out)
	}
	h.out.Reset()
	if code := runUninstall(context.Background(), &installEnv{EUID: 1, RootUID: 0, Out: h.out}, uninstallOpts{}); code != 1 || !strings.Contains(h.out.String(), "must run as root") {
		t.Fatal("must be root")
	}
}

// What the server buttons changed on the server is named before it is taken away, also in a
// dry run, and a server where only such parts are left is not called "not installed".
func TestUninstallNamesWhatTheButtonsChanged(t *testing.T) {
	for _, c := range []struct{ name, path, body, want string }{
		{"automatic updates", autoAptFile, autoOffText, "the settings for automatic updates"},
		{"swap", swapUnitPath, swapUnitText, "the swap file " + swapFile},
		{"backup folders", checks.HostFoldersPath, foldersHeader, "the permission to write to the backup folders"},
	} {
		for _, installed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/installed=%v", c.name, installed), func(t *testing.T) {
				h := newHost(t)
				if installed {
					h.uninstallSetup()
				}
				if _, out := h.uninstall(uninstallOpts{DryRun: true}); strings.Contains(out, c.want) {
					t.Fatalf("named without being there:\n%s", out)
				}
				h.out.Reset()
				if err := os.MkdirAll(filepath.Dir(h.p(c.path)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(h.p(c.path), []byte(c.body), 0o644); err != nil {
					t.Fatal(err)
				}
				code, out := h.uninstall(uninstallOpts{DryRun: true})
				if code != 0 || !strings.Contains(out, c.want) || !strings.Contains(out, "they still let people in") || !h.exists(c.path) {
					t.Fatalf("%d\n%s", code, out)
				}
			})
		}
	}
}

// Uninstall unloads and removes our BuildKit AppArmor profile, and never a file of
// that name it did not write.
func TestUninstallRemovesOurAppArmorProfileOnly(t *testing.T) {
	for _, ours := range []bool{true, false} {
		h := newHost(t)
		h.uninstallSetup()
		os.MkdirAll(h.p("/etc/apparmor.d"), 0o755)
		body := build.AppArmorProfileText
		if !ours {
			body = "# someone else's profile\nprofile serverdock-buildkit {}\n"
		}
		os.WriteFile(h.p(build.AppArmorProfilePath), []byte(body), 0o644)
		h.answers = []string{"y"}
		code, out := h.uninstall(uninstallOpts{})
		if code != 0 {
			t.Fatalf("ours=%v: %d\n%s", ours, code, out)
		}
		unloaded := strings.Contains(strings.Join(h.calls, "\n"), "apparmor_parser -R")
		if ours == h.exists(build.AppArmorProfilePath) || ours != unloaded || ours != strings.Contains(out, "BuildKit AppArmor profile") {
			t.Fatalf("ours=%v: exists=%v unloaded=%v\n%s", ours, h.exists(build.AppArmorProfilePath), unloaded, out)
		}
	}
}

// The Cloudflare tunnel's container is named first and removed after the service stopped
// (plan 0041).
func TestUninstallRemovesTheTunnelContainer(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	removed := 0
	h.env.Life.Tunnel = func(_ context.Context, instance string) ([]string, error) {
		if instance != testInstance {
			t.Errorf("instance %q", instance)
		}
		return []string{"serverdock-tunnel-abc-1"}, nil
	}
	h.env.Life.RemoveTunnel = func(ctx context.Context, _, instance string) error {
		if d, ok := ctx.Deadline(); !ok || time.Until(d) < 45*time.Second {
			t.Errorf("the limit is shorter than the stop: %v %v", ok, time.Until(d))
		}
		removed++
		return nil
	}
	code, out := h.uninstall(uninstallOpts{DryRun: true})
	if code != 0 || removed != 0 || !strings.Contains(out, "serverdock-tunnel-abc-1") || !strings.Contains(out, "stays listed in your Cloudflare account") {
		t.Fatalf("%d %d\n%s", code, removed, out)
	}
	if code, out = h.uninstall(uninstallOpts{Yes: true}); code != 0 || removed != 1 {
		t.Fatalf("%d %d\n%s", code, removed, out)
	}
}
