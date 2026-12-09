package checks

import (
	"os"
	"strings"
	"testing"
)

// Tests for the batch C review fixes (security M1, L1 to L3, L5, L6 and the systems and
// reviewer items) that are not part of an older test's table.

func TestDoctorComparesTheUnitsGroups(t *testing.T) {
	problem := func(t *testing.T, groups, wantInDetail string) {
		t.Helper()
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(map[string]string{"SupplementaryGroups": groups})}
		r := runOK(t, env)
		x := expectState(t, r, IDDockerGroup, Refuse)
		if !strings.Contains(x.Detail, wantInDetail) {
			t.Errorf("%q: %q", groups, x.Detail)
		}
		if r.Exit != 1 {
			t.Errorf("%q: exit %d", groups, r.Exit)
		}
	}
	t.Run("more than one name", func(t *testing.T) {
		problem(t, "docker deploy", "lists 2 groups")
		problem(t, "docker docker", "lists 2 groups")
	})
	t.Run("every banned name, alone or with docker", func(t *testing.T) {
		for _, b := range []string{"root", "sudo", "wheel", "adm", "disk", "shadow"} {
			problem(t, b, "includes "+b)
			problem(t, "docker "+b, "includes "+b)
		}
	})
	t.Run("a name other than the socket's group", func(t *testing.T) {
		problem(t, "deploy", "but the Docker socket's group is docker")
	})
	t.Run("no group at all", func(t *testing.T) {
		problem(t, "", "lists no group")
	})
	t.Run("exactly the socket's group is fine", func(t *testing.T) {
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(nil)}
		expectState(t, runOK(t, env), IDDockerGroup, Ok)
	})
	t.Run("the group cannot be skipped away", func(t *testing.T) {
		env, _, rn := doctorEnv()
		env.Skip = []string{IDDockerGroup}
		rn.out = map[string]string{"systemctl show": showOutput(map[string]string{"SupplementaryGroups": "docker sudo"})}
		expectState(t, runOK(t, env), IDDockerGroup, Refuse)
	})
	t.Run("Group= is in the table", func(t *testing.T) {
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(map[string]string{"Group": "root"})}
		x := expectState(t, runOK(t, env), IDUnit, Warn)
		if !strings.Contains(x.Detail, `Group is "root"`) {
			t.Errorf("%q", x.Detail)
		}
	})
}

func TestUnitCheckComparesTimesLimitsAndSyscallFilter(t *testing.T) {
	ok := func(t *testing.T, ch map[string]string) {
		t.Helper()
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(ch)}
		if x := expectState(t, runOK(t, env), IDUnit, Ok); x.Detail == "" {
			t.Error("no detail")
		}
	}
	diff := func(t *testing.T, ch map[string]string, want string) {
		t.Helper()
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(ch)}
		x := expectState(t, runOK(t, env), IDUnit, Warn)
		if !strings.Contains(x.Detail, want) {
			t.Errorf("%v: %q", ch, x.Detail)
		}
	}
	t.Run("the same time in other spellings is the same time", func(t *testing.T) {
		ok(t, map[string]string{"TimeoutStartUSec": "120s"})
		ok(t, map[string]string{"TimeoutStartUSec": "1min 60s"})
		ok(t, map[string]string{"TimeoutStartUSec": "120000000"})
		ok(t, map[string]string{"RestartUSec": "5000ms"})
		ok(t, map[string]string{"StartLimitIntervalUSec": "600s"})
		ok(t, map[string]string{"SystemCallFilter": " @system-service"})
	})
	t.Run("different times", func(t *testing.T) {
		diff(t, map[string]string{"TimeoutStartUSec": "infinity"}, `TimeoutStartUSec is "infinity"`)
		diff(t, map[string]string{"TimeoutStartUSec": "1min 30s"}, "TimeoutStartUSec")
		diff(t, map[string]string{"TimeoutStopUSec": "1min 30s"}, "TimeoutStopUSec")
		diff(t, map[string]string{"RestartUSec": "100ms"}, "RestartUSec")
		diff(t, map[string]string{"StartLimitIntervalUSec": "0"}, "StartLimitIntervalUSec")
		diff(t, map[string]string{"StartLimitBurst": "100"}, `StartLimitBurst is "100"`)
	})
	t.Run("a time nobody can read is unknown, not a difference", func(t *testing.T) {
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(map[string]string{"RestartUSec": "soon"})}
		x := expectState(t, runOK(t, env), IDUnit, Unknown)
		if !strings.Contains(x.Detail, "RestartUSec") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("no system call filter, or a deny list", func(t *testing.T) {
		diff(t, map[string]string{"SystemCallFilter": ""}, "no system call filter")
		diff(t, map[string]string{"SystemCallFilter": "~@mount @swap"}, "deny list")
		diff(t, map[string]string{"SystemCallFilter": "~"}, "deny list")
	})
	t.Run("a filter systemd did not report is unknown", func(t *testing.T) {
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(map[string]string{"SystemCallFilter": "\x00"})}
		expectState(t, runOK(t, env), IDUnit, Unknown)
	})
}

// The value formats are documented, not seen on a real host (needs-maintainer). This pins
// the fixture that must be replaced with a real dump.
func TestUnitCheckAgainstTheUnverifiedShowFixture(t *testing.T) {
	b, err := os.ReadFile("testdata/systemctl-show-unverified.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "UNVERIFIED") || !strings.Contains(string(b), "needs-maintainer") {
		t.Fatal("the fixture must say that it is unverified")
	}
	env, _, rn := doctorEnv()
	rn.out = map[string]string{"systemctl show": string(b)}
	r := runOK(t, env)
	expectState(t, r, IDUnit, Ok)
	expectState(t, r, IDDockerGroup, Ok)
	// Every property the table compares is in the fixture.
	show := ParseShow(b)
	for _, kv := range unitWanted() {
		if _, ok := show[kv[0]]; !ok {
			t.Errorf("the fixture lacks %s", kv[0])
		}
	}
	for _, p := range unitExtraProps() {
		if _, ok := show[p]; !ok {
			t.Errorf("the fixture lacks %s", p)
		}
	}
}

func TestParseTimespan(t *testing.T) {
	for in, want := range map[string]string{"2min": "2m0s", "1min 30s": "1m30s", "5s": "5s", "100ms": "100ms", "10min": "10m0s",
		"1h 5min": "1h5m0s", "120000000": "2m0s", "infinity": "infinity", "1.5s": "1.5s", "250us": "250µs"} {
		d, ok := parseTimespan(in)
		if !ok || showTimespan(d) != want {
			t.Errorf("%q: %v %v, want %s", in, d, ok, want)
		}
	}
	for _, in := range []string{"", "soon", "5", "min", "1 min", "-5s", "5parsecs", "99999999999s"} {
		if d, ok := parseTimespan(in); ok && in != "5" {
			t.Errorf("%q parsed as %v", in, d)
		}
	}
}

func FuzzParseTimespan(f *testing.F) {
	for _, s := range []string{"2min", "1min 30s", "infinity", "", "999999999999999999999", "1.5.5s"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if d, ok := parseTimespan(s); ok && d < 0 {
			t.Fatalf("%q parsed negative: %v", s, d)
		}
	})
}

func TestDockerHostIsNeverShown(t *testing.T) {
	for _, tc := range []struct {
		host     string
		want     string // in the detail
		mustHide []string
	}{
		{"tcp://admin:hunter2@10.0.0.5:2375", "(tcp://...)", []string{"admin", "hunter2", "10.0.0.5"}},
		{"ssh://root:pw@h", "(ssh://...)", []string{"root:pw", "pw@h"}},
		{"user:secret@host", "an unsupported value", []string{"user", "secret", "host"}},
		{"hunter2", "an unsupported value", []string{"hunter2"}},
		{"TCP://x", "an unsupported value", []string{"TCP"}},
		{"verylongscheme://x", "an unsupported value", []string{"verylongscheme"}},
		{"tcp\n://x", "an unsupported value", []string{"tcp"}},
		{"://secret", "an unsupported value", []string{"secret"}},
		{"secret-token-value", "an unsupported value", []string{"secret-token-value"}},
	} {
		env, _, _, _ := goodHost()
		env.Getenv = func(k string) string {
			if k == "DOCKER_HOST" {
				return tc.host
			}
			return ""
		}
		r := runOK(t, env)
		x := expectState(t, r, IDDockerSocket, Refuse)
		if !strings.Contains(x.Detail, tc.want) {
			t.Errorf("%q: %q", tc.host, x.Detail)
		}
		var sb strings.Builder
		r.WriteText(&sb)
		if err := r.WriteJSON(&sb); err != nil {
			t.Fatal(err)
		}
		for _, h := range tc.mustHide {
			if strings.Contains(sb.String(), h) {
				t.Errorf("%q: %q was printed", tc.host, h)
			}
		}
	}
}

func TestOnlyTheListedChecksCanBeSkippedByAnyCaller(t *testing.T) {
	env, m, _, _ := goodHost()
	m.sock(dockerSocket, 0o666, 0, 999) // refused by D1
	env.Skip = []string{IDDockerSocket, IDDockerGroup, IDDocker}
	r := runOK(t, env)
	expectState(t, r, IDDockerSocket, Refuse)
	expectState(t, r, IDDockerGroup, Unknown)
	expectState(t, r, IDDocker, Skipped)
	for _, n := range r.Skipped {
		if n == IDDockerSocket || n == IDDockerGroup {
			t.Errorf("%s is recorded as skipped", n)
		}
	}
	if len(r.Skipped) != 1 || r.Skipped[0] != IDDocker {
		t.Errorf("skipped: %v", r.Skipped)
	}
	if r.Exit != 1 {
		t.Errorf("exit %d", r.Exit)
	}
	// Names that are checks of doctor, or nothing at all.
	env, _, _, _ = goodHost()
	env.Mode = ModeDoctor
	env.Skip = []string{IDBinaryHash, IDService, IDWrapper, IDDatabase, "nonsense", ""}
	r = runOK(t, env)
	if len(r.Skipped) != 0 {
		t.Errorf("skipped: %v", r.Skipped)
	}
	for _, id := range []string{IDBinaryHash, IDService, IDWrapper, IDDatabase} {
		if x := mustResult(t, r, id); x.State == Skipped && strings.Contains(x.Detail, "--skip-check") {
			t.Errorf("%s was skipped on request", id)
		}
	}
}

func TestEveryNameOfTheSocketsGroupIsChecked(t *testing.T) {
	for _, tc := range []struct{ name, group string }{
		{"a banned name second", "docker:x:999:\nsudo:x:999:\n"},
		{"a banned name first", "sudo:x:999:\ndocker:x:999:\n"},
		{"wheel", "docker:x:999:\nwheel:x:999:\n"},
		{"disk", "disk:x:999:\ndocker:x:999:\n"},
		{"shadow", "docker:x:999:\nshadow:x:999:\n"},
		{"adm", "docker:x:999:\nadm:x:999:\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, m, _, _ := goodHost()
			m.file("/etc/group", "root:x:0:\n"+tc.group, 0o644, 0, 0)
			r := runOK(t, env)
			x := expectState(t, r, IDDockerGroup, Refuse)
			if !strings.Contains(x.Detail, "also called") {
				t.Errorf("%q", x.Detail)
			}
			if r.DockerGroup != "" {
				t.Errorf("the group %q was accepted", r.DockerGroup)
			}
		})
	}
	t.Run("a harmless second name is fine", func(t *testing.T) {
		env, m, _, _ := goodHost()
		m.file("/etc/group", "root:x:0:\nzdocker:x:999:\ndocker:x:999:\n", 0o644, 0, 0)
		r := runOK(t, env)
		expectState(t, r, IDDockerGroup, Ok)
		if r.DockerGroup != "docker" {
			t.Errorf("group %q", r.DockerGroup)
		}
	})
}

func TestDockerNotAnsweringIsNotExit10(t *testing.T) {
	env, _, d, _ := goodHost()
	d.factsErr = os.ErrDeadlineExceeded
	r := runOK(t, env)
	x := expectState(t, r, IDDocker, Refuse)
	if !strings.Contains(x.Detail, "Docker is installed but not answering") || r.Exit != 1 {
		t.Errorf("exit %d: %q", r.Exit, x.Detail)
	}
	var sb strings.Builder
	r.WriteText(&sb)
	if strings.Contains(sb.String(), "missing or older") {
		t.Errorf("the summary says Docker is missing:\n%s", sb.String())
	}
	// No socket: exit 10, and the summary says so.
	env, m, _, _ := goodHost()
	delete(m.nodes, dockerSocket)
	r = runOK(t, env)
	sb.Reset()
	r.WriteText(&sb)
	if r.Exit != 10 || !strings.Contains(sb.String(), "Docker is missing or older than version 25") {
		t.Errorf("exit %d\n%s", r.Exit, sb.String())
	}
}

func TestDoctorChecksTheRunningProgramIsTheInstalledOne(t *testing.T) {
	const want = "/var/lib/serverdock/bin/serverdock"
	run := func(show string, link string) Result {
		env, m, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": show}
		if link != "" {
			m.link("/proc/42/exe", link)
		}
		return expectState2(t, runOK(t, env), IDRunning)
	}
	active := showOutput(map[string]string{"MainPID": "42"})
	if x := run(active, want); x.State != Ok {
		t.Errorf("%s %s", x.State, x.Detail)
	}
	if x := run(active, want+" (deleted)"); x.State != Refuse || !strings.Contains(x.Detail, "not the installed one") {
		t.Errorf("%s %s", x.State, x.Detail)
	}
	if x := run(active, "/tmp/serverdock"); x.State != Refuse {
		t.Errorf("%s %s", x.State, x.Detail)
	}
	if x := run(active, ""); x.State != Unknown {
		t.Errorf("%s %s", x.State, x.Detail)
	}
	if x := run(strings.Replace(active, "ActiveState=active", "ActiveState=inactive", 1), want); x.State != Skipped {
		t.Errorf("%s %s", x.State, x.Detail)
	}
	if x := run("LoadState=not-found\n", ""); x.State != Skipped {
		t.Errorf("%s %s", x.State, x.Detail)
	}
	env, _, rn := doctorEnv()
	rn.err = map[string]error{"systemctl": ErrNotFound}
	if x := expectState2(t, runOK(t, env), IDRunning); x.State != Unknown {
		t.Errorf("%s", x.State)
	}
	// A reloading service is running.
	x := run(strings.Replace(active, "ActiveState=active", "ActiveState=reloading", 1), want)
	if x.State != Ok {
		t.Errorf("reloading: %s %s", x.State, x.Detail)
	}
}

func expectState2(t *testing.T, r *Report, id string) Result {
	t.Helper()
	return mustResult(t, r, id)
}

func TestSharedFilesystemSkipNeverHidesDockersThreshold(t *testing.T) {
	setup := func(skip ...string) *Report {
		env, m, _, _ := goodHost()
		m.setFree("/var/lib", 4<<30, 1) // DATA is fine at 4 GiB; Docker's root warns below 5 GiB
		m.setFree("/var/lib/docker", 4<<30, 1)
		env.Skip = skip
		return runOK(t, env)
	}
	r := setup()
	if x := expectState(t, r, IDDiskData, Warn); !strings.Contains(x.Title, "one file system") {
		t.Errorf("%q", x.Title)
	}
	r = setup(IDDiskData)
	expectState(t, r, IDDiskData, Skipped)
	x := expectState(t, r, IDDiskDocker, Warn)
	if !strings.Contains(x.Detail, "Docker's own threshold still applies") {
		t.Errorf("%q", x.Detail)
	}
	r = setup(IDDiskDocker)
	expectState(t, r, IDDiskData, Ok)
	expectState(t, r, IDDiskDocker, Skipped)
	r = setup(IDDiskData, IDDiskDocker)
	expectState(t, r, IDDiskData, Skipped)
	expectState(t, r, IDDiskDocker, Skipped)
}

func TestDoctorSaysTheLastRunDidNotCloseTheDatabase(t *testing.T) {
	env, m, _ := doctorEnv()
	m.file("/var/lib/serverdock/serverdock.db", "x", 0o600, 990, 990)
	env.DB = func(string) (DBState, error) { return DBState{Unclean: true}, nil }
	x := expectState(t, runOK(t, env), IDDatabase, Unknown)
	if !strings.Contains(x.Detail, "the last run did not close the database (crash or kill)") || strings.Contains(x.Detail, "could not be read") {
		t.Errorf("%q", x.Detail)
	}
}
