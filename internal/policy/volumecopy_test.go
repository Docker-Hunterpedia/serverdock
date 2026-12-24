package policy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCheckVolumeHelper(t *testing.T) {
	img := "sha256:" + strings.Repeat("a", 64)
	exp := VolumeHelperExpect{Instance: tInstance, ImageID: img, Volume: "sd-v", Target: "/sd-volume-1", Held: "none", ReadOnly: true}
	body := func(mutate func(root, host, mount map[string]any)) []byte {
		mount := map[string]any{"Type": "volume", "Source": "sd-v", "Target": "/sd-volume-1", "ReadOnly": true, "VolumeOptions": map[string]any{"NoCopy": true}}
		host := map[string]any{"RestartPolicy": map[string]any{"Name": "no"}, "LogConfig": map[string]any{"Type": "none", "Config": map[string]any{}},
			"NetworkMode": "none", "PidsLimit": PidsLimit, "Mounts": []any{mount}, "SecurityOpt": []any{noNewPrivileges}}
		root := map[string]any{"Image": img, "Cmd": []any{VolumeHelperCmd}, "HostConfig": host,
			"Labels":           map[string]any{LabelManaged: "1", LabelInstance: tInstance, LabelVolumeCopy: "none"},
			"NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{}}}
		if mutate != nil {
			mutate(root, host, mount)
		}
		b, err := json.Marshal(root)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if err := CheckVolumeHelper(body(nil), exp); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(root, host, mount map[string]any){
		"another image":   func(r, _, _ map[string]any) { r["Image"] = "alpine" },
		"env":             func(r, _, _ map[string]any) { r["Env"] = []any{"A=1"} },
		"entrypoint":      func(r, _, _ map[string]any) { r["Entrypoint"] = []any{"sh"} },
		"command":         func(r, _, _ map[string]any) { r["Cmd"] = []any{"sh"} },
		"network":         func(_, h, _ map[string]any) { h["NetworkMode"] = "bridge" },
		"restart":         func(_, h, _ map[string]any) { h["RestartPolicy"] = map[string]any{"Name": "always"} },
		"privileged":      func(_, h, _ map[string]any) { h["Privileged"] = true },
		"binds":           func(_, h, _ map[string]any) { h["Binds"] = []any{"/:/host"} },
		"two mounts":      func(_, h, m map[string]any) { h["Mounts"] = []any{m, m} },
		"a bind":          func(_, _, m map[string]any) { m["Type"] = "bind" },
		"another volume":  func(_, _, m map[string]any) { m["Source"] = "other" },
		"writable":        func(_, _, m map[string]any) { delete(m, "ReadOnly") },
		"copies the data": func(_, _, m map[string]any) { delete(m, "VolumeOptions") },
		"another label":   func(r, _, _ map[string]any) { r["Labels"].(map[string]any)["x"] = "1" },
		"another held":    func(r, _, _ map[string]any) { r["Labels"].(map[string]any)[LabelVolumeCopy] = "abc" },
	} {
		if CheckVolumeHelper(body(mutate), exp) == nil {
			t.Error(name, "passed")
		}
	}
}
