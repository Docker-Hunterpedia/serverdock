package agentops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

func taskSpec() dockerapi.CreateSpec {
	return dockerapi.CreateSpec{
		Image:      imgID,
		Labels:     map[string]string{LabelManaged: "1", LabelProject: "1", LabelService: "2", LabelDeploy: "3", LabelTask: "9"},
		Env:        []string{"SD_DEPLOY_ID=3", "SD_ENV=production", "SD_FQDN=", "SD_COMMIT=", "TOKEN=s3cret-value-1"},
		Entrypoint: []string{"/bin/sh", "-c", "true"},
		HostConfig: dockerapi.HostConfig{RestartPolicy: dockerapi.RestartPolicy{Name: "no"},
			LogConfig: dockerapi.LogConfig{Type: "local", Config: map[string]string{"max-size": "10m", "max-file": "3"}}, NetworkMode: testNet, PidsLimit: 4096},
		NetworkingConfig: dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointConfig{testNet: {}}},
	}
}

func TestTaskRunsWaitsAndEnds(t *testing.T) {
	r0 := newRig(t)
	f, c := r0.fd, r0.cl
	ctx := context.Background()
	id, err := c.TaskStart(ctx, TaskStartArgs{Name: "sd-shop-web-t9", Spec: taskSpec(), ImageID: imgID})
	if err != nil {
		t.Fatal(err)
	}
	// Still running: the wait ends without a result, and nothing is changed.
	if r, err := c.TaskWait(ctx, id, time.Second); err != nil || r.Done {
		t.Fatalf("a running task: %+v %v", r, err)
	}
	// The version ops never touch a task, and the task ops never touch a version.
	if err := c.ContainerStop(ctx, id, 0); !IsCode(err, agent.CodeRefusedUnowned) {
		t.Fatalf("container_stop on a task: %v", err)
	}
	l, err := c.TaskList(ctx)
	if err != nil || len(l) != 1 || l[0] != (ListedTask{ID: id, Task: "9", Service: "2"}) {
		t.Fatalf("task_list: %+v %v", l, err)
	}
	all, err := c.ContainerList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all.Containers {
		if e.ID == id && !e.Unowned {
			t.Error("a task is listed as a version of the app")
		}
	}
	f.mu.Lock()
	f.taskOut = []byte(strings.Repeat("a line of output\n", 4000) + "the end\xff\n")
	f.find(id).State = "exited"
	f.mu.Unlock()
	r, err := c.TaskWait(ctx, id, time.Minute)
	if err != nil || !r.Done || !r.Truncated || !strings.HasPrefix(r.Output, "a line of output\n") || !strings.HasSuffix(r.Output, "the end\uFFFD\n") || len(r.Output) > MaxTaskOutput+3 {
		t.Fatalf("task_wait: done %v, %d bytes, cut %v, %v", r.Done, len(r.Output), r.Truncated, err)
	}
	if r, err := c.TaskEnd(ctx, id, 0); err != nil || !r.Done || !strings.HasSuffix(r.Output, "the end\uFFFD\n") {
		t.Fatalf("task_end: %+v %v", r, err)
	}
	if l, _ := c.TaskList(ctx); len(l) != 0 {
		t.Fatalf("the container is still there: %+v", l)
	}
	if _, err := c.TaskEnd(ctx, id, 0); !IsCode(err, agent.CodeNotFound) {
		t.Fatalf("ending it twice: %v", err)
	}
}

// A command that is stopped (its time is up) still says what it had printed.
func TestTaskEndReturnsTheOutputOfAStoppedTask(t *testing.T) {
	r0 := newRig(t)
	ctx := context.Background()
	id, err := r0.cl.TaskStart(ctx, TaskStartArgs{Name: "sd-shop-web-t9", Spec: taskSpec(), ImageID: imgID})
	if err != nil {
		t.Fatal(err)
	}
	r0.fd.mu.Lock()
	r0.fd.taskOut = []byte("half way\n")
	r0.fd.mu.Unlock()
	if r, err := r0.cl.TaskEnd(ctx, id, 1); err != nil || r.Done || r.Output != "half way\n" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestTaskStartRefusals(t *testing.T) {
	c := newRig(t).cl
	for name, change := range map[string]func(a *TaskStartArgs){
		"a name of a version": func(a *TaskStartArgs) { a.Name = "sd-shop-web-d3-a1" },
		"another task's name": func(a *TaskStartArgs) { a.Name = "sd-shop-web-t10" },
		"another image":       func(a *TaskStartArgs) { a.Spec.Image = otherImgID },
		"restart always":      func(a *TaskStartArgs) { a.Spec.HostConfig.RestartPolicy.Name = "always" },
		"the host network":    func(a *TaskStartArgs) { a.Spec.HostConfig.NetworkMode = "host" },
		"the instance label":  func(a *TaskStartArgs) { a.Spec.Labels[LabelInstance] = testInstance },
		"a port":              func(a *TaskStartArgs) { a.Spec.ExposedPorts = map[string]struct{}{"80/tcp": {}} },
		"no command":          func(a *TaskStartArgs) { a.Spec.Entrypoint = nil },
		"an address": func(a *TaskStartArgs) {
			a.Spec.NetworkingConfig.EndpointsConfig[testNet] = dockerapi.EndpointConfig{IPAMConfig: dockerapi.EndpointIPAM{IPv4Address: "10.250.7.9"}}
		},
		"another app's volume": func(a *TaskStartArgs) {
			a.Spec.HostConfig.Mounts = []dockerapi.Mount{{Type: "volume", Source: "sd-01234567-s8-data", Target: "/d"}}
		},
	} {
		a := TaskStartArgs{Name: "sd-shop-web-t9", Spec: taskSpec(), ImageID: imgID}
		change(&a)
		_, err := c.TaskStart(context.Background(), a)
		if err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if l, err := c.TaskList(context.Background()); err != nil || len(l) != 0 {
		t.Fatalf("a refused task left something: %v %v", l, err)
	}
}
