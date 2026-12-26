package compose

import (
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

func load(t *testing.T, file string, vars ...Var) (*Stack, error) {
	t.Helper()
	return Load(Inline(file), "shop", vars)
}

func mustLoad(t *testing.T, file string, vars ...Var) *Stack {
	t.Helper()
	st, err := load(t, file, vars...)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// refused asserts the file is refused with a problem at path whose reason contains want.
func refused(t *testing.T, file, path, want string, vars ...Var) {
	t.Helper()
	_, err := load(t, file, vars...)
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("%s: not refused with a problem list: %v", path, err)
	}
	for _, p := range ce.Problems {
		if strings.HasPrefix(p.Path, path) && strings.Contains(p.Reason, want) {
			return
		}
	}
	t.Fatalf("%s: no problem %q in %+v", path, want, ce.Problems)
}

const good = `
name: shop
x-common: &common
  restart: unless-stopped
services:
  web:
    <<: *common
    image: ghcr.io/acme/web:1.2
    command: ["serve", "--port", "8080"]
    environment:
      DATABASE_URL: postgres://app:${DB_PASSWORD}@db/app
      MODE: ${MODE:-production}
    ports: ["8081:8080"]
    depends_on: [db]
    deploy:
      resources:
        limits: {memory: 256m, cpus: "0.5"}
  db:
    image: postgres:17.6-alpine
    environment:
      - POSTGRES_PASSWORD=${DB_PASSWORD}
    volumes:
      - pgdata:/var/lib/postgresql/data
    stop_grace_period: 30s
volumes:
  pgdata:
`

func TestLoadAGoodStack(t *testing.T) {
	st := mustLoad(t, good, Var{Name: "DB_PASSWORD", Value: "correct-horse-battery", Secret: true})
	if len(st.Services) != 2 || st.Services[0].Name != "db" || st.Services[1].Name != "web" {
		t.Fatalf("order %+v", st.Services)
	}
	db, web := st.Services[0], st.Services[1]
	if db.Volumes[0] != (Volume{Name: "pgdata", Target: "/var/lib/postgresql/data"}) || db.StopGraceS != 30 {
		t.Fatalf("db %+v", db)
	}
	if web.ContainerPort != 8080 || web.PublicPort != 8081 || web.MemoryMB != 256 || web.CPUsMilli != 500 {
		t.Fatalf("web %+v", web)
	}
	if strings.Join(web.Command, " ") != "serve --port 8080" {
		t.Fatalf("command %q", web.Command)
	}
	env := map[string]EnvVar{}
	for _, e := range web.Env {
		env[e.Name] = e
	}
	if !env["DATABASE_URL"].Secret || env["MODE"].Secret || env["MODE"].Value != "production" {
		t.Fatalf("env %+v", web.Env)
	}
}

// Every deny-list entry of plan 0002 and plan 0008 D5 is refused with its reason.
func TestDenyListFixtures(t *testing.T) {
	svc := func(extra string) string {
		return "services:\n  app:\n    image: nginx:1.27\n" + extra
	}
	cases := []struct{ name, file, path, want string }{
		{"privileged", svc("    privileged: true\n"), "services.app.privileged", "take over the host"},
		{"network_mode host", svc("    network_mode: host\n"), "services.app.network_mode", "network"},
		{"network_mode container", svc("    network_mode: container:other\n"), "services.app.network_mode", "network"},
		{"network_mode service", svc("    network_mode: service:db\n"), "services.app.network_mode", "network"},
		{"pid host", svc("    pid: host\n"), "services.app.pid", "process namespace"},
		{"pid container", svc("    pid: container:x\n"), "services.app.pid", "process namespace"},
		{"ipc", svc("    ipc: host\n"), "services.app.ipc", "IPC"},
		{"ipc service", svc("    ipc: service:db\n"), "services.app.ipc", "IPC"},
		{"userns_mode", svc("    userns_mode: host\n"), "services.app.userns_mode", "user namespace"},
		{"cgroup_parent", svc("    cgroup_parent: /x\n"), "services.app.cgroup_parent", "cgroup"},
		{"security_opt", svc("    security_opt: [\"seccomp:unconfined\"]\n"), "services.app.security_opt", "unconfined"},
		{"sysctls", svc("    sysctls: {net.core.somaxconn: 1024}\n"), "services.app.sysctls", "kernel"},
		{"device_cgroup_rules", svc("    device_cgroup_rules: [\"c 1:3 mr\"]\n"), "services.app.device_cgroup_rules", "device"},
		{"devices", svc("    devices: [\"/dev/sda:/dev/sda\"]\n"), "services.app.devices", "devices"},
		{"cap_add", svc("    cap_add: [SYS_ADMIN]\n"), "services.app.cap_add", "capabilities"},
		{"docker socket", svc("    volumes: [\"/var/run/docker.sock:/var/run/docker.sock\"]\n"), "services.app.volumes", "Docker socket"},
		{"bind mount", svc("    volumes: [\"/etc:/host-etc:ro\"]\n"), "services.app.volumes", "bind mounts"},
		{"home folder bind", svc("    volumes: [\"~/data:/data\"]\n"), "services.app.volumes", "bind mounts"},
		{"long bind", svc("    volumes: [{type: bind, source: /, target: /host}]\n"), "services.app.volumes", "bind mounts"},
		{"external volume", svc("    volumes: [\"d:/d\"]\n") + "volumes:\n  d:\n    external: true\n", "volumes.d.external", "external volumes"},
		{"volume driver", svc("") + "volumes:\n  d:\n    driver: nfs\n", "volumes.d.driver", "drivers"},
		{"external network", svc("") + "networks:\n  outside:\n    external: true\n", "networks.outside.external", "external networks"},
		{"serverdock label", svc("    labels: {serverdock.managed: \"1\"}\n"), "services.app.labels", "reserved"},
		{"serverdock label list", svc("    labels: [\"SERVERDOCK.project=1\"]\n"), "services.app.labels", "reserved"},
		{"volumes_from", svc("    volumes_from: [db]\n"), "services.app.volumes_from", "another container"},
		{"build", svc("    build: .\n"), "services.app.build", "from Git"},
		{"unknown key", svc("    dns: 1.1.1.1\n"), "services.app.dns", "not supported"},
		{"unknown top key", "foo: 1\n" + svc(""), "foo", "not supported"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { refused(t, c.file, c.path, c.want) })
	}
}

// Every refused key is listed, not just the first.
func TestEveryProblemIsListed(t *testing.T) {
	_, err := load(t, "services:\n  app:\n    image: nginx:1\n    privileged: true\n    cap_add: [ALL]\n    dns: 1.1.1.1\n")
	var ce *Error
	if !errors.As(err, &ce) || len(ce.Problems) != 3 {
		t.Fatalf("%v", err)
	}
}

// The policy judges the resolved model: values that only become dangerous after
// interpolation are refused.
func TestPolicyRunsOnTheResolvedModel(t *testing.T) {
	// An interpolated host address makes the port one that is only suggested.
	bound := mustLoad(t, "services:\n  app:\n    image: nginx:1\n    ports: [\"${BIND}:8080:80\"]\n", Var{Name: "BIND", Value: "127.0.0.1"})
	if a := bound.Services[0]; a.PublicPort != 0 || len(bound.Suggestions) != 1 || bound.Suggestions[0].HostIP != "127.0.0.1" {
		t.Fatalf("%+v %+v", a, bound.Suggestions)
	}
	refused(t, "services:\n  app:\n    image: nginx:1\n    volumes: [\"${SRC}:/s\"]\n", "services.app.volumes", "Docker socket", Var{Name: "SRC", Value: "/var/run/docker.sock"})
	refused(t, "services:\n  app:\n    image: nginx:1\n    restart: ${R}\n", "services.app.restart", "not a restart rule", Var{Name: "R", Value: "never"})
}

// Interpolation never reads the process environment.
func TestProcessEnvironmentIsNotInterpolated(t *testing.T) {
	t.Setenv("XTEST_LEAK", "from-the-process")
	st := mustLoad(t, "services:\n  app:\n    image: nginx:1\n    environment:\n      A: \"${XTEST_LEAK}\"\n      B: \"$XTEST_LEAK\"\n      XTEST_LEAK_X:\n")
	for _, e := range st.Services[0].Env {
		if strings.Contains(e.Value, "from-the-process") {
			t.Fatalf("%s read the process environment", e.Name)
		}
	}
	// "NAME" with no value takes the request's variable, never the process's.
	st = mustLoad(t, "services:\n  app:\n    image: nginx:1\n    environment: [XTEST_LEAK]\n")
	if len(st.Services[0].Env) != 0 {
		t.Fatalf("%+v", st.Services[0].Env)
	}
}

func TestInterpolationForms(t *testing.T) {
	ip := newInterpolator([]Var{{Name: "A", Value: "a"}, {Name: "E", Value: ""}, {Name: "S", Value: "secret-value", Secret: true}})
	for in, want := range map[string]string{
		"$A": "a", "${A}": "a", "${B:-d}": "d", "${E:-d}": "d", "${E-d}": "", "${A:+x}": "x", "${B+x}": "",
		"$$A": "$A", "x$": "x$", "${B:-${A}}": "a", "$1": "$1",
	} {
		got, _, err := ip.expand(in)
		if err != nil || got != want {
			t.Errorf("%q -> %q, %v (want %q)", in, got, err, want)
		}
	}
	if _, _, err := ip.expand("${B:?set B please}"); err == nil || !strings.Contains(err.Error(), "set B please") {
		t.Errorf("required: %v", err)
	}
	// A message built from a secret is never shown.
	if _, _, err := ip.expand("${B:?$S}"); err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Errorf("secret leaked: %v", err)
	}
	if _, sec, _ := ip.expand("x${S}"); !sec {
		t.Error("secret use not recorded")
	}
	if _, _, err := ip.expand("${A"); err == nil {
		t.Error("unclosed accepted")
	}
}

// A secret variable may only reach environment values; never an image, a port or the
// command text.
func TestSecretsStayInTheEnvironment(t *testing.T) {
	s := Var{Name: "S", Value: "hunter2-hunter2", Secret: true}
	refused(t, "services:\n  app:\n    image: \"nginx:${S}\"\n", "services.app.image", "secret", s)
	refused(t, "services:\n  app:\n    image: nginx:1\n    command: [\"--pw\", \"${S}\"]\n", "services.app.command", "secret", s)
	// The supported way: $$(NAME) in the file becomes a $(NAME) reference.
	st := mustLoad(t, "services:\n  app:\n    image: redis:7\n    environment: {PW: \"${S}\"}\n    command: [redis-server, --requirepass, \"$$(PW)\"]\n", s)
	if st.Services[0].Command[2] != "$(PW)" {
		t.Fatalf("%q", st.Services[0].Command)
	}
	refused(t, "services:\n  app:\n    image: redis:7\n    command: [redis-server, \"$$(NOPE)\"]\n", "services.app.command", "not in the service")
	// A short secret cannot be redacted reliably, so it is refused.
	refused(t, "services:\n  app:\n    image: nginx:1\n    environment: {A: \"${T}\"}\n", "services.app.environment", "at least", Var{Name: "T", Value: "short", Secret: true})
}

// No remote include or extends, and file references need a directory.
func TestRemoteAndFileReferences(t *testing.T) {
	refused(t, "include:\n  - https://example.com/c.yml\nservices:\n  a:\n    image: nginx:1\n", "include", "remote")
	refused(t, "include:\n  - path: git@github.com:x/y.git\nservices:\n  a:\n    image: nginx:1\n", "include", "remote")
	refused(t, "services:\n  a:\n    image: nginx:1\n    extends:\n      file: https://example.com/base.yml\n      service: web\n", "services.a.extends", "remote")
	refused(t, "services:\n  a:\n    image: nginx:1\n    env_file: https://example.com/.env\n", "services.a.env_file", "remote")
	refused(t, "include: [other.yml]\nservices:\n  a:\n    image: nginx:1\n", "include", "no project directory")
}

// Path escapes are refused by InsideDir: "..", absolute paths and symlinks out.
func TestInsideDirRefusesEscapes(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ok.env"), []byte("A=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "dirlink")); err != nil {
		t.Fatal(err)
	}
	if _, err := InsideDir(root, "ok.env"); err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[string]string{
		"../x": "leaves", "a/../../x": "leaves", "/etc/passwd": "absolute", "link": "outside", "dirlink/secret": "outside",
		"https://example.com/x": "remote", `..\x`: "leaves",
	} {
		if _, err := InsideDir(root, ref); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", ref, err)
		}
	}
	// The directory source runs the same rule for env_file and refuses the escape.
	_, err := Load(DirSource{Root: root, Name: "ok.env"}, "shop", nil)
	if err == nil {
		t.Fatal("a non-compose file loaded")
	}
	if err := os.WriteFile(filepath.Join(root, "compose.yml"), []byte("services:\n  a:\n    image: nginx:1\n    env_file: ../x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Load(DirSource{Root: root, Name: "compose.yml"}, "shop", nil)
	var ce *Error
	if !errors.As(err, &ce) || !strings.Contains(ce.Problems[0].Reason, "leaves") {
		t.Fatalf("%v", err)
	}
}

func TestAliasBombIsBounded(t *testing.T) {
	var b strings.Builder
	b.WriteString("x-a: &a [1,1,1,1,1,1,1,1,1,1]\n")
	prev := "a"
	for i := 0; i < 8; i++ {
		name := string(rune('b' + i))
		b.WriteString("x-" + name + ": &" + name + " [")
		for j := 0; j < 10; j++ {
			if j > 0 {
				b.WriteString(",")
			}
			b.WriteString("*" + prev)
		}
		b.WriteString("]\n")
		prev = name
	}
	b.WriteString("services:\n  app:\n    image: nginx:1\n    <<: *" + prev + "\n")
	if _, err := load(t, b.String()); err == nil {
		t.Fatal("accepted")
	}
}

func TestStackShapeRules(t *testing.T) {
	refused(t, "name: other\nservices:\n  a:\n    image: nginx:1\n", "name", "deployed as")
	refused(t, "services:\n  a:\n    image: nginx:1\n    depends_on: [b]\n  b:\n    image: nginx:1\n    depends_on: [a]\n", "services", "cycle")
	refused(t, "services:\n  a:\n    image: nginx:1\n    volumes: [d:/d]\n  b:\n    image: nginx:1\n    volumes: [d:/e]\nvolumes:\n  d:\n", "services.b.volumes", "already used")
	refused(t, "services:\n  a:\n    image: nginx:1\n    volumes: [nope:/d]\n", "services.a.volumes", "not declared")
	refused(t, "services:\n  a:\n    command: x\n", "services.a.image", "needs an image")
	refused(t, "services:\n  a:\n    image: nginx:1\n    deploy: {replicas: 11}\n", "services.a.deploy.replicas", "1 to 10")
	refused(t, "services:\n  a:\n    image: nginx:1\n    mem_limit: 1000000\n", "services.a.mem_limit", "MiB")
	refused(t, "services:\n  a:\n    image: nginx:1\n    command: \"sh -c 'echo hi' && x\"\n", "services.a.command", "needs a shell")
	refused(t, "services:\n  a:\n    image: nginx:1\n    depends_on: {b: {condition: service_completed_successfully}}\n  b:\n    image: nginx:1\n", "services.a.depends_on", "before a deploy")
	if _, err := Load(Inline(good), "Bad Name", nil); err == nil {
		t.Fatal("a bad project name was accepted")
	}
}

// A list or mapping that holds itself is refused, not walked for ever: it ended the process.
func TestSelfReferencingAliasIsRefused(t *testing.T) {
	debug.SetMaxStack(64 << 20)
	for _, f := range []string{
		"include: &a [*a]\nservices: {a: {image: nginx}}\n",
		"services: {a: {image: nginx, env_file: &a [*a, *a]}}\n",
		"services: {a: {image: nginx, extends: &a {path: *a}}}\n",
		"services: {a: &a {image: nginx, <<: *a}}\n",
		"services: {a: {image: nginx, command: &a [*a]}}\n",
		"services: {a: {image: nginx, expose: &a [*a]}}\n",
		"services: {a: {image: nginx, ports: &a [*a]}}\n",
		"services: {a: {image: nginx, volumes: &a [*a]}}\n",
		"services: &a {a: *a}\n",
	} {
		if _, err := load(t, f); err == nil {
			t.Error("accepted:", f)
		}
	}
}

// Valid Compose, and never possible here: without this the apply stopped half way, with the app
// made and its volumes not.
func TestOneVolumeAtTwoPlacesIsRefusedByTheCheck(t *testing.T) {
	refused(t, "services: {web: {image: nginx, volumes: ['a:/x', 'a:/y']}}\nvolumes: {a: {}}\n", "services.web.volumes[1]", "at two places")
}
