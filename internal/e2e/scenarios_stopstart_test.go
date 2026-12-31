package e2e

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// Stop and Start of a service (plan 0052) on a real server: ServerDock killed around a Stop,
// restarted, Docker restarted and killed, and an app in a crash loop. The test app's httpd is
// PID 1 and takes no SIGTERM, so every stop lasts the grace time: that is where a kill lands.
func TestE2EStopAndStart(t *testing.T) {
	h := newHost(t)
	h.prepareApp()
	h.fresh(relset.New)
	h.setServerEnv(appFlags)
	h.restartViaCLI()
	p, _ := h.firstAdmin()

	const stoppedPort, otherPort, loopPort = 18081, 18082, 18083
	for name, port := range map[string]int{"web": stoppedPort, "other": otherPort} {
		ref, err := p.createApp(name, port, "/", true)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.waitDeploy(ref, 5*time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	id := func(name string) string { return project + "/" + name }
	state := func(name string) string {
		var out struct {
			State string `json:"state"`
		}
		if err := p.action("services.get", map[string]any{"service": id(name)}, &out); err != nil {
			return err.Error()
		}
		return out.State
	}
	isState := func(name, want string) {
		t.Helper()
		h.waitFor(name+" to be "+want, 2*time.Minute, time.Second, func() bool { return state(name) == want })
	}
	// running is what Docker says of the service's containers, without ServerDock.
	running := func(name string) int {
		r := h.sudo("sh", "-c", "docker ps -q --filter name=-"+name+"- | wc -l")
		n := 0
		_, _ = fmt.Sscan(r.Out, &n)
		return n
	}
	// answer is what the service's public port says.
	answer := func(port int) (int, string, error) {
		resp, err := shortClient().Get(fmt.Sprintf("http://127.0.0.1:%d/cgi-bin/id", port))
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return resp.StatusCode, string(b), nil
	}
	says503 := func(port int) error {
		code, body, err := answer(port)
		if err != nil {
			return err
		}
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "This service is stopped") {
			return fmt.Errorf("status %d: %.80q", code, body)
		}
		return nil
	}
	// down is what a stopped service looks like, and stays: nothing runs, 503, "stopped".
	down := func(what, name string, port int) {
		t.Helper()
		isState(name, "stopped")
		h.waitServing(what+": the 503", time.Minute, func() error { return says503(port) })
		for range 10 {
			if n := running(name); n != 0 {
				t.Fatalf("%s: %d containers of %s run", what, n, name)
			}
			if err := says503(port); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			time.Sleep(time.Second)
		}
		var out struct {
			Alerts []struct {
				Service, Title string
				ResolvedAt     string `json:"resolved_at"`
			} `json:"alerts"`
		}
		if err := p.action("alerts.recent", nil, &out); err != nil {
			t.Fatal(err)
		}
		for _, a := range out.Alerts {
			if a.Service == id(name) && a.ResolvedAt == "" {
				t.Errorf("%s: an open alert: %s", what, a.Title)
			}
		}
	}
	stop := func(name string) {
		t.Helper()
		if err := p.action("services.stop", map[string]any{"service": id(name)}, nil); err != nil {
			t.Fatal(err)
		}
	}
	start := func(name string, port int) {
		t.Helper()
		if err := p.action("services.start", map[string]any{"service": id(name)}, nil); err != nil {
			t.Fatal(err)
		}
		isState(name, "running")
		h.waitServing(name+" after its Start", time.Minute, publicPortGet(port))
	}
	kill := func(process string) {
		t.Helper()
		h.must(h.sudo("sh", "-c", "kill -9 $(pidof "+process+")"), "kill -9 "+process)
	}

	h.sub("stop and start", func() {
		stop("web")
		down("after Stop", "web", stoppedPort)
		start("web", stoppedPort)
	})

	for _, c := range []struct {
		name  string
		pause time.Duration
	}{{"killed as the Stop was answered", 0}, {"killed during the grace time", 4 * time.Second}} {
		h.sub(c.name, func() {
			stop("web")
			time.Sleep(c.pause)
			if n := running("web"); n == 0 {
				t.Fatalf("%s: the container had stopped before the kill: nothing was tested", c.name)
			}
			kill("serverdock")
			time.Sleep(3 * time.Second)
			h.waitReady(3 * time.Minute)
			down(c.name, "web", stoppedPort)
			if err := publicPortGet(otherPort)(); err != nil {
				t.Errorf("the other app: %v", err)
			}
			start("web", stoppedPort)
		})
	}

	h.sub("restart of ServerDock: never anything but the 503", func() {
		stop("web")
		down("before the restart", "web", stoppedPort)
		w := startWatcher("the stopped port", func() error {
			code, body, err := answer(stoppedPort)
			if err != nil {
				return nil // nothing listens while ServerDock is down
			}
			if code != http.StatusServiceUnavailable {
				return fmt.Errorf("status %d: %.60q", code, body)
			}
			return nil
		})
		h.restartAndWait()
		_, bad, _ := w.finish()
		if bad != 0 {
			t.Errorf("%d answers were not the 503 during the restart", bad)
		}
		down("after the restart of ServerDock", "web", stoppedPort)
	})

	docker := func(what string, act func()) {
		h.sub(what, func() {
			act()
			h.waitFor("Docker", 2*time.Minute, time.Second, func() bool { return h.sudo("docker", "info").Code == 0 })
			h.waitServing("the other app, "+what, 2*time.Minute, publicPortGet(otherPort))
			down(what, "web", stoppedPort)
		})
	}
	docker("restart of Docker", func() {
		h.must(h.sudo("systemctl", "restart", "docker.service"), "restarting Docker")
	})
	docker("dockerd killed", func() {
		kill("dockerd")
		time.Sleep(10 * time.Second)
	})
	// Docker's own restart policy alone, with no ServerDock to stop what comes up.
	h.sub("restart of Docker while ServerDock is down", func() {
		h.must(h.sudo("systemctl", "stop", "serverdock"), "stopping ServerDock")
		h.must(h.sudo("systemctl", "restart", "docker.service"), "restarting Docker")
		h.waitFor("Docker", 2*time.Minute, time.Second, func() bool { return h.sudo("docker", "info").Code == 0 })
		h.waitFor("the other app's container", 2*time.Minute, time.Second, func() bool { return running("other") == 1 })
		time.Sleep(10 * time.Second)
		if n := running("web"); n != 0 {
			t.Errorf("Docker's restart policy started the stopped app: %d containers", n)
		}
		// This scenario has started ServerDock often enough to meet systemd's start limit.
		h.sudo("systemctl", "reset-failed", "serverdock")
		h.restartViaCLI()
		down("after ServerDock came back", "web", stoppedPort)
	})

	h.sub("an app in a crash loop", func() {
		// It serves for 30 s the first time, then exits at once every time.
		err := p.action("services.create", map[string]any{"project": project, "name": "loop", "image_ref": appImage,
			"container_port": 8080, "public_port": loopPort, "deploy": false, "health": map[string]any{"kind": "http", "path": "/", "passes": 1}}, nil)
		if err == nil {
			err = p.action("services.set_command", map[string]any{"service": id("loop"),
				"command": []string{"sh", "-c", "if [ -f /tmp/ran ]; then exit 1; fi; touch /tmp/ran; httpd -p 8080 -h /www; sleep 30; exit 1"}}, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		ref, err := p.deploy("loop")
		if err != nil {
			t.Fatal(err)
		}
		if err := p.waitDeploy(ref, 5*time.Minute); err != nil {
			t.Fatal(err)
		}
		restarts := func() int {
			r := h.sudo("sh", "-c", "docker inspect -f '{{.RestartCount}}' $(docker ps -aq --filter name=-loop-)")
			n := 0
			_, _ = fmt.Sscan(r.Out, &n)
			return n
		}
		h.waitFor("Docker to wait between restarts", 3*time.Minute, time.Second, func() bool { return restarts() >= 7 })
		stop("loop")
		down("stopped in a crash loop", "loop", loopPort)
		was := restarts()
		time.Sleep(20 * time.Second)
		if n := restarts(); n != was {
			t.Errorf("Docker restarted it after the Stop: %d, then %d", was, n)
		}
		h.must(h.sudo("systemctl", "restart", "docker.service"), "restarting Docker")
		h.waitFor("Docker", 2*time.Minute, time.Second, func() bool { return h.sudo("docker", "info").Code == 0 })
		down("crash loop, after Docker's restart", "loop", loopPort)
	})

	h.sub("start again", func() { start("web", stoppedPort) })
}
