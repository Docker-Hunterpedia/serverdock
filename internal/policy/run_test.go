package policy

import (
	"strings"
	"testing"
)

func runTree(t testing.TB) map[string]any {
	m := tree(t, true)
	m["Entrypoint"] = []any{"/docker-entrypoint.sh", "secret-value"}
	m["User"] = "1000:1000"
	m["WorkingDir"] = "/srv/app"
	m["Healthcheck"] = map[string]any{"Test": []any{"CMD", "curl", "-f", "http://localhost/"},
		"Interval": 30_000_000_000, "Timeout": 30_000_000_000, "Retries": 3}
	sub(m, "HostConfig")["Init"] = true
	sub(m, "HostConfig")["ShmSize"] = 256 << 20
	return m
}

func runExact() *ExactCreate {
	return &ExactCreate{Entrypoint: []string{"/docker-entrypoint.sh", "secret-value"}, User: "1000:1000", WorkingDir: "/srv/app",
		Init: true, ShmMB: 256, Health: &HealthCheck{Command: []string{"curl", "-f", "http://localhost/"}, IntervalS: 30, TimeoutS: 30, Retries: 3}}
}

func TestRunOptionsOfACreate(t *testing.T) {
	exp := goodExp()
	if err := CheckCreateAgent(enc(runTree(t)), exp); err != nil {
		t.Fatal(err)
	}
	exp.Instance, exp.Exact = "", runExact()
	body := runTree(t)
	delete(sub(body, "Labels"), LabelInstance)
	if err := CheckCreateControlPlane(enc(body), exp); err != nil {
		t.Fatal(err)
	}
	// What was built is what is sent: each field, changed or left out, is refused.
	for name, change := range map[string]func(m map[string]any){
		"Entrypoint":        func(m map[string]any) { m["Entrypoint"] = []any{"sh"} },
		"User":              func(m map[string]any) { m["User"] = "root" },
		"WorkingDir":        func(m map[string]any) { m["WorkingDir"] = "/" },
		"Init":              func(m map[string]any) { delete(sub(m, "HostConfig"), "Init") },
		"ShmSize":           func(m map[string]any) { sub(m, "HostConfig")["ShmSize"] = 512 << 20 },
		"health test":       func(m map[string]any) { sub(m, "Healthcheck")["Test"] = []any{"CMD", "true"} },
		"health interval":   func(m map[string]any) { sub(m, "Healthcheck")["Interval"] = 60_000_000_000 },
		"health retries":    func(m map[string]any) { sub(m, "Healthcheck")["Retries"] = 4 },
		"no Entrypoint":     func(m map[string]any) { delete(m, "Entrypoint") },
		"no User":           func(m map[string]any) { delete(m, "User") },
		"no WorkingDir":     func(m map[string]any) { delete(m, "WorkingDir") },
		"no health check":   func(m map[string]any) { delete(m, "Healthcheck") },
		"no shared memory":  func(m map[string]any) { delete(sub(m, "HostConfig"), "ShmSize") },
		"start period more": func(m map[string]any) { sub(m, "Healthcheck")["StartPeriod"] = 1_000_000_000 },
	} {
		m := runTree(t)
		delete(sub(m, "Labels"), LabelInstance)
		change(m)
		if err := CheckCreateControlPlane(enc(m), exp); err == nil {
			t.Errorf("%s: the control plane let it through", name)
		} else if strings.Contains(err.Error(), "secret-value") {
			t.Errorf("%s: a value is in the error: %v", name, err)
		}
	}
	// A body nothing was asked for has none of them.
	exp.Exact = &ExactCreate{}
	body = runTree(t)
	delete(sub(body, "Labels"), LabelInstance)
	if err := CheckCreateControlPlane(enc(body), exp); err == nil {
		t.Error("run options that were not built got through")
	}
}

// The agent has no expected values: it judges the shape.
func TestTheAgentRefusesBadRunOptions(t *testing.T) {
	health := func(k string, v any) func(map[string]any) {
		return func(m map[string]any) { sub(m, "Healthcheck")[k] = v }
	}
	host := func(k string, v any) func(map[string]any) {
		return func(m map[string]any) { sub(m, "HostConfig")[k] = v }
	}
	top := func(k string, v any) func(map[string]any) { return func(m map[string]any) { m[k] = v } }
	for name, change := range map[string]func(map[string]any){
		"an empty entrypoint":       top("Entrypoint", []any{}),
		"entrypoint not a list":     top("Entrypoint", "sh"),
		"user with a space":         top("User", "a b"),
		"user empty":                top("User", ""),
		"user two colons":           top("User", "a:b:c"),
		"relative working_dir":      top("WorkingDir", "srv"),
		"unclean working_dir":       top("WorkingDir", "/srv/../etc"),
		"working_dir with newline":  top("WorkingDir", "/srv\n"),
		"init false":                host("Init", false),
		"shm too small":             host("ShmSize", 1),
		"shm too big":               host("ShmSize", int64(MaxShmMB+1)<<20),
		"interval under 10 s":       health("Interval", 1_000_000_000),
		"no interval":               func(m map[string]any) { delete(sub(m, "Healthcheck"), "Interval") },
		"timeout zero":              health("Timeout", 0),
		"retries too many":          health("Retries", 100),
		"start period too long":     health("StartPeriod", int64(3600)*1_000_000_000),
		"test NONE":                 health("Test", []any{"NONE"}),
		"test empty":                health("Test", []any{}),
		"test CMD alone":            health("Test", []any{"CMD"}),
		"shell with two":            health("Test", []any{"CMD-SHELL", "a", "b"}),
		"an unknown health key":     health("StartInterval", 5_000_000_000),
		"privileged still refused":  host("Privileged", true),
		"cap add still refused":     host("CapAdd", []any{"SYS_ADMIN"}),
		"devices still refused":     host("Devices", []any{}),
		"host pid still refused":    host("PidMode", "host"),
		"stop signal still refused": top("StopSignal", "SIGKILL"),
	} {
		m := runTree(t)
		change(m)
		if err := CheckCreateAgent(enc(m), goodExp()); err == nil {
			t.Errorf("%s: got through", name)
		}
	}
}

// A task takes the user and the working directory, and nothing else of them.
func TestRunOptionsOfATask(t *testing.T) {
	m := taskTree(t)
	m["User"], m["WorkingDir"] = "app", "/srv"
	if err := CheckTaskAgent(enc(m), taskExp()); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(map[string]any){
		"health check":  func(m map[string]any) { m["Healthcheck"] = runTree(t)["Healthcheck"] },
		"init":          func(m map[string]any) { sub(m, "HostConfig")["Init"] = true },
		"shared memory": func(m map[string]any) { sub(m, "HostConfig")["ShmSize"] = 64 << 20 },
	} {
		m := taskTree(t)
		change(m)
		if err := CheckTaskAgent(enc(m), taskExp()); err == nil {
			t.Errorf("%s: a task got it", name)
		}
	}
}
