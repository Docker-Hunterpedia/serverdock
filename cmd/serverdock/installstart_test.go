package main

import (
	"context"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// Tests of step 6b: the prompts, the start, the printouts and the lifecycle writer.

// upgradeHost is a host with 0.1.0 installed and the options to install 0.2.0 over it.
func upgradeHost(t *testing.T) (*fakeHost, installOpts) {
	t.Helper()
	h := newHost(t)
	h.installed("0.1.0", "0.1.0")
	return h, h.release("0.2.0", "0.1.0")
}

const oneJob = `{"format":1,"exit":0,"jobs":{"known":true,"running":1,"queued":0,"stale":false,"list":[{"id":42,"kind":"deploy"}],"meaning":""}}`

func (h *fakeHost) callIndex(prefix string) int {
	for i, c := range h.calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func TestJobsShownBeforeCopyInstruction(t *testing.T) {
	h, o := upgradeHost(t)
	h.statusJSON = oneJob
	code, out := h.run(o)
	if code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	jobs, copyAt := strings.Index(out, "Jobs right now: 1 running"), strings.Index(out, "Copy DATA off this server first")
	if jobs < 0 || copyAt < 0 || jobs > copyAt {
		t.Fatalf("the jobs (%d) must come before the copy instruction (%d):\n%s", jobs, copyAt, out)
	}
	if !strings.Contains(out, "deploy, job 42") || !strings.Contains(out[jobs:copyAt], "Wait for them to finish") {
		t.Fatalf("the job is not named, or the wait advice is missing:\n%s", out)
	}
}

func TestCopyPrintoutSaysItStopsTheService(t *testing.T) {
	h, o := upgradeHost(t)
	_, out := h.run(o)
	for _, want := range []string{
		"This command stops the service",
		"If you stop here and do not update, start it again with:\n  ssh root@SERVER systemctl start serverdock",
		"systemctl stop serverdock && tar -C /var/lib/serverdock --exclude=./bin -cf - .",
		"age -r AGE_PUBLIC_KEY", "umask 077", "age -p",
		"keys/master.key", "Keep it like a password",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the printout lacks %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "This command stops the service") > strings.Index(out, "systemctl stop serverdock &&") {
		t.Error("the warning must come before the command")
	}
}

func TestStoppedButNotRestartedSaysRerun(t *testing.T) {
	notContinues := func(t *testing.T, name, out string) {
		t.Helper()
		if strings.Contains(strings.ToLower(out), "continues") || strings.Contains(out, "is running") {
			t.Errorf("%s: it must not say the start continues before the restart was issued:\n%s", name, out)
		}
		if !strings.Contains(out, "Re-run the same command") {
			t.Errorf("%s: it must say to re-run:\n%s", name, out)
		}
	}
	t.Run("a signal arrives during placement", func(t *testing.T) {
		h, o := upgradeHost(t)
		var cancel context.CancelFunc
		h.env.NotifyCtx = func(p context.Context) (context.Context, context.CancelFunc) {
			var c context.Context
			c, cancel = context.WithCancel(p)
			return c, cancel
		}
		h.env.Hook = func(step string) error {
			if step == "floor" {
				cancel()
			}
			return nil
		}
		code, out := h.run(o)
		if code != 1 {
			t.Fatalf("%d\n%s", code, out)
		}
		notContinues(t, "signal", out)
		if h.callIndex("systemctl restart") >= 0 || h.callIndex("systemctl daemon-reload") >= 0 {
			t.Fatalf("it went on after the signal: %v", h.calls)
		}
		if !h.exists(instUnit) || !h.exists(instFloor) {
			t.Fatal("placement was cut short; it must finish first")
		}
	})
	t.Run("daemon-reload fails", func(t *testing.T) {
		h, o := upgradeHost(t)
		h.failCalls = []string{"systemctl daemon-reload"}
		code, out := h.run(o)
		if code != 1 {
			t.Fatalf("%d", code)
		}
		notContinues(t, "daemon-reload", out)
		if h.callIndex("systemctl restart") >= 0 {
			t.Fatal("restart was issued")
		}
	})
	t.Run("systemd refuses the restart request", func(t *testing.T) {
		h, o := upgradeHost(t)
		h.restartFail = true
		code, out := h.run(o)
		if code != 1 || strings.Contains(strings.ToLower(out), "continues") || strings.Contains(out, "and running") {
			t.Fatalf("%d\n%s", code, out)
		}
		if !strings.Contains(out, "did not accept the restart request") || !strings.Contains(out, "re-run the same command") {
			t.Fatalf("it must say the request was not accepted and to re-run:\n%s", out)
		}
	})
}

func TestJobsPromptDefaultsNoAndRefusesWithoutTTY(t *testing.T) {
	refused := func(t *testing.T, name string, h *fakeHost, code int, out string, before string) {
		t.Helper()
		if code != 1 || !strings.Contains(out, "Nothing was changed") || h.snapshot() != before || h.callIndex("systemctl stop") >= 0 {
			t.Errorf("%s: want a refusal that changed nothing, got %d\n%s", name, code, out)
		}
	}
	for _, ans := range []string{"", "n", "no", "maybe", "yes please"} {
		h, o := upgradeHost(t)
		h.statusJSON = oneJob
		o.Yes = false
		h.answers = []string{ans, "y"}
		before := h.snapshot()
		code, out := h.run(o)
		refused(t, "answer "+ans, h, code, out, before)
		if len(h.asked) != 1 || !strings.Contains(h.asked[0], "[y/N]") || !strings.Contains(h.asked[0], "interrupting these jobs") {
			t.Errorf("answer %q: the first question must be the jobs question with the default shown: %v", ans, h.asked)
		}
	}
	// No terminal: refused, and it says how to go on.
	h, o := upgradeHost(t)
	h.statusJSON = oneJob
	o.Yes = false
	h.noTTY = true
	before := h.snapshot()
	code, out := h.run(o)
	refused(t, "no tty", h, code, out, before)
	if !strings.Contains(out, "No terminal") || !strings.Contains(out, "--yes") {
		t.Errorf("it must say there is no terminal and name --yes:\n%s", out)
	}
	// Yes to both goes on; --yes skips the questions.
	h, o = upgradeHost(t)
	h.statusJSON = oneJob
	o.Yes = false
	h.answers = []string{"y", "yes"}
	if code, out = h.run(o); code != 0 || len(h.asked) != 2 {
		t.Fatalf("yes: %d %v\n%s", code, h.asked, out)
	}
	h, o = upgradeHost(t)
	h.statusJSON = oneJob
	h.noTTY = true
	if code, out = h.run(o); code != 0 || len(h.asked) != 0 {
		t.Fatalf("--yes: %d %v\n%s", code, h.asked, out)
	}
}

func TestStatusFailureIsUnknownAndAsks(t *testing.T) {
	for name, set := range map[string]func(h *fakeHost){
		"fails":   func(h *fakeHost) { h.statusFail = true },
		"garbage": func(h *fakeHost) { h.statusJSON = "this is not json" },
		"no jobs": func(h *fakeHost) { h.statusJSON = `{"format":1,"jobs":{"known":false,"meaning":"database not read"}}` },
	} {
		t.Run(name, func(t *testing.T) {
			h, o := upgradeHost(t)
			set(h)
			o.Yes = false
			h.answers = []string{"", "y"}
			before := h.snapshot()
			code, out := h.run(o)
			if !strings.Contains(out, "Jobs right now: not known") || strings.Contains(out, "Jobs right now: none") {
				t.Fatalf("a failed status must read as unknown:\n%s", out)
			}
			if code != 1 || len(h.asked) != 1 || !strings.Contains(h.asked[0], "interrupting these jobs") || h.snapshot() != before {
				t.Fatalf("it must ask, and refuse on the default: %d %v", code, h.asked)
			}
			// The answer yes goes on.
			h2, o2 := upgradeHost(t)
			set(h2)
			o2.Yes = false
			h2.answers = []string{"y", "y"}
			if code, out = h2.run(o2); code != 0 || len(h2.asked) != 2 {
				t.Fatalf("%d %v\n%s", code, h2.asked, out)
			}
		})
	}
	// A status that hangs is unknown after 10 seconds, not for ever.
	h, o := upgradeHost(t)
	h.env.Exec = func(ctx context.Context, path string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "status" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return h.exec(ctx, path, args...)
	}
	h.env.ProbeTimeout = 50 * time.Millisecond
	o.Yes = false
	h.answers = []string{"n"}
	start := time.Now()
	h.run(o)
	if time.Since(start) > 5*time.Second || !strings.Contains(h.out.String(), "did not answer in time") || !strings.Contains(h.out.String(), "Jobs right now: not known") {
		t.Fatalf("a hanging status: %v\n%s", time.Since(start), h.out.String())
	}
}

func TestCopyQuestionSkippedOnlyWithYes(t *testing.T) {
	h, o := upgradeHost(t)
	o.Yes = false
	h.answers = []string{"y"}
	code, out := h.run(o)
	if code != 0 || len(h.asked) != 1 || !strings.Contains(h.asked[0], "Have you copied DATA off this server, and do you want to upgrade now? [y/N]") {
		t.Fatalf("without --yes the copy question is asked: %d %v\n%s", code, h.asked, out)
	}
	// The default is no.
	h, o = upgradeHost(t)
	o.Yes = false
	if code, out = h.run(o); code != 1 || h.callIndex("systemctl stop") >= 0 {
		t.Fatalf("Enter must mean no: %d\n%s", code, out)
	}
	// --yes skips it, and says what that means.
	h, o = upgradeHost(t)
	if code, out = h.run(o); code != 0 || len(h.asked) != 0 || !strings.Contains(out, "--yes was given") {
		t.Fatalf("--yes: %d %v\n%s", code, h.asked, out)
	}
	// A repair and a downgrade name themselves in the question.
	h = newHost(t)
	h.installed("0.2.0", "0.1.0")
	o = h.release("0.2.0", "0.1.0")
	o.Reinstall, o.Yes = true, false
	h.answers = []string{"y"}
	h.run(o)
	if len(h.asked) != 1 || !strings.Contains(h.asked[0], "do you want to repair now?") {
		t.Fatalf("repair: %v", h.asked)
	}
	// A fresh install has nothing to copy and no jobs: no question, even without --yes.
	h = newHost(t)
	o = h.release("0.1.0", "0.1.0")
	o.Yes = false
	h.noTTY = true
	if code, out = h.run(o); code != 0 || len(h.asked) != 0 {
		t.Fatalf("fresh: %d %v\n%s", code, h.asked, out)
	}
}

func TestOperatingRulesInUpdatePrintout(t *testing.T) {
	h, o := upgradeHost(t)
	_, out := h.run(o)
	for _, want := range []string{
		"df -h",
		"docker image prune", "keeping the images of deploys you may roll back to",
		"SSH tunnel", "port 443 only from your own addresses",
		"Copy DATA off this server first",
		"DATA (/var/lib/serverdock) and /etc/serverdock/server.env are kept",
		"apps' public ports and domains do not answer",
		"up to 10 minutes if the database is migrated",
		"There is no automatic way back",
		"sudo serverdock upgrade --version 0.1.0 --downgrade-to 0.1.0",
		"removes the containers of apps deployed after that copy",
		"an old program must never come back with a restore",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the update printout lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b[") {
		t.Error("no colour")
	}
}

func TestResetFailedBeforeRestart(t *testing.T) {
	h, o := upgradeHost(t)
	if code, out := h.run(o); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	idx := map[string]int{}
	for _, want := range []string{"systemctl stop serverdock", "systemctl daemon-reload", "systemctl enable serverdock", "systemctl reset-failed serverdock", "systemctl restart --no-block serverdock"} {
		idx[want] = h.callIndex(want)
		if idx[want] < 0 {
			t.Fatalf("%q was never called: %v", want, h.calls)
		}
	}
	order := []string{"systemctl stop serverdock", "systemctl daemon-reload", "systemctl enable serverdock", "systemctl reset-failed serverdock", "systemctl restart --no-block serverdock"}
	for i := 1; i < len(order); i++ {
		if idx[order[i-1]] >= idx[order[i]] {
			t.Fatalf("%q must come before %q: %v", order[i-1], order[i], h.calls)
		}
	}
	// A failed reset-failed is not fatal; it is said.
	h2, o2 := upgradeHost(t)
	h2.failCalls = []string{"systemctl reset-failed"}
	if code, out := h2.run(o2); code != 0 || !strings.Contains(out, "reset-failed did not succeed") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func statusScript(texts ...string) []map[string]string {
	var s []map[string]string
	for _, tx := range texts {
		s = append(s, map[string]string{"ActiveState": "activating", "SubState": "start", "StatusText": tx})
	}
	return s
}

func TestPollPrintsEachStatusLine(t *testing.T) {
	h, o := upgradeHost(t)
	h.showScript = append(statusScript("migrating 1 of 3", "migrating 1 of 3", "migrating 2 of 3", "migrating 2 of 3", "starting the proxy"),
		map[string]string{"ActiveState": "active", "SubState": "running", "StatusText": "ready"})
	code, out := h.run(o)
	if code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	last := -1
	for _, line := range []string{"status: migrating 1 of 3", "status: migrating 2 of 3", "status: starting the proxy"} {
		if n := strings.Count(out, line); n != 1 {
			t.Errorf("%q is printed %d times, want once:\n%s", line, n, out)
		}
		i := strings.Index(out, line)
		if i < last {
			t.Errorf("%q is out of order:\n%s", line, out)
		}
		last = i
	}
	if strings.Index(out, "starting the proxy") > strings.Index(out, "ServerDock is running.") {
		t.Error("the last status line must come before the success line")
	}
}

func TestSuccessOnlyWhenActive(t *testing.T) {
	success := "ServerDock is upgraded from 0.1.0 to 0.2.0 and running."
	// Activating for ever: not a success, and the words of success never appear.
	h, o := upgradeHost(t)
	h.showScript = statusScript("starting the proxy")
	code, out := h.run(o)
	if code == 0 || strings.Contains(out, success) || strings.Contains(out, "ServerDock is running.") {
		t.Fatalf("%d\n%s", code, out)
	}
	// An old, active state with the old invocation id is not this start's outcome.
	h, o = upgradeHost(t)
	h.showScript = []map[string]string{{"ActiveState": "active", "SubState": "running", "InvocationID": h.inv}}
	code, out = h.run(o)
	if code == 0 || strings.Contains(out, "is running") || strings.Contains(out, "and running") {
		t.Fatalf("the old invocation's active state was counted:\n%d\n%s", code, out)
	}
	// A start queued behind docker.service reads inactive (old id) for a while, then runs.
	h, o = upgradeHost(t)
	queued := map[string]string{"ActiveState": "inactive", "SubState": "dead", "InvocationID": h.inv}
	h.showScript = []map[string]string{queued, queued, queued, queued, queued, queued,
		{"ActiveState": "activating", "SubState": "start", "StatusText": "starting the proxy"},
		{"ActiveState": "active", "SubState": "running"}}
	code, out = h.run(o)
	if code != 0 || !strings.HasPrefix(strings.TrimSpace(out[strings.Index(out, "ServerDock is running."):]), "ServerDock is running.") || !strings.Contains(out, success) {
		t.Fatalf("%d\n%s", code, out)
	}
	if i, j := strings.Index(out, "has not begun this start yet"), strings.Index(out, "ServerDock is running."); i < 0 || i > j {
		t.Fatalf("the wait for a queued start must be said before success:\n%s", out)
	}
	if strings.Index(out, success) < strings.Index(out, "ServerDock is running.") {
		t.Fatal("the success line comes after the unit is active")
	}
}

func TestExit78ReportedAsNoRetry(t *testing.T) {
	h, o := upgradeHost(t)
	h.showScript = []map[string]string{
		{"ActiveState": "activating", "SubState": "start", "StatusText": "migrating 1 of 1"},
		{"ActiveState": "failed", "SubState": "failed", "Result": "exit-code", "ExecMainStatus": "78", "StatusText": "the database is newer than this program"},
	}
	code, out := h.run(o)
	if code != 1 {
		t.Fatalf("%d\n%s", code, out)
	}
	for _, want := range []string{"ServerDock did not start.", "refused to start (exit status 78)", "systemd will not retry", "the database is newer than this program", "journalctl -u serverdock"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "and running") {
		t.Errorf("success words after a refusal:\n%s", out)
	}
	if !strings.Contains(out, "The files of version 0.2.0 are in place") {
		t.Errorf("it must say where things stand:\n%s", out)
	}
}

func TestStartLimitHitMentionsResetFailed(t *testing.T) {
	h, o := upgradeHost(t)
	h.showScript = []map[string]string{{"ActiveState": "failed", "SubState": "failed", "Result": "start-limit-hit", "ExecMainStatus": "1"}}
	code, out := h.run(o)
	if code != 1 || !strings.Contains(out, "systemd gave up") || !strings.Contains(out, "sudo systemctl reset-failed serverdock") || !strings.Contains(out, "sudo serverdock start") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestOverallLimitSaysUnknown(t *testing.T) {
	h, o := upgradeHost(t)
	h.showScript = statusScript("migrating 1 of 3")
	start := h.clock
	code, out := h.run(o)
	if code != checks.ExitServiceUnknown {
		t.Fatalf("exit %d, want %d\n%s", code, checks.ExitServiceUnknown, out)
	}
	if !strings.Contains(out, "Unknown: ServerDock is not ready after 13m0s and has not failed") || !strings.Contains(out, "sudo serverdock status") {
		t.Fatalf("%s", out)
	}
	if strings.Contains(out, "and running") || strings.Contains(out, "ServerDock is running.") {
		t.Fatal("success words")
	}
	if got := h.clock.Sub(start); got < 13*time.Minute || got > 14*time.Minute {
		t.Fatalf("it waited %v of fake time, want 13 minutes", got)
	}
}

func TestCtrlCAfterRestartSaysStartContinues(t *testing.T) {
	h, o := upgradeHost(t)
	var cancel context.CancelFunc
	h.env.NotifyCtx = func(p context.Context) (context.Context, context.CancelFunc) {
		var c context.Context
		c, cancel = context.WithCancel(p)
		return c, cancel
	}
	h.showScript = statusScript("migrating 1 of 3")
	h.onShow = func(n int) {
		if n == 3 {
			cancel()
		}
	}
	code, out := h.run(o)
	if code != checks.ExitServiceUnknown || !strings.Contains(out, "The start continues in the background; check: sudo serverdock status") {
		t.Fatalf("%d\n%s", code, out)
	}
	if h.callIndex("systemctl restart --no-block serverdock") < 0 {
		t.Fatal("the message is only true after the restart was issued")
	}
	if strings.Contains(out, "and running") || strings.Contains(out, "Re-run the same command") {
		t.Fatalf("after the restart the run must not ask for a re-run or claim success:\n%s", out)
	}
}

func TestEveryExternalCallHasATimeout(t *testing.T) {
	limit := func(call string) time.Duration {
		switch {
		case strings.HasPrefix(call, "systemctl show"), strings.HasPrefix(call, "systemctl is-"):
			return 5 * time.Second
		case strings.HasPrefix(call, "systemctl stop"):
			return 150 * time.Second // the unit's TimeoutStopSec=60s, the kill after it, and a margin
		case strings.HasPrefix(call, "setpriv"), strings.Contains(call, "serverdock version"), strings.Contains(call, "serverdock status"):
			return 10 * time.Second
		}
		return 30 * time.Second
	}
	check := func(t *testing.T, h *fakeHost) {
		t.Helper()
		if len(h.deadlines) < 5 {
			t.Fatalf("only %d calls were recorded", len(h.deadlines))
		}
		for _, c := range h.deadlines {
			if !c.Has || c.Left > limit(c.Name) {
				t.Errorf("%q: deadline %v (has %v), limit %v", c.Name, c.Left, c.Has, limit(c.Name))
			}
		}
	}
	h, o := upgradeHost(t)
	h.deadlines = nil
	h.statusJSON = oneJob
	if code, out := h.run(o); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	check(t, h)
	h2 := newHost(t)
	if code, out := h2.run(h2.release("0.1.0", "0.1.0")); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	check(t, h2)
	// No call site reaches the runner except through the helper that sets the limit.
	for _, name := range []string{"installenv.go", "installstate.go", "installplace.go", "installstart.go"} {
		b, _ := os.ReadFile(name)
		n := strings.Count(string(b), "e.Run.Run(")
		if (name == "installenv.go") != (n == 1) {
			t.Errorf("%s calls the runner directly %d times", name, n)
		}
		if strings.Contains(string(b), "e.Exec(") && name != "installstate.go" && name != "installstart.go" {
			t.Errorf("%s runs the wrapper outside the two guarded places", name)
		}
	}
}

func TestFirstRunPrintoutHasNoToken(t *testing.T) {
	const sentinel = "SENTINEL-setup-token-0123456789abcdef"
	h := newHost(t)
	h.onShow = func(n int) {
		if n == 1 { // the server has started: it wrote its token and its panel fingerprint
			os.WriteFile(h.p(instData+"/setup-token"), []byte(sentinel+"\n"), 0o600)
			os.MkdirAll(h.p(instData+"/pki"), 0o700)
			os.WriteFile(h.p(instData+"/pki/panel.fingerprint"), []byte("AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89\n"), 0o600)
		}
	}
	h.showScript = []map[string]string{{"ActiveState": "activating", "SubState": "start"}, {"ActiveState": "active", "SubState": "running"}}
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	if strings.Contains(out, sentinel) || strings.Contains(out, "SENTINEL") {
		t.Fatalf("the setup token was printed:\n%s", out)
	}
	for _, want := range []string{
		"sudo cat /var/lib/serverdock/setup-token",
		"lasts one hour",
		"ssh -L 8443:127.0.0.1:443",
		"https://localhost:8443/setup",
		"https://203.0.113.5/setup", "https://[2001:db8::1]/setup",
		"Behind NAT",
		"AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89",
		"Settings > Panel address",
		"port 443 only from your own addresses",
		"backs up its own state every day",
		"https://serverdock.oday-bakkour.com/install/",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the first-run printout lacks %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"no backups of its own state", "docs/install.md"} {
		if strings.Contains(out, bad) {
			t.Errorf("the first-run printout still says %q:\n%s", bad, out)
		}
	}
	// The Next block is the last thing on screen, with the first public address.
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, strings.TrimSpace(l))
		}
	}
	if n := len(lines); n < 4 || lines[n-4] != "Next:" ||
		lines[n-3] != "1. Open https://203.0.113.5/setup (or the tunnel address above)" ||
		lines[n-2] != "2. Paste the setup token: sudo cat /var/lib/serverdock/setup-token (valid for one hour)" ||
		lines[n-1] != "3. Check that the browser's certificate fingerprint matches the one above" {
		t.Errorf("the printout does not end with the Next block:\n%s", out)
	}
	if strings.Contains(out, "https://10.0.0.5") || strings.Contains(out, "127.0.0.1/setup") || strings.Contains(out, "fe80") {
		t.Errorf("private, loopback or link-local addresses must not be offered:\n%s", out)
	}
	// The token file is never opened: the printout code does not read it.
	for _, name := range []string{"installstart.go"} {
		b, _ := os.ReadFile(name)
		if strings.Contains(string(b), `"setup-token")`) || strings.Contains(string(b), "ReadFile(") {
			t.Errorf("%s must not read the setup token", name)
		}
	}
}

func TestNoOutsideIPServiceIsCalled(t *testing.T) {
	for _, name := range []string{"installenv.go", "installstate.go", "installplace.go", "installstart.go", "installtmpl.go"} {
		b, _ := os.ReadFile(name)
		src := string(b)
		for _, bad := range []string{`"net/http"`, "http.Get", "http.Client", "net.Dial", "net.Lookup", "net.Resolver", "ifconfig.me", "ipify", "icanhazip", "checkip", "ipinfo", "amazonaws.com/checkip"} {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains %q: the installer asks no outside service for an address", name, bad)
			}
		}
	}
	// The addresses come from the interface list the environment gives, and nothing else.
	h := newHost(t)
	asked := 0
	orig := h.env.LocalAddrs
	h.env.LocalAddrs = func() ([]netip.Addr, error) { asked++; return orig() }
	if code, out := h.run(h.release("0.1.0", "0.1.0")); code != 0 || asked != 1 {
		t.Fatalf("%d, interface list read %d times\n%s", code, asked, out)
	}
	// With no public address the text says so and does not invent one.
	h2 := newHost(t)
	h2.env.LocalAddrs = func() ([]netip.Addr, error) { return nil, nil }
	code, out := h2.run(h2.release("0.1.0", "0.1.0"))
	if code != 0 || !strings.Contains(out, "shows no public address") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func readEvents(t *testing.T, h *fakeHost) lifecycleDoc {
	t.Helper()
	doc, skipped, err := parseLifecycle([]byte(h.read(instData + "/" + lifecycleFileName)))
	if err != nil || skipped != 0 {
		t.Fatalf("lifecycle.json: %v (skipped %d): %s", err, skipped, h.read(instData+"/"+lifecycleFileName))
	}
	return doc
}

func TestLifecycleEventAppendedWithIDAndTo(t *testing.T) {
	h, o := upgradeHost(t)
	o.Skip = []string{"memory"}
	if code, out := h.run(o); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	doc := readEvents(t, h)
	var ev lifecycleEvent
	for _, e := range doc.Events {
		if e.To == "0.2.0" {
			ev = e
		}
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(ev.ID) || ev.To != "0.2.0" || ev.From != "0.1.0" || ev.Kind != "upgrade" || ev.Schema != 6 {
		t.Fatalf("event: %+v", ev)
	}
	if len(ev.SkipChecks) != 1 || ev.SkipChecks[0] != "memory" {
		t.Fatalf("the skipped check is not recorded: %+v", ev)
	}
	if _, err := time.Parse(time.RFC3339, ev.Time); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(h.p(instData + "/" + lifecycleFileName)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	// Re-running the same command (the run was interrupted) reuses the unfinished event.
	id := ev.ID
	if code, out := h.run(h.release("0.2.0", "0.1.0")); code != 0 && !strings.Contains(out, "Nothing was changed") {
		t.Fatalf("%d\n%s", code, out)
	}
	n := 0
	for _, e := range readEvents(t, h).Events {
		if e.To == "0.2.0" {
			n++
			if e.ID != id {
				t.Errorf("the event was replaced: %s -> %s", id, e.ID)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d events for 0.2.0, want 1", n)
	}
	// The password-like fields are not in it: the file holds ids, versions, kinds and times only.
	for _, bad := range []string{"token", "password", "secret"} {
		if strings.Contains(strings.ToLower(h.read(instData+"/"+lifecycleFileName)), bad) {
			t.Errorf("lifecycle.json mentions %q", bad)
		}
	}
}

func TestLifecycleKeepsEightAndCountsDropped(t *testing.T) {
	h := newHost(t)
	h.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getgid(), Home: instData}
	if err := os.MkdirAll(h.p(instData), 0o700); err != nil {
		t.Fatal(err)
	}
	var evs []string
	for i := 1; i <= 8; i++ {
		evs = append(evs, `{"id":"`+strings.Repeat("a", 31)+string(rune('0'+i))+`","kind":"upgrade","from":"0.0.`+string(rune('0'+i))+`","to":"0.0.`+string(rune('0'+i+1))+`","schema":6,"time":"2026-12-0`+string(rune('0'+i))+`T10:00:00Z"}`)
	}
	seed := `{"format":1,"events":[` + strings.Join(evs, ",") + `],"dropped":2}`
	if err := os.WriteFile(h.p(instData+"/"+lifecycleFileName), []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := h.run(h.release("0.9.0", "0.1.0")); code != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	doc := readEvents(t, h)
	if len(doc.Events) != 8 || doc.Dropped != 3 {
		t.Fatalf("%d events, dropped %d; want 8 and 3\n%s", len(doc.Events), doc.Dropped, h.read(instData+"/"+lifecycleFileName))
	}
	if doc.Events[0].To != "0.0.3" || doc.Events[7].To != "0.9.0" || doc.Events[7].Kind != "install" {
		t.Fatalf("the oldest must be dropped and the new one last: %+v", doc.Events)
	}
	if len(h.read(instData+"/"+lifecycleFileName)) > lifecycleMaxBytes {
		t.Fatal("larger than the 4 KiB cap")
	}
	// A newer format is read as far as known and never rewritten.
	h2 := newHost(t)
	h2.users[serviceUser] = userInfo{UID: os.Getuid(), GID: os.Getgid(), Home: instData}
	os.MkdirAll(h2.p(instData), 0o700)
	newer := `{"format":2,"events":[],"dropped":0,"extra":"kept"}`
	os.WriteFile(h2.p(instData+"/"+lifecycleFileName), []byte(newer), 0o600)
	code, out := h2.run(h2.release("0.1.0", "0.1.0"))
	if code != 0 || h2.read(instData+"/"+lifecycleFileName) != newer || !strings.Contains(out, "newer format") {
		t.Fatalf("a newer format must be left as it is: %d\n%s\n%s", code, out, h2.read(instData+"/"+lifecycleFileName))
	}
}

func TestStagingRemovedByGo(t *testing.T) {
	// After a successful run.
	h := newHost(t)
	o := h.release("0.1.0", "0.1.0")
	if code, _ := h.run(o); code != 0 || h.exists(instVarLib+"/"+instStagePrefix+"cur") {
		t.Fatal("the staging directory is still there after a successful run")
	}
	// After a refusal.
	h2 := newHost(t)
	h2.installed("0.3.0", "0.3.0")
	o = h2.release("0.1.0", "0.1.0") // below the floor and older: refused
	if code, _ := h2.run(o); code == 0 || h2.exists(instVarLib+"/"+instStagePrefix+"cur") {
		t.Fatal("the staging directory is still there after a refusal")
	}
	// After a run that failed half way.
	h3 := newHost(t)
	h3.failCalls = []string{"useradd"}
	if code, _ := h3.run(h3.release("0.1.0", "0.1.0")); code == 0 || h3.exists(instVarLib+"/"+instStagePrefix+"cur") {
		t.Fatal("the staging directory is still there after a failure")
	}
	// It is gone before the long wait for the start, not only at the end.
	h4 := newHost(t)
	gone := false
	h4.showScript = statusScript("starting")
	h4.onShow = func(n int) { gone = !h4.exists(instVarLib + "/" + instStagePrefix + "cur") }
	h4.run(h4.release("0.1.0", "0.1.0"))
	if !gone {
		t.Fatal("the staged copy was still there while waiting for the start")
	}
	// Only a real staging directory is removed: not another name, not another place, not a link.
	h5 := newHost(t)
	o = h5.release("0.1.0", "0.1.0")
	elsewhere := t.TempDir()
	os.WriteFile(elsewhere+"/keep", []byte("x"), 0o600)
	link := h5.p(instVarLib + "/" + instStagePrefix + "link")
	os.Symlink(elsewhere, link)
	other := h5.p(instVarLib + "/not-staging")
	os.MkdirAll(other, 0o700)
	nested := h5.p(instVarLib + "/sub/" + instStagePrefix + "x")
	os.MkdirAll(nested, 0o700)
	for _, st := range []string{link, other, nested, h5.p("/etc"), h5.p(instVarLib)} {
		o2 := o
		o2.Stage = st
		h5.removeStageForTest(o2)
	}
	if _, err := os.Stat(elsewhere + "/keep"); err != nil {
		t.Fatal("a link was followed")
	}
	for _, p := range []string{link, other, nested, h5.p("/etc"), h5.p(instVarLib)} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s was removed", p)
		}
	}
}

func (h *fakeHost) removeStageForTest(o installOpts) { h.env.removeStage(o.Stage) }

func TestChildrenGetNullStdin(t *testing.T) {
	// The installer's own runner and the checks' runner both start children with the null device
	// as stdin. A child reports where its file descriptor 0 points.
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	const probe = "readlink /proc/$$/fd/0"
	out, err := execFile(t.Context(), sh, "-c", probe)
	if err != nil || strings.TrimSpace(string(out)) != "/dev/null" {
		t.Fatalf("execFile: stdin is %q (%v)", out, err)
	}
	out, err = checks.ExecRunner{}.Run(t.Context(), "sh", "-c", probe)
	if err != nil || strings.TrimSpace(string(out)) != "/dev/null" {
		t.Fatalf("checks.ExecRunner: stdin is %q (%v)", out, err)
	}
	// No code that starts a child hands it a terminal or a pipe from this process.
	for _, dir := range []string{".", "../../internal/checks"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, _ := os.ReadFile(f)
			if regexp.MustCompile(`\.Stdin\s*=\s*os\.Stdin`).Match(b) {
				t.Errorf("%s gives a child the process's own stdin", f)
			}
		}
	}
}

func TestElapsedLine(t *testing.T) {
	for d, want := range map[time.Duration]string{
		4 * time.Second:   "Done in under 10 s.",
		47 * time.Second:  "Done in 40 s.",
		100 * time.Second: "Done in 1 min 40 s.",
		125 * time.Second: "Done in 2 min.",
	} {
		if got := elapsedLine(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

func TestFreshInstallSaysElapsedTime(t *testing.T) {
	h := newHost(t)
	code, out := h.run(h.release("0.1.0", "0.1.0"))
	if code != 0 || !regexp.MustCompile(`(?m)^Done in (under 10 s|\d+ (s|min)( \d+ s)?)\.$`).MatchString(out) {
		t.Fatalf("%d: no elapsed-time line:\n%s", code, out)
	}
}
