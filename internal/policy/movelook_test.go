package policy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCheckMoveLookHelper(t *testing.T) {
	exp := MoveLookExpect{Instance: strings.Repeat("a", 32), ImageID: "sha256:" + strings.Repeat("b", 64), Source: DokployProxyDir, Target: "/sd-look-1"}
	body := func(change func(root, hc, mount map[string]any)) []byte {
		mount := map[string]any{"Type": "bind", "Source": exp.Source, "Target": exp.Target, "ReadOnly": true}
		hc := map[string]any{"RestartPolicy": map[string]any{"Name": "no"}, "LogConfig": map[string]any{"Type": "none", "Config": map[string]any{}},
			"NetworkMode": "none", "PidsLimit": PidsLimit, "Mounts": []any{mount}, "SecurityOpt": []any{noNewPrivileges}, "CapDrop": []any{"ALL"}}
		root := map[string]any{"Image": exp.ImageID, "Cmd": []any{VolumeHelperCmd},
			"Labels":     map[string]any{LabelManaged: "1", LabelInstance: exp.Instance, LabelMoveLook: "1"},
			"HostConfig": hc, "NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{}}}
		if change != nil {
			change(root, hc, mount)
		}
		b, _ := json.Marshal(root)
		return b
	}
	if err := CheckMoveLookHelper(body(nil), exp); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(root, hc, mount map[string]any){
		"writable":            func(_, _, m map[string]any) { m["ReadOnly"] = false },
		"another folder":      func(_, _, m map[string]any) { m["Source"] = "/etc" },
		"Binds":               func(_, hc, _ map[string]any) { hc["Binds"] = []any{"/x:/y"} },
		"a second mount":      func(_, hc, m map[string]any) { hc["Mounts"] = []any{m, m} },
		"a network":           func(_, hc, _ map[string]any) { hc["NetworkMode"] = "bridge" },
		"privileged":          func(_, hc, _ map[string]any) { hc["Privileged"] = true },
		"capabilities":        func(_, hc, _ map[string]any) { delete(hc, "CapDrop") },
		"another command":     func(root, _, _ map[string]any) { root["Cmd"] = []any{"/bin/sh"} },
		"an entrypoint":       func(root, _, _ map[string]any) { root["Entrypoint"] = []any{"/bin/sh"} },
		"another label":       func(root, _, _ map[string]any) { root["Labels"].(map[string]any)["x"] = "1" },
		"propagation options": func(_, _, m map[string]any) { m["BindOptions"] = map[string]any{"Propagation": "shared"} },
	} {
		if err := CheckMoveLookHelper(body(change), exp); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	for _, src := range []string{"", "/", "/etc/dokploy"} {
		bad := exp
		bad.Source = src
		if err := CheckMoveLookHelper(body(nil), bad); err == nil {
			t.Errorf("source %q: taken", src)
		}
	}
}
