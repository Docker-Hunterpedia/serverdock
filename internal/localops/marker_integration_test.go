//go:build integration

package localops

import (
	"context"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// On real Docker: a terminal's shell with a background child, and one that ignores HUP, end;
// an exec without the marker stays.
func TestEndMarkedOnDocker(t *testing.T) {
	r := start(t, "alpine:latest", nil, []string{"sleep", "600"}, "true")
	ctx := context.Background()
	execID, err := r.docker.ExecCreate(ctx, r.container, []string{"/bin/sh", "-c", `sleep 301 & sh -c 'trap "" HUP; sleep 302; true' & wait`},
		[]string{MarkerEnv + "=" + testMarker})
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = r.docker.ExecStart(ctx, execID, io.Discard, io.Discard)
	}()
	name := docker(t, "inspect", "-f", "{{.Name}}", r.container)[1:]
	docker(t, "exec", "-d", name, "sleep", "303")
	procs := func() string {
		out, _ := exec.Command("docker", "exec", name, "ps", "-o", "args").Output()
		return string(out)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if p := procs(); strings.Contains(p, "sleep 301") && strings.Contains(p, "sleep 302") && strings.Contains(p, "sleep 303") {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the processes did not start: %s", p)
		}
	}
	if !EndMarked(ctx, r.docker, r.container, testMarker, execID) {
		t.Errorf("not confirmed: %s", procs())
	}
	p := procs()
	if strings.Contains(p, "sleep 301") || strings.Contains(p, "sleep 302") {
		t.Errorf("marked processes are left: %s", p)
	}
	if !strings.Contains(p, "sleep 303") {
		t.Errorf("an unmarked process was ended: %s", p)
	}
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Error("the exec did not end")
	}
}
