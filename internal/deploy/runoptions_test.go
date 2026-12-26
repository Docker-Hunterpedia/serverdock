package deploy

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func runOpts() *RunOptions {
	return &RunOptions{Entrypoint: []string{"/entry", "--token=$(TOKEN)"}, User: "1000", WorkingDir: "/srv", Init: true, ShmMB: 128,
		Healthcheck: &policy.HealthCheck{Command: []string{"check", "$(TOKEN)"}}}
}

func createInput() CreateInput {
	return CreateInput{ProjectName: "p", ServiceName: "web", ProjectID: 3, ServiceID: 7, DeployID: 12, Attempt: 1,
		ImageID: "sha256:" + strings.Repeat("a", 64), IP: "10.250.7.2", ContainerPort: 8080,
		Network: "serverdock-01234567", Subnet: "10.250.7.0/24", Instance: "0123456789abcdef0123456789abcdef",
		Env: []policy.EnvVar{{Name: "TOKEN", Value: "s3cret"}}, Run: runOpts()}
}

// The main process gets all the run options, an extra process and a task only the user and
// the working directory; variables are filled in like in the command.
func TestRunOptionsReachTheContainers(t *testing.T) {
	got, err := BuildCreate(createInput())
	if err != nil {
		t.Fatal(err)
	}
	s := got.Spec
	if strings.Join(s.Entrypoint, " ") != "/entry --token=s3cret" || s.User != "1000" || s.WorkingDir != "/srv" || !s.HostConfig.Init || s.HostConfig.ShmSize != 128<<20 {
		t.Fatalf("%+v", s)
	}
	if h := s.Healthcheck; h == nil || strings.Join(h.Test, " ") != "CMD check s3cret" || h.Interval != 30_000_000_000 || h.Retries != 3 {
		t.Fatalf("%+v", s.Healthcheck)
	}

	extra := createInput()
	extra.Process, extra.ContainerPort = "worker", 0
	got, err = BuildCreate(extra)
	if err != nil {
		t.Fatal(err)
	}
	if s := got.Spec; s.Entrypoint != nil || s.Healthcheck != nil || s.HostConfig.Init || s.HostConfig.ShmSize != 0 || s.User != "1000" || s.WorkingDir != "/srv" {
		t.Fatalf("%+v", s)
	}

	in := createInput()
	in.IP, in.Attempt = "", 0
	task, err := BuildTask(in, 44, []string{"run", "it"})
	if err != nil {
		t.Fatal(err)
	}
	if s := task.Spec; strings.Join(s.Entrypoint, " ") != "run it" || s.Healthcheck != nil || s.HostConfig.Init || s.User != "1000" || s.WorkingDir != "/srv" {
		t.Fatalf("%+v", s)
	}
}

// A variable that is not there fails without saying any value.
func TestRunOptionsWithAMissingVariable(t *testing.T) {
	in := createInput()
	in.Run = &RunOptions{Entrypoint: []string{"x", "$(NOPE)"}}
	if _, err := BuildCreate(in); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatal(err)
	}
}

func TestSnapshotRunFields(t *testing.T) {
	base := Snapshot{V: SnapshotVersion, ImageRef: "nginx:1", ContainerPort: 80, Strategy: "blue_green", DrainS: 10, StopGraceS: 10,
		Health: SnapHealth{Kind: HealthContainer, TimeoutS: 60, Passes: 1}}
	ok := base
	ok.Run, ok.ConfigFileID = runOpts(), 3
	raw, err := ok.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseSnapshot(string(raw))
	if err != nil || !back.Run.equal(ok.Run) || back.ConfigFileID != 3 {
		t.Fatal(back, err)
	}
	if !back.needsRunCap() || (Snapshot{}).needsRunCap() {
		t.Error("needsRunCap")
	}
	for name, change := range map[string]func(*Snapshot){
		"a bad user":                  func(s *Snapshot) { s.Run = &RunOptions{User: "a b"} },
		"a short interval":            func(s *Snapshot) { s.Run = &RunOptions{Healthcheck: &policy.HealthCheck{Shell: "x", IntervalS: 5}} },
		"a path for docker's check":   func(s *Snapshot) { s.Health.Path = "/" },
		"major_ok without a pin":      func(s *Snapshot) { s.MajorOK = true },
		"a negative config file":      func(s *Snapshot) { s.ConfigFileID = -1 },
		"run options in version 1":    func(s *Snapshot) { s.V, s.Run = 1, &RunOptions{Init: true} },
		"major_ok in version 1":       func(s *Snapshot) { s.V, s.MajorOK = 1, true },
		"a config file in version 1":  func(s *Snapshot) { s.V, s.ConfigFileID = 1, 1 },
		"run options of an empty one": func(s *Snapshot) { s.Run = &RunOptions{} },
	} {
		s := base
		change(&s)
		if s.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
