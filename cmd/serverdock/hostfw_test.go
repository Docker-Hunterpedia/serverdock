package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// While a firewall change waits for Keep, upgrade and uninstall change nothing (plan 0050 D5).
func TestUpgradeAndUninstallWaitForTheFirewall(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	p := h.p(checks.HostFirewallChange)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	boot(t, h, "x")
	if err := os.WriteFile(p, []byte(`{"boot_id":"x","deadline_ns":9000000000000000000}`), 0o640); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Dir(p), filepath.Dir(filepath.Dir(p))} {
		if err := os.Chmod(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(p, 0o640); err != nil {
		t.Fatal(err)
	}
	before := h.snapshot()
	code, out := h.uninstall(uninstallOpts{Yes: true})
	if code == 0 || !strings.Contains(out, textFirewallWaits) {
		t.Fatalf("uninstall: %d\n%s", code, out)
	}
	h.out.Reset()
	if code := runUpgrade(context.Background(), h.env, upgradeOpts{}); code == 0 || !strings.Contains(h.out.String(), textFirewallWaits) {
		t.Fatalf("upgrade: %d\n%s", code, h.out.String())
	}
	// install looks again under its lock: an upgrade's download takes minutes.
	h.out.Reset()
	if code := runInstall(context.Background(), h.env, installOpts{}); code == 0 || !strings.Contains(h.out.String(), textFirewallWaits) {
		t.Fatalf("install: %d\n%s", code, h.out.String())
	}
	if h.snapshot() != before {
		t.Error("something was changed")
	}
	// A change of an earlier boot blocks nothing.
	boot(t, h, "y")
	h.out.Reset()
	if _, out := h.uninstall(uninstallOpts{Yes: true}); strings.Contains(out, textFirewallWaits) {
		t.Fatalf("uninstall after a boot:\n%s", out)
	}
}

// An upgrade looks at both: a firewall change that waits and a restore that is not finished
// (plans 0050 and 0054).
func TestUpgradeRefusesAnUnfinishedRestoreToo(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	boot(t, h, "x")
	data := h.p(instData)
	if err := os.MkdirAll(statebackup.RestoreDir(data), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := statebackup.WriteJournal(data, &statebackup.Journal{Format: statebackup.JournalFormat, ID: "0123456789abcdef", Kind: statebackup.KindRestore, Source: statebackup.SourceConsole, Phase: statebackup.PhaseStaged}); err != nil {
		t.Fatal(err)
	}
	if code := runUpgrade(context.Background(), h.env, upgradeOpts{}); code == 0 || !strings.Contains(h.out.String(), "nothing was changed. Run `sudo -u serverdock serverdock state back`") && !strings.Contains(h.out.String(), "a restore of ServerDock is not finished") {
		t.Fatalf("%d\n%s", code, h.out.String())
	}
}

func boot(t *testing.T, h *fakeHost, id string) {
	t.Helper()
	p := h.p("/proc/sys/kernel/random/boot_id")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(id+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// While a change waits every job is refused, a firewall change too; one that is past its
// time is taken back first.
func TestHostJobsWaitForTheFirewall(t *testing.T) {
	setReq := `{"id":"` + jobID + `","job":"firewall.set","values":{"state":"off","ssh":"everybody","session":"s1"}}`
	for name, c := range map[string]struct {
		deadline string
		refused  bool
	}{
		"waiting": {"9000000000000000000", true},
		"overdue": {"1", false},
	} {
		// ssh.set is refused like any other job (one gate for the two changes).
		sshReq := `{"id":"` + jobID + `","job":"ssh.set","values":{"password":"off","root":"own","seen":"` + jobID + `","session":"s1"}}`
		for _, req := range []string{restartReq, setReq, sshReq} {
			r := newJobRig(t)
			p := r.p(checks.HostFirewallChange)
			if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(`{"format":1,"boot_id":"`+rigBoot+`","deadline_ns":`+c.deadline+`}`), 0o640); err != nil {
				t.Fatal(err)
			}
			for _, x := range []string{filepath.Dir(filepath.Dir(p)), filepath.Dir(p), p} {
				mode := os.FileMode(0o750)
				if x == p {
					mode = 0o640
				}
				if err := os.Chmod(x, mode); err != nil {
					t.Fatal(err)
				}
			}
			_, res, err := r.run(req)
			if err != nil || (res.Reason == hostfw.ReasonPending) != c.refused {
				t.Errorf("%s %s: %+v %v", name, req, res, err)
			}
		}
	}
}

// `firewall off` says that ufw is off too when this firewall turned it off.
func TestFirewallOffSaysUFWIsOff(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	h.env.Firewall = &hostfw.Host{Sys: &hostfw.Sys{Root: h.env.Root, RootUID: h.env.RootUID, GID: os.Getgid(),
		Run: func(context.Context, ...string) ([]byte, error) { return []byte("Status: inactive\n"), nil },
		Has: func(n string) bool { return n == "ufw" }}, BootID: func() string { return "x" }, Mono: func() int64 { return 1 }}
	dir := h.p(hostfw.Dir)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, hostfw.SettingsFile)
	if err := os.WriteFile(p, []byte(`{"format":1,"on":false,"ssh":"everybody","addresses":[],"keep":[],"found":{},"ufw_off":true}`), 0o640); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{dir: 0o750, p: 0o640} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	h.out.Reset()
	if code := runFirewallCmd(context.Background(), h.env, "off"); code != 0 || !strings.Contains(h.out.String(), textUFWOffToo) {
		t.Fatalf("%d\n%s", code, h.out.String())
	}
}
