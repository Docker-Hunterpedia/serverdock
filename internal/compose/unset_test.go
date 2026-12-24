package compose

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

func given(file string, vars ...map[string]any) map[string]any {
	list := []any{}
	for _, v := range vars {
		list = append(list, v)
	}
	return map[string]any{"project": "shop", "file": file, "variables": list}
}

func change1(t *testing.T, c CheckOut, setting string) Change {
	t.Helper()
	for _, s := range c.Services {
		for _, ch := range s.Changes {
			if ch.Setting == setting {
				return ch
			}
		}
	}
	t.Fatalf("no change of %s in %q", setting, changes(c))
	return Change{}
}

var pwVar = map[string]any{"name": "PW", "value": "first-password-123", "secret": true}

const unsetFile = "services:\n  db:\n    image: redis:7\n    command: [redis-server, \"--maxmemory=${MEM:-1mb}\"]\n    ports: [\"${PORT}:6379\"]\n    environment: [PW, \"COPY=${PW}\"]\n"

// A second apply without the variables keeps what the app has, says so, and leaves the
// record as it was, so that the next apply with them asks nothing.
func TestAVariableWithoutAValueKeepsWhatTheAppHas(t *testing.T) {
	g := newRig(t)
	full := given(unsetFile, pwVar, map[string]any{"name": "PORT", "value": "8500"})
	g.must("compose.deploy", full)
	bare := given(unsetFile)
	chk := g.check(bare)
	for _, setting := range []string{"env.PW", "env.COPY", "public_port"} {
		c := change1(t, chk, setting)
		if c.Kind != KindKeep || c.Note != noValue || !slices.Equal(c.Options, []string{UseKeep, UseFile}) || c.Secret != strings.HasPrefix(setting, "env.") {
			t.Fatalf("%s: %+v", setting, c)
		}
	}
	for _, name := range []string{"variables.PORT", "variables.PW"} {
		if !slices.ContainsFunc(chk.Notes, func(n Note) bool { return n.Path == name }) {
			t.Fatal(name, "is not listed", chk.Notes)
		}
	}
	bare["digest"] = chk.Digest
	g.must("compose.deploy", bare)
	if g.env("shop/db", "PW") != "first-password-123" || g.env("shop/db", "COPY") != "first-password-123" || *g.get("shop/db").PublicPort != 8500 {
		t.Fatal("a value was lost")
	}
	equal(t, changes(g.check(full)))

	// Emptying it is a choice.
	chk = g.check(bare)
	bare["digest"] = chk.Digest
	bare["choices"] = []Choice{{Service: "db", Setting: "env.COPY", Use: UseFile}}
	g.must("compose.deploy", bare)
	if g.env("shop/db", "COPY") != "" || g.env("shop/db", "PW") != "first-password-123" {
		t.Fatal(g.env("shop/db", "COPY"), "not emptied, or more than chosen was")
	}
}

func TestANewServiceWithoutAValue(t *testing.T) {
	g := newRig(t)
	for _, c := range []struct{ file, problem string }{
		{"services:\n  a:\n    image: nginx:1\n    environment: [\"DB_PASSWORD=${DB}\"]\n", "variables.DB"},
		{"services:\n  a:\n    image: nginx:1\n    environment: [API_TOKEN]\n", "variables.API_TOKEN"},
		{"services:\n  a:\n    image: nginx:1\n    environment: {URL: \"${DATABASE_URL}\"}\n", "variables.DATABASE_URL"},
		{"services:\n  a:\n    image: nginx:1\n    environment: {MODE: \"${NEED:?say which}\"}\n", "services.a.environment.MODE"},
		{"services:\n  a:\n    image: nginx:1\n    environment: {MODE: \"${MODE}\"}\n", ""},
	} {
		out := g.must("compose.check", given(c.file)).(CheckOut)
		switch {
		case c.problem == "" && (!out.OK || !slices.ContainsFunc(out.Notes, func(n Note) bool { return n.Path == "variables.MODE" })):
			t.Errorf("%s: %+v", c.file, out)
		case c.problem != "" && (out.OK || !slices.ContainsFunc(out.Problems, func(p Problem) bool { return p.Path == c.problem })):
			t.Errorf("%s: %+v", c.file, out.Problems)
		}
	}
	if _, err := g.call(admin(), "compose.deploy", given("services:\n  a:\n    image: nginx:1\n    environment: [API_TOKEN]\n")); !errors.Is(err, actions.ErrInvalidInput) {
		t.Fatal(err)
	}
}

const checked = "services:\n  web:\n    image: nginx:1.27\n    ports: [\"8600:80\"]\n    healthcheck: {test: [CMD, x], retries: 2}\n"

// A wait chosen on the service page stays when the file's check changes, and the digest
// covers it.
func TestAChosenWaitIsNotOverwritten(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", given(checked))
	g.must("services.update", map[string]any{"service": "shop/web", "health": map[string]any{"kind": "container", "timeout_s": 500}})
	next := given(strings.Replace(checked, "retries: 2", "retries: 3", 1))
	chk := g.check(next)
	if c := change1(t, chk, sTimeout); c.Kind != KindKeep && c.Kind != KindConflict {
		t.Fatalf("%+v", c)
	}
	if _, err := g.apply(next, UseKeep); err != nil {
		t.Fatal(err)
	}
	if h := g.get("shop/web").Health; h.TimeoutS != 500 {
		t.Fatalf("%+v", h)
	}
	chk = g.check(next)
	g.must("services.update", map[string]any{"service": "shop/web", "health": map[string]any{"kind": "container", "timeout_s": 400}})
	next["digest"] = chk.Digest
	if _, err := g.call(admin(), "compose.deploy", next); !errors.Is(err, actions.ErrConflict) {
		t.Fatal("a wait changed after the check was applied over", err)
	}
}

func TestAnHTTPCheckStaysWhenTheFilesCheckChanges(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", given(checked))
	g.must("services.update", map[string]any{"service": "shop/web", "health": map[string]any{"kind": "http", "path": "/ready"}})
	if _, err := g.apply(given(strings.Replace(checked, "retries: 2", "retries: 3", 1)), UseKeep); err != nil {
		t.Fatal(err)
	}
	if so := g.get("shop/web"); so.Health.Kind != "http" || so.Health.Path != "/ready" || so.Run.Healthcheck.Retries != 3 {
		t.Fatalf("%+v %+v", so.Health, so.Run)
	}
}

func TestTheDigestCoversTheFile(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", given(checked))
	chk := g.check(given(strings.Replace(checked, "nginx:1.27", "nginx:1.28", 1)))
	in := given(strings.Replace(checked, "nginx:1.27", "nginx:1.29", 1))
	in["digest"] = chk.Digest
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrConflict) || !strings.HasSuffix(g.get("shop/web").ImageRef, "nginx:1.27") {
		t.Fatal(err, g.get("shop/web").ImageRef)
	}
}

func TestSettingsOfTheAppSurviveAnotherChange(t *testing.T) {
	g := newRig(t)
	const file = "services:\n  web:\n    image: nginx:1.27\n    mem_limit: 64m\n    volumes: [\"d:/data\"]\nvolumes: {d: }\n"
	g.must("compose.deploy", given(file))
	g.must("services.set_resources", map[string]any{"service": "shop/web", "memory_mb": 64, "no_new_privileges": true})
	// A host folder cannot be set on this rig, which has no bind root: it is written as saved.
	g.sql(`INSERT INTO service_volumes(service_id, kind, name, host_path, target, read_only, created_at) SELECT id, 'bind', NULL, '/srv/shop', '/host', 0, 'x' FROM services`)
	next := given(strings.Replace(file, "64m", "128m", 1))
	if c := change1(t, g.check(next), sVolume+"/host"); c.Kind != KindKeep || !strings.Contains(c.App, "host folder /srv/shop") {
		t.Fatalf("%+v", c)
	}
	if _, err := g.apply(next, UseKeep); err != nil {
		t.Fatal(err)
	}
	so := g.get("shop/web")
	if so.MemoryMB != 128 || !so.NoNewPrivileges || !slices.ContainsFunc(so.Volumes, func(v deploy.VolumeOut) bool { return v.Path == "/srv/shop" }) {
		t.Fatalf("%+v", so)
	}
}

func TestAPortTheFileDropsIsClosedAndOthersAreKeptListed(t *testing.T) {
	g := newRig(t)
	const file = "services:\n  web:\n    image: nginx:1.27\n    ports: [\"8700:80\"]\n  old:\n    image: nginx:1.27\n"
	g.must("compose.deploy", given(file))
	next := given("services:\n  web:\n    image: nginx:1.27\n    expose: [80]\n")
	if kept := g.check(next).Kept; !slices.Equal(kept, []string{"shop/old"}) {
		t.Fatal(kept)
	}
	if _, err := g.apply(next, UseKeep); err != nil {
		t.Fatal(err)
	}
	if p := g.get("shop/web").PublicPort; p != nil {
		t.Fatal(*p)
	}
}

func TestATakenWebPortIsAProblemOfTheCheck(t *testing.T) {
	g := newRig(t)
	g.must("services.create", map[string]any{"project": "blog", "name": "web", "image_ref": "nginx:1", "container_port": 80, "public_port": 8800})
	file := "services:\n  web:\n    image: nginx:1.27\n    ports: [\"8800:80\", \"443:443\"]\n"
	out := g.must("compose.check", given(file)).(CheckOut)
	if out.OK || !strings.Contains(out.Problems[0].Reason, "port 8800 is in use") {
		t.Fatalf("%+v", out)
	}
	if _, err := g.call(admin(), "compose.deploy", given(file)); !errors.Is(err, actions.ErrInvalidInput) {
		t.Fatal(err)
	}
	// A suggestion avoids the other project's port.
	chk := g.check(given("services:\n  web:\n    image: nginx:1.27\n    ports: [\"8900:80\", \"800:443\"]\n"))
	if len(chk.Ports) != 1 || chk.Ports[0].Free == 8800 {
		t.Fatalf("%+v", chk.Ports)
	}
	// Where the person chooses, the file's taken port is not offered.
	g.must("compose.deploy", given("services:\n  web:\n    image: nginx:1.27\n    ports: [\"8801:80\"]\n"))
	g.must("services.set_public_port", map[string]any{"service": "shop/web", "public_port": 8802})
	if c := change1(t, g.check(given(file)), sPublic); !slices.Equal(c.Options, []string{UseKeep}) {
		t.Fatalf("%+v", c)
	}
}

// A first apply that stopped before the copies can still get them.
func TestCopiesNeverSetCanStillBeSet(t *testing.T) {
	g := newRig(t)
	const file = "services:\n  web:\n    image: nginx:1.27\n    mem_limit: 64m\n    deploy: {replicas: 3}\n"
	fail := true
	g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
		if fail && name == "services.set_resources" {
			return actions.Conflict("not now")
		}
		return nil
	})
	if _, err := g.call(admin(), "compose.deploy", given(file)); err == nil {
		t.Fatal("no failure")
	}
	fail = false
	if _, err := g.apply(given(file), UseFile); err != nil {
		t.Fatal(err)
	}
	if n := g.get("shop/web").Replicas; n != 3 {
		t.Fatal(n)
	}
}

func TestAFailureAfterAQueuedDeploySaysSo(t *testing.T) {
	g := newRig(t)
	const file = "services:\n  a:\n    image: nginx:1.27\n  b:\n    image: nginx:1.27\n"
	g.must("compose.deploy", given(file))
	n := 0
	g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
		if name == "services.deploy" {
			if n++; n == 2 {
				return actions.Unavailable("no queue")
			}
		}
		return nil
	})
	in := given(file)
	in["deploy"] = true
	_, err := g.call(admin(), "compose.deploy", in)
	if err == nil || !strings.Contains(err.Error(), "Already queued to deploy: shop/a") || strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatal(err)
	}
}

// Every field of a service makes the round trip: applied, then checked, nothing differs.
func TestEveryServiceFieldSurvivesTheRoundTrip(t *testing.T) {
	keys := map[string]string{
		"Image": "", "Command": "command: [a, b]", "ContainerPort": "expose: [81]", "PublicPort": "ports: [\"8950:81\"]",
		"MemoryMB": "mem_limit: 64m", "CPUsMilli": "cpus: 0.5", "NoNewPrivileges": "security_opt: [no-new-privileges:true]",
		"StopGraceS": "stop_grace_period: 7s", "Env": "environment: {A: b, C: \"${PW}\"}", "Volumes": "volumes: [\"d:/data:ro\"]",
		"Entrypoint": "entrypoint: [/bin/x]", "User": "user: \"1000\"", "WorkingDir": "working_dir: /srv", "Init": "init: true",
		"ShmMB": "shm_size: 64m", "Healthcheck": "healthcheck: {test: [CMD, x], interval: 90s}", "Replicas": "deploy: {replicas: 2}",
	}
	typ := reflect.TypeOf(Service{})
	for i := range typ.NumField() {
		field := typ.Field(i).Name
		if slices.Contains([]string{"Name", "DependsOn", "Ports", "Unset", "NotPasted", "Needed", "Written"}, field) {
			continue
		}
		line, ok := keys[field]
		if !ok {
			t.Errorf("the field %s has no round trip", field)
			continue
		}
		g := newRig(t)
		file := "services:\n  web:\n    image: nginx:1.27\n    " + line + "\nvolumes: {d: }\n"
		g.must("compose.deploy", given(file, pwVar))
		if got := changes(g.check(given(file, pwVar))); len(got) != 0 {
			t.Errorf("%s: %q differs after the apply", field, got)
		}
	}
}

// A service built from Git is neither changed nor deployed by a file.
func TestABuiltServiceIsNotDeployedByAFile(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", given("services:\n  web:\n    image: nginx:1.27\n"))
	g.sql(`INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) SELECT id, 'git', 'https://example.com/a.git', 'main', 'x', 'x' FROM services`)
	in := given("services:\n  web:\n    image: nginx:1.28\n")
	in["digest"], in["deploy"] = g.check(in).Digest, true
	in["choices"] = []Choice{{Service: "web", Setting: "source", Use: UseKeep}}
	out := g.must("compose.deploy", in).(DeployOut)
	if d := out.Services[0]; d.Job != 0 || len(d.Changes) != 0 || !strings.Contains(d.Note, "not changed and not deployed") {
		t.Fatalf("%+v", d)
	}
}
