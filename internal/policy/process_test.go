package policy

import "testing"

// Plan 0043: only a container that carries the process mark joins its project network
// without an alias. Every other deploy container keeps exactly one, and a task none.
func TestOnlyAnExtraProcessHasNoNameOnTheProjectNetwork(t *testing.T) {
	endpoint := func(m map[string]any) map[string]any { return sub(m, "NetworkingConfig", "EndpointsConfig") }
	aliased := func(name string) func(map[string]any) {
		return func(m map[string]any) { endpoint(m)[tPNet] = map[string]any{"Aliases": []any{name}} }
	}
	bare := func(m map[string]any) { endpoint(m)[tPNet] = map[string]any{} }
	mark := func(key string, v any, then func(map[string]any)) func(map[string]any) {
		return func(m map[string]any) { sub(m, "Labels")[key] = v; then(m) }
	}
	for name, c := range map[string]struct {
		change func(map[string]any)
		ok     bool
	}{
		"web":                         {aliased("web"), true},
		"web without an alias":        {bare, false},
		"web with an empty list":      {func(m map[string]any) { endpoint(m)[tPNet] = map[string]any{"Aliases": []any{}} }, false},
		"worker":                      {mark(LabelProcess, "worker", bare), true},
		"worker with an alias":        {mark(LabelProcess, "worker", aliased("web")), false},
		"worker without its mark":     {bare, false},
		"a database":                  {aliased("main-db"), true},
		"a database without an alias": {bare, false},
		"a pooler":                    {aliased("main-db-pooler"), true},
		"a pooler without an alias":   {bare, false},
		"a foreign label":             {mark("io.serverdock.processx", "worker", bare), false},
		"a foreign serverdock label":  {mark("serverdock.process", "worker", bare), false},
		"a foreign label beside it":   {mark("com.example.x", "1", mark(LabelProcess, "worker", bare)), false},
		"the mark says web":           {mark(LabelProcess, "web", bare), false},
		"an empty mark":               {mark(LabelProcess, "", bare), false},
		"a mark that is no name":      {mark(LabelProcess, "Worker 1", bare), false},
		"a mark that is no string":    {mark(LabelProcess, 1, bare), false},
		"another project's network": {mark(LabelProcess, "worker", func(m map[string]any) {
			endpoint(m)[ProjectNetworkName(tInstance, 4)] = map[string]any{}
			delete(endpoint(m), tPNet)
		}), false},
	} {
		m := m3bTree(t, true)
		c.change(m)
		if err := CheckCreateAgent(enc(m), goodExp()); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A task takes no mark: it already has no name.
	task := taskTree(t)
	sub(task, "Labels")[LabelProcess] = "worker"
	if err := CheckTaskAgent(enc(task), taskExp()); err == nil {
		t.Error("a task with the process mark was accepted")
	}
	// The control plane takes exactly the mark it built.
	for name, c := range map[string]struct {
		built, sent string
		ok          bool
	}{
		"the built one": {"worker", "worker", true},
		"another":       {"worker", "mailer", false},
		"left out":      {"worker", "", false},
		"added":         {"", "worker", false},
	} {
		exp := goodExp()
		exp.Exact = m3bExact()
		exp.Exact.Process = c.built
		m := m3bTree(t, false)
		if c.built != "" {
			exp.Exact.Alias = ""
		}
		if c.sent != "" {
			sub(m, "Labels")[LabelProcess] = c.sent
			bare(m)
		} else if c.built != "" {
			bare(m)
		}
		if err := CheckCreateControlPlane(enc(m), exp); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
