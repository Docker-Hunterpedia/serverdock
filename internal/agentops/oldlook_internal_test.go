package agentops

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/movein"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// A stand-in Docker with another panel on it, shaped as research 11 saw Dokploy. All names
// and values are invented; every "planted" word must never leave the look.

type lookDocker struct {
	services   []any
	containers map[string]map[string]any // by full id: the inspect answer
	images     map[string]map[string]any
	folder     []lookFile
	containerd bool
	created    []string // the create bodies
	removed    []string
}

type lookFile struct {
	name, body string
	mode       int64
	kind       byte
}

const lookService, lookDB = "svcweb0000000000000000000", "svcdb00000000000000000000"

func (d *lookDocker) serve(t *testing.T) *adopter {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/_ping" {
			w.Header().Set("API-Version", "1.45")
			return
		}
		_, p, _ = strings.Cut(strings.TrimPrefix(p, "/"), "/")
		p = "/" + p
		parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
		var v any
		switch {
		case p == "/info":
			status := [][]string{}
			if d.containerd {
				status = [][]string{{"driver-type", "io.containerd.snapshotter.v1"}}
			}
			v = map[string]any{"DockerRootDir": "/var/lib/docker", "DriverStatus": status, "Swarm": map[string]any{"LocalNodeState": "active", "Nodes": 1}}
		case p == "/services":
			v = d.services
		case p == "/networks":
			v = []any{map[string]any{"Id": adoptID('e'), "Name": "dokploy-network", "Driver": "overlay"}}
		case p == "/containers/json":
			list := []any{}
			for id, c := range d.containers {
				config, _ := c["Config"].(map[string]any)
				state, _ := c["State"].(map[string]any)
				list = append(list, map[string]any{"Id": id, "Names": []any{c["Name"]}, "Labels": config["Labels"], "State": state["Status"], "Mounts": c["Mounts"], "ImageID": c["Image"]})
			}
			v = list
		case p == "/containers/create":
			b, _ := io.ReadAll(r.Body)
			d.created = append(d.created, string(b))
			w.WriteHeader(http.StatusCreated)
			v = map[string]any{"Id": adoptID('f')}
		case r.Method == http.MethodDelete && parts[0] == "containers":
			d.removed = append(d.removed, parts[1])
			w.WriteHeader(http.StatusNoContent)
			return
		case len(parts) == 3 && parts[0] == "containers" && parts[2] == "archive":
			var req struct {
				HostConfig struct{ Mounts []struct{ Target string } }
			}
			_ = json.Unmarshal([]byte(d.created[len(d.created)-1]), &req)
			base := strings.TrimPrefix(req.HostConfig.Mounts[0].Target, "/")
			w.Header().Set("Content-Type", "application/x-tar")
			w.Write(lookTar(base, d.folder))
			return
		case len(parts) == 3 && parts[0] == "containers":
			if c, ok := d.containers[parts[1]]; ok {
				v = c
			}
		case parts[0] == "images":
			ref := strings.Join(parts[1:len(parts)-1], "/")
			if strings.HasPrefix(ref, volumeHelperRepo) {
				v = map[string]any{"Id": "sha256:" + adoptID('0'), "Config": map[string]any{}}
			} else if i, ok := d.images[ref]; ok {
				v = i
			}
		}
		if v == nil {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"no such thing"}`)
			return
		}
		json.NewEncoder(w).Encode(v)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return &adopter{AdoptDeps{Docker: dockerapi.New(sock), Instance: testInstance}}
}

func lookTar(base string, files []lookFile) []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, f := range append([]lookFile{{name: "", mode: 0o755, kind: tar.TypeDir}}, files...) {
		h := &tar.Header{Name: base + "/" + f.name, Mode: f.mode, Typeflag: f.kind, Size: int64(len(f.body))}
		if f.kind == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		w.WriteHeader(h)
		if h.Size > 0 {
			io.WriteString(w, f.body)
		}
	}
	w.Close()
	return b.Bytes()
}

func lookContainer(name, image string, labels map[string]any, env []any) map[string]any {
	return map[string]any{
		"Name": "/" + name, "Created": "2026-12-20T10:00:00.25Z", "Image": "sha256:" + adoptID('1'),
		"State":           map[string]any{"Status": "running"},
		"Config":          map[string]any{"Image": image, "Labels": labels, "Env": env},
		"HostConfig":      map[string]any{"NetworkMode": "bridge"},
		"Mounts":          []any{},
		"NetworkSettings": map[string]any{"Networks": map[string]any{}},
	}
}

func lookSwarm(id, name, image string, labels map[string]any, env []any, mounts []any) map[string]any {
	return map[string]any{"ID": id, "Version": map[string]any{"Index": 7}, "CreatedAt": "2026-12-01T08:00:00.5Z",
		"ServiceStatus": map[string]any{"RunningTasks": 1, "DesiredTasks": 1},
		"Spec": map[string]any{"Name": name, "Labels": map[string]any{}, "Mode": map[string]any{"Replicated": map[string]any{"Replicas": 1}},
			"TaskTemplate": map[string]any{"ContainerSpec": map[string]any{"Image": image, "Labels": labels, "Env": env, "Mounts": mounts},
				"Networks": []any{map[string]any{"Target": adoptID('e')}}}}}
}

const lookStatic = `
api:
  insecure: true
entryPoints:
  web:
    address: ':80'
  websecure:
    address: ':443'
providers:
  swarm: {}
  docker: {}
  file:
    directory: /etc/dokploy/traefik/dynamic
`

const lookRoutes = `
http:
  routers:
    web:
      rule: Host(` + "`web.example.com`" + `)
      entryPoints: [websecure]
      middlewares: [planted-middleware]
      service: web
    panel:
      rule: Host(` + "`panel.example.com`" + `)
      entryPoints: [websecure]
      service: panel
  services:
    web:
      loadBalancer:
        servers:
          - url: http://web-1a2b:3000
    panel:
      loadBalancer:
        servers:
          - url: http://dokploy:3000
  middlewares:
    planted-middleware:
      basicAuth:
        users: ['planted-user:$apr1$plantedhash']
`

func dokployDocker() *lookDocker {
	d := &lookDocker{
		services: []any{
			lookSwarm(lookService, "web-1a2b", "web-1a2b:latest",
				map[string]any{"dokploy.project": "shop", "other.label": "planted-label",
					"traefik.http.routers.l.rule": "Host(`label.example.com`) && ClientIP(`10.9.9.9`)", "traefik.http.routers.l.entrypoints": "websecure"},
				[]any{"DATABASE_URL=postgres://u:planted-password@db-3c4d:5432/x", "TOKEN=planted-token"}, nil),
			lookSwarm(lookDB, "db-3c4d", "postgres:16@sha256:"+strings.Repeat("a", 64), nil, []any{"POSTGRES_PASSWORD=planted-password"},
				[]any{map[string]any{"Type": "volume", "Source": "db-3c4d-data", "Target": "/var/lib/postgresql/data"}}),
			lookSwarm("svcpanel00000000000000000", "dokploy", "dokploy/dokploy:v0.32.1", nil, []any{"SECRET=planted-panel"}, nil),
		},
		containers: map[string]map[string]any{},
		images:     map[string]map[string]any{"sha256:" + adoptID('1'): {"Id": "sha256:" + adoptID('1'), "Size": 1000, "RepoDigests": []any{}}},
		folder: []lookFile{
			{name: "traefik.yml", body: lookStatic, mode: 0o600},
			{name: "dynamic", mode: 0o755, kind: tar.TypeDir},
			{name: "dynamic/routes.yml", body: lookRoutes, mode: 0o600},
			{name: "dynamic/acme.json", body: `{"key":"planted-private-key"}`, mode: 0o600},
		},
	}
	task := lookContainer("web-1a2b.1.x", "web-1a2b:latest", map[string]any{"com.docker.swarm.service.id": lookService}, nil)
	task["Mounts"] = []any{map[string]any{"Type": "volume", "Name": "anon", "Destination": "/uploads", "RW": true}}
	d.containers[adoptID('a')] = task
	proxy := lookContainer("dokploy-traefik", "traefik:v3", nil, nil)
	proxy["HostConfig"] = map[string]any{"PortBindings": map[string]any{"8080/tcp": []any{map[string]any{"HostIp": "127.0.0.1", "HostPort": "8080"}},
		"443/tcp": []any{map[string]any{"HostIp": "0.0.0.0", "HostPort": "443"}}}}
	d.containers[adoptID('b')] = proxy
	cron := lookContainer("cron", "cron:1", map[string]any{"com.docker.compose.project": "tools"}, []any{"API=http://web-1a2b:3000/planted-url"})
	cron["HostConfig"] = map[string]any{"Privileged": true, "Memory": 1048576, "PortBindings": map[string]any{"53/udp": []any{map[string]any{"HostPort": "5353"}}}}
	cron["Mounts"] = []any{map[string]any{"Type": "bind", "Source": "/var/run/docker.sock", "Destination": "/var/run/docker.sock", "RW": true}}
	d.containers[adoptID('c')] = cron
	d.containers[adoptID('d')] = lookContainer("sd-own", "x", map[string]any{LabelManaged: "1", LabelInstance: testInstance}, nil)
	return d
}

func look(t *testing.T, d *lookDocker) (movein.Report, string) {
	t.Helper()
	out, err := d.serve(t).oldLook(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	return out.(movein.Report), string(b)
}

func app(t *testing.T, r movein.Report, name string) movein.App {
	t.Helper()
	i := slices.IndexFunc(r.Apps, func(a movein.App) bool { return a.Name == name })
	if i < 0 {
		t.Fatalf("no app %s in %+v", name, r.Apps)
	}
	return r.Apps[i]
}

func TestLookAtAnotherPanel(t *testing.T) {
	d := dokployDocker()
	r, raw := look(t, d)
	for _, secret := range []string{"planted", "apr1", "10.9.9.9", "$"} {
		if strings.Contains(raw, secret) {
			t.Errorf("%q left the look: %s", secret, raw)
		}
	}
	if r.Kind != "dokploy" || r.OldVersion != "v0.32.1" || r.Swarm != "active" || r.Nodes != 1 || len(r.Apps) != 3 || !r.ProxyRead {
		t.Fatalf("%+v", r)
	}
	// The API is open and its port is published on this machine only; the files are root's.
	if r.Readers != movein.ReadersApps || r.ProxyPort != 443 {
		t.Errorf("readers %q", r.Readers)
	}
	web := app(t, r, "web-1a2b")
	if web.Kind != movein.OldService || web.Version != 7 || web.Project != "shop" || web.FromRegistry != movein.No || web.OtherLabels == 0 ||
		!slices.Equal(web.EnvNames, []string{"DATABASE_URL", "TOKEN"}) || !slices.Equal(web.Uses, []string{"db-3c4d"}) || web.Running != 1 ||
		!slices.Equal(web.Networks, []string{"dokploy-network"}) {
		t.Errorf("%+v", web)
	}
	if len(web.Mounts) != 1 || web.Mounts[0].Source != "anon" || web.Mounts[0].Bytes != -1 {
		t.Errorf("the image's own volume: %+v", web.Mounts)
	}
	if db := app(t, r, "db-3c4d"); db.FromRegistry != movein.Yes || len(db.Mounts) != 1 {
		t.Errorf("%+v", db)
	}
	cron := app(t, r, "cron")
	if !cron.Privileged || !cron.DockerSocket || cron.Stack != "tools" || cron.MemoryLimit != 1048576 ||
		!slices.Equal(cron.Ports, []movein.Port{{Published: 5353, Target: 53, Proto: "udp"}}) || !slices.Equal(cron.Uses, []string{"web-1a2b"}) {
		t.Errorf("%+v", cron)
	}
	hosts := map[string]movein.Host{}
	for _, h := range r.Hosts {
		hosts[h.Name] = h
	}
	if len(r.Hosts) != 2 || hosts["web.example.com"].App != lookService || !slices.Equal(hosts["web.example.com"].Locks, []string{movein.LockBasicAuth}) ||
		hosts["label.example.com"].App != lookService || !hosts["label.example.com"].OtherLock {
		t.Errorf("%+v", r.Hosts)
	}
	// One helper, judged by the policy, and removed.
	if len(d.created) != 1 || !slices.Equal(d.removed, []string{adoptID('f')}) || !strings.Contains(d.created[0], policy.DokployProxyDir) {
		t.Errorf("helpers: %v %v", d.created, d.removed)
	}
}

func TestLookSaysWhatItCannotRead(t *testing.T) {
	for name, change := range map[string]func(*lookDocker){
		"the proxy on one address only": func(d *lookDocker) {
			d.containers[adoptID('b')]["HostConfig"] = map[string]any{"PortBindings": map[string]any{"443/tcp": []any{map[string]any{"HostIp": "10.8.0.1", "HostPort": "443"}}}}
		},
		"a file that cannot be parsed": func(d *lookDocker) {
			d.folder = append(d.folder, lookFile{name: "dynamic/x.yml", body: "a: [planted-password"})
		},
		"a toml file": func(d *lookDocker) { d.folder = append(d.folder, lookFile{name: "dynamic/x.toml", body: "x"}) },
		"a link": func(d *lookDocker) {
			d.folder = append(d.folder, lookFile{name: "dynamic/l.yml", kind: tar.TypeSymlink})
		},
		"more apps than are shown": func(d *lookDocker) {
			for i := range lookMaxApps + 1 {
				d.containers[fmt.Sprintf("%064x", i+1)] = lookContainer(fmt.Sprintf("app%d", i), "nginx:1", nil, nil)
			}
		},
		"no static":      func(d *lookDocker) { d.folder = d.folder[1:] },
		"another folder": func(d *lookDocker) { d.folder[0].body = strings.Replace(lookStatic, "traefik/dynamic", "elsewhere", 1) },
		"too large": func(d *lookDocker) {
			d.folder = append(d.folder, lookFile{name: "dynamic/big.yml", body: strings.Repeat("#", movein.MaxProxyBytes+1)})
		},
		"a huge file beside them": func(d *lookDocker) {
			d.folder = append([]lookFile{{name: "big.log", body: strings.Repeat("x", lookMaxStream+1)}}, d.folder...)
		},
	} {
		d := dokployDocker()
		change(d)
		r, raw := look(t, d)
		if r.ProxyRead || strings.Contains(raw, "planted") {
			t.Errorf("%s: read %v, %s", name, r.ProxyRead, raw)
		}
		if len(d.removed) != len(d.created) {
			t.Errorf("%s: a helper was left", name)
		}
	}
}

func TestLookSaysWhoCanReadTheSettings(t *testing.T) {
	closed := strings.Replace(lookStatic, "insecure: true", "insecure: false", 1)
	for name, c := range map[string]struct {
		change func(*lookDocker)
		want   string
	}{
		"a published API": {func(d *lookDocker) {
			d.containers[adoptID('b')]["HostConfig"] = map[string]any{"PortBindings": map[string]any{"8080/tcp": []any{map[string]any{"HostIp": "", "HostPort": "8080"}},
				"443/tcp": []any{map[string]any{"HostIp": "", "HostPort": "443"}}}}
		}, movein.ReadersPort},
		"files for every user": {func(d *lookDocker) { d.folder[0].body, d.folder[3].mode = closed, 0o644 }, movein.ReadersUsers},
		"closed":               {func(d *lookDocker) { d.folder[0].body = closed }, movein.ReadersClosed},
		"not known":            {func(d *lookDocker) { d.folder = nil }, movein.ReadersUnknown},
	} {
		d := dokployDocker()
		c.change(d)
		if r, _ := look(t, d); r.Readers != c.want {
			t.Errorf("%s: %q", name, r.Readers)
		}
	}
}

// Without Swarm and without a known panel there are containers, labels and no files.
func TestLookAtPlainContainers(t *testing.T) {
	d := &lookDocker{containers: map[string]map[string]any{adoptID('a'): lookContainer("web", "nginx:1", nil, nil)},
		containerd: true, images: map[string]map[string]any{"sha256:" + adoptID('1'): {"Id": "x", "RepoDigests": []any{"web@sha256:x"}}}}
	r, _ := look(t, d)
	// With containerd's image store a digest proves nothing about a registry.
	if r.Kind != "docker" || r.ProxyRead || r.Readers != movein.ReadersUnknown || len(d.created) != 0 || app(t, r, "web").FromRegistry != movein.Unknown {
		t.Fatalf("%+v", r)
	}
}
