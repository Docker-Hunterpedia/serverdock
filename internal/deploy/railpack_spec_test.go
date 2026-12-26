package deploy

// Plan 0045, 45-D: Railpack's image starts "bash -c <one string>", so a service's command
// replaces the entrypoint there, and only there.

import (
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func TestCommandOfAShellImageKeepsItsWords(t *testing.T) {
	command := []string{"myapp", "--bind", "127.0.0.1"}
	in := CreateInput{ProjectName: "p", ServiceName: "web", ProjectID: 1, ServiceID: 2, DeployID: 3, Attempt: 1, ContainerPort: 80,
		ImageID: "sha256:" + "a000000000000000000000000000000000000000000000000000000000000000", Network: "sd", Subnet: "10.250.0.0/24", IP: "10.250.0.5", Command: command}
	made := func(in CreateInput) (entry, cmd []string) {
		t.Helper()
		out, err := BuildCreate(in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Spec.Entrypoint, out.Spec.Cmd
	}
	if entry, cmd := made(in); entry != nil || !slices.Equal(cmd, command) {
		t.Errorf("another image: %q %q", entry, cmd)
	}
	in.ShellImage = true
	if entry, cmd := made(in); !slices.Equal(entry, command) || cmd != nil {
		t.Errorf("Railpack's image: %q %q", entry, cmd)
	}
	// A process of the service, which takes no run options of the main one.
	in.Process, in.ContainerPort, in.ProjectNetwork = "worker", 0, false
	in.Run = &RunOptions{Entrypoint: []string{"main-only"}}
	if entry, cmd := made(in); !slices.Equal(entry, command) || cmd != nil {
		t.Errorf("a process: %q %q", entry, cmd)
	}
	// The service's own entrypoint stays, with the command as its arguments.
	in.Process, in.ContainerPort = "", 80
	if entry, cmd := made(in); !slices.Equal(entry, []string{"main-only"}) || !slices.Equal(cmd, command) {
		t.Errorf("an entrypoint of its own: %q %q", entry, cmd)
	}
}

// The image of the version that is started decides, so a rollback between a Dockerfile
// version and a Railpack one gives each its own form.
func TestEveryVersionGetsTheFormOfItsOwnImage(t *testing.T) {
	g := newRRig(t)
	g.start(false)
	command := []string{"node", "server.js"}
	for i, railpack := range []bool{false, true, false} {
		g.ops.railpack.Store(railpack)
		d, job := g.deploy(g.svc, func(s *Snapshot) { s.Command = command })
		if state := g.wait(job); state != jobs.StateSucceeded {
			t.Fatalf("deploy %d: %s %+v", i, state, g.row(d))
		}
		g.ops.mu.Lock()
		spec := g.ops.specs[len(g.ops.specs)-1]
		g.ops.mu.Unlock()
		want, empty := spec.Cmd, spec.Entrypoint
		if railpack {
			want, empty = spec.Entrypoint, spec.Cmd
		}
		if !slices.Equal(want, command) || len(empty) != 0 {
			t.Errorf("railpack %v: entrypoint %q, command %q", railpack, spec.Entrypoint, spec.Cmd)
		}
	}
}
