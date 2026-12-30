package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"go.yaml.in/yaml/v3"

	"github.com/Docker-Hunterpedia/serverdock/internal/templates"
)

// blueprint is one template of a made-up collection.
type blueprint struct{ toml, compose, description, tags string }

const web = `[config]
env = ["ADMIN_PASSWORD=${password:24}", "URL=http://${domain}"]
[[config.domains]]
serviceName = "web"
port = 80
host = "${domain}"
`

const webFile = `services:
  web:
    image: example/web
    ports: ["80:80", "2222:22"]
    environment:
      ADMIN_PASSWORD: ${ADMIN_PASSWORD}
      PUBLIC_URL: ${URL}
      DB_PASSWORD: changeme
`

func collect(t *testing.T, all map[string]blueprint) (src, logos string) {
	t.Helper()
	src, logos = t.TempDir(), t.TempDir()
	for id, b := range all {
		dir := filepath.Join(src, "blueprints", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if b.description == "" {
			b.description = "An app that does a useful thing. Deploy it on Dokploy today."
		}
		m, _ := json.Marshal(map[string]any{"id": id, "name": id, "description": b.description, "tags": strings.Fields(b.tags)})
		for name, data := range map[string]string{"meta.json": string(m), "template.toml": b.toml, "docker-compose.yml": b.compose} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(logos, id+".webp"), []byte("RIFF\x00\x00\x00\x00WEBPVP8 "), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return src, logos
}

// importInto runs the importer and returns the archive and what it printed.
func importInto(t *testing.T, src, logos, out string) (fs.FS, string) {
	t.Helper()
	var log bytes.Buffer
	if err := run(src, logos, "abc1234", out, "../../../templates", true, &log); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	texts, err := templates.Texts(z)
	if err != nil {
		t.Fatal(err)
	}
	// The files of the archive: its own entries, and the texts its parts hold.
	all := fstest.MapFS{}
	for name, data := range texts {
		all[name] = &fstest.MapFile{Data: data}
	}
	index, err := fs.ReadFile(z, "index.json")
	if err != nil {
		t.Fatal(err)
	}
	all["index.json"] = &fstest.MapFile{Data: index}
	return all, log.String()
}

func read(t *testing.T, fsys fs.FS, name string) string {
	t.Helper()
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestImport(t *testing.T) {
	src, logos := collect(t, map[string]blueprint{
		"good_app": {toml: web, compose: webFile, tags: "monitoring"},
		"files":    {toml: web + "[[config.mounts]]\nfilePath = \"a.conf\"\ncontent = \"x\"\n", compose: webFile},
		"signed":   {toml: strings.Replace(web, "${password:24}", "${jwt:secret:payload}", 1), compose: webFile},
		"two":      {toml: web + "[[config.domains]]\nserviceName = \"web\"\nport = 8080\nhost = \"${domain}\"\n", compose: webFile},
		"socket":   {toml: web, compose: webFile + "    volumes: [\"/var/run/docker.sock:/var/run/docker.sock\"]\n"},
		"written":  {toml: web, compose: webFile + "      API_TOKEN: 0f9a8b7c6d5e4f3a2b1c\n"},
		"gitea":    {toml: web, compose: webFile}, // ServerDock has its own
	})
	out := filepath.Join(t.TempDir(), "community.zip")
	z, log := importInto(t, src, logos, out)

	var idx templates.Index
	if err := json.Unmarshal([]byte(read(t, z, "index.json")), &idx); err != nil {
		t.Fatal(err)
	}
	if len(idx.Templates) != 1 || idx.Templates[0].ID != "good-app" || !idx.Templates[0].Logo || idx.Commit != "abc1234" {
		t.Fatalf("%+v\n%s", idx, log)
	}
	e := idx.Templates[0]
	if e.Category != "Monitoring" || e.Origin != templates.OriginCommunity || e.Version != "1" || e.AppVersion != "latest" || e.Summary != "An app that does a useful thing." {
		t.Errorf("%+v", e)
	}
	if !slices.Equal(idx.Logos, []string{"gitea"}) {
		t.Errorf("logos of tested templates: %v", idx.Logos)
	}
	for _, id := range []string{"files", "signed", "two", "socket", "written"} {
		if !strings.Contains(log, "left out "+id+": ") {
			t.Errorf("%s: no reason printed\n%s", id, log)
		}
		if _, err := fs.Stat(z, id+"/compose.yaml"); err == nil {
			t.Errorf("%s was taken", id)
		}
	}

	compose, meta := read(t, z, "good-app/compose.yaml"), read(t, z, "good-app/template.toml")
	for _, want := range []string{"127.0.0.1:8080:80", "${ADMIN_PASSWORD}", "https://${APP_DOMAIN}", "${DB_PASSWORD}"} {
		if !strings.Contains(compose, want) {
			t.Errorf("the file lacks %s:\n%s", want, compose)
		}
	}
	for _, not := range []string{"changeme", "2222:22", "80:80\n", "${password"} {
		if strings.Contains(compose, "\""+not) || strings.Contains(compose, " "+not) {
			t.Errorf("the file still has %q:\n%s", not, compose)
		}
	}
	for _, want := range []string{`kind = "setup"`, "Not published: port 22", `shape = "password"`, `from = "host"`} {
		if !strings.Contains(meta, want) {
			t.Errorf("template.toml lacks %s:\n%s", want, meta)
		}
	}

	// The same input gives the same bytes, and the same versions.
	first, _ := os.ReadFile(out)
	importInto(t, src, logos, out)
	if second, _ := os.ReadFile(out); !bytes.Equal(first, second) {
		t.Error("a second import gives another file")
	}
	// New words give no new version; a new image does.
	dir := filepath.Join(src, "blueprints", "good_app")
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"name":"Good","description":"Other words about the same app.","tags":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	z, _ = importInto(t, src, logos, out)
	if got := read(t, z, "good-app/template.toml"); !strings.Contains(got, `version = "1"`) {
		t.Errorf("new words:\n%s", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(strings.Replace(webFile, "example/web", "example/web:2.0", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	z, _ = importInto(t, src, logos, out)
	if got := read(t, z, "good-app/template.toml"); !strings.Contains(got, `version = "2"`) {
		t.Errorf("a new image:\n%s", got)
	}
}

func TestWordsAboutAnApp(t *testing.T) {
	summary, _ := words("X", "X is a tool that you can self-host with Dokploy.", nil)
	if strings.Contains(strings.ToLower(summary), "dokploy") || summary == "" {
		t.Errorf("%q", summary)
	}
	summary, description := words("X", strings.Repeat("A long sentence about it. ", 12), nil)
	if len([]rune(summary)) > longest || !strings.HasSuffix(summary, "…") || description == "" {
		t.Errorf("%q %q", summary, description)
	}
	if got := category([]string{"no-such-tag"}); got != "Other" {
		t.Errorf("category %q", got)
	}
}

func TestAnAppWaitsForItsDatabase(t *testing.T) {
	const file = `services:
  web:
    image: example/web
    depends_on: [cache]
    environment:
      DB_HOST: maria
      PG_URL: postgres://app@pg:5432/app
      MONGO: mongodb://docs:27017
  maria:
    image: mariadb:11
  pg:
    image: postgres:17-alpine
    healthcheck:
      test: ["CMD", "pg_isready"]
  docs:
    image: percona/percona-server-mongodb:4.4
  cache:
    image: redis:7
  admin:
    image: example/admin
    depends_on:
      pg:
        condition: service_started
  alone:
    image: example/maria-tools
`
	var tree yaml.Node
	if err := yaml.Unmarshal([]byte(file), &tree); err != nil {
		t.Fatal(err)
	}
	waitForDatabases(mapGet(tree.Content[0], "services"))
	out, err := yaml.Marshal(&tree)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Services map[string]struct {
			DependsOn any `yaml:"depends_on"`
			Check     *struct {
				Test    []string
				Retries int
			} `yaml:"healthcheck"`
		}
	}
	if err := yaml.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	on := func(service string) string {
		b, _ := json.Marshal(got.Services[service].DependsOn)
		return string(b)
	}
	const healthy = `{"condition":"service_healthy"}`
	if want := `{"cache":{"condition":"service_started"},"docs":` + healthy + `,"maria":` + healthy + `,"pg":` + healthy + `}`; on("web") != want {
		t.Errorf("web waits for %s", on("web"))
	}
	if on("admin") != `{"pg":`+healthy+`}` || on("alone") != "null" || on("maria") != "null" {
		t.Errorf("admin %s, alone %s, maria %s", on("admin"), on("alone"), on("maria"))
	}
	for name, want := range map[string]string{"maria": "mariadb-admin", "docs": `--host "$$(hostname)"`} {
		c := got.Services[name].Check
		if c == nil || c.Retries != 10 || c.Test[0] != "CMD-SHELL" || !strings.Contains(c.Test[1], want) {
			t.Errorf("%s: %+v", name, c)
		}
	}
	if c := got.Services["pg"].Check; len(c.Test) != 2 || c.Test[0] != "CMD" {
		t.Errorf("a check that was there: %+v", c)
	}
	if got.Services["cache"].Check != nil || got.Services["alone"].Check != nil {
		t.Error("a check where there is no database")
	}
}

// No two services wait for each other.
func TestWaitingMakesNoCircle(t *testing.T) {
	var tree yaml.Node
	if err := yaml.Unmarshal([]byte("a:\n  image: mysql:8\n  environment: {PEER: b}\nb:\n  image: mysql:8\n  environment: {PEER: a}\n"), &tree); err != nil {
		t.Fatal(err)
	}
	waitForDatabases(tree.Content[0])
	out, _ := yaml.Marshal(&tree)
	if n := strings.Count(string(out), "service_healthy"); n != 1 {
		t.Errorf("%d waits:\n%s", n, out)
	}
}

// TestAnArchiveThatCannotBeReadIsNoEmptyOne: taken as empty, every template would start at
// version 1 again, and no server would be offered an update.
func TestAnArchiveThatCannotBeReadIsNoEmptyOne(t *testing.T) {
	if fsys, err := readPrevious(filepath.Join(t.TempDir(), "none.zip")); err != nil {
		t.Fatalf("no archive yet: %v", err)
	} else if names, _ := fs.Glob(fsys, "*"); len(names) != 0 {
		t.Fatalf("no archive yet gives %v", names)
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	// The layout before the texts were packed in parts.
	for name, data := range map[string]string{"index.json": `{"templates":[{"id":"a"}]}`, "a/template.toml": "version = \"3\"", "a/compose.yaml": "services: {}"} {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(data))
	}
	_ = z.Close()
	src := t.TempDir()
	if err := os.Mkdir(filepath.Join(src, "blueprints"), 0o755); err != nil {
		t.Fatal(err)
	}
	for what, data := range map[string][]byte{"the old layout": b.Bytes(), "a cut off archive": b.Bytes()[:b.Len()/2]} {
		path := filepath.Join(t.TempDir(), "community.zip")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := run(src, "", "c", path, "../../../templates", false, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: %v", what, err)
		}
		if now, _ := os.ReadFile(path); !bytes.Equal(now, data) {
			t.Errorf("%s was written over", what)
		}
	}
}
