package agentops

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

const oldServiceID = "abcdefghij0123456789klmno"

// swarmTask is a fake Docker with one Swarm service and its running container, with what
// Swarm writes into a container (research 11, D15). All names and values are invented.
func swarmTask(t *testing.T) (*adoptDocker, map[string]any) {
	d := newAdoptDocker()
	m := d.container(t, 'a', "web-1a2b.1.xyz", nil, map[string]any{"dokploy-network": map[string]any{
		"NetworkID": adoptID('e'), "IPAMConfig": map[string]any{"IPv4Address": "10.0.1.5"}, "Aliases": []any{"web-1a2b"},
	}})
	m["Created"] = "2026-12-20T10:00:00.25Z"
	sub(m, "Config")["Labels"] = map[string]any{"com.docker.swarm.service.id": oldServiceID, "com.docker.swarm.service.name": "web-1a2b"}
	sub(m, "Config")["Image"] = "web-1a2b:latest"
	sub(m, "Config")["Env"] = []any{"DATABASE_URL=postgres://u:invented-value-1@db:5432/x", "OLD=enc:v1:invented", "GONE=[redacted]"}
	sub(m, "HostConfig")["Isolation"] = "default"
	sub(m, "HostConfig")["CgroupnsMode"] = "private"
	d.networks[adoptID('e')] = map[string]any{"Id": adoptID('e'), "Name": "dokploy-network", "Driver": "overlay"}
	d.services = map[string]map[string]any{oldServiceID: {
		"ID": oldServiceID, "CreatedAt": "2026-12-01T08:00:00.5Z", "Version": map[string]any{"Index": 42},
		"Spec": map[string]any{"TaskTemplate": map[string]any{"ContainerSpec": map[string]any{"Image": "web-1a2b:latest"}}},
	}}
	return d, m
}

func oldRef() OldRef {
	return OldRef{Kind: "service", ID: oldServiceID, Created: "2026-12-01T08:00:00.5Z", Image: "web-1a2b:latest", Version: 42}
}

func readOld(t *testing.T, d *adoptDocker, refs ...OldRef) []AdoptContainer {
	t.Helper()
	a := &adopter{AdoptDeps{Docker: d.serve(t), Folder: func(p string) (string, error) { return p, nil }, moving: true}}
	raw, _ := json.Marshal(OldValuesArgs{Apps: refs})
	out, err := a.oldValues(context.Background(), raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out.(AdoptReadResult).Containers
}

// A Swarm task passes for a move, and the same container is refused to adoption.
func TestOldValuesAcceptsWhatSwarmWrites(t *testing.T) {
	for _, cgroup := range []string{"1", "2"} {
		d, _ := swarmTask(t)
		d.cgroup = cgroup
		c := readOld(t, d, oldRef())[0]
		if len(c.Refused) != 0 || c.Raw == nil {
			t.Fatalf("cgroup v%s: refused %v", cgroup, c.Refused)
		}
		if len(c.Raw.Env) != 1 || c.Raw.Env[0].Name != "DATABASE_URL" {
			t.Errorf("values of %d variables", len(c.Raw.Env))
		}
		problems := 0
		for _, e := range c.Env {
			if e.Problem == oldNoValue {
				problems++
			}
		}
		if problems != 2 {
			t.Errorf("%d values said to be unreadable", problems)
		}

		adopted := read(t, d, 'a')[0]
		for _, field := range []string{"Labels", "Isolation", "Networks"} {
			if !slices.Contains(refusedFields(adopted), field) {
				t.Errorf("adoption takes a Swarm container's %s: %v", field, adopted.Refused)
			}
		}
	}
}

func TestOldValuesRefusesOtherIsolation(t *testing.T) {
	for _, v := range []string{"hyperv", "process", "Default"} {
		d, m := swarmTask(t)
		sub(m, "HostConfig")["Isolation"] = v
		if c := readOld(t, d, oldRef())[0]; !slices.Contains(refusedFields(c), "Isolation") {
			t.Errorf("%q passed: %v", v, c.Refused)
		}
	}
}

// An app that is not the one the look showed gives no value.
func TestOldValuesRefusesAReplacedApp(t *testing.T) {
	cases := map[string]func(*adoptDocker, *OldRef){
		"changed since, by version": func(d *adoptDocker, _ *OldRef) { d.services[oldServiceID]["Version"] = map[string]any{"Index": 43} },
		"being updated": func(d *adoptDocker, _ *OldRef) {
			d.services[oldServiceID]["UpdateStatus"] = map[string]any{"State": "updating"}
		},
		"old and new containers": func(d *adoptDocker, _ *OldRef) {
			one := d.containers[adoptID('a')]
			two := maps.Clone(one)
			two["Id"], two["Image"] = adoptID('b'), "sha256:"+adoptID('9')
			d.containers[adoptID('b')] = two
		},
		"made again":          func(_ *adoptDocker, r *OldRef) { r.Created = "2026-11-01T08:00:00Z" },
		"another image":       func(_ *adoptDocker, r *OldRef) { r.Image = "web-1a2b:older" },
		"the service is gone": func(d *adoptDocker, _ *OldRef) { d.services = nil },
		"a container made again": func(_ *adoptDocker, r *OldRef) {
			*r = OldRef{Kind: "container", ID: adoptID('a'), Created: "2026-12-19T10:00:00Z", Image: "web-1a2b:latest"}
		},
		"a container of another image": func(_ *adoptDocker, r *OldRef) {
			*r = OldRef{Kind: "container", ID: adoptID('a'), Created: "2026-12-20T10:00:00.25Z", Image: "x"}
		},
		"a container that is gone": func(_ *adoptDocker, r *OldRef) {
			*r = OldRef{Kind: "container", ID: adoptID('b'), Created: "2026-12-20T10:00:00.25Z", Image: "x"}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			d, _ := swarmTask(t)
			r := oldRef()
			change(d, &r)
			c := readOld(t, d, r)[0]
			if c.Raw != nil || !c.Gone || len(c.Refused) != 1 || c.Refused[0].Reason != changedSinceLook {
				t.Fatalf("%+v", c)
			}
		})
	}
	t.Run("the container as it was looked at is read", func(t *testing.T) {
		d, _ := swarmTask(t)
		c := readOld(t, d, OldRef{Kind: "container", ID: adoptID('a'), Created: "2026-12-20T10:00:00.25Z", Image: "web-1a2b:latest"})[0]
		if c.Raw == nil {
			t.Fatalf("%v", c.Refused)
		}
	})
	// A Docker that lists another service's container despite the filter is not believed.
	t.Run("a container of another service", func(t *testing.T) {
		d, m := swarmTask(t)
		sub(m, "Config")["Labels"] = map[string]any{"com.docker.swarm.service.id": "zzzzzzzzzz0123456789klmno"}
		if c := readOld(t, d, oldRef())[0]; c.Raw != nil || !c.Gone {
			t.Fatalf("%+v", c)
		}
	})
	t.Run("no running container", func(t *testing.T) {
		d, m := swarmTask(t)
		sub(m, "State")["Status"] = "exited"
		c := readOld(t, d, oldRef())[0]
		if c.Raw != nil || c.Gone || len(c.Refused) != 1 || c.Refused[0].Reason != oldNotRunning {
			t.Fatalf("%+v", c)
		}
	})
}

func TestOldValuesInputAndReach(t *testing.T) {
	a := &adopter{AdoptDeps{moving: true}}
	ref := oldRef()
	for _, apps := range [][]OldRef{
		nil, {ref, ref},
		{{Kind: "service", ID: "../services", Created: ref.Created, Image: ref.Image}},
		{{Kind: "container", ID: ref.ID, Created: ref.Created, Image: ref.Image}},
		{{Kind: "pod", ID: ref.ID, Created: ref.Created, Image: ref.Image}},
		{{Kind: "service", ID: ref.ID, Image: ref.Image}},
		{{Kind: "service", ID: ref.ID, Created: ref.Created}},
		{{Kind: "service", ID: ref.ID, Created: ref.Created, Image: ref.Image}},
		slices.Repeat([]OldRef{ref}, AdoptMaxRead+1),
	} {
		raw, _ := json.Marshal(OldValuesArgs{Apps: apps})
		if _, err := a.oldValues(context.Background(), raw, nil); err == nil || !strings.Contains(err.Error(), "app") {
			t.Errorf("%d apps: %v", len(apps), err)
		}
	}
	if spec, ok := agent.SpecFor(agent.OpOldValues); !ok || spec.RemoteOK || spec.EnrolledOK {
		t.Fatalf("old_values must stay local: %+v", spec)
	}
}
