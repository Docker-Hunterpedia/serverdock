package policy

import (
	"encoding/json"
	"strings"
	"testing"
)

func restoreTestExp() RestoreTestExpect {
	return RestoreTestExpect{Instance: tInstance, Test: "12", ImageID: tImg, MemoryBytes: 256 << 20, Env: []string{"POSTGRES_PASSWORD=s3cret-value"}, Cmd: []string{"redis-server", "--save", ""}}
}

func restoreTestTree() map[string]any {
	return map[string]any{
		"Image":  tImg,
		"Labels": map[string]any{LabelManaged: "1", LabelInstance: tInstance, LabelRestoreTest: "12"},
		"Env":    []any{"POSTGRES_PASSWORD=s3cret-value"},
		"Cmd":    []any{"redis-server", "--save", ""},
		"HostConfig": map[string]any{
			"RestartPolicy": map[string]any{"Name": "no"},
			"LogConfig":     map[string]any{"Type": "none", "Config": map[string]any{}},
			"NetworkMode":   "none", "PidsLimit": PidsLimit, "Memory": 256 << 20, "MemorySwap": 256 << 20,
			"SecurityOpt": []any{"no-new-privileges:true"}, "CapDrop": []any{"NET_RAW"}, "CpuShares": 128, "OomScoreAdj": 1000,
		},
		"NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{}},
	}
}

func TestRestoreTestBody(t *testing.T) {
	check := func(m map[string]any, exp RestoreTestExpect) error {
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return CheckRestoreTest(b, exp)
	}
	if err := check(restoreTestTree(), restoreTestExp()); err != nil {
		t.Fatalf("a good body was refused: %v", err)
	}
	host := func(k string, v any) func(m map[string]any) {
		return func(m map[string]any) { sub(m, "HostConfig")[k] = v }
	}
	label := func(k string, v any) func(m map[string]any) {
		return func(m map[string]any) { sub(m, "Labels")[k] = v }
	}
	root := func(k string, v any) func(m map[string]any) { return func(m map[string]any) { m[k] = v } }
	without := func(k string, path ...string) func(m map[string]any) {
		return func(m map[string]any) { delete(sub(m, path...), k) }
	}
	for name, c := range map[string]struct {
		change func(m map[string]any)
		want   string
	}{
		"a service label":        {label(LabelService, "7"), "not allowed"},
		"a project label":        {label(LabelProject, "3"), "not allowed"},
		"a deploy label":         {label(LabelDeploy, "1"), "not allowed"},
		"a task label":           {label(LabelTask, "1"), "not allowed"},
		"a label of someone":     {label("com.example", "1"), "not allowed"},
		"more CPU":               {host("CpuShares", 1024), "behind everything else"},
		"spared by the kernel":   {host("OomScoreAdj", -1000), "behind everything else"},
		"no OOM preference":      {without("OomScoreAdj", "HostConfig"), "OomScoreAdj"},
		"another test":           {label(LabelRestoreTest, "13"), "unexpected value"},
		"another install":        {label(LabelInstance, strings.Repeat("f", 32)), "unexpected value"},
		"no test label":          {without(LabelRestoreTest, "Labels"), "missing"},
		"another image":          {root("Image", "postgres:17"), "image id"},
		"another environment":    {root("Env", []any{"POSTGRES_PASSWORD=other-s3cret"}), "Env"},
		"more environment":       {root("Env", []any{"POSTGRES_PASSWORD=s3cret-value", "A=1"}), "Env"},
		"no environment":         {without("Env"), "Env"},
		"another command":        {root("Cmd", []any{"sh"}), "Cmd"},
		"an entrypoint":          {root("Entrypoint", []any{"sh"}), "not allowed"},
		"a user":                 {root("User", "0"), "not allowed"},
		"a volume":               {root("Volumes", map[string]any{"/x": map[string]any{}}), "not allowed"},
		"a port":                 {root("ExposedPorts", map[string]any{"5432/tcp": map[string]any{}}), "not allowed"},
		"the bridge network":     {host("NetworkMode", "bridge"), "must be none"},
		"the host network":       {host("NetworkMode", "host"), "must be none"},
		"another's network":      {host("NetworkMode", "container:abc"), "must be none"},
		"no network mode":        {without("NetworkMode", "HostConfig"), "missing"},
		"a mount":                {host("Mounts", []any{}), "not allowed"},
		"a bind":                 {host("Binds", []any{"/:/x"}), "not allowed"},
		"volumes from another":   {host("VolumesFrom", []any{"db"}), "not allowed"},
		"a published port":       {host("PortBindings", map[string]any{}), "not allowed"},
		"privileged":             {host("Privileged", true), "not allowed"},
		"a capability":           {host("CapAdd", []any{"SYS_ADMIN"}), "not allowed"},
		"a device":               {host("Devices", []any{}), "not allowed"},
		"restart always":         {host("RestartPolicy", map[string]any{"Name": "always"}), "must be no"},
		"a kept log":             {host("LogConfig", map[string]any{"Type": "local", "Config": map[string]any{}}), "must be none"},
		"no memory limit":        {without("Memory", "HostConfig"), "missing"},
		"another memory limit":   {host("Memory", 1<<30), "memory limit"},
		"swap":                   {host("MemorySwap", -1), "memory limit"},
		"another process limit":  {host("PidsLimit", -1), "PidsLimit"},
		"no no-new-privileges":   {host("SecurityOpt", []any{}), "SecurityOpt"},
		"raw sockets":            {without("CapDrop", "HostConfig"), "CapDrop"},
		"another drop":           {host("CapDrop", []any{"ALL"}), "CapDrop"},
		"seccomp off":            {host("SecurityOpt", []any{"no-new-privileges:true", "seccomp=unconfined"}), "SecurityOpt"},
		"an endpoint":            {func(m map[string]any) { sub(m, "NetworkingConfig", "EndpointsConfig")[tNet] = map[string]any{} }, "joins no network"},
		"another key of network": {func(m map[string]any) { sub(m, "NetworkingConfig")["X"] = 1 }, "not allowed"},
	} {
		m := restoreTestTree()
		c.change(m)
		err := check(m, restoreTestExp())
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the error quotes a value", name)
		}
	}
	for name, change := range map[string]func(e *RestoreTestExpect){
		"no instance": func(e *RestoreTestExpect) { e.Instance = "" },
		"no test":     func(e *RestoreTestExpect) { e.Test = "" },
		"no image":    func(e *RestoreTestExpect) { e.ImageID = "" },
		"no memory":   func(e *RestoreTestExpect) { e.MemoryBytes = 0 },
	} {
		e := restoreTestExp()
		change(&e)
		if err := check(restoreTestTree(), e); err == nil || !strings.Contains(err.Error(), "incomplete") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The other checks refuse a test's body, and this one refuses theirs.
	b, _ := json.Marshal(restoreTestTree())
	if CheckTaskAgent(b, taskExp()) == nil {
		t.Error("the task check takes a restore test")
	}
	b, _ = json.Marshal(taskTree(t))
	if CheckRestoreTest(b, restoreTestExp()) == nil {
		t.Error("the restore test check takes a task")
	}
}
