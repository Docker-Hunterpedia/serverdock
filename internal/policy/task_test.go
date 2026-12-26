package policy

import (
	"encoding/json"
	"strings"
	"testing"
)

func taskExp() CreateExpect {
	return CreateExpect{Instance: tInstance, Network: tNet, ImageID: tImg, Subnet: tSubnet, Project: "3", Service: "7", Deploy: "12", Task: "44"}
}

func taskTree(t testing.TB) map[string]any {
	m := tree(t, true)
	delete(m, "ExposedPorts")
	l := sub(m, "Labels")
	delete(l, LabelAttempt)
	l[LabelTask] = "44"
	sub(m, "HostConfig", "RestartPolicy")["Name"] = "no"
	sub(m, "NetworkingConfig", "EndpointsConfig")[tNet] = map[string]any{}
	m["Entrypoint"] = []any{"/bin/sh", "-c", "echo $(date)"}
	return m
}

func TestTaskBody(t *testing.T) {
	check := func(m map[string]any, exp CreateExpect) error {
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return CheckTaskAgent(b, exp)
	}
	if err := check(taskTree(t), taskExp()); err != nil {
		t.Fatalf("a good task body was refused: %v", err)
	}
	for name, c := range map[string]struct {
		change func(m map[string]any)
		want   string
	}{
		"restart policy":   {func(m map[string]any) { sub(m, "HostConfig", "RestartPolicy")["Name"] = "always" }, "must be no"},
		"attempt label":    {func(m map[string]any) { sub(m, "Labels")[LabelAttempt] = "1" }, "is not allowed"},
		"no task label":    {func(m map[string]any) { delete(sub(m, "Labels"), LabelTask) }, "missing"},
		"another task":     {func(m map[string]any) { sub(m, "Labels")[LabelTask] = "45" }, "unexpected value"},
		"another install":  {func(m map[string]any) { sub(m, "Labels")[LabelInstance] = strings.Repeat("f", 32) }, "not this install"},
		"no command":       {func(m map[string]any) { delete(m, "Entrypoint") }, "Entrypoint"},
		"a Cmd":            {func(m map[string]any) { m["Cmd"] = []any{"x"} }, "not allowed"},
		"a port":           {func(m map[string]any) { m["ExposedPorts"] = map[string]any{"80/tcp": map[string]any{}} }, "not allowed"},
		"a bad user":       {func(m map[string]any) { m["User"] = "a b" }, "not allowed"},
		"privileged":       {func(m map[string]any) { sub(m, "HostConfig")["Privileged"] = true }, "not allowed"},
		"a published port": {func(m map[string]any) { sub(m, "HostConfig")["PortBindings"] = map[string]any{} }, "not allowed"},
		"the host network": {func(m map[string]any) { sub(m, "HostConfig")["NetworkMode"] = "host" }, "app network"},
		"a static address": {func(m map[string]any) {
			sub(m, "NetworkingConfig", "EndpointsConfig", tNet)["IPAMConfig"] = map[string]any{"IPv4Address": tIP}
		}, "not allowed"},
		"an alias": {func(m map[string]any) { sub(m, "NetworkingConfig", "EndpointsConfig", tNet)["Aliases"] = []any{"db"} }, "not allowed"},
		"a project alias": {func(m map[string]any) {
			sub(m, "NetworkingConfig", "EndpointsConfig")[ProjectNetworkName(tInstance, 3)] = map[string]any{"Aliases": []any{"db"}}
		}, "not allowed"},
		"another project": {func(m map[string]any) {
			sub(m, "NetworkingConfig", "EndpointsConfig")[ProjectNetworkName(tInstance, 4)] = map[string]any{}
		}, "container's project"},
		"someone's volume": {func(m map[string]any) {
			sub(m, "HostConfig")["Mounts"] = []any{map[string]any{"Type": "volume", "Source": VolumeDockerName(tInstance, 8, "data"), "Target": "/data"}}
		}, "volume"},
		"a control character": {func(m map[string]any) { m["Entrypoint"] = []any{"a\nb"} }, "control character"},
	} {
		m := taskTree(t)
		c.change(m)
		if err := check(m, taskExp()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error with %q", name, err, c.want)
		}
	}
	// A task body is never a deploy body, and the other way round.
	b, _ := json.Marshal(taskTree(t))
	if CheckCreateAgent(b, goodExp()) == nil {
		t.Error("a task body passed as a deploy container")
	}
	b, _ = json.Marshal(tree(t, true))
	if CheckTaskAgent(b, taskExp()) == nil {
		t.Error("a deploy body passed as a task")
	}
	// An address in the expectations is a caller's mistake, never ignored.
	exp := taskExp()
	exp.IP = tIP
	if check(taskTree(t), exp) == nil {
		t.Error("a task with an address was accepted")
	}
	exp = taskExp()
	exp.Exact = &ExactCreate{Entrypoint: []string{"/bin/true"}}
	if check(taskTree(t), exp) == nil {
		t.Error("another command than the control plane built was accepted")
	}
}
