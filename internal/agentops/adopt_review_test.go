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
	got, _ := masking(env...).mask(strings.Repeat("a", 64), "")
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
		if got, _ := masking(env...).mask(tc.arg, ""); strings.Contains(got, tc.secret) {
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
	if want := []AdoptHidden{{"healthcheck", 0, 0, "PASSWORD"}, {"command", 1, 0, "--password"}}; !slices.Equal(c.Hidden, want) {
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

// The work and the answer stay small whatever the variables are: a value is looked for once,
// its hits are joined, and no more of a command is read than ServerDock takes.
func TestAdoptMaskingIsBounded(t *testing.T) {
	var same, pieces []string
	text := strings.Repeat("abcdefghij", 408)
	for i := range 200 {
		same = append(same, fmt.Sprintf("V%d=aaaa", i))
		pieces = append(pieces, fmt.Sprintf("P%d=%s", i, text[i%10:i%10+4+i%40]))
	}
	m := masking(same...)
	if len(m) != 1 || len(m.hits(strings.Repeat("a", policy.MaxCommandArg), "")) != 1 {
		t.Fatalf("%d values, %d hits", len(m), len(m.hits(strings.Repeat("a", policy.MaxCommandArg), "")))
	}
	// A value that overlaps itself is one hit that still names it, not one for every place.
	if got, _ := m.mask(strings.Repeat("a", 4000), ""); got != "[value of V0]" {
		t.Fatalf("%.80q", got)
	}
	if got, _ := masking(pieces...).mask(text, ""); len(got) > 2*len(text) {
		t.Fatalf("%d bytes", len(got))
	}
	argv := make([]string, adoptMaxArgs)
	for i := range argv {
		argv[i] = strings.Repeat("x", policy.MaxCommandArg)
	}
	out, _ := m.argv(argv)
	read := 0
	for _, a := range out {
		if a != "[too long]" {
			read += len(a)
		}
	}
	if read > policy.MaxCommandTotal {
		t.Fatalf("%d bytes were masked", read)
	}
}

// Only a variable's whole, exact value is its own: another form, or an overlap, is a hidden
// part, since $(NAME) would not give the same text back.
func TestAdoptOnlyAWholeValueStandsForItsVariable(t *testing.T) {
	for _, tc := range []struct {
		env   []string
		arg   string
		parts int
	}{
		{[]string{"P=hunter2xyz"}, "--x=hunter2xyz", 0},
		{[]string{"DATABASE_URL=postgres://u:hunter2xyz@db/x"}, "--x=postgres://u:hunter2xyz@db/x", 0},
		{[]string{"DATABASE_URL=postgres://u:hunter2xyz@db/x"}, "--x=hunter2xyz", 1},
		{[]string{"P=p@ss/word1"}, "--x=p%40ss%2Fword1", 1},
		{[]string{"P=padded-value\n"}, "--x=padded-value", 1},
		{[]string{"A=abcdefgh", "B=efghijkl"}, "--x=abcdefghijkl", 1},
		{[]string{"A=abab"}, "--x=ababab", 1},
		// The whole value of one variable is preferred to a form of another's.
		{[]string{"DATABASE_URL=postgres://u:hunter2xyz@db/x", "P=hunter2xyz"}, "--x=hunter2xyz", 0},
	} {
		got, parts := masking(tc.env...).mask(tc.arg, "")
		if len(parts) != tc.parts || got == tc.arg {
			t.Errorf("%q %q: %q %v", tc.env, tc.arg, got, parts)
		}
	}
}

// All of a secret is hidden, spaces, quotes and a leading "-" included.
func TestAdoptHidesAllOfASecret(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		rest []string // nothing of these may be shown
	}{
		{[]string{"--password=correct horse battery"}, []string{"correct", "horse", "battery"}},
		{[]string{`--password=ab"cdEFgh`}, []string{"cdEF"}},
		{[]string{`sh`, `-c`, `app --password=ab"cd EF"gh -v`}, []string{"cd EF", "gh -v\x00"}},
		{[]string{"--password=-Zz9typed"}, []string{"Zz9"}},
		{[]string{"--token", "-Zz9typed"}, []string{"Zz9"}},
		{[]string{"sh", "-c", "app --token -Zz9typed"}, []string{"Zz9"}},
		{[]string{"sh", "-c", "PASSWORD=-Zz9typed app"}, []string{"Zz9"}},
		{[]string{"git", "clone", "https://ghp_Zz9typedZz9typed@github.com/a/b"}, []string{"Zz9"}},
		{[]string{"git", "clone", "https://ghp_Zz9typedZz9typed:x-oauth-basic@github.com/a/b"}, []string{"Zz9"}},
	} {
		got, hidden := masker(nil).argv(tc.argv)
		for _, r := range tc.rest {
			if len(hidden) == 0 || strings.Contains(strings.Join(got, " "), r) {
				t.Errorf("%q: %q %v", tc.argv, got, hidden)
			}
		}
	}
	for _, argv := range [][]string{{"git", "clone", "ssh://git@github.com/a/b"}, {"app", "https://admin@host/x"}} {
		if got, hidden := masker(nil).argv(argv); len(hidden) != 0 {
			t.Errorf("%q: %q", argv, got)
		}
	}
}

// One argument can hold several hidden parts, each with its number and the name in front. The
// count is of what was found, not of what the text shows.
func TestAdoptCountsHiddenParts(t *testing.T) {
	got, hidden := masker(nil).argv([]string{"sh", "-c", "A_TOKEN=aaaa1 B_SECRET=bbbb2 run [hidden]"})
	want := []AdoptHidden{{Arg: 2, Part: 0, Name: "A_TOKEN"}, {Arg: 2, Part: 1, Name: "B_SECRET"}}
	if !slices.Equal(hidden, want) || got[2] != "A_TOKEN=[hidden] B_SECRET=[hidden] run [hidden]" {
		t.Fatalf("%q %v", got, hidden)
	}
	if _, parts := masking("P=secretword").mask("secretword=abcdefg", ""); !slices.Equal(parts, []string{""}) {
		t.Errorf("a name that holds a value is shown: %q", parts)
	}
	// A secret with "key" in it and a "=" at its end is no name of what follows.
	for _, arg := range []string{"amqp://u:Zz9typedkeyQ=@mq:5672/v", "--password=Zz9authQ=x"} {
		text, parts := masker(nil).mask(arg, "")
		if strings.Contains(text+strings.Join(parts, " "), "Zz9") {
			t.Errorf("%q: shown as %q with the names %q", arg, text, parts)
		}
	}
	m := adoptFixture(t)
	var cmd []any
	for i := range adoptMaxHidden {
		cmd = append(cmd, fmt.Sprintf("TOKEN=aaaa%d", i))
	}
	sub(m, "Config")["Cmd"] = []any{"sh", "-c", "PASS=x1 PASS=x2"}
	sub(m, "Config")["Entrypoint"] = cmd[:adoptMaxHidden-1]
	if c := judgeFixture(t, m, adoptImage, adoptDefaults); len(c.Hidden) != adoptMaxHidden || len(c.Refused) == 0 {
		t.Errorf("%d parts, refused %v", len(c.Hidden), c.Refused)
	}
}
