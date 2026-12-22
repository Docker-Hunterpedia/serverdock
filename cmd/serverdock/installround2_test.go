package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// Tests of the batch D round 2 review fixes (plan 0009, Revision 6).

// within fails the test when f does not return in time (a FIFO would hang for ever).
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s hung", what)
	}
}

func TestFifoAsPanelFingerprintDoesNotHang(t *testing.T) {
	h := newHost(t)
	if err := os.MkdirAll(h.p(instData+"/pki"), 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(h.p(instData), "pki", pki.PanelFingerprintFile)
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	var got string
	within(t, "panelFingerprint", func() { got = h.env.panelFingerprint() })
	if got != "" {
		t.Fatalf("a FIFO must give no fingerprint, got %q", got)
	}
}

func TestFifoInPlaceOfBinDoesNotHangTheSweepOrTheOldPairRemoval(t *testing.T) {
	h := newHost(t)
	if err := os.MkdirAll(h.p(instData), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(h.p(instData+"/bin"), 0o600); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	var serr, rerr error
	within(t, "sweep", func() { serr = h.env.sweep() })
	if serr == nil {
		t.Fatal("the sweep must fail on a FIFO in place of bin")
	}
	within(t, "removeOldPairs", func() { rerr = h.env.removeOldPairs("0.2.0") })
	if rerr == nil {
		t.Fatal("removeOldPairs must fail on a FIFO in place of bin")
	}
}

// ---- no database is fresh only when DATA holds nothing the server wrote ----

func noDBHost(t *testing.T, active bool, files ...string) *fakeHost {
	t.Helper()
	h := newHost(t)
	h.installed("0.1.0", "0.1.0")
	os.Remove(h.p(instData + "/serverdock.db"))
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(h.p(f)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(h.p(f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.active = active
	return h
}

func TestNoDatabaseWithServerWrittenFilesIsRefusedWhateverTheUnitDoes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		active bool
		file   string
	}{
		{"active unit and master key", true, instData + "/keys/master.key"},
		{"inactive unit and master key", false, instData + "/keys/master.key"},
		{"inactive unit and pki", false, instData + "/pki/panel.pem"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := noDBHost(t, tc.active, tc.file)
			o := h.release("0.2.0", "0.1.0")
			before := h.snapshot()
			code, out := h.run(o)
			if code != 1 || !strings.Contains(out, "holds ServerDock files but no serverdock.db. Restore the database from your copy (see docs/install.md), or move /var/lib/serverdock away to start over. Nothing was changed.") {
				t.Fatalf("%d\n%s", code, out)
			}
			if h.callIndex("systemctl stop") >= 0 || h.callIndex("systemctl restart") >= 0 || h.snapshot() != before {
				t.Fatalf("something was changed: %v", h.calls)
			}
		})
	}
}

func TestNoDatabaseWithAnActiveUnitIsRefusedEvenWithNothingElse(t *testing.T) {
	h := noDBHost(t, true)
	before := h.snapshot()
	code, out := h.run(h.release("0.2.0", "0.1.0"))
	if code != 1 || !strings.Contains(out, "no serverdock.db") || h.callIndex("systemctl stop") >= 0 || h.snapshot() != before {
		t.Fatalf("%d\n%s", code, out)
	}
}

// An install cut after "host-units", "apparmor" or "floor" leaves the empty host-requests
// directory: the same command must finish it (the known limit of v0.1.1).
func TestNoDatabaseWithTheEmptyHostRequestsDirIsFresh(t *testing.T) {
	h := noDBHost(t, false)
	if err := os.MkdirAll(h.p(checks.HostRequestsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	code, out := h.run(h.release("0.2.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "This run is: FRESH.") {
		t.Fatalf("%d\n%s", code, out)
	}
}

// A host-requests that holds something, or that is not a directory, was not left by the
// installer: a server ran here, so the missing database is still refused.
func TestNoDatabaseWithAUsedHostRequestsIsRefused(t *testing.T) {
	for name, prepare := range map[string]func(h *fakeHost) error{
		"a request inside": func(h *fakeHost) error {
			if err := os.MkdirAll(h.p(checks.HostRequestsDir), 0o700); err != nil {
				return err
			}
			return os.WriteFile(h.p(checks.HostRequestsDir+"/check"), nil, 0o600)
		},
		"a plain file": func(h *fakeHost) error { return os.WriteFile(h.p(checks.HostRequestsDir), nil, 0o600) },
		"a link":       func(h *fakeHost) error { return os.Symlink(t.TempDir(), h.p(checks.HostRequestsDir)) },
	} {
		t.Run(name, func(t *testing.T) {
			h := noDBHost(t, false)
			if err := prepare(h); err != nil {
				t.Fatal(err)
			}
			before := h.snapshot()
			code, out := h.run(h.release("0.2.0", "0.1.0"))
			if code != 1 || !strings.Contains(out, "no serverdock.db") || h.snapshot() != before {
				t.Fatalf("%d\n%s", code, out)
			}
		})
	}
}

func TestNoDatabaseWithOnlyInstallerFilesIsFresh(t *testing.T) {
	h := noDBHost(t, false, instData+"/"+instTempPrefix+"abc123")
	if !h.exists(instData+"/bin") || !h.exists(instData+"/"+lifecycleFileName) {
		t.Fatal("the host should hold bin and lifecycle.json")
	}
	code, out := h.run(h.release("0.2.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "This run is: FRESH.") {
		t.Fatalf("%d\n%s", code, out)
	}
}

// ---- the notes after a signal ----

func TestSignalBeforeTheStopOfAnInactiveServiceDoesNotSayItIsRunning(t *testing.T) {
	h, o := upgradeHost(t)
	h.active = false
	cancelAt(h, "sweep")
	code, out := h.run(o)
	if code != 1 || !strings.Contains(out, "Nothing was stopped. Re-run to finish.") || strings.Contains(out, "still running") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestStopFailureAfterASignalSaysItIsNotKnown(t *testing.T) {
	h, o := upgradeHost(t)
	h.active = true
	var cancel context.CancelFunc
	h.env.NotifyCtx = func(p context.Context) (context.Context, context.CancelFunc) {
		var c context.Context
		c, cancel = context.WithCancel(p)
		return c, cancel
	}
	h.onStop = func() { cancel() }
	h.stopFail = true
	code, out := h.run(o)
	if code != 1 || !strings.Contains(out, "it is not known whether the service stopped. Check: sudo serverdock status, then re-run the same command.") {
		t.Fatalf("%d\n%s", code, out)
	}
	if strings.Contains(out, "was not stopped") || strings.Contains(out, "is stopped") {
		t.Fatalf("it claims to know the outcome:\n%s", out)
	}
}

func TestStopFailureWithoutASignalStillSaysNotStopped(t *testing.T) {
	h, o := upgradeHost(t)
	h.active = true
	h.stopFail = true
	code, out := h.run(o)
	if code != 1 || !strings.Contains(out, "The service was not stopped.") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestRestartFailureAfterASignalSaysItIsNotKnown(t *testing.T) {
	h, o := upgradeHost(t)
	var cancel context.CancelFunc
	h.env.NotifyCtx = func(p context.Context) (context.Context, context.CancelFunc) {
		var c context.Context
		c, cancel = context.WithCancel(p)
		return c, cancel
	}
	h.onRestart = func() { cancel() }
	h.restartFail = true
	code, out := h.run(o)
	if code == 0 || !strings.Contains(out, "it is not known whether the start was queued. Check: sudo serverdock status, then re-run the same command.") {
		t.Fatalf("%d\n%s", code, out)
	}
	if strings.Contains(out, "was not started") || strings.Contains(out, "was not restarted") {
		t.Fatalf("it claims to know the outcome:\n%s", out)
	}
}

func TestAStopLineIsPrintedBeforeTheBlockingStop(t *testing.T) {
	h, o := upgradeHost(t)
	h.active = true
	var seen string
	h.onStop = func() { seen = h.out.String() }
	if code, out := h.run(o); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if !strings.Contains(seen, "Stopping ServerDock (this can take up to about 2 minutes; Ctrl-C now waits until the files are in place).") {
		t.Fatalf("the line was not printed before the stop:\n%s", seen)
	}
}
