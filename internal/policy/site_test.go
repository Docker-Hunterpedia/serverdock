package policy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCheckSiteHelper(t *testing.T) {
	exp := SiteHelperExpect{Instance: strings.Repeat("a", 32), Service: "7", ImageID: "sha256:" + strings.Repeat("b", 64)}
	good := func() map[string]any {
		return map[string]any{
			"Image": exp.ImageID, "Cmd": []any{SiteHelperCmd},
			"Labels": map[string]any{LabelManaged: "1", LabelInstance: exp.Instance, LabelSite: "7"},
			"HostConfig": map[string]any{
				"RestartPolicy": map[string]any{"Name": "no"}, "LogConfig": map[string]any{"Type": "none", "Config": map[string]any{}},
				"NetworkMode": "none", "PidsLimit": PidsLimit, "SecurityOpt": []any{noNewPrivileges}, "CapDrop": []any{NetRaw},
			},
			"NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{}},
		}
	}
	check := func(b map[string]any) error {
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		return CheckSiteHelper(raw, exp)
	}
	if err := check(good()); err != nil {
		t.Fatal(err)
	}
	part := func(b map[string]any, k string) map[string]any { return b[k].(map[string]any) }
	for name, edit := range map[string]func(b map[string]any){
		"another image":   func(b map[string]any) { b["Image"] = "sha256:" + strings.Repeat("c", 64) },
		"another command": func(b map[string]any) { b["Cmd"] = []any{"sh"} },
		"no command":      func(b map[string]any) { delete(b, "Cmd") },
		"an entrypoint":   func(b map[string]any) { b["Entrypoint"] = []any{"sh"} },
		"an environment":  func(b map[string]any) { b["Env"] = []any{"A=1"} },
		"a fourth label":  func(b map[string]any) { part(b, "Labels")[LabelService] = "7" },
		"a missing label": func(b map[string]any) { delete(part(b, "Labels"), LabelSite) },
		"another service": func(b map[string]any) { part(b, "Labels")[LabelSite] = "8" },
		"a mount":         func(b map[string]any) { part(b, "HostConfig")["Mounts"] = []any{} },
		"a bind":          func(b map[string]any) { part(b, "HostConfig")["Binds"] = []any{"/:/host"} },
		"privileged":      func(b map[string]any) { part(b, "HostConfig")["Privileged"] = true },
		"a network":       func(b map[string]any) { part(b, "HostConfig")["NetworkMode"] = "bridge" },
		"a restart":       func(b map[string]any) { part(b, "HostConfig")["RestartPolicy"] = map[string]any{"Name": "always"} },
		"a log": func(b map[string]any) {
			part(b, "HostConfig")["LogConfig"] = map[string]any{"Type": "json-file", "Config": map[string]any{}}
		},
		"raw sockets":    func(b map[string]any) { part(b, "HostConfig")["CapDrop"] = []any{} },
		"new privileges": func(b map[string]any) { part(b, "HostConfig")["SecurityOpt"] = []any{} },
		"an endpoint": func(b map[string]any) {
			part(b, "NetworkingConfig")["EndpointsConfig"] = map[string]any{"x": map[string]any{}}
		},
	} {
		b := good()
		edit(b)
		if check(b) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if CheckSiteHelper(nil, SiteHelperExpect{}) == nil {
		t.Error("incomplete expectations were accepted")
	}
}
