package agentops

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

const (
	testInstance = "0123456789abcdef0123456789abcdef"
	testSubnet   = "10.250.7.0/24"
	imgID        = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherImgID   = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

var testNet = NetworkName(testInstance)

type fakeContainer struct {
	ID, Name, Image string
	Labels          map[string]string
	State           string
	IP, Configured  string
	Ports           []map[string]any
	OOM             bool
	Health          string // Docker's health check status; "": no health check
	HealthEvery     int64  // its interval in ns, as Docker shows it; 0: the default
	// Plan 0038: who the container runs as, its mounts, and whether it ever ran.
	User    string
	Mounts  []map[string]any
	Started string
	CapDrop []string
}

// fakeDocker is a small stateful dockerd on a unix socket.
type fakeDocker struct {
	mu           sync.Mutex
	calls        []string
	createBodies [][]byte
	containers   []*fakeContainer
	images       map[string]string // reference or id -> inspect JSON
	netMissing   bool
	netFails     bool // GET /networks/... answers 500 (Docker unhealthy)
	down         bool // the network and container lists answer 500
	netLabels    map[string]string
	netUsed      map[string]string // ip -> container id
	// netICC, netGateway and netRange override the inspected network's settings
	// ("" keeps the right ones: ICC "false", gateway .1, range 10.250.7.192/26).
	netICC, netGateway, netRange string
	dataRoot                     string
	pull                         func(w http.ResponseWriter, r *http.Request)
	events                       func(w http.ResponseWriter, r *http.Request)
	listExtra                    []map[string]any // raw list entries appended as they are
	imagesJSON                   string           // the body of GET /images/json (plan 0019 tests)
	dfJSON                       string           // the body of GET /system/df
	// extra serves the Docker page's calls (plan 0022) before the fake's own routes; the
	// paths it sees have no version prefix.
	extra *http.ServeMux

	// Plan 0005 step 3: volumes and project networks.
	volumes       map[string]*fakeVolume
	volInUse      map[string]bool
	pnets         map[string]*fakeNet // by name
	pnetRace      *fakeNet            // created by "someone else" while our create is in flight (answers 409)
	pnetEndpoint  map[string]bool     // network name -> has active endpoints
	pnetCreates   int
	deleteQueries []string // raw query of every DELETE
	pullAuths     []string // X-Registry-Auth values seen on /images/create
	// errBody makes /containers/create answer 500 with this message.
	errBody string
	// createNotFound, if set, runs and /containers/create then answers 404 ("no such image").
	createNotFound func()
	// pullErr makes /images/create answer 500 with this message.
	pullErr string

	taskOut []byte // what /containers/<id>/logs answers (plan 0037)

	// Plan 0008: exec and archive upload.
	execOut    []byte                                    // what an exec writes to stdout
	execStderr string                                    // and to stderr
	execCode   int                                       // its exit code
	execs      []execCall                                // every exec created
	execStdin  [][]byte                                  // what each exec started with stdin attached received (until a clean end of input)
	execReply  func(cmd []string) (out string, code int) // when set, answers instead of execOut and execCode
	execCut    int                                       // execs whose input was cut short (the connection closed without a clean end)
	archives   map[string][]byte                         // "<dir>/<name>" -> content, from PUT archive

	// Plan 0038: what is at a path of every container (a link has a target), and what the
	// archive API was asked to write.
	fs      map[string]fakePath
	user    string // Config.User of a container that is created
	putDirs []string
	puts    []tar.Header
	putErr  string
}

// fakePath is one path of the image.
type fakePath struct {
	mode os.FileMode
	link string
}

type fakeVolume struct {
	Driver  string
	Labels  map[string]string
	Options map[string]string
}

type fakeNet struct {
	ID, Name, Subnet string
	Labels           map[string]string
	Internal         bool
	Driver           string
	Options          map[string]string
}

func containerID(name string) string {
	h := sha256.Sum256([]byte(name))
	return hex.EncodeToString(h[:])
}

func (f *fakeDocker) record(s string) { f.mu.Lock(); f.calls = append(f.calls, s); f.mu.Unlock() }

// netInspects counts the network inspect calls Docker has seen.
func (f *fakeDocker) netInspects() int { return f.called("GET /networks/") }

func (f *fakeDocker) called(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeDocker) add(c *fakeContainer) *fakeContainer {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c.ID == "" {
		c.ID = containerID(c.Name)
	}
	if c.State == "" {
		c.State = "running"
	}
	if c.Image == "" {
		c.Image = imgID
	}
	f.containers = append(f.containers, c)
	return c
}

func ours(extra map[string]string) map[string]string {
	l := map[string]string{
		LabelManaged: "1", LabelInstance: testInstance, LabelProject: "3", LabelService: "7", LabelDeploy: "1", LabelAttempt: "1",
	}
	for k, v := range extra {
		if v == "" {
			delete(l, k)
		} else {
			l[k] = v
		}
	}
	return l
}

func (f *fakeDocker) addImage(ref, id string, digests ...string) {
	b, _ := json.Marshal(map[string]any{
		"Id": id, "RepoDigests": digests,
		"Config": map[string]any{"ExposedPorts": map[string]any{"8080/tcp": map[string]any{}}},
	})
	f.mu.Lock()
	f.images[ref], f.images[id] = string(b), string(b)
	f.mu.Unlock()
}

func (f *fakeDocker) writeVolume(w http.ResponseWriter, name string) {
	v := f.volumes[name]
	json.NewEncoder(w).Encode(map[string]any{"Name": name, "Driver": v.Driver, "Labels": v.Labels, "Options": v.Options})
}

func (f *fakeDocker) find(idOrName string) *fakeContainer {
	for _, c := range f.containers {
		if c.ID == idOrName || c.Name == idOrName {
			return c
		}
	}
	return nil
}

func (f *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_ping" {
		w.Header().Set("API-Version", "1.45")
		io.WriteString(w, "OK")
		return
	}
	_, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v"), "/")
	path = "/" + path
	if f.extra != nil {
		r2 := r.Clone(r.Context())
		r2.URL.Path = path
		if _, pat := f.extra.Handler(r2); pat != "" {
			f.record(r.Method + " " + path)
			f.extra.ServeHTTP(w, r2)
			return
		}
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	f.record(r.Method + " " + path)
	jerr := func(code int, msg string) {
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]string{"message": msg})
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodDelete {
		f.deleteQueries = append(f.deleteQueries, path+"?"+r.URL.RawQuery)
	}
	switch {
	case path == "/info":
		json.NewEncoder(w).Encode(map[string]string{"DockerRootDir": f.dataRoot})
	case path == "/system/df":
		io.WriteString(w, f.dfJSON)
	case path == "/images/json":
		io.WriteString(w, f.imagesJSON)
	case path == "/images/create":
		f.pullAuths = append(f.pullAuths, r.Header.Get("X-Registry-Auth"))
		if f.pullErr != "" {
			jerr(500, f.pullErr)
			return
		}
		f.mu.Unlock()
		f.pull(w, r)
		f.mu.Lock()
	case path == "/volumes/create":
		var req struct {
			Name, Driver string
			Labels       map[string]string
		}
		_ = json.Unmarshal(body, &req)
		if _, ok := f.volumes[req.Name]; !ok {
			f.volumes[req.Name] = &fakeVolume{Driver: req.Driver, Labels: req.Labels}
		}
		w.WriteHeader(201)
		f.writeVolume(w, req.Name)
	case strings.HasPrefix(path, "/volumes/") && r.Method == http.MethodGet:
		name := strings.TrimPrefix(path, "/volumes/")
		if _, ok := f.volumes[name]; !ok {
			jerr(404, "no such volume")
			return
		}
		f.writeVolume(w, name)
	case strings.HasPrefix(path, "/volumes/") && r.Method == http.MethodDelete:
		name := strings.TrimPrefix(path, "/volumes/")
		switch {
		case f.volumes[name] == nil:
			jerr(404, "no such volume")
		case f.volInUse[name]:
			jerr(409, "remove "+name+": volume is in use")
		default:
			delete(f.volumes, name)
			w.WriteHeader(204)
		}
	case strings.HasPrefix(path, "/networks/") && r.Method == http.MethodGet && f.pnets[strings.TrimPrefix(path, "/networks/")] != nil:
		n := f.pnets[strings.TrimPrefix(path, "/networks/")]
		json.NewEncoder(w).Encode(map[string]any{
			"Id": n.ID, "Name": n.Name, "Driver": n.Driver, "Internal": n.Internal, "Labels": n.Labels, "Options": n.Options,
			"IPAM": map[string]any{"Config": []map[string]string{{"Subnet": n.Subnet}}},
		})
	case strings.HasPrefix(path, "/networks/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(path, "/networks/")
		for name, n := range f.pnets {
			if n.ID != id {
				continue
			}
			if f.pnetEndpoint[name] {
				jerr(403, "error while removing network: network "+name+" has active endpoints")
				return
			}
			delete(f.pnets, name)
			w.WriteHeader(204)
			return
		}
		jerr(404, "no such network")
	case path == "/networks/create" && !strings.Contains(string(body), `"`+testNet+`"`):
		var req struct {
			Name     string
			Driver   string
			Internal bool
			Labels   map[string]string
			Options  map[string]string
			IPAM     struct{ Config []struct{ Subnet string } }
		}
		_ = json.Unmarshal(body, &req)
		f.pnetCreates++
		if f.pnetRace != nil {
			f.pnets[f.pnetRace.Name] = f.pnetRace
			f.pnetRace = nil
			jerr(409, "network with name "+req.Name+" already exists")
			return
		}
		if f.pnets[req.Name] != nil {
			jerr(409, "network with name "+req.Name+" already exists")
			return
		}
		sub := ""
		if len(req.IPAM.Config) > 0 {
			sub = req.IPAM.Config[0].Subnet
		}
		f.pnets[req.Name] = &fakeNet{ID: containerID("net-" + req.Name), Name: req.Name, Subnet: sub, Labels: req.Labels,
			Internal: req.Internal, Driver: req.Driver, Options: req.Options}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]string{"Id": f.pnets[req.Name].ID})
	case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
		ref := strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json")
		if j, ok := f.images[ref]; ok {
			io.WriteString(w, j)
			return
		}
		jerr(404, "no such image")
	case strings.HasPrefix(path, "/networks/") && r.Method == http.MethodGet && f.netFails:
		jerr(500, "docker is unwell")
	case strings.HasPrefix(path, "/networks/") && r.Method == http.MethodGet:
		if f.netMissing || strings.TrimPrefix(path, "/networks/") != testNet {
			jerr(404, "no such network")
			return
		}
		used := map[string]any{}
		for ip, id := range f.netUsed {
			used[id] = map[string]string{"IPv4Address": ip + "/24"}
		}
		icc, gw, rng := f.netICC, f.netGateway, f.netRange
		if icc == "" {
			icc = "false"
		}
		if gw == "" {
			gw = "10.250.7.1"
		}
		if rng == "" {
			rng = "10.250.7.192/26"
		}
		json.NewEncoder(w).Encode(map[string]any{
			"Id": "net1", "Name": testNet, "Driver": "bridge", "Labels": f.netLabels,
			"Options":    map[string]string{"com.docker.network.bridge.enable_icc": icc},
			"IPAM":       map[string]any{"Config": []map[string]string{{"Subnet": testSubnet, "IPRange": rng, "Gateway": gw}}},
			"Containers": used,
		})
	case path == "/networks/create":
		f.netMissing = false
		var req struct{ Labels map[string]string }
		_ = json.Unmarshal(body, &req)
		f.netLabels = req.Labels
		w.WriteHeader(201)
		io.WriteString(w, `{"Id":"net1"}`)
	case path == "/containers/create":
		name := r.URL.Query().Get("name")
		if f.find(name) != nil {
			jerr(409, "Conflict. The container name is already in use")
			return
		}
		if f.errBody != "" {
			jerr(500, f.errBody)
			return
		}
		if f.createNotFound != nil {
			f.createNotFound()
			jerr(404, "No such image: x")
			return
		}
		f.createBodies = append(f.createBodies, body)
		var req struct {
			Image            string
			Labels           map[string]string
			NetworkingConfig struct {
				EndpointsConfig map[string]struct{ IPAMConfig struct{ IPv4Address string } }
			}
		}
		_ = json.Unmarshal(body, &req)
		c := &fakeContainer{Name: name, ID: containerID(name), Image: req.Image, Labels: req.Labels, State: "created", User: f.user,
			Configured: req.NetworkingConfig.EndpointsConfig[testNet].IPAMConfig.IPv4Address}
		f.containers = append(f.containers, c)
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]string{"Id": c.ID})
	case f.down && (path == "/networks" || path == "/containers/json"):
		w.WriteHeader(500)
	case path == "/networks" && r.Method == http.MethodGet:
		io.WriteString(w, `[{"Id":"n1","Name":"`+testNet+`","IPAM":{"Config":[{"Subnet":"`+testSubnet+`"}]}}]`)
	case path == "/containers/json":
		var flt struct{ Label []string }
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &flt)
		out := []map[string]any{}
	next:
		for _, c := range f.containers {
			for _, l := range flt.Label {
				k, v, hasV := strings.Cut(l, "=")
				if got, ok := c.Labels[k]; !ok || (hasV && got != v) {
					continue next
				}
			}
			if r.URL.Query().Get("all") != "1" && c.State != "running" {
				continue
			}
			out = append(out, map[string]any{
				"Id": c.ID, "Names": []string{"/" + c.Name}, "ImageID": c.Image, "State": c.State, "Labels": c.Labels, "Ports": c.Ports,
				"NetworkSettings": map[string]any{"Networks": map[string]any{testNet: map[string]any{
					"IPAddress": c.IP, "IPAMConfig": map[string]string{"IPv4Address": c.Configured}}}},
			})
		}
		out = append(out, f.listExtra...)
		json.NewEncoder(w).Encode(out)
	case strings.HasPrefix(path, "/containers/"):
		rest := strings.TrimPrefix(path, "/containers/")
		idOrName, action, _ := strings.Cut(rest, "/")
		c := f.find(idOrName)
		if c == nil {
			jerr(404, "no such container")
			return
		}
		switch {
		case action == "json":
			running := c.State == "running"
			json.NewEncoder(w).Encode(map[string]any{
				"Id": c.ID, "Name": "/" + c.Name, "Image": c.Image, "RestartCount": 0,
				"State":      withHealth(map[string]any{"Status": c.State, "Running": running, "StartedAt": c.Started, "OOMKilled": c.OOM}, c.Health),
				"Config":     map[string]any{"Labels": c.Labels, "User": c.User, "Healthcheck": map[string]any{"Interval": c.HealthEvery}},
				"Mounts":     c.Mounts,
				"HostConfig": map[string]any{"NetworkMode": testNet, "CapDrop": c.CapDrop},
				"NetworkSettings": map[string]any{"Networks": map[string]any{testNet: map[string]any{
					"IPAddress": c.IP, "IPAMConfig": map[string]string{"IPv4Address": c.Configured}}}},
			})
		case action == "exec" && r.Method == http.MethodPost:
			var x struct{ Cmd, Env []string }
			json.Unmarshal(body, &x)
			f.execs = append(f.execs, execCall{Container: c.ID, Cmd: x.Cmd, Env: x.Env})
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]string{"Id": containerID(fmt.Sprint("exec", len(f.execs)))})
		case action == "archive" && r.Method == http.MethodHead:
			p, ok := f.fs[r.URL.Query().Get("path")]
			if !ok {
				w.WriteHeader(404)
				return
			}
			b, _ := json.Marshal(map[string]any{"name": "x", "mode": uint32(p.mode), "linkTarget": p.link})
			w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString(b))
		case action == "archive" && r.Method == http.MethodPut && f.putErr != "":
			jerr(500, f.putErr)
		case action == "archive" && r.Method == http.MethodPut:
			f.putArchive(r.URL.Query().Get("path"), body)
		case action == "start":
			if c.State == "running" {
				w.WriteHeader(304)
				return
			}
			c.State, c.Started = "running", "2026-01-01T00:00:00Z"
			c.IP = c.Configured
			w.WriteHeader(204)
		case action == "wait":
			for c.State == "running" && r.Context().Err() == nil {
				f.mu.Unlock()
				time.Sleep(5 * time.Millisecond)
				f.mu.Lock()
			}
			json.NewEncoder(w).Encode(map[string]int{"StatusCode": 0})
		case action == "logs":
			hdr := []byte{1, 0, 0, 0, 0, 0, 0, 0}
			binary.BigEndian.PutUint32(hdr[4:], uint32(len(f.taskOut)))
			w.Write(append(hdr, f.taskOut...))
		case action == "stop":
			c.State = "exited"
			c.IP = ""
			w.WriteHeader(204)
		case action == "restart":
			c.State = "running"
			w.WriteHeader(204)
		case action == "" && r.Method == http.MethodDelete:
			if c.State == "running" {
				jerr(409, "You cannot remove a running container")
				return
			}
			for i, x := range f.containers {
				if x == c {
					f.containers = append(f.containers[:i], f.containers[i+1:]...)
					break
				}
			}
			w.WriteHeader(204)
		default:
			jerr(400, "unsupported")
		}
	case strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/start") && r.Header.Get("Upgrade") == "tcp":
		// An attach with stdin: hijack, read stdin to its end, then answer like a process
		// that ran on it. A connection closed without a half-close is an input cut short.
		conn, brw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		brw.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		brw.Flush()
		in, err := io.ReadAll(brw)
		if err != nil {
			f.execCut++
			return
		}
		if _, werr := conn.Write(dockerFrame(1, f.execOutput(path))); werr != nil {
			f.execCut++ // the client went away: it closed the whole connection
			return
		}
		f.execStdin = append(f.execStdin, in)
		if f.execStderr != "" {
			conn.Write(dockerFrame(2, []byte(f.execStderr)))
		}
	case strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/start"):
		w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
		w.Write(dockerFrame(1, f.execOutput(path)))
		if f.execStderr != "" {
			w.Write(dockerFrame(2, []byte(f.execStderr)))
		}
	case strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/json"):
		json.NewEncoder(w).Encode(map[string]any{"Running": false, "ExitCode": f.execExit(path)})
	case path == "/events":
		f.mu.Unlock()
		f.events(w, r)
		f.mu.Lock()
	default:
		jerr(404, "unknown path "+path)
	}
}

func (f *fakeDocker) replyTo(path string) (string, int, bool) {
	for i := range f.execs {
		if f.execReply != nil && strings.Contains(path, containerID(fmt.Sprint("exec", i+1))) {
			out, code := f.execReply(f.execs[i].Cmd)
			return out, code, true
		}
	}
	return "", 0, false
}

func (f *fakeDocker) execOutput(path string) []byte {
	if out, _, ok := f.replyTo(path); ok {
		return []byte(out)
	}
	return f.execOut
}

func (f *fakeDocker) execExit(path string) int {
	if _, code, ok := f.replyTo(path); ok {
		return code
	}
	return f.execCode
}

// rig is an agent (real Serve over a pipe, ModeLocal) with a hub session in
// front of it, talking to a fake dockerd.
type rig struct {
	t    *testing.T
	fd   *fakeDocker
	sess *hub.Session
	cl   *Client
	deps Deps
}

func newFake() *fakeDocker {
	f := &fakeDocker{
		images:    map[string]string{},
		netLabels: map[string]string{LabelInstance: testInstance},
		netUsed:   map[string]string{},
		dataRoot:  "/var/lib/docker",

		volumes: map[string]*fakeVolume{}, volInUse: map[string]bool{},
		pnets: map[string]*fakeNet{}, pnetEndpoint: map[string]bool{},
		archives: map[string][]byte{},
	}
	f.pull = func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"status":"Status: Image is up to date for x"}`+"\n")
	}
	f.events = func(w http.ResponseWriter, r *http.Request) {}
	f.addImage(imgID, imgID)
	f.addImage(otherImgID, otherImgID)
	return f
}

func newRig(t *testing.T, mods ...func(*Deps)) *rig {
	t.Helper()
	return newRigMode(t, agent.ModeLocal, mods...)
}

// newRigMode is newRig with the agent's serving mode chosen: the remote-only rules are
// tested with agent.ModeEnrolled and Deps.Remote.
func newRigMode(t *testing.T, mode agent.Mode, mods ...func(*Deps)) *rig {
	t.Helper()
	fd := newFake()
	dir, err := os.MkdirTemp("", "sdo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: fd}}
	srv.Start()
	t.Cleanup(srv.Close)
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)

	deps := Deps{Docker: docker, Instance: testInstance, CheckCreate: policy.CheckCreateAgent, PanelOps: PanelOps, Log: quiet,
		freeBytes: func(string) (uint64, error) { return 100 << 30, nil },
		AppSubnet: func(context.Context) (string, error) { return testSubnet, nil },
		// As on this server: the hook is wired, and no database is open.
		DatabaseAccess: func(context.Context) (bool, error) { return false, nil }}
	for _, m := range mods {
		m(&deps)
	}
	sess := attachAgentAs(t, docker, deps, hub.LocalID, mode)
	return &rig{t: t, fd: fd, sess: sess, cl: NewClient(sess), deps: deps}
}

// goodCreate is a valid create request for the rig's network.
func goodCreate() CreateArgs {
	return CreateArgs{
		Name: "sd-p-web-d1-a1", IP: "10.250.7.2", ImageID: imgID,
		Spec: dockerapi.CreateSpec{
			Image:        imgID,
			Labels:       map[string]string{LabelManaged: "1", LabelProject: "3", LabelService: "7", LabelDeploy: "1", LabelAttempt: "1"},
			ExposedPorts: map[string]struct{}{"8080/tcp": {}},
			HostConfig: dockerapi.HostConfig{
				RestartPolicy: dockerapi.RestartPolicy{Name: "unless-stopped"},
				LogConfig:     dockerapi.LogConfig{Type: "local", Config: map[string]string{"max-size": "10m", "max-file": "3"}},
				NetworkMode:   testNet, PidsLimit: 4096,
			},
			NetworkingConfig: dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointConfig{
				testNet: {IPAMConfig: dockerapi.EndpointIPAM{IPv4Address: "10.250.7.2"}}}},
		},
	}
}

func (r *rig) create(a CreateArgs) (CreateResult, error) {
	return r.cl.ContainerCreate(context.Background(), a.Name, a.Spec, a.IP, a.ImageID)
}

// rawCall sends a request the typed client would not (to test the agent's
// refusals of hostile input).
func (r *rig) rawCall(op string, args any) (json.RawMessage, error) {
	return r.sess.Call(context.Background(), op, args, nil)
}

func mustURL(s string) *url.URL { u, _ := url.Parse(s); return u }

func newNetInfo(subnet string) dockerapi.NetworkInfo {
	gw, rng, _ := networkAddrsForTest(subnet)
	return dockerapi.NetworkInfo{Subnet: subnet, Gateway: gw, IPRange: rng}
}

func networkAddrsForTest(subnet string) (string, string, error) {
	p := netip.MustParsePrefix(subnet)
	r, err := dockerapi.DynamicRange(subnet)
	return p.Addr().Next().String(), r.String(), err
}

func mustAddr(t *testing.T, s string) netip.Addr {
	t.Helper()
	a, err := netip.ParseAddr(s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// attachAgent serves the handlers over an in-memory pipe (the real agent.Serve
// in ModeLocal) and returns the hub session in front of it, handshake done.
func attachAgent(t *testing.T, docker *dockerapi.Client, deps Deps) *hub.Session {
	t.Helper()
	return attachAgentAs(t, docker, deps, hub.LocalID, agent.ModeLocal)
}

// attachAgentAs is attachAgent with the hub's session id and the agent's mode
// chosen: a remote-mode agent behind the local id, or a local-mode agent behind
// another id, are the two ways a "remote" setup can be wrong.
func attachAgentAs(t *testing.T, docker *dockerapi.Client, deps Deps, id string, mode agent.Mode) *hub.Session {
	t.Helper()
	ops, err := Handlers(deps)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := hub.New(ctx, deps.Log)
	a, b := net.Pipe()
	var wg sync.WaitGroup
	wg.Go(func() { _ = h.Attach(ctx, id, a, 0) })
	wg.Go(func() {
		_ = agent.Serve(ctx, b, agent.Config{Logs: docker, Version: "t", Mode: mode, Ops: ops}, 0, deps.Log)
	})
	t.Cleanup(func() { cancel(); wg.Wait() })
	var sess *hub.Session
	for i := 0; i < 500 && sess == nil; i++ {
		if s, ok := h.Get(id); ok {
			sess = s
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sess == nil {
		t.Fatal("agent did not attach")
	}
	select {
	case <-sess.HelloDone():
	case <-time.After(10 * time.Second):
		t.Fatal("no hello")
	}
	return sess
}

func withHealth(state map[string]any, status string) map[string]any {
	if status != "" {
		state["Health"] = map[string]any{"Status": status, "Log": []any{map[string]any{"Output": "secret output"}}}
	}
	return state
}
