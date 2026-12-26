package localops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

const testMarker = "abcdefghij_-KLMNOP012345"

type markerFake struct {
	*fakeDocker
	inspectErr, createErr, exitErr error
	ran                            int
}

func (f *markerFake) ContainerInspect(context.Context, string) (dockerapi.ContainerInfo, error) {
	return f.info, f.inspectErr
}

func (f *markerFake) ExecCreate(ctx context.Context, c string, argv, env []string) (string, error) {
	if f.createErr != nil {
		return "", f.createErr
	}
	return f.fakeDocker.ExecCreate(ctx, c, argv, env)
}

func (f *markerFake) ExecStart(ctx context.Context, id string, o, e io.Writer) (int, error) {
	f.ran++
	return f.fakeDocker.ExecStart(ctx, id, o, e)
}

func (f *markerFake) ExecExitCode(context.Context, string) (int, error) { return 0, f.exitErr }

func TestEndMarked(t *testing.T) {
	exec := strings.Repeat("e", 64)
	for name, c := range map[string]struct {
		change func(*markerFake)
		exec   string
		want   bool
		ran    int
	}{
		"ended":                     {func(*markerFake) {}, exec, true, 1},
		"one process is left":       {func(f *markerFake) { f.code = 4 }, exec, false, 1},
		"a program of another user": {func(f *markerFake) { f.code = 5 }, exec, false, 1},
		"the image has no grep":     {func(f *markerFake) { f.code = 3 }, exec, false, 1},
		"the exec still runs":       {func(f *markerFake) { f.exitErr = errors.New("did not stop") }, exec, false, 1},
		"no exec id was recorded":   {func(*markerFake) {}, "", false, 1},
		"Docker forgot the exec":    {func(f *markerFake) { f.exitErr = fmt.Errorf("inspect: %w", dockerapi.ErrNotFound) }, exec, true, 1},
		"no shell":                  {func(f *markerFake) { f.createErr = errors.New("no /bin/sh") }, exec, false, 0},
		"a stopped container":       {func(f *markerFake) { f.info.State.Running = false }, "", true, 0},
		"a missing container":       {func(f *markerFake) { f.inspectErr = dockerapi.ErrNotFound }, "", true, 0},
		"Docker does not answer":    {func(f *markerFake) { f.inspectErr, f.createErr = errors.New("x"), errors.New("x") }, exec, false, 0},
	} {
		f := &markerFake{fakeDocker: newFake()}
		c.change(f)
		cancelled, cancel := context.WithCancel(context.Background())
		cancel() // it is called when the stream's context is cancelled already
		if got := EndMarked(cancelled, f, testContainer, testMarker, c.exec, 90*time.Second); got != c.want || f.ran != c.ran {
			t.Errorf("%s: ended %v (want %v), %d scripts run", name, got, c.want, f.ran)
		}
		if c.ran == 1 && (len(f.argv) != 6 || f.argv[4] != testMarker || f.argv[5] != "92" || strings.Contains(f.argv[2], testMarker)) {
			t.Errorf("%s: the id is an argument of the constant script, not part of it: %v", name, f.argv)
		}
	}
	f := &markerFake{fakeDocker: newFake()}
	for _, bad := range []string{"", "short", testMarker + "x", "abcdefghij;rm -rf /;0123"} {
		if EndMarked(context.Background(), f, testContainer, bad, "", 0) || f.ran != 0 {
			t.Errorf("marker %q was used", bad)
		}
	}
}

func TestExecEndOp(t *testing.T) {
	op := func(f *markerFake, change func(map[string]any)) (any, error) {
		args := map[string]any{"container": testContainer, "service": 7, "id": testMarker, "exec_id": strings.Repeat("e", 64)}
		change(args)
		raw, _ := json.Marshal(args)
		return Handlers(Deps{Docker: f, Instance: "me"})[agent.OpExecEnd](context.Background(), raw, nil)
	}
	same := func(map[string]any) {}
	f := &markerFake{fakeDocker: newFake()}
	if out, err := op(f, same); err != nil || out != (agentops.ExecEndResult{Ended: true}) || f.ran != 1 {
		t.Errorf("%v %v", out, err)
	}
	// Another app's container, and input that is not what the panel records.
	for name, change := range map[string]func(map[string]any){
		"another service":  func(a map[string]any) { a["service"] = 8 },
		"a short id":       func(a map[string]any) { a["id"] = "x" },
		"a name":           func(a map[string]any) { a["container"] = "web" },
		"an unknown field": func(a map[string]any) { a["argv"] = []string{"sh"} },
		"a negative age":   func(a map[string]any) { a["age_seconds"] = -1 },
	} {
		f := &markerFake{fakeDocker: newFake()}
		if _, err := op(f, change); err == nil || f.ran != 0 {
			t.Errorf("%s: %v, %d scripts run", name, err, f.ran)
		}
	}
	f = &markerFake{fakeDocker: newFake(), inspectErr: dockerapi.ErrNotFound}
	if out, err := op(f, same); err != nil || out != (agentops.ExecEndResult{Ended: true}) {
		t.Errorf("missing container: %v %v", out, err)
	}
}
