//go:build integration

package main

// Plan 0044 B, "The suite", part 3: the same effect, for six cases. A real server applies a
// stack with compose.deploy, the deploys run, and docker inspect is read back: command,
// variables, mounts, limits, user and health check.

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

type inspected struct {
	Config struct {
		Env         []string
		Cmd         []string
		Entrypoint  []string
		User        string
		WorkingDir  string
		Healthcheck *struct {
			Test     []string
			Interval time.Duration
		}
	}
	HostConfig struct {
		Memory   int64
		NanoCpus int64
		Init     *bool
		ShmSize  int64
	}
	Mounts []struct {
		Type, Destination string
		RW                bool
	}
	State struct {
		Running bool
		Health  *struct{ Status string }
	}
}

func TestIntegrationComposeSameEffect(t *testing.T) {
	image := os.Getenv("SD_TEST_APP_IMAGE")
	if image == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	base := testbin.ShortDir(t)
	r := &dbRig{t: t, data: filepath.Join(base, "data")}
	if err := os.MkdirAll(r.data, 0o700); err != nil {
		t.Fatal(err)
	}
	srv, release := testbin.ReserveAddrs(t, 2)
	_, port, _ := net.SplitHostPort(srv[1])
	args := []string{"server", "--data", r.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", srv[0], "--https-listen", srv[1],
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry", "--app-subnet", "10.231.214.0/24", "--project-pool", "10.232.214.0/24"}
	release()
	r.proc = testbin.Start(t, testbin.Options{Args: args})
	var instance string
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("server log:\n%s", r.proc.Logs())
		}
		if instance == "" {
			return
		}
		label := "label=serverdock.instance=" + instance
		for _, k := range [][2][]string{{{"ps", "-aq"}, {"rm", "-f", "-v"}}, {{"volume", "ls", "-q"}, {"volume", "rm"}}, {{"network", "ls", "-q"}, {"network", "rm"}}} {
			out, _ := exec.Command("docker", append(k[0], "--filter", label)...).Output()
			for _, id := range strings.Fields(string(out)) {
				_ = exec.Command("docker", append(k[1], id)...).Run()
			}
		}
	})
	if err := r.proc.WaitLog("control plane listening", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	r.scan(`SELECT value FROM meta WHERE key = 'install_id'`, &instance)
	r.admin, r.authed = newAdminSession(t, "127.0.0.1:"+port, r.data), time.Now()

	file := strings.ReplaceAll(`
services:
  command:
    image: IMAGE
    entrypoint: [sh, -c]
    command: ["exec httpd -f -p 8080 -h /www"]
    init: true
    shm_size: 32mb
  variables:
    image: IMAGE
    environment: {PLAIN: one, DOLLAR: "a$$b", HIDDEN: "${HIDDEN}"}
  mounts:
    image: IMAGE
    volumes: ["app_Data:/data", "settings:/settings:ro"]
  limits:
    image: IMAGE
    deploy: {resources: {limits: {memory: 64m, cpus: "0.5"}}}
  user:
    image: IMAGE
    user: "1000:1000"
    working_dir: /tmp
  health:
    image: IMAGE
    healthcheck: {test: [CMD, sh, -c, "test -f /www/index.html"], interval: 10s, timeout: 5s}
volumes:
  app_Data:
  settings:
`, "IMAGE", image)
	r.must("compose.deploy", "", map[string]any{"project": "composeit", "file": file, "deploy": true,
		"variables": []any{map[string]any{"name": "HIDDEN", "value": "a-hidden-value-1234", "secret": true}}})
	r.settled()

	read := func(service string) inspected {
		t.Helper()
		var id int64
		var status string
		r.scan(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'composeit' AND s.name = ?`, &id, service)
		r.scan(`SELECT status || ' ' || ifnull(reason, '') FROM deploys WHERE service_id = ? ORDER BY number DESC LIMIT 1`, &status, id)
		if !strings.HasPrefix(status, "succeeded") {
			t.Fatalf("%s: the deploy is %s", service, status)
		}
		var sid string
		r.scan(`SELECT CAST(? AS TEXT)`, &sid, id)
		out, err := exec.Command("docker", "ps", "-q", "--filter", "label=serverdock.instance="+instance, "--filter", "label=serverdock.service="+sid).Output()
		ids := strings.Fields(string(out))
		if err != nil || len(ids) != 1 {
			t.Fatalf("%s: %d containers run: %v", service, len(ids), err)
		}
		out, err = exec.Command("docker", "inspect", ids[0]).Output()
		var list []inspected
		if err != nil || json.Unmarshal(out, &list) != nil || len(list) != 1 {
			t.Fatalf("%s: inspect: %v", service, err)
		}
		return list[0]
	}

	c := read("command")
	if !slices.Equal(c.Config.Entrypoint, []string{"sh", "-c"}) || !slices.Equal(c.Config.Cmd, []string{"exec httpd -f -p 8080 -h /www"}) ||
		c.HostConfig.Init == nil || !*c.HostConfig.Init || c.HostConfig.ShmSize != 32<<20 {
		t.Errorf("command: %+v %+v", c.Config, c.HostConfig)
	}
	v := read("variables")
	for _, want := range []string{"PLAIN=one", "DOLLAR=a$b", "HIDDEN=a-hidden-value-1234"} {
		if !slices.Contains(v.Config.Env, want) {
			t.Errorf("variables: no %s", want[:strings.IndexByte(want, '=')])
		}
	}
	got := map[string]bool{}
	for _, m := range read("mounts").Mounts {
		if m.Type == "volume" {
			got[m.Destination] = m.RW
		}
	}
	if len(got) != 2 || !got["/data"] || got["/settings"] {
		t.Errorf("mounts: %v", got)
	}
	if l := read("limits"); l.HostConfig.Memory != 64<<20 || l.HostConfig.NanoCpus != 500_000_000 {
		t.Errorf("limits: %+v", l.HostConfig)
	}
	if u := read("user"); u.Config.User != "1000:1000" || u.Config.WorkingDir != "/tmp" {
		t.Errorf("user: %+v", u.Config)
	}
	h := read("health")
	if h.Config.Healthcheck == nil || !slices.Equal(h.Config.Healthcheck.Test, []string{"CMD", "sh", "-c", "test -f /www/index.html"}) ||
		h.Config.Healthcheck.Interval != 10*time.Second || h.State.Health == nil || h.State.Health.Status != "healthy" {
		t.Errorf("health check: %+v %+v", h.Config.Healthcheck, h.State.Health)
	}
}
