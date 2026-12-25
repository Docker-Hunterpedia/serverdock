package agentops

import (
	"context"
	"encoding/json"
	"testing"
)

// M5: a running container outside the request with the same Compose project and service is
// said, and so are the ids of those that read the data and those that have the Docker socket.
func TestAdoptReadSaysWhoCouldGetInTheWay(t *testing.T) {
	d := newAdoptDocker()
	labels := map[string]any{"com.docker.compose.project": "shop", "com.docker.compose.service": "web"}
	old := d.container(t, 'a', "shop-web-1", []any{volumeMount("data", "/data")}, nil)
	again := d.container(t, 'b', "shop-web-2", []any{}, nil)
	stopped := d.container(t, 'c', "shop-web-3", []any{}, nil)
	for _, c := range []map[string]any{old, again, stopped} {
		sub(c, "Config")["Labels"] = labels
	}
	sub(stopped, "State")["Status"] = "exited"
	d.container(t, 'e', "watchtower", []any{bindMount("/var/run/docker.sock", "/var/run/docker.sock")}, nil)
	above := bindMount("/var/lib/docker/volumes", "/volumes")
	above["RW"] = false
	d.container(t, 'f', "backup", []any{above}, nil)
	d.volumes["data"] = map[string]any{"Driver": "local"}
	got := read(t, d, 'a')[0]
	if len(got.Newcomers) != 1 || got.Newcomers[0] != (AdoptOther{ID: adoptID('b'), Name: "shop-web-2"}) {
		t.Errorf("newcomers: %+v", got.Newcomers)
	}
	m := mountAt(t, got, "/data")
	if len(m.ReadBy) != 1 || len(m.Others) != 1 || m.Others[0] != adoptID('f') || m.OthersMore {
		t.Errorf("readers: %+v", m)
	}
}

// D3-14: a container with the Docker socket can restart or replace the old ones.
func TestAdoptReadNamesWhoHasTheDockerSocket(t *testing.T) {
	d := newAdoptDocker()
	d.container(t, 'a', "web", []any{}, nil)
	d.container(t, 'e', "watchtower", []any{bindMount("/var/run/docker.sock", "/var/run/docker.sock")}, nil)
	d.container(t, 'f', "quiet", []any{}, nil)
	for _, c := range d.containers {
		c["Created"] = "2026-12-25T04:00:00.5Z"
	}
	a := &adopter{AdoptDeps{Docker: d.serve(t), Folder: func(p string) (string, error) { return p, nil }}}
	raw, _ := json.Marshal(AdoptReadArgs{Containers: []AdoptRef{{ID: adoptID('a'), Created: 1798171200}}})
	out, err := a.read(context.Background(), raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.(AdoptReadResult).SocketBy; len(got) != 1 || got[0] != "watchtower" {
		t.Errorf("socket: %v", got)
	}
}
