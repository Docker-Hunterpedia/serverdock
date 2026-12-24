package agentops

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

type hostFiles map[string]string

func (f hostFiles) ReadFile(name string, _ int) ([]byte, error) {
	v, ok := f[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	if v == "!" { // there, and cannot be read
		return nil, fs.ErrPermission
	}
	return []byte(v), nil
}

// Changed: Docker started after every file.
func (f hostFiles) Changed(name string) (time.Time, error) {
	if name == "/run/docker.pid" {
		n, err := strconv.Atoi(f["@pid"])
		if err != nil {
			n = 100
		}
		return time.Unix(int64(n), 0), nil
	}
	return time.Unix(0, 0), nil
}

func (f hostFiles) ReadDir(name string) ([]string, error) {
	var out []string
	for n := range f {
		if path.Dir(n) == name {
			out = append(out, path.Base(n))
		}
	}
	if out == nil {
		return nil, fs.ErrNotExist
	}
	return out, nil
}

const (
	nfFile   = "/proc/sys/net/bridge/bridge-nf-call-ip6tables"
	bootFile = "/proc/sys/kernel/random/boot_id"
)

func useHost(t *testing.T, mods ...func(hostFiles)) hostFiles {
	t.Helper()
	f := hostFiles{
		"/proc/net/ipv6_route":                   "00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000400 00000001 00000000 00000003     eth0\n",
		"/proc/sys/net/ipv6/conf/all/forwarding": "1",
		"/proc/sys/net/ipv6/conf/eth0/accept_ra": "1",
		"/lib/systemd/system/docker.service":     "[Service]\nExecStart=/usr/bin/dockerd -H fd://\n",
		nfFile:                                   "1",
		"/run/docker.pid":                        "4242",
		bootFile:                                 "11111111-2222-3333-4444-555555555555\n",
	}
	for _, m := range mods {
		m(f)
	}
	old := hostFS
	hostFS = f
	t.Cleanup(func() { hostFS = old })
	return f
}

// v6docker is a Docker with at most the app network.
type v6docker struct {
	mu           sync.Mutex
	network      map[string]any // nil: there is none
	creates      []map[string]any
	deletes      int
	refuse6      bool // a create with IPv6 fails
	refuseDelete bool
	foreign      bool // the network is not ours
	stopped      bool // a stopped container is on the app network
}

var apiPrefix = regexp.MustCompile(`^/v[0-9.]+`)

func (d *v6docker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	w.Header().Set("Api-Version", "1.47")
	switch p := apiPrefix.ReplaceAllString(r.URL.Path, ""); {
	case p == "/_ping":
		io.WriteString(w, "OK")
	case p == "/version":
		io.WriteString(w, `{"Version":"27.3.1","ApiVersion":"1.47","MinAPIVersion":"1.24"}`)
	case p == "/info":
		io.WriteString(w, `{"MemTotal":1073741824,"NCPU":2}`)
	case p == "/containers/json":
		if d.stopped {
			io.WriteString(w, `[{"Id":"`+strings.Repeat("c", 64)+`","State":"exited","NetworkSettings":{"Networks":{"`+testNet+`":{}}}}]`)
		} else {
			io.WriteString(w, `[]`)
		}
	case p == "/networks/create":
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		d.creates = append(d.creates, req)
		if d.refuse6 && req["EnableIPv6"] == true {
			w.WriteHeader(500)
			io.WriteString(w, `{"message":"cannot set up IPv6"}`)
			return
		}
		d.network = map[string]any{"Id": strings.Repeat("a", 64), "Name": req["Name"], "Driver": "bridge", "Labels": req["Labels"],
			"Options": req["Options"], "IPAM": req["IPAM"], "EnableIPv6": req["EnableIPv6"] == true}
		w.WriteHeader(201)
		io.WriteString(w, `{"Id":"`+strings.Repeat("a", 64)+`"}`)
	case strings.HasPrefix(p, "/networks/") && r.Method == http.MethodDelete:
		if d.refuseDelete {
			w.WriteHeader(500)
			io.WriteString(w, `{"message":"busy"}`)
			return
		}
		d.deletes++
		d.network = nil
		w.WriteHeader(204)
	case strings.HasPrefix(p, "/networks/") && d.network != nil:
		_ = json.NewEncoder(w).Encode(d.network)
	default:
		w.WriteHeader(404)
		io.WriteString(w, `{"message":"no such thing"}`)
	}
}

// vanish removes the network behind the agent's back.
func (d *v6docker) vanish() { d.mu.Lock(); d.network = nil; d.mu.Unlock() }

func (d *v6docker) state() (creates []map[string]any, deletes int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.creates, d.deletes
}

func newV6(t *testing.T, d *v6docker, on bool, mods ...func(*Deps)) *handlers {
	t.Helper()
	dir, err := os.MkdirTemp("", "sd6")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: d}}
	srv.Start()
	t.Cleanup(srv.Close)
	c := dockerapi.New(filepath.Join(dir, "d.sock"))
	t.Cleanup(c.Close)
	h := &handlers{Deps: Deps{Docker: c, Instance: testInstance, AppIPv6: on, Log: quiet, Data: t.TempDir(), freeBytes: func(string) (uint64, error) { return 1 << 30, nil }}, network: testNet}
	for _, m := range mods {
		m(&h.Deps)
	}
	h.initIPv6()
	return h
}

func ensure(t *testing.T, h *handlers) dockerapi.NetworkInfo {
	t.Helper()
	n, err := h.ensureAppNetwork(context.Background(), dockerapi.NetworkSpec{Name: testNet, Subnet: testSubnet, Labels: map[string]string{LabelInstance: testInstance}})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAppNetworkWithoutTheOptionIsAsBefore(t *testing.T) {
	useHost(t)
	d := &v6docker{}
	h := newV6(t, d, false)
	ensure(t, h)
	creates, _ := d.state()
	if _, set := creates[0]["EnableIPv6"]; set || len(creates[0]["IPAM"].(map[string]any)["Config"].([]any)) != 1 {
		t.Errorf("the create changed: %v", creates[0])
	}
	if h.ipv6Status() != nil {
		t.Error("a status nobody asked for")
	}
}

func TestAppNetworkGetsIPv6AndKeepsItsSubnet(t *testing.T) {
	useHost(t)
	d := &v6docker{}
	h := newV6(t, d, true)
	if s := h.ipv6Status(); s.On || s.Reason == "" {
		t.Errorf("before it exists: %+v", s)
	}
	first := ensure(t, h)
	if !first.EnableIPv6 || !dockerapi.IsAppSubnet6(first.Subnet6) || first.Subnet != testSubnet {
		t.Fatalf("%+v", first)
	}
	if s := h.ipv6Status(); !s.On || s.Reason != "" {
		t.Errorf("%+v", s)
	}
	d.vanish()
	if again := ensure(t, h); again.Subnet6 != first.Subnet6 {
		t.Errorf("made again with %q, was %q", again.Subnet6, first.Subnet6)
	}
}

func TestAppNetworkIPv6Refusals(t *testing.T) {
	for name, tc := range map[string]struct {
		host    func(hostFiles)
		refuse6 bool
		creates int
		deletes int
		want    string
	}{
		"no default route":       {host: func(f hostFiles) { delete(f, "/proc/net/ipv6_route") }, creates: 1, want: "default route"},
		"router advertisements":  {host: func(f hostFiles) { f["/proc/sys/net/ipv6/conf/all/forwarding"] = "0" }, creates: 1, want: "accept_ra"},
		"bridge not filtered":    {host: func(f hostFiles) { f[nfFile] = "0" }, creates: 2, deletes: 1, want: "bridge-nf-call-ip6tables"},
		"Docker refuses the net": {refuse6: true, creates: 2, want: "Docker did not make"},
	} {
		t.Run(name, func(t *testing.T) {
			var mods []func(hostFiles)
			if tc.host != nil {
				mods = append(mods, tc.host)
			}
			useHost(t, mods...)
			d := &v6docker{refuse6: tc.refuse6}
			h := newV6(t, d, true)
			if n := ensure(t, h); n.EnableIPv6 {
				t.Errorf("IPv6 is on: %+v", n)
			}
			creates, deletes := d.state()
			if len(creates) != tc.creates || deletes != tc.deletes {
				t.Errorf("%d creates and %d deletes", len(creates), deletes)
			}
			if s := h.ipv6Status(); s.On || !strings.Contains(s.Reason, tc.want) {
				t.Errorf("%+v", s)
			}
			// It stays off for this start, also when the network vanishes.
			d.vanish()
			if n := ensure(t, h); n.EnableIPv6 {
				t.Errorf("IPv6 turned on later: %+v", n)
			}
		})
	}
}

// A network that exists is never made again or removed, whatever the option and the host say.
func TestAppNetworkThatExistsStays(t *testing.T) {
	host := useHost(t)
	d := &v6docker{}
	ensure(t, newV6(t, d, false)) // an installation from before
	h := newV6(t, d, true)
	ensure(t, h)
	creates, deletes := d.state()
	if s := h.ipv6Status(); len(creates) != 1 || deletes != 0 || s.On || !strings.Contains(s.Reason, "Gateway mode recovery") {
		t.Errorf("%d creates, %d deletes, %+v", len(creates), deletes, h.ipv6Status())
	}

	d = &v6docker{}
	first := ensure(t, newV6(t, d, true))
	d.stopped = true   // an app's container is on it
	host[nfFile] = "0" // the next start finds the firewall check failing
	for _, on := range []bool{true, false} {
		h = newV6(t, d, on)
		n := ensure(t, h)
		creates, deletes = d.state()
		if n.Subnet6 != first.Subnet6 || len(creates) != 1 || deletes != 0 {
			t.Errorf("on=%v: %+v, %d creates, %d deletes", on, n, len(creates), deletes)
		}
		if !strings.Contains(h.ipv6.reason, "firewall") {
			t.Errorf("on=%v: no warning: %q", on, h.ipv6.reason)
		}
		if s := h.ipv6Status(); on && !s.On {
			t.Errorf("%+v", s)
		}
	}
	// Vanished while the check fails: it is not made with IPv6 again (a network may never be
	// made while Docker's filtering cannot be confirmed).
	d.vanish()
	if n := ensure(t, h); n.EnableIPv6 {
		t.Errorf("made with IPv6 while the check fails: %+v", n)
	}
	if s := h.ipv6Status(); s == nil || s.On || !strings.Contains(s.Reason, "bridge-nf-call-ip6tables") {
		t.Errorf("%+v", s)
	}
}

// With the option off, an IPv6 network is still checked at start: the panel is told, the hub
// gets it in server_info, and a later start that passes ends the warning.
func TestIPv6WarningWithTheOptionOff(t *testing.T) {
	host := useHost(t)
	d := &v6docker{}
	ensure(t, newV6(t, d, true))
	start := func() (told *agent.IPv6Status, info agent.ServerInfoResult) {
		t.Helper()
		h := newV6(t, d, false, func(dp *Deps) { dp.OnIPv6 = func(s *agent.IPv6Status) { told = s } })
		out, err := h.serverInfo(context.Background(), json.RawMessage(`{"app_ipv6":true}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		return told, out.(agent.ServerInfoResult)
	}
	host[nfFile] = "0"
	told, info := start()
	if told == nil || !told.On || !strings.Contains(told.Reason, "firewall") || !info.HasCap(agent.CapIPv6) || info.IPv6 == nil || info.IPv6.Reason != told.Reason {
		t.Fatalf("told %+v, info %+v %v", told, info.IPv6, info.Caps)
	}
	if strings.Contains(told.Reason, "dockerapi") || len(told.Reason) > 200 {
		t.Errorf("not a sentence to show: %q", told.Reason)
	}
	host[nfFile] = "1"
	if told, info = start(); told == nil || !told.On || told.Reason != "" || info.IPv6 == nil || info.IPv6.Reason != "" {
		t.Errorf("a later start that passes: %+v", told)
	}
	// Without IPv6 anywhere there is nothing to say.
	d = &v6docker{}
	ensure(t, newV6(t, d, false))
	if told, info = start(); told != nil || info.HasCap(agent.CapIPv6) {
		t.Errorf("%+v %v", told, info.Caps)
	}
}

// A new network that cannot be filtered and cannot be removed is an error, and the next call
// tries again.
func TestIPv6UnfilteredNetworkThatStays(t *testing.T) {
	host := useHost(t)
	host[nfFile] = "0"
	d := &v6docker{refuseDelete: true}
	h := newV6(t, d, true)
	spec := dockerapi.NetworkSpec{Name: testNet, Subnet: testSubnet, Labels: map[string]string{LabelInstance: testInstance}}
	for range 2 {
		if _, err := h.ensureAppNetwork(context.Background(), spec); err == nil {
			t.Fatal("success with an unfiltered network")
		}
		// server_info in between does not make it an accepted one.
		if _, err := h.serverInfo(context.Background(), json.RawMessage(`{}`), nil); err != nil {
			t.Fatal(err)
		}
	}
	d.mu.Lock()
	d.refuseDelete = false
	d.mu.Unlock()
	if n := ensure(t, h); n.EnableIPv6 {
		t.Errorf("%+v", n)
	}
}

// The firewall is checked again directly before a network with IPv6 is made.
func TestIPv6FirewallCheckedBeforeEachCreate(t *testing.T) {
	for name, on := range map[string]bool{"first": false, "again": true} {
		host := useHost(t)
		d := &v6docker{}
		h := newV6(t, d, true)
		if on {
			ensure(t, h)
			d.vanish()
		}
		host["/etc/docker/daemon.json"] = `{"ip6tables":false}`
		if n := ensure(t, h); n.EnableIPv6 {
			t.Errorf("%s: %+v", name, n)
		}
		if s := h.ipv6Status(); s.On || !strings.Contains(s.Reason, "ip6tables") {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

func TestIPv6StatusDoesNotWaitAndSaysWhy(t *testing.T) {
	useHost(t)
	d := &v6docker{foreign: true, network: map[string]any{"Id": strings.Repeat("b", 64), "Name": testNet, "Driver": "bridge"}}
	h := newV6(t, d, true)
	if s := h.ipv6Status(); s.On || !strings.Contains(s.Reason, "not ServerDock's") {
		t.Errorf("%+v", s)
	}
	h.ipv6.mu.Lock() // an ensure in progress
	defer h.ipv6.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ipv6Status()
		if _, err := h.serverInfo(context.Background(), json.RawMessage(`{"app_ipv6":true}`), nil); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("server_info waits for network_ensure")
	}
}

// A new, unused network that was never checked (ServerDock was stopped in between) is not taken
// for an existing one: without containers it is removed and made without IPv6.
func TestIPv6EmptyNetworkAfterARestart(t *testing.T) {
	for _, on := range []bool{true, false} {
		host := useHost(t)
		d := &v6docker{}
		ensure(t, newV6(t, d, true))
		host[nfFile] = "0"
		if n := ensure(t, newV6(t, d, on)); n.EnableIPv6 {
			t.Errorf("on=%v: %+v", on, n)
		}
		if _, deletes := d.state(); deletes != 1 {
			t.Errorf("on=%v: %d deletes", on, deletes)
		}
	}
}

// A filter seen turned off stays refused after the file is fixed, until what runs can have
// read the fix: Docker's pid file for daemon.json, the server's boot for the unit.
func TestIPv6FilterSeenOffIsRemembered(t *testing.T) {
	const dropIn, daemon = "/etc/systemd/system/docker.service.d/off.conf", "/etc/docker/daemon.json"
	unitOff := "[Service]\nExecStart=\nExecStart=/usr/bin/dockerd --ip6tables=false\n"
	daemonOff := `{"ip6tables":false}`
	newDocker := func(h hostFiles) { h["@pid"] = "200" }
	exec := func(line string) map[string]string {
		return map[string]string{dropIn: "[Service]\nExecStart=\nExecStart=" + line + "\n"}
	}
	const custom = "/etc/docker/other.json"
	named := exec("/usr/bin/dockerd --config-file=" + custom)
	named[custom] = daemonOff
	newBoot := func(h hostFiles) { newDocker(h); h[bootFile] = "99999999-2222-3333-4444-555555555555\n" }
	for name, tc := range map[string]struct {
		off   map[string]string
		later func(hostFiles)
		want  string // part of the reason; "": IPv6 is allowed
	}{
		"unit, ServerDock restarted":      {off: map[string]string{dropIn: unitOff}, want: "restart the server"},
		"unit, Docker restarted":          {off: map[string]string{dropIn: unitOff}, later: newDocker, want: "restart the server"},
		"unit, a new boot":                {off: map[string]string{dropIn: unitOff}, later: newBoot},
		"daemon.json, ServerDock only":    {off: map[string]string{daemon: daemonOff}, want: "restart Docker"},
		"daemon.json, Docker restarted":   {off: map[string]string{daemon: daemonOff}, later: newDocker},
		"both: the unit's rule wins":      {off: map[string]string{dropIn: unitOff, daemon: daemonOff}, later: newDocker, want: "restart the server"},
		"both, a new boot":                {off: map[string]string{dropIn: unitOff, daemon: daemonOff}, later: newBoot},
		"through a shell":                 {off: exec(`/bin/sh -c "exec dockerd --ip6tables=false"`), later: newDocker, want: "restart the server"},
		"an environment file pattern":     {off: map[string]string{dropIn: "[Service]\nEnvironmentFile=-/etc/default/dock*\n"}, later: newDocker, want: "restart the server"},
		"a specifier":                     {off: exec("/usr/bin/dockerd --label=%H"), later: newDocker, want: "restart the server"},
		"off in a named config file":      {off: named, later: newDocker, want: "restart the server"},
		"a unit that cannot be read":      {off: map[string]string{dropIn: "!"}, later: newDocker, want: "restart the server"},
		"daemon.json that does not parse": {off: map[string]string{daemon: `{"ip6tables":`}, want: "restart Docker"},
		"daemon.json that cannot be read": {off: map[string]string{daemon: "!"}, want: "restart Docker"},
	} {
		host := useHost(t)
		data := t.TempDir()
		d := &v6docker{}
		same := func(dp *Deps) { dp.Data = data }
		maps.Copy(host, tc.off)
		newV6(t, d, false, same) // seen with the option off
		for k := range tc.off {
			delete(host, k)
		}
		if tc.later != nil {
			tc.later(host)
		}
		h := newV6(t, d, true, same)
		n := ensure(t, h)
		if st := h.ipv6Status(); n.EnableIPv6 != (tc.want == "") || !strings.Contains(st.Reason, tc.want) || len(st.Reason) > 120 {
			t.Errorf("%s: IPv6 %v, %+v", name, n.EnableIPv6, st)
		}
	}
}

// Also an existing IPv6 network is warned about while the filter is remembered as off.
func TestIPv6FilterRememberedWarns(t *testing.T) {
	host := useHost(t)
	data := t.TempDir()
	d := &v6docker{}
	same := func(dp *Deps) { dp.Data = data }
	ensure(t, newV6(t, d, true, same))
	d.stopped = true
	host["/etc/docker/daemon.json"] = `{"ip6tables":false}`
	newV6(t, d, false, same)
	delete(host, "/etc/docker/daemon.json")
	h := newV6(t, d, false, same)
	ensure(t, h)
	if st := h.ipv6Status(); st == nil || !st.On || !strings.Contains(st.Reason, "restart Docker") {
		t.Errorf("%+v", st)
	}
}

// A record that cannot be read, or one that cannot be written, refuses.
func TestIPv6FilterRecordThatCannotBeUsed(t *testing.T) {
	for name, tc := range map[string]struct {
		off    bool
		record func(data string) string
	}{
		"not JSON": {record: func(d string) string {
			_ = os.WriteFile(filepath.Join(d, "ipv6-filter.json"), []byte("{"), 0o600)
			return d
		}},
		"an unknown one": {record: func(d string) string {
			_ = os.WriteFile(filepath.Join(d, "ipv6-filter.json"), []byte(`{}`), 0o600)
			return d
		}},
		"a directory":    {record: func(d string) string { _ = os.Mkdir(filepath.Join(d, "ipv6-filter.json"), 0o700); return d }},
		"no data folder": {record: func(string) string { return "" }},
		"not writable":   {off: true, record: func(d string) string { return filepath.Join(d, "gone") }},
	} {
		host := useHost(t)
		data := tc.record(t.TempDir())
		d := &v6docker{}
		same := func(dp *Deps) { dp.Data = data }
		if tc.off {
			host["/etc/docker/daemon.json"] = `{"ip6tables":false}`
		}
		h := newV6(t, d, !tc.off, same) // with the file off: seen, not yet decided
		delete(host, "/etc/docker/daemon.json")
		h.AppIPv6 = true
		if n := ensure(t, h); n.EnableIPv6 {
			t.Errorf("%s: IPv6 is on", name)
		}
		if st := h.ipv6Status(); !strings.Contains(st.Reason, "ipv6-filter.json") {
			t.Errorf("%s: %+v", name, st)
		}
	}
}

// A link that was switched to an older file is a change.
func TestOSFilesChangedSeesASwitchedLink(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "old"), filepath.Join(dir, "link")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old, err := osFiles{}.Changed(target)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if got, err := (osFiles{}).Changed(link); err != nil || !got.After(old) {
		t.Errorf("the link's own change is missed: %v, %v %v", got, old, err)
	}
}

// What appears while ServerDock runs is kept too, not only what was there at its start.
func TestIPv6FilterSeenOffWhileRunning(t *testing.T) {
	host := useHost(t)
	data := t.TempDir()
	same := func(dp *Deps) { dp.Data = data }
	h := newV6(t, &v6docker{}, true, same) // a clean start, decided for IPv6
	host["/etc/docker/daemon.json"] = `{"ip6tables":false}`
	if n := ensure(t, h); n.EnableIPv6 {
		t.Fatalf("%+v", n)
	}
	delete(host, "/etc/docker/daemon.json")
	h = newV6(t, &v6docker{}, true, same)
	if n := ensure(t, h); n.EnableIPv6 || !strings.Contains(h.ipv6Status().Reason, "restart Docker") {
		t.Errorf("not remembered: %+v %+v", n, h.ipv6Status())
	}
}

// A normal server gets no record: the units as packaged, a daemon.json that is absent or just
// being written, Docker not installed, or installed while ServerDock runs.
func TestIPv6NoFilterRecordOnANormalServer(t *testing.T) {
	const unit, daemon = "/lib/systemd/system/docker.service", "/etc/docker/daemon.json"
	packaged := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "checks", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	sysconfig := map[string]string{
		"/etc/sysconfig/docker":         "# /etc/sysconfig/docker\n\nOPTIONS='--selinux-enabled --log-driver=journald --live-restore'\n",
		"/etc/sysconfig/docker-storage": "DOCKER_STORAGE_OPTIONS=\n",
		"/etc/sysconfig/docker-network": "DOCKER_NETWORK_OPTIONS=\n",
	}
	for name, tc := range map[string]struct {
		unit  string
		files map[string]string
		later string // the unit that appears while ServerDock runs
		on    bool
	}{
		"docker-ce on Ubuntu":            {unit: "docker-ce-noble.service", on: true},
		"docker.io on Ubuntu":            {unit: "docker.io-noble.service", on: true},
		"moby-engine on Fedora":          {unit: "moby-engine-fedora.service", files: sysconfig, on: true},
		"an empty daemon.json":           {unit: "docker-ce-noble.service", files: map[string]string{daemon: ""}, on: true},
		"no Docker unit":                 {},
		"Docker installed while running": {later: "docker-ce-noble.service", on: true},
	} {
		host := useHost(t)
		delete(host, unit)
		if tc.unit != "" {
			host[unit] = packaged(tc.unit)
		}
		maps.Copy(host, tc.files)
		data := t.TempDir()
		h := newV6(t, &v6docker{}, tc.later == "", func(dp *Deps) { dp.Data = data })
		if tc.later != "" {
			host[unit] = packaged(tc.later)
			h.AppIPv6 = true
		}
		if n := ensure(t, h); n.EnableIPv6 != tc.on {
			t.Errorf("%s: IPv6 %v, %+v", name, n.EnableIPv6, h.ipv6Status())
		}
		if _, err := os.Stat(filepath.Join(data, "ipv6-filter.json")); !os.IsNotExist(err) {
			t.Errorf("%s: a record was made (%v)", name, err)
		}
	}
}
