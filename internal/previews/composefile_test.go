package previews

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

const (
	composeFile = `
services:
  web:
    build: {context: app, dockerfile: Dockerfile.prod}
    ports: ["8080:3000"]
    environment: {FROM_FILE: "${KEY:-none}", OTHER: x}
  db:
    image: postgres:16
  cache:
    image: redis:7.4
    volumes: ["cache:/data"]
volumes: {cache: {}}
`
	composeWebOnly = "services:\n  web:\n    build: {context: app}\n"
)

// composeRig is a preview from a Compose file, read and applied.
func composeRig(t *testing.T, file string) *settleRig {
	t.Helper()
	s, _ := readRig(t)
	s.serve(file)
	s.apply(shaA)
	return s
}

func (s *settleRig) serve(file string) {
	s.p.ReadFile = func(context.Context, deploy.PreviewRead) ([]byte, bool, error) { return []byte(file), true, nil }
}

// apply runs the pending read of commit and settles.
func (s *settleRig) apply(commit string) {
	s.t.Helper()
	if err := s.read(commit); err != nil {
		s.t.Fatal(err)
	}
	s.end("preview_read", ok)
	s.settle()
}

func (s *settleRig) column(name, column string) string {
	s.t.Helper()
	return s.text(`SELECT ifnull(`+column+`, '-') FROM services WHERE id = ?`, s.id(name))
}

func (s *settleRig) services() string {
	s.t.Helper()
	return s.text(`SELECT group_concat(name, ' ') FROM (SELECT v.name FROM services v JOIN previews p ON p.project_id = v.project_id ORDER BY v.name)`)
}

// Plan 0045, B8: the preview is made from the file: the built service from the commit with
// the file's context, an added one, and the project's database as it is.
func TestPreviewFromAComposeFile(t *testing.T) {
	s := composeRig(t, composeFile)
	if got := s.state(); got != "creating" {
		t.Fatal(got)
	}
	if got := s.services(); got != "cache db web" {
		t.Fatal(got)
	}
	if got := s.column("db", "image_ref"); strings.Contains(got, "16") {
		t.Error("the file changed the database: ", got)
	}
	if got := s.text(`SELECT dockerfile || '@' || context_dir || ' ' || pinned_ref FROM git_sources WHERE service_id = ?`, s.id("web")); got != "Dockerfile.prod@app refs/heads/feature" && !strings.HasPrefix(got, "Dockerfile.prod@app refs/heads/") {
		t.Error(got)
	}
	if got := s.column("web", "public_port"); got != "-" {
		t.Error("a port of the server: ", got)
	}
	if got := s.column("cache", "image_ref"); !strings.Contains(got, "redis:7.4") {
		t.Error(got)
	}
	var env []deploy.PreviewVar
	if err := s.st.WriteTx(context.Background(), func(tx txT) (err error) {
		env, err = s.p.Kit.Env(context.Background(), tx, s.id("web"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	all := ""
	for _, v := range env {
		all += v.Name + "=" + v.Value + " "
	}
	// Only the preview's values: the project's KEY is not one.
	if !strings.Contains(all, "FROM_FILE=none") || !strings.Contains(all, "OTHER=x") || strings.Contains(all, "ORIGINAL") {
		t.Error(all)
	}
	// The database first, then the others; the added service runs its own image.
	s.end("deploy", ok)
	s.settle()
	if got := s.pending(); !strings.Contains(got, "deploy shop-pr-1/cache") || !strings.Contains(got, "build shop-pr-1/web") {
		t.Fatal(got, s.state())
	}
	if got := s.text(`SELECT snapshot_json FROM deploys WHERE service_id = ? ORDER BY id DESC LIMIT 1`, s.id("cache")); !strings.Contains(got, "redis:7.4") {
		t.Error(got)
	}
}

// A service that a new commit no longer lists stays as it is and is named.
func TestComposeServiceNoLongerListed(t *testing.T) {
	s := composeRig(t, composeFile)
	s.end("deploy", ok)
	s.settle()
	s.end("deploy", ok) // the added one
	s.built(shaA)
	s.settle()
	if got := s.state(); got != "active: no port of the server is published" {
		t.Fatal(got, s.pending())
	}
	image := s.column("cache", "image_ref")
	deploys := s.count("deploys WHERE service_id = ?", s.id("cache"))
	s.serve(composeWebOnly)
	s.event(ev{"updated", shaB, 2, false})
	s.settle()
	s.apply(shaB)
	if got := s.pending(); got != "build shop-pr-1/web" {
		t.Fatal(got, s.state())
	}
	s.built(shaB)
	s.settle()
	if got := s.state(); got != "active: cache: not in the project or its Compose file, and left as it is" {
		t.Fatal(got)
	}
	if s.services() != "cache db web" || s.column("cache", "image_ref") != image || s.count("deploys WHERE service_id = ?", s.id("cache")) != deploys {
		t.Error("the service did not stay as it was")
	}
}

// So does a service of the project: it keeps what the file gave it, and is not built again.
func TestComposeProjectServiceNoLongerListed(t *testing.T) {
	s := composeRig(t, composeFile)
	s.end("deploy", ok)
	s.settle()
	s.end("deploy", ok)
	s.built(shaA)
	s.settle()
	env := s.column("web", "env_version_id")
	s.serve("services:\n  cache:\n    image: redis:7.4\n    volumes: [\"cache:/data\"]\nvolumes: {cache: {}}\n")
	s.event(ev{"updated", shaB, 2, false})
	s.settle()
	s.apply(shaB)
	for range 3 {
		if strings.Contains(s.pending(), "deploy") {
			s.end("deploy", ok)
			s.settle()
		}
	}
	if got := s.state(); got != "active: web: no longer in the Compose file, and left as it is" || s.pending() != "" {
		t.Fatal(got, s.pending())
	}
	if s.column("web", "env_version_id") != env {
		t.Error("its variables were replaced")
	}
}

// "build" is for a service the project builds from this repository, and no other.
func TestComposeBuildOfAnotherRepository(t *testing.T) {
	s := newSettleRig(t, nil)
	s.exec(`UPDATE preview_settings SET compose_path = 'compose.yaml'`)
	s.exec(`UPDATE git_sources SET repo_url = 'https://git.example.net/acme/lib' WHERE service_id = 1`)
	s.serve(composeWebOnly)
	s.open()
	s.apply(shaA)
	if got := s.state(); !strings.Contains(got, "web: build is accepted only") {
		t.Fatal(got)
	}
}

func TestComposeFileRefused(t *testing.T) {
	for what, c := range map[string]struct{ file, want string }{
		"too many services":         {"services:\n  a: {image: nginx}\n  b: {image: nginx}\n  c: {image: nginx}\n", "at most 4"},
		"build of an added service": {"services:\n  new:\n    build: .\n", "build is accepted only"},
		"a context outside":         {"services:\n  web:\n    build: {context: ../..}\n", "inside the repository"},
		"a folder of the server":    {"services:\n  web:\n    image: nginx\n    volumes: ['/etc:/x']\n", "the Compose file was refused"},
		"a reserved image":          {"services:\n  web:\n    image: serverdock.invalid/s1:b1\n", "reserved"},
	} {
		s := composeRig(t, c.file)
		if got := s.state(); !strings.HasPrefix(got, "failed: ") || !strings.Contains(got, c.want) {
			t.Error(what, ": ", got)
		}
		if s.count("previews WHERE project_id IS NOT NULL") != "0" || s.pending() != "" {
			t.Error(what, ": something was left: ", s.pending())
		}
	}
}

// Two services more than the project's at most; a fork's preview none.
func TestComposeAddedServices(t *testing.T) {
	two := "services:\n  a: {image: nginx}\n  b: {image: nginx}\n"
	if s := composeRig(t, two); s.services() != "a b db web" {
		t.Fatal(s.state())
	}
}

// A fork's preview has no service the project does not have, and no secret of the list
// reaches it through the file.
func TestComposeFileOfAFork(t *testing.T) {
	for file, want := range map[string]string{
		"services:\n  extra: {image: nginx}\n": "failed: the Compose file adds services, which a fork's preview cannot have",
		"services:\n  web:\n    build: {context: app}\n    environment: {GOT: \"${TOKEN:-nothing}\"}\n": "creating",
	} {
		s := newSettleRig(t, m{"variables": []m{{"service": "web", "name": "TOKEN", "value": "sentinel-secret", "secret": true}}})
		s.exec(`UPDATE preview_settings SET compose_path = 'compose.yaml'`)
		s.serve(file)
		s.event(ev{"opened", shaA, 1, false})
		s.exec(`INSERT INTO users(id, username, created_at) VALUES (2, 'bo', 0)`)
		s.exec(`UPDATE users SET scope = 'admin' WHERE id = 2`)
		s.exec(`UPDATE previews SET fork = 1, approved_sha = head_sha, approved_by = 2, approved_at = 'x'`)
		s.server("fork", "D1")
		s.exec(`DELETE FROM services WHERE name = 'db'`) // a fork's server holds no database
		s.exec(`UPDATE preview_settings SET forks = 1, server_name = 'fork', shared_site_ok = 0`)
		s.settle()
		s.apply(shaA)
		if got := s.state(); got != want {
			t.Fatal(got, " want ", want)
		}
		if want != "creating" {
			continue
		}
		var env []deploy.PreviewVar
		if err := s.st.WriteTx(context.Background(), func(tx txT) (err error) {
			env, err = s.p.Kit.Env(context.Background(), tx, s.id("web"))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(env) != 1 || env[0].Value != "nothing" {
			t.Errorf("%+v", env)
		}
		if got := s.text(`SELECT ifnull(credential_id, '-') || ' ' || pinned_ref FROM git_sources WHERE service_id = ?`, s.id("web")); got != "- refs/pull/1/head" {
			t.Error(got)
		}
	}
}

// The preview variables fill the file, and go over what the file says; an unlisted service of
// the project that never ran is made as without a file.
func TestComposeFileVariables(t *testing.T) {
	s := newSettleRig(t, m{"variables": []m{{"service": "web", "name": "MODE", "value": "preview"}}})
	s.exec(`UPDATE preview_settings SET compose_path = 'deploy/compose.yaml'`)
	s.serve("services:\n  web:\n    build: {context: .., dockerfile: build/Dockerfile}\n    environment: {MODE: production, SAID: \"${MODE}\"}\n")
	s.open()
	s.apply(shaA)
	var env []deploy.PreviewVar
	if err := s.st.WriteTx(context.Background(), func(tx txT) (err error) {
		env, err = s.p.Kit.Env(context.Background(), tx, s.id("web"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(env) != 2 || env[0].Value != "preview" || env[1].Value != "preview" {
		t.Errorf("%+v", env)
	}
	if got := s.text(`SELECT dockerfile || '@' || context_dir FROM git_sources WHERE service_id = ?`, s.id("web")); got != "build/Dockerfile@" {
		t.Error(got)
	}

	s = composeRig(t, "services:\n  cache: {image: redis}\n")
	if got := s.services(); got != "cache db web" || s.count("git_sources WHERE service_id = ? AND pinned_ref IS NOT NULL", s.id("web")) != "1" {
		t.Error(got, s.state())
	}
}

// Nothing is made from a file of another commit than the one being applied.
func TestComposeFileOfAnotherCommit(t *testing.T) {
	s := composeRig(t, composeWebOnly)
	s.exec(`UPDATE previews SET head_sha = ?`, shaB)
	s.settle()
	if got := s.pending(); !strings.Contains(got, "preview_read") || s.text(`SELECT applied_sha FROM previews`) != shaA {
		t.Fatal(got, s.state())
	}
}

// An image the file leaves as the project has it runs as the project's does, by id; another
// one is pulled by its own name.
func TestComposeImageOfTheProject(t *testing.T) {
	for file, pinned := range map[string]bool{"nginx:1.27": true, "nginx:1.28": false} {
		s := newSettleRig(t, nil)
		s.exec(`UPDATE preview_settings SET compose_path = 'compose.yaml'`)
		s.exec(`DELETE FROM git_sources WHERE service_id = 1`)
		s.exec(`UPDATE services SET image_ref = 'nginx:1.27' WHERE id = 1`)
		s.live(1, `{"v":2,"image_ref":"nginx:1.27","health":{"kind":"tcp","timeout_s":60,"passes":3},"strategy":"blue_green","drain_s":10,"stop_grace_s":10,"container_port":3000}`)
		s.serve("services:\n  web: {image: \"" + file + "\"}\n")
		s.open()
		s.apply(shaA)
		s.end("deploy", ok) // the database
		s.settle()
		got := s.text(`SELECT ifnull(snapshot_json, '') FROM deploys WHERE service_id = ? ORDER BY id DESC LIMIT 1`, s.id("web"))
		if strings.Contains(got, `"image_id":"sha256:`+strings.Repeat("1", 64)) != pinned || !strings.Contains(got, "nginx") {
			t.Error(file, ": ", got, s.state())
		}
	}
}

// A service of an earlier commit's file that never ran is not made again, and a preview
// does not stay failed for it; emptying the path ends the same way.
func TestComposeServiceOfAnEarlierFileIsNotMadeAgain(t *testing.T) {
	for what, without := range map[string]func(*settleRig){
		"the file dropped it": func(s *settleRig) { s.serve(composeWebOnly) },
		"the path is emptied": func(s *settleRig) { s.save(m{"compose_path": ""}) },
	} {
		s := composeRig(t, composeFile)
		s.end("deploy", ok) // the database
		s.settle()
		s.end("deploy", failed) // cache, which never ran
		s.end("build", ok)
		s.queueDeploy(s.id("web"), shaA)
		s.end("deploy", ok)
		s.settle()
		cache := s.count("deploys WHERE service_id = ?", s.id("cache"))
		without(s)
		s.event(ev{"updated", shaB, 2, false})
		s.settle()
		if strings.Contains(s.pending(), "preview_read") {
			s.apply(shaB)
		}
		for range 3 {
			if strings.Contains(s.pending(), "build") {
				s.built(shaB)
				s.settle()
			}
		}
		if got := s.state(); got != "active: cache: not in the project or its Compose file, and left as it is" || s.pending() != "" {
			t.Error(what, ": ", got, " ", s.pending())
		}
		if s.count("deploys WHERE service_id = ?", s.id("cache")) != cache {
			t.Error(what, ": it was deployed again")
		}
	}
}

// What a file set on a service of the project stands no longer once no file defines it:
// Dockerfile, context, source, command and volumes are the project's again.
func TestComposeDefinitionDoesNotOutliveTheFile(t *testing.T) {
	const file = `
services:
  web:
    build: {context: app, dockerfile: Dockerfile.prod}
    command: ["bad"]
    volumes: ["data:/data"]
volumes: {data: {}}
`
	const image = "services:\n  web: {image: nginx, command: [\"bad\"], volumes: [\"data:/data\"]}\nvolumes: {data: {}}\n"
	const other = "services:\n  cache: {image: redis}\n"
	definition := func(s *settleRig) string {
		return s.text(`SELECT ifnull(command_json, '-') || ' ' || ifnull(container_port, '-') || ' ' ||
			(SELECT COUNT(*) FROM service_volumes v WHERE v.service_id = s.id AND detached_at IS NULL) || ' ' ||
			ifnull((SELECT ifnull(dockerfile, '') || '@' || ifnull(context_dir, '') FROM git_sources g WHERE g.service_id = s.id), 'no source') FROM services s WHERE id = ?`, s.id("web"))
	}
	for what, c := range map[string]struct {
		file    string
		without func(*settleRig)
	}{
		"the path is emptied":   {file, func(s *settleRig) { s.save(m{"compose_path": ""}) }},
		"never ran, not listed": {image, func(s *settleRig) { s.serve(other) }},
	} {
		s := composeRig(t, c.file)
		if got := definition(s); !strings.HasPrefix(got, `["bad"]`) {
			t.Fatal(what, ": ", got)
		}
		clean := newSettleRig(t, nil)
		clean.open()
		c.without(s)
		s.event(ev{"updated", shaB, 2, false})
		s.settle()
		if strings.Contains(s.pending(), "preview_read") {
			s.apply(shaB)
		}
		if got, want := definition(s), definition(clean); got != want {
			t.Errorf("%s: %q, want %q (%s)", what, got, want, s.state())
		}
	}
}

// The services a file may add count toward what a preview may use.
func TestPreviewMemoryCountsAddedServices(t *testing.T) {
	g := newRig(t)
	without := g.save(nil).PreviewMemoryMB
	with := g.save(m{"compose_path": "compose.yaml"}).PreviewMemoryMB
	if with != without+extraServices*defaultMemory {
		t.Error(without, with)
	}
}

// A service starts after those it names in depends_on run, and not at all when one fails.
func TestComposeDependsOn(t *testing.T) {
	const file = "services:\n  aaa: {image: nginx, depends_on: [bbb]}\n  bbb: {image: nginx, depends_on: [zzz]}\n  zzz: {image: nginx}\n"
	start := func() *settleRig {
		s := newSettleRig(t, nil)
		s.exec(`UPDATE preview_settings SET compose_path = 'compose.yaml'`)
		s.exec(`DELETE FROM services WHERE id = 1`)
		s.serve("services:\n  one: {image: nginx}\n")
		s.exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			SELECT 8, project_id, 'aaa', 'nginx', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x' FROM services WHERE id = 2`)
		s.serve(file)
		s.open()
		s.apply(shaA)
		s.end("deploy", ok) // the database
		s.settle()
		return s
	}
	s := start()
	if got := s.pending() + "|" + s.state(); got != "deploy shop-pr-1/zzz|creating: bbb waits for zzz; aaa waits for bbb" {
		t.Fatal(got)
	}
	s.end("deploy", ok)
	s.settle()
	if got := s.pending(); got != "deploy shop-pr-1/bbb" {
		t.Fatal(got, s.state())
	}
	s.end("deploy", ok)
	s.settle()
	if got := s.pending(); got != "deploy shop-pr-1/aaa" {
		t.Fatal(got, s.state())
	}

	s = start()
	s.end("deploy", failed)
	s.settle()
	if got := s.pending() + "|" + s.state(); got != "|failed: zzz: the deploy failed" {
		t.Error(got)
	}
}

// Names without a value are said, never a value; a name with two values has none.
func TestComposeVariablesWithoutAValue(t *testing.T) {
	s := newSettleRig(t, nil)
	s.exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT 8, project_id, 'api', 'nginx', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x' FROM services WHERE id = 2`)
	s.save(m{"compose_path": "compose.yaml", "variables": []m{
		{"service": "web", "name": "BOTH", "value": "sentinel-one", "secret": true},
		{"service": "api", "name": "BOTH", "value": "sentinel-two", "secret": true},
	}})
	s.serve("services:\n  api: {image: nginx, environment: {GOT: \"${BOTH}\", URL: \"${API_URL}\"}}\n  web: {build: .}\n")
	s.open()
	s.apply(shaA)
	s.end("deploy", ok) // the database
	s.settle()
	s.end("deploy", ok)
	s.end("build", ok)
	s.queueDeploy(s.id("web"), shaA)
	s.end("deploy", ok)
	s.settle()
	if got := s.state(); got != "active: no value for API_URL, BOTH" {
		t.Error(got, " ", s.pending())
	}
}

// A service the file lists runs within the preview's limits, behind its login and at its
// address, with the project's protection.
func TestComposeServiceIsConfined(t *testing.T) {
	s := newSettleRig(t, m{"login_user": "look", "login_password": "a-long-password-1", "memory_mb": 256, "cpus_milli": 250})
	s.exec(`UPDATE preview_settings SET compose_path = 'compose.yaml'`)
	s.exec(`UPDATE services SET no_new_privileges = 1 WHERE id = 1`)
	s.serve("services:\n  web:\n    build: .\n    mem_limit: 4g\n    cpus: 4\n")
	s.open()
	s.apply(shaA)
	got := s.text(`SELECT memory_mb || ' ' || cpus_milli || ' ' || no_new_privileges || ' ' ||
		(SELECT group_concat(username) FROM site_logins l WHERE l.service_id = v.id) || ' ' ||
		(SELECT COUNT(*) FROM domains d WHERE d.service_id = v.id) FROM services v WHERE id = ?`, s.id("web"))
	if got != "256 250 1 look 1" {
		t.Error(got, " ", s.state())
	}
}

// Both folders of a build stay inside the repository.
func TestComposeBuildPaths(t *testing.T) {
	for _, b := range []compose.Build{{Context: "/etc"}, {Context: "../.."}, {Context: ".", Dockerfile: "../Dockerfile"}, {Context: ".", Dockerfile: "/Dockerfile"}} {
		if c, d, err := buildPaths("deploy/compose.yaml", &b); err == nil {
			t.Errorf("%+v: %q %q", b, c, d)
		}
	}
}

// A fork's file adds no service, also when the project has since got one more.
func TestComposeForkAddsNothingAfterTheProjectGrew(t *testing.T) {
	s := newSettleRig(t, nil)
	s.exec(`UPDATE preview_settings SET compose_path = 'compose.yaml'`)
	s.serve("services:\n  web: {build: .}\n")
	s.event(ev{"opened", shaA, 1, false})
	s.exec(`INSERT INTO users(id, username, created_at) VALUES (2, 'bo', 0)`)
	s.exec(`UPDATE users SET scope = 'admin' WHERE id = 2`)
	s.exec(`UPDATE previews SET fork = 1, approved_sha = head_sha, approved_by = 2, approved_at = 'x'`)
	s.server("fork", "D1")
	s.exec(`DELETE FROM services WHERE name = 'db'`)
	s.exec(`UPDATE preview_settings SET forks = 1, server_name = 'fork', shared_site_ok = 0`)
	s.settle()
	s.apply(shaA)
	// The project grows after the preview was made, and the next commit is approved.
	s.exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT 8, project_id, 'later', 'nginx', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x' FROM services WHERE id = 1`)
	s.serve("services:\n  web: {build: .}\n  evil: {image: evil/miner}\n")
	s.exec(`UPDATE previews SET head_sha = ?1, approved_sha = ?1`, shaB)
	s.settle()
	s.apply(shaB)
	if got := s.state(); got != "failed: the Compose file adds services, which a fork's preview cannot have" {
		t.Error(got)
	}
}

// A refused file is not parsed again at each settle, until a Rebuild; one that is too large
// to read is not kept at all.
func TestComposeRefusedFileIsNotReadAgain(t *testing.T) {
	s := composeRig(t, "services:\n  web: {image: nginx, privileged: true}\n")
	before := s.state()
	s.exec(`UPDATE previews SET compose_file = x'00'`) // read again, it would say so
	s.settle()
	s.boot()
	if got := s.state(); got != before || !strings.HasPrefix(got, "failed: ") {
		t.Error(before, " then ", got)
	}

	var bomb strings.Builder
	bomb.WriteString("x-a: &a {0")
	for i := range 9000 {
		fmt.Fprintf(&bomb, ",%d", i+1)
	}
	bomb.WriteString("}\nservices:\n  web:\n    <<: [" + strings.Repeat("*a,", 19) + "*a]\n")
	if _, err := compose.ServiceNames([]byte(bomb.String())); err == nil || !strings.Contains(err.Error(), "too many values") {
		t.Error(err)
	}
	s, _ = readRig(t)
	s.serve(bomb.String())
	if err := s.read(shaA); err == nil || !strings.Contains(err.Error(), "too many values") || s.text(`SELECT ifnull(read_sha, 'none') FROM previews`) != "none" {
		t.Error("the read job: ", err)
	}
}

// A database waits for nothing, whatever the file says: every app waits for it.
func TestComposeDatabaseWithDependsOn(t *testing.T) {
	s := composeRig(t, "services:\n  web: {build: .}\n  db: {image: postgres:17, depends_on: [web]}\n")
	if got := s.pending(); got != "deploy shop-pr-1/db" {
		t.Error(got, " ", s.state())
	}
}

// A database the project got after the preview was made is not one it can wait for; the way
// out that the reason names gives the preview that database.
func TestComposeDependsOnALaterDatabase(t *testing.T) {
	s := composeRig(t, composeWebOnly)
	s.end("deploy", ok)
	s.settle()
	s.built(shaA)
	s.settle()
	s.exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (8, 1, 'cache', 'postgres:17', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
	s.exec(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (8, 'postgres', 'app', 'app', 'x')`)
	s.setEnv(8, deploy.PreviewVar{Name: "POSTGRES_PASSWORD", Value: "ORIGINALCACHE", Secret: true})
	s.live(8, `{"v":2,"image_ref":"postgres:17","health":{"kind":"running","timeout_s":60,"passes":3},"strategy":"stop_first","drain_s":10,"stop_grace_s":10}`)
	s.serve("services:\n  web: {build: ., depends_on: [cache]}\n  cache: {image: postgres:17}\n")
	s.event(ev{"updated", shaB, 2, false})
	s.settle()
	s.apply(shaB)
	want := "failed: web depends on cache, which the project got after this preview was made: remove the preview, then press Rebuild"
	if got := s.state(); got != want || s.pending() != "" {
		t.Fatal(got, " ", s.pending())
	}

	if _, err := s.removeButton(); err != nil {
		t.Fatal(err)
	}
	s.settle()
	for range 3 {
		if strings.Contains(s.pending(), "service_delete") {
			s.end("service_delete", ok)
			s.settle()
		}
	}
	if got := s.state(); got != "closed" {
		t.Fatal(got, " ", s.pending())
	}
	if _, err := call[PreviewOut](s.rig, admin(), "previews.rebuild", m{"project": "shop", "number": 1}); err != nil {
		t.Fatal(err)
	}
	s.settle()
	if strings.Contains(s.pending(), "preview_read") {
		s.apply(shaB)
	}
	for range 3 {
		if strings.Contains(s.pending(), "deploy") {
			s.end("deploy", ok)
			s.settle()
		}
	}
	if got := s.pending() + "|" + s.state() + "|" + s.services(); got != "build shop-pr-1/web|creating|cache db web" {
		t.Error(got)
	}
}

// What settling needs of the file is kept when it is applied: it is not read again, so a
// variable removed since counts only after a Rebuild.
func TestComposeAppliedFileIsNotReadAgain(t *testing.T) {
	s := newSettleRig(t, nil)
	settings := func(vars ...m) {
		s.save(m{"compose_path": "compose.yaml", "variables": vars})
	}
	token := m{"service": "web", "name": "TOKEN", "value": "sentinel", "secret": true}
	settings(token)
	s.serve("services:\n  web: {build: ., environment: {A: \"${TOKEN:?needed}\", B: \"${LATER}\"}}\n")
	s.open()
	s.apply(shaA)
	s.end("deploy", ok)
	s.settle()
	s.built(shaA)
	s.settle()
	const want = "active: no value for LATER"
	if got := s.state(); got != want {
		t.Fatal(got, " ", s.pending())
	}
	kept := s.text(`SELECT applied_file FROM previews`)
	if kept != `{"services":[{"name":"web"}],"notes":["no value for LATER"]}` {
		t.Error(kept)
	}
	settings(m{"service": "web", "name": "LATER", "value": "x"})
	s.exec(`UPDATE previews SET compose_file = x'00'`) // read again, it would say so
	s.p.Daily(context.Background())
	s.settle()
	s.boot()
	if got := s.state(); got != want || s.pending() != "" {
		t.Error(got, " ", s.pending())
	}
	// Made before the column: it settles all the same.
	s.exec(`UPDATE previews SET applied_file = NULL`)
	s.settle()
	if got := s.state(); got != "active" || s.pending() != "" {
		t.Error("without it: ", got, " ", s.pending())
	}
	if _, err := call[PreviewOut](s.rig, admin(), "previews.rebuild", m{"project": "shop", "number": 1}); err != nil {
		t.Fatal(err)
	}
	s.settle()
	s.apply(shaA)
	if got := s.state(); !strings.HasPrefix(got, "failed: ") || !strings.Contains(got, "TOKEN") {
		t.Error("after a Rebuild: ", got)
	}
}

// The order is kept too: a start of ServerDock while one service waits for another.
func TestComposeRestartWhileOneWaits(t *testing.T) {
	s := composeRig(t, "services:\n  web: {build: ., depends_on: [aaa]}\n  aaa: {image: nginx}\n")
	s.end("deploy", ok) // the database
	s.settle()
	before := s.state() + " | " + s.pending()
	if before != "creating: web waits for aaa | deploy shop-pr-1/aaa" {
		t.Fatal(before)
	}
	s.exec(`UPDATE previews SET compose_file = x'00'`)
	s.boot()
	if got := s.state() + " | " + s.pending(); got != before {
		t.Error(got)
	}
	s.end("deploy", ok)
	s.settle()
	if got := s.pending(); got != "build shop-pr-1/web" {
		t.Error(got, " ", s.state())
	}
}
