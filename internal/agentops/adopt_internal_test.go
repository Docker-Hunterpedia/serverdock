package agentops

import (
	"archive/tar"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// The fixture is what Docker 29 answered for "docker run -d alpine sleep 100".
func adoptFixture(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("testdata/adopt_inspect.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := decodeNumbers(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

var (
	adoptImage    = imageConfig{Env: []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}, Cmd: []string{"/bin/sh"}, WorkingDir: "/"}
	adoptDefaults = dockerapi.AdoptDefaults{LoggingDriver: "json-file", DefaultRuntime: "runc", CgroupVersion: "1"}
)

func judgeFixture(t *testing.T, m map[string]any, img imageConfig, def dockerapi.AdoptDefaults) AdoptContainer {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	in, err := parseInspect(b)
	if err != nil {
		t.Fatal(err)
	}
	c := judgeContainer(in, img, def)
	c.Networks = nil
	return c
}

func sub(m map[string]any, k string) map[string]any { return m[k].(map[string]any) }

func refusedFields(c AdoptContainer) []string {
	var out []string
	for _, f := range c.Refused {
		out = append(out, f.Field)
	}
	return out
}

func dropKeys(c AdoptContainer) []string {
	var out []string
	for _, d := range c.Drops {
		out = append(out, d.Key)
	}
	return out
}

func TestAdoptTheDefaultContainerIsTaken(t *testing.T) {
	c := judgeFixture(t, adoptFixture(t), adoptImage, adoptDefaults)
	if len(c.Refused) != 0 || len(c.Drops) != 0 {
		t.Fatalf("refused %v, drops %v", c.Refused, c.Drops)
	}
	if !slices.Equal(c.Command, []string{"sleep", "100"}) || c.Restart != "no" || c.StopGraceS != -1 || c.MemoryB != 0 || c.ShmB != 0 {
		t.Fatalf("%+v", c)
	}
}

// Every field of HostConfig with a value that is not Docker's default: refused, unless it has a
// place in ServerDock or is one that is confirmed by itself. A field the table does not know is
// refused like any other.
func TestAdoptEveryHostConfigFieldIsJudged(t *testing.T) {
	const refused, mapped, ignored = "refused", "mapped", "ignored"
	l := func(v ...any) []any { return v }
	obj := func(k string, v any) map[string]any { return map[string]any{k: v} }
	cases := []struct {
		field string
		value any
		want  string
	}{
		{"AutoRemove", true, refused}, {"Annotations", obj("a", "b"), refused}, {"BlkioWeight", 100, refused},
		{"BlkioWeightDevice", l(obj("Path", "/dev/sda")), refused}, {"BlkioDeviceReadBps", l(obj("Path", "/dev/sda")), refused},
		{"BlkioDeviceReadIOps", l(obj("Path", "/dev/sda")), refused}, {"BlkioDeviceWriteBps", l(obj("Path", "/dev/sda")), refused},
		{"BlkioDeviceWriteIOps", l(obj("Path", "/dev/sda")), refused}, {"CapAdd", l("SYS_ADMIN"), refused},
		{"CapDrop", l("ALL"), "cap_drop"}, {"Cgroup", "x", refused}, {"CgroupParent", "x", refused}, {"CgroupnsMode", "container:x", refused},
		{"CpuCount", 1, refused}, {"CpuPercent", 1, refused}, {"CpuPeriod", 1000, refused}, {"CpuQuota", 1000, refused},
		{"CpuRealtimePeriod", 1, refused}, {"CpuRealtimeRuntime", 1, refused}, {"CpuShares", 512, refused},
		{"CpusetCpus", "0", refused}, {"CpusetMems", "0", refused}, {"DeviceCgroupRules", l("c 1:3 rmw"), refused},
		{"DeviceRequests", l(obj("Driver", "nvidia")), refused}, {"Devices", l(obj("PathOnHost", "/dev/x")), refused},
		{"Dns", l("1.1.1.1"), refused}, {"DnsOptions", l("ndots:1"), refused}, {"DnsSearch", l("example.org"), refused},
		{"ExtraHosts", l("a:1.2.3.4"), refused}, {"GroupAdd", l("docker"), refused}, {"IOMaximumBandwidth", 1, refused},
		{"IOMaximumIOps", 1, refused}, {"IpcMode", "host", refused}, {"Isolation", "hyperv", refused}, {"KernelMemoryTCP", 1, refused},
		{"Links", l("/a:/b/a"), refused}, {"LogConfig", map[string]any{"Type": "syslog", "Config": obj("tag", "x")}, "log_options"},
		{"MaskedPaths", l(), refused}, {"ReadonlyPaths", l(), refused}, {"Memory", 64 << 20, mapped}, {"MemoryReservation", 1 << 20, refused},
		{"MemorySwap", -1, refused}, {"MemorySwappiness", 10, refused}, {"NanoCpus", 500000000, mapped},
		{"NetworkMode", "host", refused}, {"OomKillDisable", true, refused}, {"OomScoreAdj", -500, refused},
		{"PidMode", "host", refused}, {"PidsLimit", 100, refused}, {"PortBindings", obj("80/tcp", l(obj("HostPort", "8080"))), mapped},
		{"Privileged", true, refused}, {"PublishAllPorts", true, refused}, {"ReadonlyRootfs", true, "read_only"},
		{"RestartPolicy", map[string]any{"Name": "always", "MaximumRetryCount": 0}, mapped}, {"Runtime", "sysbox-runc", refused},
		{"SecurityOpt", l("seccomp=unconfined"), refused}, {"ShmSize", 128 << 20, mapped}, {"StorageOpt", obj("size", "1G"), refused},
		{"Sysctls", obj("net.core.somaxconn", "1"), refused}, {"Tmpfs", obj("/run", ""), refused}, {"UTSMode", "host", refused},
		{"Ulimits", l(obj("Name", "nofile")), refused}, {"UsernsMode", "host", refused}, {"VolumeDriver", "rclone", refused},
		{"VolumesFrom", l("other"), refused}, {"Init", true, mapped},
		// Judged with the mounts (Binds, Mounts) or nothing of the container.
		{"Binds", l("v:/data"), ignored}, {"Mounts", l(obj("Type", "volume")), ignored},
		{"ConsoleSize", l(50, 120), ignored}, {"ContainerIDFile", "/tmp/cid", ignored},
		{"SomethingNewInDocker", "on", refused},
	}
	covered := map[string]bool{}
	for _, tc := range cases {
		covered[tc.field] = true
		m := adoptFixture(t)
		sub(m, "HostConfig")[tc.field] = tc.value
		c := judgeFixture(t, m, adoptImage, adoptDefaults)
		var bad bool
		switch tc.want {
		case refused:
			bad = !slices.Contains(refusedFields(c), tc.field) && !(tc.field == "LogConfig")
		case mapped, ignored:
			bad = len(c.Refused) != 0 || len(c.Drops) != 0
		default:
			bad = len(c.Refused) != 0 || !slices.Equal(dropKeys(c), []string{tc.want})
		}
		if bad {
			t.Errorf("%s = %v: want %s, got refused %v drops %v", tc.field, tc.value, tc.want, c.Refused, c.Drops)
		}
	}
	for k := range sub(adoptFixture(t), "HostConfig") {
		if !covered[k] {
			t.Errorf("Docker's HostConfig.%s is not in the table", k)
		}
	}
}

func TestAdoptEveryConfigFieldIsJudged(t *testing.T) {
	cases := []struct {
		field   string
		value   any
		refused bool
		drop    string
	}{
		{field: "Domainname", value: "example.org", refused: true}, {field: "MacAddress", value: "02:00:00:00:00:01", refused: true},
		{field: "NetworkDisabled", value: true, refused: true}, {field: "StopSignal", value: "SIGQUIT", refused: true},
		{field: "Shell", value: []any{"/bin/bash", "-c"}, refused: true}, {field: "StopTimeout", value: 301, refused: true},
		{field: "User", value: "a b", refused: true}, {field: "WorkingDir", value: "rel", refused: true},
		{field: "Entrypoint", value: []any{"a\nb"}, refused: true}, {field: "Cmd", value: []any{"a\nb"}, refused: true},
		{field: "SomethingNew", value: 1, refused: true},
		{field: "Hostname", value: "my-host", drop: "hostname"}, {field: "Labels", value: map[string]any{"traefik.enable": "true"}, drop: "labels"},
		{field: "StopTimeout", value: 30}, {field: "Tty", value: true}, {field: "OpenStdin", value: true},
		{field: "AttachStdin", value: true}, {field: "ExposedPorts", value: map[string]any{"80/tcp": map[string]any{}}},
	}
	covered := map[string]bool{"Env": true, "Image": true, "Healthcheck": true, "AttachStdout": true, "AttachStderr": true, "StdinOnce": true, "Volumes": true}
	for _, tc := range cases {
		covered[tc.field] = true
		m := adoptFixture(t)
		sub(m, "Config")[tc.field] = tc.value
		c := judgeFixture(t, m, adoptImage, adoptDefaults)
		got := slices.Contains(refusedFields(c), tc.field)
		if got != tc.refused || (!tc.refused && len(c.Refused) != 0) || (tc.drop != "" && !slices.Equal(dropKeys(c), []string{tc.drop})) || (tc.drop == "" && len(c.Drops) != 0) {
			t.Errorf("%s = %v: refused %v drops %v", tc.field, tc.value, c.Refused, c.Drops)
		}
	}
	for k := range sub(adoptFixture(t), "Config") {
		if !covered[k] {
			t.Errorf("Docker's Config.%s is not in the table", k)
		}
	}
}

func TestAdoptSecurityOptions(t *testing.T) {
	for _, tc := range []struct {
		opt           string
		refused, nnp  bool
		confirmNeeded bool
	}{
		{opt: "no-new-privileges", nnp: true}, {opt: "no-new-privileges:true", nnp: true}, {opt: "no-new-privileges=false"},
		{opt: "apparmor=docker-default"}, {opt: "seccomp={\"defaultAction\":\"SCMP_ACT_ALLOW\"}", confirmNeeded: true},
		{opt: "apparmor=my-profile", confirmNeeded: true}, {opt: "seccomp=unconfined", refused: true},
		{opt: "apparmor:unconfined", refused: true}, {opt: "label=disable", refused: true}, {opt: "systempaths=unconfined", refused: true},
		{opt: "something=else", refused: true},
	} {
		m := adoptFixture(t)
		sub(m, "HostConfig")["SecurityOpt"] = []any{tc.opt}
		c := judgeFixture(t, m, adoptImage, adoptDefaults)
		if (len(c.Refused) > 0) != tc.refused || c.NoNewPrivs != tc.nnp || (len(c.Drops) > 0) != tc.confirmNeeded {
			t.Errorf("%s: refused %v nnp %v drops %v", tc.opt, c.Refused, c.NoNewPrivs, c.Drops)
		}
		if b, _ := json.Marshal(c); strings.Contains(string(b), "SCMP_ACT_ALLOW") {
			t.Errorf("a profile is shown by name only: %s", b)
		}
	}
}

// The host's cgroup namespace is the default only where the server has cgroup v1.
func TestAdoptCgroupNamespaceFollowsTheServer(t *testing.T) {
	def := adoptDefaults
	def.CgroupVersion = "2"
	m := adoptFixture(t) // CgroupnsMode "host", recorded on cgroup v1
	if c := judgeFixture(t, m, adoptImage, def); !slices.Contains(refusedFields(c), "CgroupnsMode") {
		t.Fatalf("%v", c.Refused)
	}
}

func TestAdoptCommandEntrypointAndHealthCheckAgainstTheImage(t *testing.T) {
	img := adoptImage
	img.Entrypoint, img.Cmd = []string{"/entry"}, []string{"serve"}
	img.Healthcheck = &healthJSON{Test: []string{"CMD", "ok"}, Interval: 5e9}
	with := func(entry, cmd []any, health any) AdoptContainer {
		m := adoptFixture(t)
		cfg := sub(m, "Config")
		cfg["Entrypoint"], cfg["Cmd"] = entry, cmd
		if health != nil {
			cfg["Healthcheck"] = health
		}
		return judgeFixture(t, m, img, adoptDefaults)
	}
	same := map[string]any{"Test": []any{"CMD", "ok"}, "Interval": 5000000000}
	if c := with([]any{"/entry"}, []any{"serve"}, same); c.Entrypoint != nil || c.Command != nil || c.Health != nil || len(c.Refused) != 0 {
		t.Fatalf("the image's own is not carried: %+v", c)
	}
	// An own entrypoint drops the image's command, so both are said.
	if c := with([]any{"/other"}, []any{"serve"}, nil); !slices.Equal(c.Entrypoint, []string{"/other"}) || !slices.Equal(c.Command, []string{"serve"}) {
		t.Fatalf("%v %v", c.Entrypoint, c.Command)
	}
	if c := with(nil, []any{"serve"}, nil); !slices.Contains(refusedFields(c), "Entrypoint") {
		t.Fatalf("a removed entrypoint: %v", c.Refused)
	}
	c := with([]any{"/entry"}, []any{"serve"}, map[string]any{"Test": []any{"CMD-SHELL", "curl localhost"}, "Retries": 3})
	if c.Health == nil || c.Health.Shell != "curl localhost" || c.Health.Retries != 3 {
		t.Fatalf("%+v", c.Health)
	}
	if c := with([]any{"/entry"}, []any{"serve"}, map[string]any{"Test": []any{"NONE"}}); c.Health == nil || !c.Health.Disabled {
		t.Fatalf("%+v", c.Health)
	}
}

// A variable's value is nowhere in the answer: not where it is a variable, not where the same
// text is in the command, the entrypoint or the health check, and not in a reason.
func TestAdoptNoValueInTheAnswer(t *testing.T) {
	const marker, inImage = "S3cr3t-marker-7f31", "from-the-image-value"
	img := adoptImage
	img.Env = append(slices.Clone(img.Env), "PUBLIC="+inImage)
	m := adoptFixture(t)
	cfg := sub(m, "Config")
	cfg["Env"] = []any{"PASSWORD=" + marker, "DSN=db://u:" + marker + "@h/x", "PUBLIC=" + inImage, "PIN=4711", "BAD=" + marker + "\x00", img.Env[0]}
	cfg["Entrypoint"] = []any{"/bin/" + marker}
	cfg["Cmd"] = []any{"--password=" + marker, "--url", "db://u:" + marker + "@h/x", "--multi\n" + marker, "$(" + marker + ")"}
	cfg["Healthcheck"] = map[string]any{"Test": []any{"CMD-SHELL", "check -p " + marker + "\nsecond"}}
	c := judgeFixture(t, m, img, adoptDefaults)
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), marker) {
		t.Fatalf("a value is in the answer: %s", b)
	}
	if len(c.Refused) == 0 || c.Command[0] != "--password=[value of PASSWORD]" || c.Command[2] != "[value of DSN]" {
		t.Fatalf("%v %v", c.Command, c.Refused)
	}
	var states []string
	for _, e := range c.Env {
		switch {
		case e.Problem != "":
			states = append(states, e.Name+":problem")
		case e.FromImage:
			states = append(states, e.Name+":image")
		case e.Short:
			states = append(states, e.Name+":short")
		default:
			states = append(states, e.Name)
		}
	}
	if want := []string{"PASSWORD", "DSN", "PUBLIC:image", "PIN:short", "BAD:problem", "PATH:image"}; !slices.Equal(states, want) {
		t.Fatalf("%v, want %v", states, want)
	}
}

func TestAdoptTooManyVariables(t *testing.T) {
	m := adoptFixture(t)
	var env []any
	for i := range 101 {
		env = append(env, "V"+strings.Repeat("x", i)+"=1")
	}
	sub(m, "Config")["Env"] = env
	if c := judgeFixture(t, m, adoptImage, adoptDefaults); !slices.Contains(refusedFields(c), "Env") {
		t.Fatalf("%v", c.Refused)
	}
}

// ---- adopt_read against a Docker that answers ----

type adoptDocker struct {
	files      map[string]string         // what the archive call gives, by path
	containers map[string]map[string]any // by id: inspect answers
	volumes    map[string]map[string]any
	networks   map[string]map[string]any
	changes    []map[string]any
	noImages   bool                      // the images were removed
	services   map[string]map[string]any // Swarm services by id (old_values)
	cgroup     string                    // the cgroup version of /info, "1" when empty
}

func (d *adoptDocker) serve(t *testing.T) *dockerapi.Client {
	t.Helper()
	version := regexp.MustCompile(`^/v[0-9.]+`)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := version.ReplaceAllString(r.URL.Path, "")
		if r.URL.Path == "/_ping" {
			w.Header().Set("API-Version", "1.47")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead { // HEAD: what a path is
			t.Errorf("adopt_read sent %s %s: it only reads", r.Method, p)
		}
		parts := strings.Split(strings.Trim(p, "/"), "/")
		var v any
		if strings.HasSuffix(p, "/archive") {
			data, ok := d.files[r.URL.Query().Get("path")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString([]byte(`{}`)))
			tw := tar.NewWriter(w)
			_ = tw.WriteHeader(&tar.Header{Name: path.Base(r.URL.Query().Get("path")), Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(data))})
			_, _ = tw.Write([]byte(data))
			_ = tw.Close()
			return
		}
		switch {
		case p == "/info":
			v = map[string]any{"LoggingDriver": "json-file", "DefaultRuntime": "runc", "CgroupVersion": cmp.Or(d.cgroup, "1")}
		case len(parts) == 2 && parts[0] == "services":
			if s, ok := d.services[parts[1]]; ok {
				v = s
			}
		case p == "/containers/json":
			list := []any{}
			for id, c := range d.containers {
				state, _ := c["State"].(map[string]any)
				config, _ := c["Config"].(map[string]any)
				list = append(list, map[string]any{"Id": id, "Names": []any{c["Name"]}, "Mounts": c["Mounts"], "NetworkSettings": c["NetworkSettings"],
					"Labels": config["Labels"], "State": state["Status"], "ImageID": c["Image"]})
			}
			v = list
		case len(parts) == 3 && parts[2] == "changes":
			v = d.changes
		case len(parts) == 3 && parts[0] == "containers":
			if c, ok := d.containers[parts[1]]; ok {
				v = c
			}
		case len(parts) == 3 && parts[0] == "images" && !d.noImages:
			v = map[string]any{"Id": parts[1], "Config": map[string]any{"Cmd": []any{"/bin/sh"}, "Env": []any{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}}}
		case len(parts) == 2 && parts[0] == "volumes":
			if c, ok := d.volumes[parts[1]]; ok {
				v = c
			}
		case len(parts) == 2 && parts[0] == "networks":
			if c, ok := d.networks[parts[1]]; ok {
				v = c
			}
		}
		if v == nil {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"no such thing"}`)
			return
		}
		json.NewEncoder(w).Encode(v)
	})
	dir, err := os.MkdirTemp("", "sd44")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	c := dockerapi.New(l.Addr().String())
	t.Cleanup(c.Close)
	return c
}

func adoptID(c byte) string { return strings.Repeat(string(c), 64) }

// container is the fixture with an id, a name, mounts and networks.
func (d *adoptDocker) container(t *testing.T, id byte, name string, mounts []any, networks map[string]any) map[string]any {
	m := adoptFixture(t)
	m["Id"], m["Name"] = adoptID(id), "/"+name
	m["Mounts"] = mounts
	if networks == nil {
		networks = map[string]any{}
	}
	m["NetworkSettings"] = map[string]any{"Networks": networks}
	sub(m, "Config")["Hostname"] = adoptID(id)[:12]
	d.containers[adoptID(id)] = m
	return m
}

func volumeMount(name, target string) map[string]any {
	return map[string]any{"Type": "volume", "Name": name, "Source": "/var/lib/docker/volumes/" + name + "/_data", "Destination": target, "RW": true}
}

func bindMount(source, target string) map[string]any {
	return map[string]any{"Type": "bind", "Source": source, "Destination": target, "RW": true}
}

func read(t *testing.T, d *adoptDocker, ids ...byte) []AdoptContainer {
	t.Helper()
	a := &adopter{AdoptDeps{Docker: d.serve(t), Folder: func(p string) (string, error) {
		real, err := filepath.EvalSymlinks(p)
		if err != nil || strings.HasSuffix(real, "/denied") {
			return "", os.ErrPermission
		}
		return real, nil
	}}}
	var refs []AdoptRef
	for _, id := range ids {
		refs = append(refs, AdoptRef{ID: adoptID(id), Created: 1798171200})
	}
	for _, c := range d.containers {
		if _, ok := c["Created"].(string); ok {
			c["Created"] = "2026-12-25T04:00:00.5Z"
		}
	}
	raw, _ := json.Marshal(AdoptReadArgs{Containers: refs})
	out, err := a.read(context.Background(), raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out.(AdoptReadResult).Containers
}

func newAdoptDocker() *adoptDocker {
	return &adoptDocker{containers: map[string]map[string]any{}, volumes: map[string]map[string]any{}, networks: map[string]map[string]any{}}
}

func mountAt(t *testing.T, c AdoptContainer, target string) AdoptMount {
	t.Helper()
	for _, m := range c.Mounts {
		if m.Target == target {
			return m
		}
	}
	t.Fatalf("no mount at %s: %+v", target, c.Mounts)
	return AdoptMount{}
}

func TestAdoptReadMountsAndWhoSharesThem(t *testing.T) {
	root := t.TempDir()
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"own", "parent/child", "shared", "denied", "boundvol", "twice/in"} {
		if err := os.MkdirAll(filepath.Join(real, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name string, n int) string {
		p := filepath.Join(real, name)
		if err := os.WriteFile(p, make([]byte, n), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	small, large := write("small.conf", 100), write("large.conf", AdoptMaxFile+1)
	if err := os.Symlink(filepath.Join(real, "shared"), filepath.Join(real, "link")); err != nil {
		t.Fatal(err)
	}
	d := newAdoptDocker()
	local := map[string]any{"Driver": "local"}
	d.volumes["mine"], d.volumes["both"] = local, local
	d.volumes["nfs"] = map[string]any{"Driver": "local", "Options": map[string]any{"type": "nfs"}}
	d.volumes["plugin"] = map[string]any{"Driver": "rclone"}
	d.volumes["theirs"] = map[string]any{"Driver": "local", "Labels": map[string]any{"serverdock.instance": "x"}}
	d.volumes["alias"] = map[string]any{"Driver": "local", "Options": map[string]any{"o": "bind", "device": filepath.Join(real, "boundvol")}}
	mounts := []any{
		volumeMount("mine", "/mine"), volumeMount("both", "/both"), volumeMount("nfs", "/nfs"), volumeMount("plugin", "/plugin"),
		volumeMount("theirs", "/theirs"), bindMount(filepath.Join(real, "own"), "/own"), bindMount(filepath.Join(real, "parent"), "/parent"),
		bindMount(filepath.Join(real, "link"), "/link"), bindMount(filepath.Join(real, "denied"), "/denied"), bindMount(filepath.Join(real, "gone"), "/gone"),
		bindMount(filepath.Join(real, "boundvol"), "/boundvol"), bindMount(small, "/etc/small.conf"), bindMount(large, "/etc/large.conf"),
		map[string]any{"Type": "tmpfs", "Destination": "/tmpfs"},
		bindMount(filepath.Join(real, "twice"), "/twice"), bindMount(filepath.Join(real, "twice/in"), "/twice-in"),
	}
	d.container(t, 'a', "app", mounts, nil)
	d.container(t, 'b', "other", []any{volumeMount("both", "/x"), volumeMount("alias", "/y"),
		bindMount(filepath.Join(real, "parent/child"), "/c"), bindMount(filepath.Join(real, "shared"), "/s")}, nil)
	d.changes = []map[string]any{{"Path": "/etc"}, {"Path": "/etc/passwd"}, {"Path": "/mine"}, {"Path": "/mine/deep"}, {"Path": "/added"}}
	c := read(t, d, 'a')[0]
	for target, shared := range map[string]bool{"/both": true, "/parent": true, "/link": true, "/boundvol": true, "/mine": false, "/own": false, "/etc/small.conf": false} {
		m := mountAt(t, c, target)
		if (len(m.SharedWith) > 0) != shared {
			t.Errorf("%s shared with %v", target, m.SharedWith)
		}
		if !shared && m.Refused != "" {
			t.Errorf("%s refused: %s", target, m.Refused)
		}
	}
	for _, target := range []string{"/nfs", "/plugin", "/theirs", "/denied", "/gone", "/etc/large.conf", "/tmpfs", "/twice-in"} {
		if mountAt(t, c, target).Refused == "" {
			t.Errorf("%s is not refused", target)
		}
	}
	if m := mountAt(t, c, "/link"); m.Source != filepath.Join(real, "shared") {
		t.Errorf("the link is not followed: %s", m.Source)
	}
	if m := mountAt(t, c, "/etc/small.conf"); m.Kind != AdoptFile || m.FileBytes != 100 {
		t.Errorf("%+v", m)
	}
	if c.Changed != 2 { // /etc/passwd and /added
		t.Errorf("changed = %d", c.Changed)
	}
}

func TestAdoptReadRefusesMountOptions(t *testing.T) {
	for name, set := range map[string]func(hc map[string]any){
		"propagation in a bind": func(hc map[string]any) { hc["Binds"] = []any{"/a:/b:rshared"} },
		"subpath": func(hc map[string]any) {
			hc["Mounts"] = []any{map[string]any{"Type": "volume", "Source": "v", "Target": "/b", "VolumeOptions": map[string]any{"Subpath": "x"}}}
		},
		"driver of a mount": func(hc map[string]any) {
			hc["Mounts"] = []any{map[string]any{"Type": "volume", "VolumeOptions": map[string]any{"DriverConfig": map[string]any{"Name": "rclone"}}}}
		},
		"tmpfs options": func(hc map[string]any) {
			hc["Mounts"] = []any{map[string]any{"Type": "tmpfs", "TmpfsOptions": map[string]any{"SizeBytes": 1}}}
		},
		"non recursive": func(hc map[string]any) {
			hc["Mounts"] = []any{map[string]any{"Type": "bind", "BindOptions": map[string]any{"NonRecursive": true}}}
		},
	} {
		d := newAdoptDocker()
		set(sub(d.container(t, 'a', "app", []any{}, nil), "HostConfig"))
		if c := read(t, d, 'a')[0]; len(c.Refused) == 0 {
			t.Errorf("%s is not refused", name)
		}
	}
}

func TestAdoptReadNetworks(t *testing.T) {
	d := newAdoptDocker()
	d.networks["n1"] = map[string]any{"Id": "n1", "Driver": "bridge"}
	ep := func(id string, extra map[string]any) map[string]any {
		m := map[string]any{"NetworkID": adoptID(id[0])}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	d.networks[adoptID('1')] = map[string]any{"Id": adoptID('1'), "Name": "shop_default", "Driver": "bridge", "Internal": true}
	d.networks[adoptID('2')] = map[string]any{"Id": adoptID('2'), "Name": "lan", "Driver": "macvlan"}
	d.container(t, 'a', "app", []any{}, map[string]any{"shop_default": ep("1", map[string]any{"Aliases": []any{"app", adoptID('a')[:12]}})})
	d.container(t, 'b', "neighbour", []any{}, map[string]any{"shop_default": ep("1", nil)})
	d.container(t, 'c', "odd", []any{}, map[string]any{"lan": ep("2", map[string]any{"Aliases": []any{"db"}, "IPAMConfig": map[string]any{"IPv4Address": "10.0.0.2"}})})
	got := read(t, d, 'a', 'c')
	if a := got[0]; len(a.Refused) != 0 || len(a.Networks) != 1 || !a.Networks[0].Internal || !slices.Equal(a.Peers, []string{"neighbour"}) {
		t.Fatalf("%+v %v %v", a.Refused, a.Networks, a.Peers)
	}
	var reasons []string
	for _, f := range got[1].Refused {
		reasons = append(reasons, f.Reason)
	}
	for _, want := range []string{"alias", "fixed address", "driver"} {
		if !strings.Contains(strings.Join(reasons, "; "), want) {
			t.Errorf("no refusal about %s: %v", want, reasons)
		}
	}
}

func TestAdoptReadRefusesServerDockAndAChangedContainer(t *testing.T) {
	d := newAdoptDocker()
	sub(d.container(t, 'a', "ours", []any{}, nil), "Config")["Labels"] = map[string]any{"ServerDock.Service": "1"}
	d.container(t, 'b', "app", []any{}, nil)
	a := &adopter{AdoptDeps{Docker: d.serve(t), Folder: func(p string) (string, error) { return p, nil }}}
	d.containers[adoptID('b')]["Created"] = "2026-12-25T05:00:00Z"
	raw, _ := json.Marshal(AdoptReadArgs{Containers: []AdoptRef{{adoptID('a'), 0 + 1798171200}, {adoptID('b'), 1798171200}, {adoptID('e'), 1}}})
	d.containers[adoptID('a')]["Created"] = "2026-12-25T04:00:00Z"
	out, err := a.read(context.Background(), raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range out.(AdoptReadResult).Containers {
		// The first is there; the second was made again and the third is missing.
		if len(c.Refused) != 1 || c.ImageID != "" || c.Env != nil || c.Gone != (i > 0) {
			t.Errorf("container %d: %+v", i, c)
		}
	}
}

// Docker starts a container whose image was removed, so it is not gone: the way back needs to
// know whether it runs, since when and how long a stop takes.
func TestAdoptReadKnowsAContainerWithoutItsImage(t *testing.T) {
	d := newAdoptDocker()
	c := d.container(t, 'a', "app", []any{}, nil)
	sub(c, "Config")["StopTimeout"] = 30
	sub(c, "State")["StartedAt"] = "2026-12-25T01:00:00Z"
	d.noImages = true
	got := read(t, d, 'a')[0]
	if got.Gone || got.ImageID != "" || !got.Running || got.StartedAt == "" || got.StopGraceS != 30 || got.Name != "app" || len(got.Refused) != 1 || got.Env != nil {
		t.Errorf("%+v", got)
	}
}

func TestAdoptReadBoundsTheRequest(t *testing.T) {
	a := &adopter{}
	many := make([]AdoptRef, AdoptMaxRead+1)
	for i := range many {
		many[i] = AdoptRef{ID: strings.Repeat("0", 62) + string("0123456789abcdef"[i/16]) + string("0123456789abcdef"[i%16]), Created: 1}
	}
	for name, refs := range map[string][]AdoptRef{"none": nil, "too many": many, "twice": {{adoptID('a'), 1}, {adoptID('a'), 1}},
		"not an id": {{"../x", 1}}, "no time": {{adoptID('a'), 0}}} {
		raw, _ := json.Marshal(AdoptReadArgs{Containers: refs})
		if _, err := a.read(context.Background(), raw, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
