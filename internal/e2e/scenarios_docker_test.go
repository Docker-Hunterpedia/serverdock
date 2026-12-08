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
	if h.run(opts{Silent: true}, "systemctl", "is-active", "docker.socket").Code != 0 {
		t.Skip("this host's Docker has no docker.socket listening; the case does not apply")
	}
	h.prepareApp()
	h.fresh(relset.New)
	h.setServerEnv(appFlags)
	h.restartAndWait()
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

// A start while Docker is down must not wait for Docker: READY comes, and Docker is picked up when it appears.
func TestE2EDockerDownAtStart(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.dockerDown()
	t.Cleanup(h.dockerUp)
	start := time.Now()
	h.must(h.sudo("systemctl", "restart", "serverdock"), "restart serverdock with Docker down")
	h.waitReady(2 * time.Minute)
	h.summary("READY with Docker down came %s after the restart request", time.Since(start).Round(time.Second))
	if time.Since(start) > 90*time.Second {
		t.Errorf("READY took %s with Docker down: it waited for Docker", time.Since(start).Round(time.Second))
	}
	inv := h.invocation()
	h.dockerUp()
	time.Sleep(20 * time.Second)
	if h.active() != "active" || h.invocation() != inv {
		t.Errorf("ServerDock stopped or restarted when Docker appeared (%s)", h.active())
	}
	p, _ := h.firstAdmin()
	h.waitFor("the panel to see Docker", 3*time.Minute, 3*time.Second, func() bool {
		ok, err := p.dockerAvailable()
		return err == nil && ok
	})
}

// A Docker restart during a deploy does not stop ServerDock, the deploy settles, and the next deploy works.
func TestE2EDockerRestartDuringDeploy(t *testing.T) {
	h := newHost(t)
	h.prepareApp()
	h.fresh(relset.New)
	h.setServerEnv(appFlags)
	h.restartAndWait()
	p, _ := h.firstAdmin()
	ref, err := p.createApp("slow", 18081, "/cgi-bin/peer?name=nobody", true)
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
	h.must(h.sudo("systemctl", "restart", "serverdock"), "restart with a hung Docker")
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
	h.summary("with a hung Docker: READY %s, doctor %s, install --check %s", time.Since(start).Round(time.Second), r.Elapsed.Round(time.Second), c.Elapsed.Round(time.Second))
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
		return strings.Contains(h.systemctlShow("StatusText")["StatusText"], "migrating")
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
		if r.Code == 0 {
			t.Error("the upgrade reported success though the service was stopped in the middle of its migration")
		}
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
