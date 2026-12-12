package agentops

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

func hexid(n int) string { return fmt.Sprintf("%064x", n) }

func invMux(images string) *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `[{"Id":"%s","Names":["/web"],"Image":"nginx","ImageID":"%s","State":"running","Status":"Up 1 hour","Created":1700000000,
		"Labels":{"com.docker.compose.project":"blog","serverdock.instance":"%s","serverdock.service":"7","token":"SENTINEL"},"Env":["X=SENTINEL"],
		"Mounts":[{"Type":"volume","Name":"data"}],"NetworkSettings":{"Networks":{"bridge":{"NetworkID":"%s"}}}}]`, hexid(1), imgID, testInstance, hexid(2))
	})
	m.HandleFunc("GET /images/json", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, images) })
	m.HandleFunc("GET /volumes", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"Volumes":[{"Name":"data","Driver":"local","CreatedAt":"2026-01-02T03:04:05Z","Options":{"o":"password=SENTINEL"}}]}`)
	})
	m.HandleFunc("GET /networks", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `[{"Id":"%s","Name":"bridge","Driver":"bridge","Scope":"local"}]`, hexid(2))
	})
	return m
}

func TestInventoryThroughTheAgent(t *testing.T) {
	r := newRig(t)
	r.fd.extra = invMux(fmt.Sprintf(`[{"Id":"%s","RepoTags":["nginx:1"],"Size":10,"SharedSize":2,"Created":5}]`, imgID))
	res, err := r.cl.Inventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Containers.Items) != 1 || len(res.Images.Items) != 1 || len(res.Volumes.Items) != 1 || len(res.Networks.Items) != 1 {
		t.Fatalf("%+v", res)
	}
	c := res.Containers.Items[0]
	if c.SD.Labels["serverdock.instance"] != testInstance || c.Compose.Project != "blog" || c.Volumes[0] != "data" {
		t.Fatalf("%+v", c)
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), "SENTINEL") {
		t.Fatalf("a secret reached the control plane: %s", raw)
	}
}

func TestInventoryOneListFailingIsPartialAndAllFailingIsAnError(t *testing.T) {
	r := newRig(t)
	r.fd.extra = invMux(`[{"Id":"broken"`)
	res, err := r.cl.Inventory(t.Context())
	if err != nil || !res.Images.Failed || res.Containers.Failed || len(res.Containers.Items) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	dead := http.NewServeMux()
	for _, p := range []string{"/containers/json", "/images/json", "/volumes", "/networks"} {
		dead.HandleFunc("GET "+p, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"boom"}`, 500) })
	}
	r.fd.extra = dead
	if _, err := r.cl.Inventory(t.Context()); err == nil {
		t.Fatal("every list failed and there was no error")
	}
}

func TestInventoryIsLocalOnlyAndStrict(t *testing.T) {
	s, ok := agent.SpecFor(agent.OpDockerInventory)
	if !ok || s.RemoteOK || s.MaxResult != 4<<20 || s.Timeout.Minutes() != 2 {
		t.Fatalf("%+v", s)
	}
	r := newRig(t)
	if _, err := r.rawCall(agent.OpDockerInventory, map[string]any{"x": 1}); !IsCode(err, agent.CodeInvalid) {
		t.Fatalf("unknown argument: %v", err)
	}
}

func invContainer(id string) dockerapi.InvContainer {
	return dockerapi.InvContainer{ID: id, SizeRw: -1, Ports: []dockerapi.InvPort{}, Volumes: []string{}, Networks: []dockerapi.InvNet{}}
}

func TestInventoryTypedClientRefusesBadReplies(t *testing.T) {
	cases := map[string]func(r *InventoryResult){
		"short container id": func(r *InventoryResult) {
			r.Containers.Items = []dockerapi.InvContainer{invContainer("abc")}
			r.Containers.Total = 1
		},
		"negative size": func(r *InventoryResult) {
			r.Images.Items = []dockerapi.InvImage{{ID: imgID, TagsSHA: hexid(1), Size: -5, SharedSize: -1}}
			r.Images.Total = 1
		},
		"total below shown": func(r *InventoryResult) {
			r.Volumes.Items = []dockerapi.InvVolume{{Name: "a"}}
		},
		"not truncated but total differs": func(r *InventoryResult) {
			r.Volumes.Items = []dockerapi.InvVolume{{Name: "a"}}
			r.Volumes.Total = 5
		},
		"over the cap": func(r *InventoryResult) {
			for i := 0; i < 251; i++ {
				r.Networks.Items = append(r.Networks.Items, dockerapi.InvNetwork{ID: hexid(i + 1)})
			}
			r.Networks.Total = 251
		},
		"bad volume time": func(r *InventoryResult) {
			r.Volumes.Items = []dockerapi.InvVolume{{Name: "a", CreatedAt: "yesterday"}}
			r.Volumes.Total = 1
		},
	}
	for name, mod := range cases {
		var r InventoryResult
		mod(&r)
		if err := checkInventory(&r); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	var r InventoryResult
	c := invContainer(hexid(1))
	c.Name = "a\x1b[31mb‮"
	r.Containers.Items = []dockerapi.InvContainer{c}
	r.Containers.Total = 1
	if err := checkInventory(&r); err != nil || strings.ContainsAny(r.Containers.Items[0].Name, "\x1b‮") {
		t.Fatalf("text not cleaned: %q %v", r.Containers.Items[0].Name, err)
	}
}
