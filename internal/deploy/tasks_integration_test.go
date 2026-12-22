//go:build integration

package deploy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// TestTasksInRealDocker: a command runs in a container of its own with the app's variables,
// volume and limits; its output, exit code, time limit and a missing program are read from
// Docker itself; and nothing is left behind.
func TestTasksInRealDocker(t *testing.T) {
	g, ref := newSwitchRig(t)
	x := newITRunner(t, g, nil)
	img, err := x.cl.ImageInspect(g.ctx, ref, false)
	if err != nil {
		t.Fatal(err)
	}
	d := addDeploy(t, x.st, x.svc, 1, "succeeded", nil)
	vol := policy.VolumeDockerName(g.inst, x.svc, "data")
	if _, err := x.cl.VolumeEnsure(g.ctx, vol, x.svc); err != nil {
		t.Fatal(err)
	}
	in := CreateInput{ProjectName: "p", ServiceName: "web", ProjectID: 1, ServiceID: x.svc, DeployID: d, Instance: g.inst, ImageID: img.ID,
		Network: g.netName, Subnet: g.subnet, MemoryMB: 64, NoNewPrivileges: true, Env: []policy.EnvVar{{Name: "GREETING", Value: "hello"}, {Name: "TOKEN", Value: "s3cret-value-1"}},
		Mounts: []policy.MountExpect{{Type: policy.MountVolume, Source: vol, Target: "/data"}}}
	run := func(timeout time.Duration, argv ...string) taskEnd {
		t.Helper()
		return x.r.runTask(g.ctx, taskSpec{Service: x.svc, Kind: TaskBefore, Deploy: d, Version: 1, Command: argv, Timeout: timeout, In: in, Redact: redact.New("s3cret-value-1")})
	}
	if e := run(time.Minute, "/bin/sh", "-c", `echo "$GREETING $TOKEN"; echo kept > /data/f; cat /sys/fs/cgroup/memory.max`); e.State != TaskSucceeded ||
		!strings.Contains(e.Output, "hello ") || strings.Contains(e.Output, "s3cret") || !strings.Contains(e.Output, "67108864") {
		t.Errorf("first: %+v", e)
	}
	if e := run(time.Minute, "/bin/sh", "-c", "cat /data/f; echo oops >&2; exit 3"); e.State != TaskFailed || *e.ExitCode != 3 || !strings.Contains(e.Output, "kept") || !strings.Contains(e.Output, "oops") {
		t.Errorf("exit code: %+v", e)
	}
	began := time.Now()
	if e := run(2*time.Second, "/bin/sh", "-c", "trap 'echo ending; exit 0' TERM; echo working; while :; do sleep 0.1; done"); e.State != TaskTimedOut || !strings.Contains(e.Output, "working") || !strings.Contains(e.Output, "ending") {
		t.Errorf("time limit: %+v", e)
	}
	if took := time.Since(began); took > 12*time.Second {
		t.Errorf("a command that ends on request took %s to stop", took)
	}
	if e := run(time.Minute, "/no/such/program"); e.State != TaskFailed || e.Reason == "" {
		t.Errorf("no program: %+v", e)
	}
	ctx, cancel := context.WithCancel(g.ctx)
	time.AfterFunc(time.Second, cancel)
	if e := x.r.runTask(ctx, taskSpec{Service: x.svc, Kind: TaskBefore, Deploy: d, Command: []string{"sleep", "60"}, Timeout: time.Minute, In: in}); e.State != TaskCancelled {
		t.Errorf("cancel: %+v", e)
	}
	if l, err := x.cl.TaskList(g.ctx); err != nil || len(l) != 0 {
		t.Errorf("left behind: %+v %v", l, err)
	}
}
