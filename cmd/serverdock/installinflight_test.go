package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// A start queued by an earlier run (a cut at "restart-issued") is still in flight when the same command is run
// again: the installer waits for it instead of stopping it, so the server records its lifecycle event once.

var (
	svcActivating = map[string]string{"ActiveState": "activating", "SubState": "start", "InvocationID": "inv-9"}
	svcRunning    = map[string]string{"ActiveState": "active", "SubState": "running", "MainPID": "7", "InvocationID": "inv-9"}
	svcFailedOnce = map[string]string{"ActiveState": "failed", "SubState": "failed", "Result": "exit-code", "ExecMainStatus": "1", "InvocationID": "inv-9"}
)

func (h *fakeHost) inFlight(script ...map[string]string) {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.active, h.enabled, h.activating = false, true, true
	h.inflight, h.inflightShow = script, 0
}

func (h *fakeHost) didCall(prefix string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func TestInstallWaitsForAStartInFlightThenFindsItComplete(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	h.inFlight(svcActivating, svcActivating, svcRunning)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "A start or stop from an earlier run is still in progress") || !strings.Contains(out, "installed and complete") || !strings.Contains(out, "Nothing was changed") {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.didCall("systemctl stop") || h.didCall("systemctl restart") || h.exists(instData+"/"+lifecycleFileName) {
		t.Fatalf("a start in flight must not be stopped, and no lifecycle event is written: %v", h.calls)
	}
}

func TestInstallStartInFlightThatFailsIsRepairedLikeAFailedUnit(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	h.inFlight(svcActivating, svcActivating, svcFailedOnce)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if !strings.Contains(out, "ServerDock did not start.") || !strings.Contains(out, "REPAIR") || strings.Contains(out, "installed and complete") || code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if !h.didCall("systemctl restart") {
		t.Fatalf("the repair starts the service: %v", h.calls)
	}
}

func TestInstallStartInFlightPastTheLimitIsUnknownAndChangesNothing(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	h.inFlight(svcActivating)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 4 || !strings.Contains(out, "Unknown: ServerDock is not ready after 13m0s and has not failed") || !strings.Contains(out, "Nothing was changed") || strings.Contains(out, "is running") || strings.Contains(out, "installed and complete") {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.didCall("systemctl stop") || h.didCall("systemctl restart") {
		t.Fatalf("a start in flight must not be stopped: %v", h.calls)
	}
}

func plantLeftovers(t *testing.T, h *fakeHost) []string {
	t.Helper()
	var ps []string
	for _, rel := range []string{instData + "/.serverdock.new.x", instData + "/bin/.serverdock.new.x", "/etc/systemd/system/.serverdock.new.x"} {
		p := h.p(rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		ps = append(ps, p)
	}
	return ps
}

func TestInstallNothingChangedPathSweepsLeftovers(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	planted := plantLeftovers(t, h)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "installed and complete") {
		t.Fatalf("%d\n%s", code, out)
	}
	for _, p := range planted {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s was not swept", p)
		}
	}
	if h.didCall("systemctl stop") || h.didCall("systemctl restart") {
		t.Fatalf("nothing is stopped or restarted: %v", h.calls)
	}
}

func TestUpgradeNothingChangedPathSweepsLeftovers(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.1.0", "0.1.0", h.key)
	planted := plantLeftovers(t, h)
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 0 || !strings.Contains(out, "already installed and complete") || len(f.ran) != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	for _, p := range planted {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s was not swept", p)
		}
	}
}

func TestUpgradeWaitsForAStartInFlightThenFindsItComplete(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.1.0", "0.1.0", h.key)
	h.inFlight(svcActivating, svcRunning)
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 0 || !strings.Contains(out, "A start or stop from an earlier run is still in progress") || !strings.Contains(out, "already installed and complete") || len(f.ran) != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.didCall("systemctl stop") || h.didCall("systemctl restart") {
		t.Fatalf("a start in flight must not be stopped: %v", h.calls)
	}
}

func TestUpgradeStartInFlightPastTheLimitIsUnknown(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.1.0", "0.1.0", h.key)
	h.inFlight(svcActivating)
	code, out := h.upgrade(upgradeOpts{BaseURL: f.base, Yes: true})
	if code != 4 || !strings.Contains(out, "Unknown:") || !strings.Contains(out, "Nothing was changed") || len(f.ran) != 0 || f.requested(release.NameAMD64) != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
}

var (
	svcRestartLoop = map[string]string{"ActiveState": "activating", "SubState": "auto-restart", "Result": "timeout", "NRestarts": "3", "InvocationID": "inv-9"}
	svcDeactiv     = map[string]string{"ActiveState": "deactivating", "SubState": "stop-sigterm", "InvocationID": "inv-8"}
	svcQueued      = map[string]string{"ActiveState": "inactive", "SubState": "dead", "Result": "success", "Job": "55", "InvocationID": "inv-8"}
)

func noWaitNotice(t *testing.T, h *fakeHost, out string) {
	t.Helper()
	if strings.Contains(out, "A start or stop from an earlier run is still in progress") {
		t.Fatalf("a restart loop is not waited for\n%s", out)
	}
}

func TestInstallRestartLoopIsRepairedWithoutWaiting(t *testing.T) {
	for name, entry := range map[string]map[string]string{
		"auto-restart, timeout, restarts": svcRestartLoop,
		"auto-restart only":               {"ActiveState": "activating", "SubState": "auto-restart", "InvocationID": "inv-9"},
		"restarts only":                   {"ActiveState": "activating", "SubState": "start", "NRestarts": "2", "InvocationID": "inv-9"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t)
			h.completeAt("0.1.0", "0.1.0")
			h.inFlight(entry)
			code, out := h.run(h.release("0.1.0", "0.1.0"))
			noWaitNotice(t, h, out)
			if code == 4 || !strings.Contains(out, "REPAIR") || strings.Contains(out, "installed and complete") || !h.didCall("systemctl stop") {
				t.Fatalf("%d\n%s", code, out)
			}
		})
	}
}

func TestInstallFirstAttemptThatGoesToAutoRestartIsRepaired(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	restarting := map[string]string{"ActiveState": "activating", "SubState": "auto-restart", "Result": "timeout", "NRestarts": "1", "InvocationID": "inv-9"}
	h.inFlight(svcActivating, svcActivating, svcActivating, restarting)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code == 4 || !strings.Contains(out, "A start or stop from an earlier run is still in progress") || !strings.Contains(out, "restart loop") || !strings.Contains(out, "REPAIR") || strings.Contains(out, "installed and complete") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestInstallFirstAttemptWhoseInvocationChangesIsRepaired(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	next := map[string]string{"ActiveState": "activating", "SubState": "start", "NRestarts": "1", "InvocationID": "inv-10"}
	h.inFlight(svcActivating, svcActivating, svcActivating, next)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code == 4 || !strings.Contains(out, "restart loop") || !strings.Contains(out, "REPAIR") || strings.Contains(out, "installed and complete") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestInstallWaitsForADeactivatingUnitThenItsStart(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	h.inFlight(svcDeactiv, svcDeactiv, svcActivating, svcRunning)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "A start or stop from an earlier run is still in progress") || !strings.Contains(out, "installed and complete") || strings.Contains(out, "restart loop") {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.didCall("systemctl stop") || h.didCall("systemctl restart") || h.exists(instData+"/"+lifecycleFileName) {
		t.Fatalf("nothing is stopped, restarted or recorded: %v", h.calls)
	}
}

func TestInstallWaitsForAQueuedJobThenItsStart(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	h.inFlight(svcQueued, svcQueued, svcActivating, svcRunning)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "A start or stop from an earlier run is still in progress") || !strings.Contains(out, "installed and complete") {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.didCall("systemctl stop") || h.didCall("systemctl restart") {
		t.Fatalf("nothing is stopped or restarted: %v", h.calls)
	}
}

func TestInstallWaitsThroughSeveralQueuedPolls(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	h.inFlight(svcQueued, svcQueued, svcQueued, svcQueued, svcActivating, svcRunning)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "installed and complete") || strings.Contains(out, "ended again") || strings.Contains(out, "stopping, or has a queued job again") {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.didCall("systemctl stop") || h.didCall("systemctl restart") || h.exists(instData+"/"+lifecycleFileName) {
		t.Fatalf("nothing is stopped, restarted or recorded: %v", h.calls)
	}
}

func TestInstallWaitsForAStopThatTimedOut(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	stopTimeout := map[string]string{"ActiveState": "deactivating", "SubState": "stop-sigkill", "Result": "timeout", "InvocationID": "inv-8"}
	h.inFlight(stopTimeout, stopTimeout, svcActivating, svcRunning)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "A start or stop from an earlier run is still in progress") || !strings.Contains(out, "installed and complete") {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.didCall("systemctl stop") || h.didCall("systemctl restart") {
		t.Fatalf("nothing is stopped or restarted: %v", h.calls)
	}
}

func TestInstallTimeoutAdviceNamesStop(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	h.inFlight(svcActivating)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 4 || !strings.Contains(out, "sudo serverdock stop") || !strings.Contains(out, "run this command again") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestInstallStartAppearingJustBeforeTheStopIsNotStopped(t *testing.T) {
	h := newHost(t)
	h.completeAt("0.1.0", "0.1.0")
	h.env.Hook = func(step string) error {
		if step == "sweep" {
			h.inFlight(svcActivating)
		}
		return nil
	}
	code, out := h.run(h.release("0.2.0", "0.1.0"))
	if code != 4 || !strings.Contains(out, "was not stopped") || !strings.Contains(out, "sudo serverdock stop") {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.didCall("systemctl stop") || h.didCall("systemctl restart") || h.exists(instData+"/"+lifecycleFileName) {
		t.Fatalf("a start in flight must not be stopped: %v", h.calls)
	}
}
