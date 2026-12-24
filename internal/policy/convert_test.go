package policy

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestCheckConvert(t *testing.T) {
	image := "sha256:" + strings.Repeat("a", 64)
	exp := ConvertExpect{Instance: strings.Repeat("b", 32), Deploy: "3", Service: "7", ImageID: image, Volume: "sd-bbbbbbbb-s7-data", Target: "/data",
		MemoryBytes: 512 * mib, Env: []string{"A=1"}, Cmd: []string{"redis-server"}}
	body := func() map[string]any {
		mem := json.Number("536870912")
		return map[string]any{"Image": image, "Env": []any{"A=1"}, "Cmd": []any{"redis-server"},
			"Labels":           map[string]any{LabelManaged: "1", LabelInstance: exp.Instance, LabelConvert: "3", LabelConvertService: "7"},
			"NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{}},
			"HostConfig": map[string]any{"RestartPolicy": map[string]any{"Name": "no"}, "LogConfig": map[string]any{"Type": "none", "Config": map[string]any{}},
				"NetworkMode": "none", "PidsLimit": json.Number(strconv.Itoa(PidsLimit)), "Memory": mem, "MemorySwap": mem, "SecurityOpt": []any{noNewPrivileges}, "CapDrop": []any{NetRaw},
				"Mounts": []any{map[string]any{"Type": "volume", "Source": exp.Volume, "Target": "/data"}}}}
	}
	check := func(m map[string]any, e ConvertExpect) error {
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return CheckConvert(b, e)
	}
	if err := check(body(), exp); err != nil {
		t.Fatal(err)
	}
	host := func(k string, v any) func(map[string]any) {
		return func(m map[string]any) { m["HostConfig"].(map[string]any)[k] = v }
	}
	mount := func(k string, v any) func(map[string]any) {
		return func(m map[string]any) { m["HostConfig"].(map[string]any)["Mounts"].([]any)[0].(map[string]any)[k] = v }
	}
	for name, change := range map[string]func(map[string]any){
		"image":           func(m map[string]any) { m["Image"] = "redis:8" },
		"another env":     func(m map[string]any) { m["Env"] = []any{"A=1", "POSTGRES_HOST_AUTH_METHOD=trust"} },
		"another command": func(m map[string]any) { m["Cmd"] = []any{"sh"} },
		"entrypoint":      func(m map[string]any) { m["Entrypoint"] = []any{"sh"} },
		"service label":   func(m map[string]any) { m["Labels"].(map[string]any)["serverdock.service"] = "7" },
		"other deploy":    func(m map[string]any) { m["Labels"].(map[string]any)[LabelConvert] = "4" },
		"network":         host("NetworkMode", "bridge"),
		"endpoint": func(m map[string]any) {
			m["NetworkingConfig"] = map[string]any{"EndpointsConfig": map[string]any{"x": map[string]any{}}}
		},
		"restart":     host("RestartPolicy", map[string]any{"Name": "always"}),
		"logs":        host("LogConfig", map[string]any{"Type": "json-file", "Config": map[string]any{}}),
		"privileged":  host("Privileged", true),
		"ports":       host("PortBindings", map[string]any{}),
		"no limit":    host("Memory", json.Number("0")),
		"security":    host("SecurityOpt", []any{"seccomp=unconfined"}),
		"raw sockets": host("CapDrop", []any{}),
		"two mounts": host("Mounts", []any{map[string]any{"Type": "volume", "Source": exp.Volume, "Target": "/data"},
			map[string]any{"Type": "volume", "Source": "x", "Target": "/x"}}),
		"bind":         mount("Type", "bind"),
		"other volume": mount("Source", "sd-bbbbbbbb-s8-data"),
		"other target": mount("Target", "/x"),
		"mount option": mount("VolumeOptions", map[string]any{}),
	} {
		m := body()
		change(m)
		if check(m, exp) == nil {
			t.Error(name, "passed")
		}
	}
	// Without a limit of the database, none may be set.
	free := exp
	free.MemoryBytes = 0
	if check(body(), free) == nil {
		t.Error("a limit that was not asked for passed")
	}
	m := body()
	delete(m["HostConfig"].(map[string]any), "Memory")
	delete(m["HostConfig"].(map[string]any), "MemorySwap")
	if err := check(m, free); err != nil {
		t.Error(err)
	}
}
