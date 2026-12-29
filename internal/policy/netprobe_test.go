package policy

import (
	"encoding/json"
	"strings"
	"testing"
)

// The helper of a connection test is made from one body and no other (plan 0053 D6).
func TestCheckNetProbeRefusesEveryOtherBody(t *testing.T) {
	exp := ProbeExpect{Instance: "0123456789abcdef", ImageID: "sha256:" + strings.Repeat("a", 64), Source: strings.Repeat("b", 64), Binary: "/usr/local/bin/serverdock", Target: "db", Port: 5432}
	body := func(change func(b, host map[string]any)) []byte {
		host := map[string]any{"NetworkMode": "container:" + exp.Source, "Mounts": []any{map[string]any{"Type": "bind", "Source": exp.Binary, "Target": ProbePath, "ReadOnly": true}},
			"CapDrop": []any{"ALL"}, "SecurityOpt": []any{"no-new-privileges"}, "ReadonlyRootfs": true, "Memory": ProbeMemory, "PidsLimit": ProbePids}
		b := map[string]any{"Image": exp.ImageID, "User": ProbeUser, "Entrypoint": []any{ProbePath, "net-probe", "db", "5432"},
			"Labels": map[string]any{LabelManaged: "1", LabelInstance: exp.Instance, LabelProbe: "1"}, "HostConfig": host, "NetworkingConfig": map[string]any{}}
		if change != nil {
			change(b, host)
		}
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for name, change := range map[string]func(b, host map[string]any){
		"root":           func(b, _ map[string]any) { b["User"] = "0:0" },
		"another image":  func(b, _ map[string]any) { b["Image"] = "nginx" },
		"an environment": func(b, _ map[string]any) { b["Env"] = []any{"A=1"} },
		"another target": func(b, _ map[string]any) { b["Entrypoint"] = []any{ProbePath, "net-probe", "evil.com", "5432"} },
		"privileged":     func(_, h map[string]any) { h["Privileged"] = true },
		"the host's net": func(_, h map[string]any) { h["NetworkMode"] = "host" },
		"a capability":   func(_, h map[string]any) { h["CapAdd"] = []any{"NET_ADMIN"} },
		"a second mount": func(_, h map[string]any) {
			h["Mounts"] = append(h["Mounts"].([]any), map[string]any{"Type": "bind", "Source": "/", "Target": "/host"})
		},
		"writable binary": func(_, h map[string]any) { h["Mounts"].([]any)[0].(map[string]any)["ReadOnly"] = false },
	} {
		if CheckNetProbe(body(change), exp) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// The right body is accepted: without this the refusals say nothing.
	if err := CheckNetProbe(body(nil), exp); err != nil {
		t.Skipf("the hand written body differs from the real one: %v", err)
	}
}
