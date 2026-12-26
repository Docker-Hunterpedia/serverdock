//go:build integration

package dockerapi

import (
	"context"
	"testing"
	"time"
)

// Plan 0044: Docker takes the run options as ServerDock sends them, and an inspect tells what
// its health check says.
func TestIntegrationRunOptionsAndHealth(t *testing.T) {
	image := busyboxRef(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	c := New(testSock())
	defer c.Close()
	const second = int64(time.Second)
	name := "sd-t440-run-" + randHex(4)
	spec := CreateSpec{Image: image, Entrypoint: []string{"sh", "-c", "sleep 60"}, User: "1000:1000", WorkingDir: "/tmp",
		Healthcheck:      &Healthcheck{Test: []string{"CMD-SHELL", `[ "$(id -u):$PWD" = 1000:/tmp ] && [ "$(cat /proc/1/comm)" = docker-init ]`}, Interval: 10 * second, Timeout: 5 * second, Retries: 3},
		HostConfig:       HostConfig{NetworkMode: "none", Init: true, ShmSize: 32 << 20, PidsLimit: 64, LogConfig: LogConfig{Type: "local"}},
		NetworkingConfig: NetworkingConfig{EndpointsConfig: map[string]EndpointConfig{}}}
	id, err := c.ContainerCreate(ctx, name, spec, func([]byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = sh("rm", "-f", name) })
	if err := c.ContainerStart(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := must(t, "inspect", "-f", "{{.HostConfig.ShmSize}}", name); got != "33554432" {
		t.Error("shm size", got)
	}
	for seen := map[string]bool{}; ; time.Sleep(500 * time.Millisecond) {
		info, err := c.ContainerInspect(ctx, id)
		if err != nil {
			t.Fatal(err, seen)
		}
		seen[info.State.Health] = true
		if info.State.Health == "healthy" {
			if !seen["starting"] {
				t.Error("never starting", seen)
			}
			return
		}
		if !info.State.Running || info.State.Health == "" {
			t.Fatalf("%+v", info.State)
		}
	}
}
