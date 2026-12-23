package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// The step 1 failure cases (plan 0009 Revision 3) on the real units: Docker stopped, restarted, hung, and a
// migration cut by a stop. The service has Wants=docker.service, not Requires=, so none of them may stop it.

// dockerDown stops Docker and its socket and masks both until dockerUp: the unit says Wants=docker.service, so a start of
// ServerDock would otherwise start Docker again, and the case "Docker is down when ServerDock starts" could not be made.
func (h *host) dockerDown() {
	h.t.Helper()
	h.must(h.sudo("systemctl", "stop", "docker.socket", "docker.service"), "stopping Docker and its socket")
	h.must(h.sudo("systemctl", "mask", "--runtime", "docker.socket", "docker.service"), "masking Docker until the end of the case")
}

func (h *host) dockerUp() {
	h.sudo("systemctl", "unmask", "--runtime", "docker.socket", "docker.service")
	h.sudo("systemctl", "start", "docker.socket", "docker.service")
}

func (h *host) invocation() string { return h.systemctlShow("InvocationID")["InvocationID"] }

// `systemctl stop docker` while docker.socket still listens: ServerDock stays up, and Docker comes back on demand.
func TestE2EDockerStopWithSocketListening(t *testing.T) {
	h := newHost(t)
	// A host without docker.socket listening cannot show this case; that is a broken runner, not a case that does not
	// apply (every supported engine ships the socket unit), so it fails.
	if h.run(opts{Silent: true}, "systemctl", "is-active", "docker.socket").Code != 0 {
		t.Fatal("docker.socket is not active on this host: the case \"docker stop while its socket listens\" cannot be shown")
	}
	h.prepareApp()
	h.fresh(relset.New)
	h.setServerEnv(appFlags)
	h.restartViaCLI()
	p, _ := h.firstAdmin()
	if ok, err := p.dockerAvailable(); err != nil || !ok {
		t.Fatalf("the panel does not see Docker before the test: %v %v", ok, err)
	}
	inv := h.invocation()
	h.must(h.sudo("systemctl", "stop", "docker.service"), "systemctl stop docker.service")
	for i := 0; i < 15; i++ {
		if h.active() != "active" || h.invocation() != inv {
			t.Fatalf("ServerDock stopped or restarted when Docker was stopped (%s)", h.active())
		}
		time.Sleep(2 * time.Second)
	}
	// Whoever connects next starts Docker through the socket; the panel sees it again without a restart of ServerDock.
	h.sudo("docker", "version")
	h.waitFor("Docker to be active again through its socket", time.Minute, 2*time.Second, func() bool {
		return h.run(opts{Silent: true}, "systemctl", "is-active", "docker.service").Code == 0
	})
	h.waitFor("the panel to see Docker again", 3*time.Minute, 3*time.Second, func() bool {
		ok, err := p.dockerAvailable()
		return err == nil && ok
	})
	if h.invocation() != inv {
		t.Error("ServerDock was restarted")
	}
	h.expectCode(h.sd("doctor"), 0, "doctor after Docker came back")
}

// A start while Docker is down or cannot start must not wait for Docker: READY comes, `serverdock start` exits 0, and
// Docker is picked up when it appears. The service has Wants=docker.service, not Requires=.
func TestE2EDockerDownAtStart(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	var acc *account

	h.sub("docker-masked", func() {
		h.dockerDown()
		h.t.Cleanup(h.dockerUp)
		start := time.Now()
		r := h.startViaCLI()
		h.expectCode(r, 0, "sudo serverdock start with Docker down")
		h.expectText(r, "serverdock start", "ServerDock is running")
		h.waitReady(2 * time.Minute)
		h.summary("READY with Docker down came %s after the start request", time.Since(start).Round(time.Second))
		if time.Since(start) > 90*time.Second {
			h.t.Errorf("READY took %s with Docker down: it waited for Docker", time.Since(start).Round(time.Second))
		}
		inv := h.invocation()
		h.dockerUp()
		time.Sleep(20 * time.Second)
		if h.active() != "active" || h.invocation() != inv {
			h.t.Errorf("ServerDock stopped or restarted when Docker appeared (%s)", h.active())
		}
		p, a := h.firstAdmin()
		acc = a
		h.waitFor("the panel to see Docker", 3*time.Minute, 3*time.Second, func() bool {
			ok, err := p.dockerAvailable()
			return err == nil && ok
		})
	})

	// Docker is installed but its configuration is invalid, so docker.service fails to start: the service still starts.
	h.sub("invalid-daemon-json", func() {
		if acc == nil {
			h.t.Fatal("the first phase made no administrator; this phase needs one to look at the panel")
		}
		const daemonJSON = "/etc/docker/daemon.json"
		had := h.exists(daemonJSON)
		original := h.readRoot(daemonJSON)
		restore := func() {
			if had {
				h.run(opts{Silent: true, Stdin: original}, "sudo", "-n", "sh", "-c", "cat > "+daemonJSON)
			} else {
				h.sudo("rm", "-f", daemonJSON)
			}
			h.sudo("systemctl", "reset-failed", "docker.service", "docker.socket")
			h.sudo("systemctl", "start", "docker.socket", "docker.service")
		}
		h.t.Cleanup(restore)
		h.must(h.sudo("systemctl", "stop", "serverdock"), "stopping the service")
		h.must(h.sudo("systemctl", "stop", "docker.socket", "docker.service"), "stopping Docker")
		h.must(h.run(opts{Stdin: "{ this is not json\n"}, "sudo", "-n", "sh", "-c", "mkdir -p /etc/docker && cat > "+daemonJSON), "writing an invalid daemon.json")
		r := h.sd("start")
		h.expectCode(r, 0, "sudo serverdock start with an invalid daemon.json")
		h.expectText(r, "serverdock start", "ServerDock is running")
		if h.run(opts{Silent: true}, "systemctl", "is-active", "docker.service").Code == 0 {
			h.t.Error("docker.service is active with an invalid daemon.json: the case was not made")
		}
		h.waitReady(2 * time.Minute)
		inv := h.invocation()
		restore()
		h.waitFor("Docker to start with a valid configuration", 2*time.Minute, 2*time.Second, func() bool {
			return h.run(opts{Silent: true}, "systemctl", "is-active", "docker.service").Code == 0
		})
		p := newPanel(acc)
		if err := p.login(); err != nil {
			h.t.Fatalf("sign-in: %v", err)
		}
		h.waitFor("the panel to see Docker", 3*time.Minute, 3*time.Second, func() bool {
			ok, err := p.dockerAvailable()
			return err == nil && ok
		})
		if h.invocation() != inv {
			h.t.Error("ServerDock was restarted when Docker came back")
		}
	})
}

// `sudo serverdock start` while docker.service is stuck in its start (the unit orders ServerDock after it): the
// command does not claim success. After its idle limit it says Unknown (exit 4) and that systemd has not begun this
// start; when docker.service is stopped, ServerDock starts on its own, with no second command. (The unit's
// After=docker.service means a Docker that never finishes starting keeps the panel from starting at boot: see
// Revision 10 of plan 0009, "for the maintainer".)
func TestE2EDockerStartWaitsForHungDockerService(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	const dropIn = "/etc/systemd/system/docker.service.d/e2e-hang.conf"
	h.must(h.sudo("systemctl", "stop", "serverdock"), "stopping the service")
	h.must(h.sudo("systemctl", "stop", "docker.socket", "docker.service"), "stopping Docker")
	t.Cleanup(func() {
		h.sudo("rm", "-f", dropIn)
		h.sudo("systemctl", "daemon-reload")
		h.sudo("systemctl", "stop", "docker.service")
		h.sudo("systemctl", "reset-failed", "docker.service", "docker.socket")
		h.sudo("systemctl", "start", "docker.socket", "docker.service")
	})
	h.must(h.run(opts{Stdin: "[Service]\nExecStartPre=/bin/sleep infinity\nTimeoutStartSec=infinity\n"}, "sudo", "-n", "sh", "-c",
		"mkdir -p /etc/systemd/system/docker.service.d && cat > "+dropIn+" && systemctl daemon-reload"), "a docker.service that never finishes starting")

	r := h.sd("start")
	h.expectCode(r, 4, "sudo serverdock start while docker.service is stuck starting")
	h.expectText(r, "serverdock start", "has not begun this start yet", "Unknown")
	if r.Elapsed < 100*time.Second || r.Elapsed > 5*time.Minute {
		t.Errorf("the command ended after %s; its idle limit is 2 minutes", r.Elapsed.Round(time.Second))
	}
	if h.active() == "active" {
		t.Error("ServerDock is active while docker.service has not finished starting")
	}
	h.summary("serverdock start behind a stuck docker.service: exit %d after %s", r.Code, r.Elapsed.Round(time.Second))

	// docker.service is stopped: the queued start of ServerDock goes ahead, with no second command.
	h.must(h.sudo("systemctl", "stop", "docker.service"), "stopping the stuck docker.service")
	h.waitReady(3 * time.Minute)
	if h.active() != "active" {
		t.Errorf("the service is %s", h.active())
	}
}

// A Docker restart during a deploy does not stop ServerDock, the deploy settles, and the next deploy works.
func TestE2EDockerRestartDuringDeploy(t *testing.T) {
	h := newHost(t)
	h.prepareApp()
	h.fresh(relset.New)
	h.setServerEnv(appFlags)
	h.restartViaCLI()
	p, _ := h.firstAdmin()
	// The longest health limit (600 s): the deploy is still running when Docker is restarted, and does not fail for time.
	ref, err := p.createAppWithTimeout("slow", 18081, "/cgi-bin/peer?name=nobody", true, 600)
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor("the deploy to be running", time.Minute, 2*time.Second, func() bool {
		d, _ := h.status()
		return d.Jobs.Known && d.Jobs.Running > 0
	})
	inv := h.invocation()
	h.must(h.sudo("systemctl", "restart", "docker.service"), "restarting Docker during the deploy")
	time.Sleep(15 * time.Second)
	if h.active() != "active" || h.invocation() != inv {
		t.Fatalf("ServerDock stopped or restarted with the Docker restart (%s)", h.active())
	}
	// The deploy settles (it cannot go on healthy), and does not hang for ever.
	h.waitFor("the interrupted deploy to settle", 12*time.Minute, 5*time.Second, func() bool {
		var out struct {
			Deploy struct{ Status string } `json:"deploy"`
		}
		if err := p.action("deploys.get", map[string]any{"service": ref.Service, "number": ref.Deploy}, &out); err != nil {
			return false
		}
		switch out.Deploy.Status {
		case "succeeded", "failed", "cancelled", "superseded":
			return true
		}
		return false
	})
	// Docker is back: a healthy app deploys.
	h.waitFor("the registry after the Docker restart", 2*time.Minute, 2*time.Second, func() bool {
		return h.run(opts{Silent: true, Timeout: 10 * time.Second}, "curl", "-fsS", "http://127.0.0.1:5000/v2/").Code == 0
	})
	ok, err := p.createApp("fine", 18082, "/", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.waitDeploy(ok, 5*time.Minute); err != nil {
		t.Fatalf("a deploy after the Docker restart: %v", err)
	}
}

// Docker accepts connections and never answers: the checks time out (10 s) and say so; the server still gets READY.
func TestE2EDockerAcceptsButNeverAnswers(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.dockerDown()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command("sudo", "-n", "env", "SERVERDOCK_E2E_HELPER=hangsock", "SERVERDOCK_E2E_SOCKET=/run/docker.sock", self)
	helper.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// The helper is found by its environment (the variable is not in its command line), never by name.
		h.run(opts{Silent: true}, "sudo", "-n", "sh", "-c", `for p in /proc/[0-9]*; do tr '\0' '\n' <"$p/environ" 2>/dev/null | grep -qx SERVERDOCK_E2E_HELPER=hangsock && kill -9 "${p#/proc/}"; done; exit 0`)
		_ = helper.Wait()
		h.run(opts{Silent: true}, "sudo", "-n", "sh", "-c", "rm -f /run/docker.sock")
		h.dockerUp()
	})
	h.waitFor("the hanging socket", 30*time.Second, 200*time.Millisecond, func() bool { return h.exists("/run/docker.sock") })

	start := time.Now()
	sr := h.startViaCLI()
	h.expectCode(sr, 0, "sudo serverdock start with a hung Docker")
	h.waitReady(2 * time.Minute)
	if d := time.Since(start); d > 100*time.Second {
		t.Errorf("READY took %s with a hung Docker", d.Round(time.Second))
	}
	r := h.sd("doctor")
	if r.Elapsed > 90*time.Second {
		t.Errorf("doctor took %s with a hung Docker: the 10 s timeouts did not hold", r.Elapsed.Round(time.Second))
	}
	h.expectCode(r, 1, "doctor with a hung Docker")
	h.expectText(r, "doctor", "not answering")
	c := h.sd("install", "--check")
	if c.Elapsed > 90*time.Second {
		t.Errorf("install --check took %s", c.Elapsed.Round(time.Second))
	}
	h.expectCode(c, 1, "install --check with a hung Docker (not 10: Docker is installed)")
	h.expectText(c, "install --check", "not answering")
	if h.active() != "active" {
		t.Errorf("the service is %s", h.active())
	}
	// An upgrade --reinstall asks the same checks before it touches anything: it refuses before the stop, and the
	// service keeps its run.
	inv := h.invocation()
	u := h.upgrade("--version", relset.New, "--yes", "--reinstall")
	h.expectCode(u, 1, "upgrade --reinstall with a hung Docker")
	h.expectText(u, "upgrade --reinstall", "not answering", "Nothing was changed")
	if u.Elapsed > 90*time.Second {
		t.Errorf("upgrade --reinstall took %s with a hung Docker", u.Elapsed.Round(time.Second))
	}
	if h.active() != "active" || h.invocation() != inv {
		t.Errorf("upgrade --reinstall stopped or restarted the service (%s): it must refuse before the stop", h.active())
	}
	h.summary("with a hung Docker: READY %s, doctor %s, install --check %s, upgrade --reinstall %s", time.Since(start).Round(time.Second), r.Elapsed.Round(time.Second), c.Elapsed.Round(time.Second), u.Elapsed.Round(time.Second))
}

// `systemctl stop` during a migration stops the service within its limit, rolls the migration back, keeps the backup,
// and the older release starts on the database as it was.
func TestE2EStopDuringMigration(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.srv.SetLatest(relset.Cap)
	done := make(chan result, 1)
	go func() { done <- h.upgrade("--version", relset.Cap, "--yes") }()
	if !h.waitFor("the migration to be running", 4*time.Minute, time.Second, func() bool {
		// "migrating 1 of 1", not "backing up the database before migrating": the backup must be there.
		return strings.Contains(h.systemctlShow("StatusText")["StatusText"], "migrating 1 of")
	}) {
		t.FailNow()
	}
	start := time.Now()
	h.must(h.sudoO(opts{Timeout: 3 * time.Minute}, "systemctl", "stop", "serverdock"), "systemctl stop during the migration")
	stopTook := time.Since(start)
	if stopTook > 75*time.Second {
		t.Errorf("the stop took %s (TimeoutStopSec is 60 s)", stopTook.Round(time.Second))
	}
	select {
	case r := <-done:
		h.logf("the upgrade that was cut by the stop ended with exit %d", r.Code)
		h.expectCode(r, 1, "the upgrade that was cut by the stop")
		h.expectText(r, "the upgrade that was cut by the stop", "ended again before it was ready")
		h.expectNoText(r, "the upgrade that was cut by the stop", "is upgraded from", "and running")
	case <-time.After(5 * time.Minute):
		t.Error("the upgrade command did not end after the stop")
	}
	if got := h.active(); got != "inactive" && got != "failed" {
		t.Errorf("after the stop the unit is %s", got)
	}
	// The migration did not commit; the backup of the attempt is kept.
	if got, want := h.schemaNumber(), h.set.Base+1; got != want {
		t.Errorf("schema %d after the cut migration, want %d", got, want)
	}
	pattern := fmt.Sprintf("pre-migrate-*-v%04d-v%04d.db", h.set.Base+1, h.set.Base+2)
	if r := h.rootSh("ls " + dataDir + "/backups/" + pattern); r.Code != 0 {
		t.Errorf("no pre-migrate backup %s: %s", pattern, r.All())
	}
	// Back to the release that fits the database.
	h.srv.SetLatest(relset.New)
	h.must(h.upgrade("--downgrade-to", relset.New, "--yes"), "upgrade --downgrade-to "+relset.New)
	h.waitReady(3 * time.Minute)
	h.expectCode(h.run(opts{}, "sudo", "-n", "-u", "serverdock", dataBin, "audit", "verify", "--data", dataDir), 0, "audit verify")
}
