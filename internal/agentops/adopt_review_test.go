package agentops

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func masking(env ...string) masker {
	_, hide, _ := judgeEnv(env, nil)
	return hide
}

// A variable whose name holds its own value made the masked text grow with every variable.
func TestAdoptMaskingDoesNotGrow(t *testing.T) {
	var env []string
	for i := range 40 {
		env = append(env, fmt.Sprintf("%s%d=aaaa", strings.Repeat("a", 120), i))
	}
	got, _ := masking(env...).mask(strings.Repeat("a", 64), false)
	if len(got) > 16*200 || strings.Count(got, "[value of ") > 16 {
		t.Fatalf("%d bytes", len(got))
	}
}

// The forms a command repeats a value in: nothing of it is shown.
func TestAdoptMaskingKnowsTheFormsOfAValue(t *testing.T) {
	for _, tc := range []struct{ env, arg, secret string }{
		{"P=p@ss/word1", "--x=p%40ss%2Fword1", "word1"},
		{"P=p@ss word1", "--x=p%40ss+word1", "word1"},
		{"DATABASE_URL=postgres://u:hunter2xyz@db/x", "--password=hunter2xyz", "hunter2"},
		{"P=trailing-newline-value\n", "--x=trailing-newline-value", "newline-value"},
		{"OPTS=--db postgres://u:hunter3xyz@db/x -v", "--x=hunter3xyz", "hunter3"},
		// Two values that overlap leave no piece of either.
		{"A=abcdefgh\nB=efghijkl", "x-abcdefghijkl-y", "ijkl"},
	} {
		env := []string{tc.env}
		if strings.HasPrefix(tc.env, "A=") {
			env = strings.Split(tc.env, "\n")
		}
		if got, _ := masking(env...).mask(tc.arg, false); strings.Contains(got, tc.secret) {
			t.Errorf("%q in %q: %q", tc.env, tc.arg, got)
		}
	}
}

// What looks like a secret and is no variable's value is hidden, and said where.
func TestAdoptHidesWhatLooksLikeASecret(t *testing.T) {
	const s = "Zz9typed"
	for _, argv := range [][]string{
		{"run", "--password=" + s}, {"run", "--token", s}, {"run", "--api-key", s}, {"PGPASSWORD=" + s, "pg_isready"},
		{"sh", "-c", "exec app --client-secret " + s + " -v"}, {"sh", "-c", "AUTH_TOKEN='" + s + " x' exec app"},
		{"connect", "amqp://user:" + s + "@mq:5672/v"}, {"curl", "-H", "Authorization: Bearer " + s},
	} {
		got, hidden := masker(nil).argv(argv)
		if len(hidden) != 1 || strings.Contains(strings.Join(got, " "), s) {
			t.Errorf("%q: %q %v", argv, got, hidden)
		}
	}
	for _, argv := range [][]string{
		{"serve", "--port", "8080"}, {"sh", "-c", `redis-cli --pass "$REDIS_PASSWORD"`}, {"app", "--password", "--verbose"},
		{"http://authhost:8080/x"}, {"--keepalive=30", "x@y"},
	} {
		got, hidden := masker(nil).argv(argv)
		if argv[0] == "--keepalive=30" { // "keep" is no secret word
			if len(hidden) != 0 {
				t.Errorf("%q: %q", argv, got)
			}
			continue
		}
		if len(hidden) != 0 || !slices.Equal(got, argv) {
			t.Errorf("%q: %q %v", argv, got, hidden)
		}
	}
	m := adoptFixture(t)
	sub(m, "Config")["Cmd"] = []any{"run", "--password=" + s}
	sub(m, "Config")["Healthcheck"] = map[string]any{"Test": []any{"CMD-SHELL", "PASSWORD=" + s + " check"}}
	c := judgeFixture(t, m, adoptImage, adoptDefaults)
	if b, _ := json.Marshal(c); strings.Contains(string(b), s) {
		t.Fatalf("shown: %s", b)
	}
	if want := []AdoptHidden{{"healthcheck", 0}, {"command", 1}}; !slices.Equal(c.Hidden, want) {
		t.Fatalf("%v", c.Hidden)
	}
}

// What a person confirms is all of the argument.
func TestAdoptShowsAnArgumentWholeOrRefusesIt(t *testing.T) {
	long := strings.Repeat("x ", 300) + "the-end"
	for _, tc := range []struct {
		arg     string
		refused bool
	}{
		{long, false}, {strings.Repeat("x", policy.MaxCommandArg+1), true}, {"ab\u202Ecd", true}, {"ab\u0085cd", true},
	} {
		m := adoptFixture(t)
		sub(m, "Config")["Cmd"] = []any{tc.arg}
		c := judgeFixture(t, m, adoptImage, adoptDefaults)
		if (len(c.Refused) > 0) != tc.refused || (!tc.refused && c.Command[0] != tc.arg) {
			t.Errorf("%.20q: refused %v", tc.arg, c.Refused)
		}
	}
}

// Docker drops the image's command when the entrypoint is said, the image's own included.
func TestAdoptARemovedImageCommandIsSaid(t *testing.T) {
	img := adoptImage
	img.Entrypoint, img.Cmd = []string{"/entry"}, []string{"serve"}
	m := adoptFixture(t)
	cfg := sub(m, "Config")
	cfg["Entrypoint"], cfg["Cmd"] = []any{"/entry"}, nil
	if c := judgeFixture(t, m, img, adoptDefaults); !slices.Equal(c.Entrypoint, []string{"/entry"}) || c.Command != nil {
		t.Fatalf("%v %v %v", c.Entrypoint, c.Command, c.Refused)
	}
}

func TestAdoptARemovedImageVariableIsRefused(t *testing.T) {
	for name, env := range map[string][]string{"a bare name": {"MODE"}, "not there": {}} {
		out, _, _ := judgeEnv(env, []string{"MODE=prod"})
		if len(out) != 1 || out[0].Name != "MODE" || !strings.Contains(out[0].Problem, "removed") {
			t.Errorf("%s: %+v", name, out)
		}
	}
}

func TestAdoptCarriesTheStartInterval(t *testing.T) {
	m := adoptFixture(t)
	sub(m, "Config")["Healthcheck"] = map[string]any{"Test": []any{"CMD", "ok"}, "StartInterval": 2000000000}
	if c := judgeFixture(t, m, adoptImage, adoptDefaults); c.Health == nil || c.Health.StartIntervalNS != 2e9 || len(c.Refused) != 0 {
		t.Fatalf("%+v %v", c.Health, c.Refused)
	}
}

// Who else has the data: only a reader above, outside the adoption, does not refuse it.
func TestAdoptSharing(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"top/data/public"} {
		if err := os.MkdirAll(filepath.Join(root, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	at := func(p string, rw bool) map[string]any {
		m := bindMount(filepath.Join(root, p), "/x")
		m["RW"] = rw
		return m
	}
	for name, tc := range map[string]struct {
		peer                      map[string]any
		chosen                    bool
		shared, readBy, unchecked bool
	}{
		"reads above":           {peer: at("top", false), readBy: true},
		"writes above":          {peer: at("top", true), shared: true},
		"reads above, adopted":  {peer: at("top", false), chosen: true, shared: true},
		"reads the same":        {peer: at("top/data", false), shared: true},
		"reads below":           {peer: at("top/data/public", false), shared: true},
		"a path that is unseen": {peer: at("private/link", true), unchecked: true},
		"elsewhere":             {peer: volumeMount("v", "/x")},
	} {
		d := newAdoptDocker()
		d.volumes["v"] = map[string]any{"Driver": "local"}
		d.container(t, 'a', "app", []any{at("top/data", true)}, nil)
		d.container(t, 'b', "other", []any{tc.peer}, nil)
		ids := []byte{'a'}
		if tc.chosen {
			ids = append(ids, 'b')
		}
		m := read(t, d, ids...)[0].Mounts[0]
		if (len(m.SharedWith) > 0) != tc.shared || (len(m.ReadBy) > 0) != tc.readBy || (len(m.Unchecked) > 0) != tc.unchecked {
			t.Errorf("%s: shared %v, read by %v, unchecked %v", name, m.SharedWith, m.ReadBy, m.Unchecked)
		}
	}
}

func TestAdoptLeavesOutTheClockSetting(t *testing.T) {
	d := newAdoptDocker()
	ro := bindMount("/etc/localtime", "/etc/localtime")
	ro["RW"] = false
	d.container(t, 'a', "app", []any{ro, bindMount("/etc/timezone", "/etc/timezone"), bindMount("/etc/localtime", "/etc/other")}, nil)
	d.container(t, 'b', "neighbour", []any{bindMount("/etc/localtime", "/etc/localtime")}, nil)
	c := read(t, d, 'a')[0]
	if len(c.Drops) != 1 || c.Drops[0].Key != "host_time" || !slices.Equal(c.Drops[0].Names, []string{"/etc/localtime", "/etc/timezone"}) {
		t.Fatalf("%+v", c.Drops)
	}
	// Another target is a mount like any other.
	if len(c.Mounts) != 1 || c.Mounts[0].Target != "/etc/other" {
		t.Fatalf("%+v", c.Mounts)
	}
}

func TestAdoptDoesNotWaitForAHungDisk(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	hang := make(chan struct{})
	defer close(hang)
	if _, err := onDisk(ctx, func() (int, error) { <-hang; return 1, nil }); err == nil {
		t.Fatal("waited")
	}
}

// Single rules, each with the smallest container that meets it.
func TestAdoptSingleRules(t *testing.T) {
	refusedFor := func(c AdoptContainer, want string) bool {
		return slices.ContainsFunc(c.Refused, func(f AdoptFinding) bool { return strings.Contains(f.Field+": "+f.Reason, want) })
	}
	for name, tc := range map[string]struct {
		set  func(m map[string]any)
		want string
	}{
		"paused":     {func(m map[string]any) { sub(m, "State")["Status"] = "paused" }, "state: it is paused"},
		"restarting": {func(m map[string]any) { sub(m, "State")["Status"] = "restarting" }, "state: it is restarting"},
		"swarm": {func(m map[string]any) {
			sub(m, "Config")["Labels"] = map[string]any{"com.docker.swarm.service.id": "x"}
		}, "Swarm"},
		"kubernetes":       {func(m map[string]any) { sub(m, "Config")["Labels"] = map[string]any{"io.kubernetes.pod.name": "x"} }, "Kubernetes"},
		"swap with memory": {func(m map[string]any) { h := sub(m, "HostConfig"); h["Memory"], h["MemorySwap"] = 64<<20, 100<<20 }, "swap"},
		"variables too large": {func(m map[string]any) {
			sub(m, "Config")["Env"] = []any{"A=" + strings.Repeat("v", 13<<10), "B=" + strings.Repeat("w", 13<<10), adoptImage.Env[0]}
		}, "together too large"},
	} {
		m := adoptFixture(t)
		tc.set(m)
		if c := judgeFixture(t, m, adoptImage, adoptDefaults); !refusedFor(c, tc.want) {
			t.Errorf("%s: %v", name, c.Refused)
		}
	}

	dir, err := os.MkdirTemp("", "sd44")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	d := newAdoptDocker()
	d.networks[adoptID('1')] = map[string]any{"Id": adoptID('1'), "Name": "sd", "Driver": "bridge", "Labels": map[string]any{"serverdock.instance": "x"}}
	d.networks[adoptID('2')] = map[string]any{"Id": adoptID('2'), "Name": "n", "Driver": "bridge"}
	shared := bindMount(dir, "/shared")
	shared["Propagation"] = "rshared"
	d.container(t, 'a', "app", []any{bindMount(sock, "/s.sock"), shared}, map[string]any{
		"sd": map[string]any{"NetworkID": adoptID('1')},
		"n":  map[string]any{"NetworkID": adoptID('2'), "Links": []any{"a:b"}, "DriverOpts": map[string]any{"x": "y"}},
	})
	c := read(t, d, 'a')[0]
	for _, want := range []string{"ServerDock install", "links are not supported", "driver options"} {
		if !refusedFor(c, want) {
			t.Errorf("no %q: %v", want, c.Refused)
		}
	}
	for target, want := range map[string]string{"/s.sock": "socket", "/shared": "propagation"} {
		if m := mountAt(t, c, target); !strings.Contains(m.Refused, want) {
			t.Errorf("%s: %q", target, m.Refused)
		}
	}
}

func TestAdoptReadRefusesAnAnswerInAnotherOrder(t *testing.T) {
	reply, _ := json.Marshal(AdoptReadResult{Containers: []AdoptContainer{{ID: adoptID('b')}, {ID: adoptID('a')}}})
	if _, err := NewClient(&stub{result: reply}).AdoptRead(context.Background(), []AdoptRef{{ID: adoptID('a'), Created: 1}, {ID: adoptID('b'), Created: 1}}); err == nil {
		t.Fatal("accepted")
	}
}
