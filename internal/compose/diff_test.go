package compose

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

const diffBase = `
services:
  web:
    image: ghcr.io/acme/web:1.0
    command: [serve, --port, "8080"]
    environment:
      API_KEY: ${KEY}
      MODE: canary-mode-value
    ports: ["8090:8080"]
  worker:
    image: ghcr.io/acme/worker:1.0
  old:
    image: redis:7.4.5-alpine
`

var diffKey = map[string]any{"name": "KEY", "value": "canary-secret-0123456789", "secret": true}

// applied makes the project "shop" as diffBase says.
func (g *rig) appliedShop() {
	g.t.Helper()
	if _, err := g.call(admin(), "compose.deploy", map[string]any{"project": "shop", "file": diffBase, "variables": []any{diffKey}}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) review(file string) (*DiffView, []string) {
	g.t.Helper()
	view, refused, err := Review(context.Background(), g.deps, actions.Call{Actor: admin()}, "shop", []byte(file))
	if err != nil {
		g.t.Fatal(err)
	}
	return view, refused
}

func diffOfService(v *DiffView, name string) *DiffService {
	for i := range v.Services {
		if v.Services[i].Service == name {
			return &v.Services[i]
		}
	}
	return nil
}

func diffOfField(s *DiffService, field, name string) *DiffField {
	if s == nil {
		return nil
	}
	for i := range s.Fields {
		if s.Fields[i].Field == field && s.Fields[i].Name == name {
			return &s.Fields[i]
		}
	}
	return nil
}

func noCanary(t *testing.T, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), "canary") {
		t.Fatalf("a value is in the answer: %s", b)
	}
}

func TestReviewAddedRemovedChangedRenamed(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	// The same file again, without any variable: nothing differs, and what comes from a
	// variable is said not to be compared.
	same, refused := g.review(diffBase)
	if refused != nil || !reflect.DeepEqual(same.Unchanged, []string{"old", "worker"}) || len(same.Services) != 1 {
		t.Fatalf("%v %+v", refused, same)
	}
	if f := diffOfField(diffOfService(same, "web"), "env", "API_KEY"); f == nil || f.Change != DiffUnknown || !f.Hidden {
		t.Fatalf("%+v", same)
	}
	noCanary(t, same)

	// web changes, old goes, worker is renamed to jobs.
	v, refused := g.review(`
services:
  web:
    image: ghcr.io/acme/web:1.1
    command: [serve, --port, "9000"]
    environment:
      API_KEY: canary-new-literal
      EXTRA: canary-extra
    ports: ["8091:8080"]
    volumes: [data:/data]
    deploy: {resources: {limits: {memory: 256m}}}
    healthcheck: {test: [CMD, /health]}
  jobs:
    image: ghcr.io/acme/worker:1.0
volumes:
  data:
`)
	if refused != nil {
		t.Fatal(refused)
	}
	noCanary(t, v)
	web := diffOfService(v, "web")
	if web == nil || web.Status != DiffChanged || web.Base != "applied" {
		t.Fatalf("%+v", v)
	}
	for _, want := range []DiffField{
		{Field: "image", Change: DiffChanged, Old: "ghcr.io/acme/web:1.0", New: "ghcr.io/acme/web:1.1"},
		{Field: "command", Change: DiffChanged, Old: `["serve","--port","8080"]`, New: `["serve","--port","9000"]`},
		{Field: "public_port", Change: DiffChanged, Old: "8090", New: "8091", Host: true},
		{Field: "volume", Name: "/data", Change: DiffAdded, New: "data", Host: true},
		{Field: "memory_mb", Change: DiffAdded, New: "256"},
		{Field: "env", Name: "API_KEY", Change: DiffChanged, Hidden: true},
		{Field: "env", Name: "EXTRA", Change: DiffAdded, Hidden: true},
		{Field: "env", Name: "MODE", Change: DiffRemoved, Hidden: true},
	} {
		if got := diffOfField(web, want.Field, want.Name); got == nil || *got != want {
			t.Errorf("%s %s: %+v, want %+v", want.Field, want.Name, got, want)
		}
	}
	if f := diffOfField(web, "healthcheck", ""); f == nil || f.Change != DiffAdded || !strings.Contains(f.New, "/health") {
		t.Errorf("healthcheck: %+v", f)
	}
	for name, status := range map[string]string{"jobs": DiffAdded, "worker": DiffRemoved, "old": DiffRemoved} {
		if s := diffOfService(v, name); s == nil || s.Status != status {
			t.Errorf("%s: %+v, want %s", name, s, status)
		}
	}
}

// A value is not answered where it hides inside another setting either.
func TestReviewNeverShowsAValue(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	v, refused := g.review(`
services:
  web:
    image: ghcr.io/acme/web:canary-mode-value
    command: [serve, --key=canary-secret-0123456789]
    entrypoint: [/bin/sh, -c, "exec app --password hunter2"]
    working_dir: /srv/canary-mode-value
    healthcheck: {test: "curl -f http://user:canary-pw@localhost/"}
    labels: {note: canary-label}
  worker:
    image: ghcr.io/acme/worker:1.0
    command: [run, "${TOKEN:?canary-message}"]
`)
	if refused != nil {
		t.Fatal(refused)
	}
	noCanary(t, v)
	web := diffOfService(v, "web")
	for _, field := range []string{"image", "command", "entrypoint", "working_dir", "healthcheck"} {
		if f := diffOfField(web, field, ""); f == nil || !f.Hidden || f.Old != "" || f.New != "" {
			t.Errorf("%s: %+v", field, f)
		}
	}
	if b, _ := json.Marshal(v); strings.Contains(string(b), "hunter2") {
		t.Fatalf("a password of a command is in the answer: %s", b)
	}
	if f := diffOfField(diffOfService(v, "worker"), "command", ""); f == nil || f.Change != DiffUnknown || f.Old != "" || f.New != "" {
		t.Errorf("a command from a variable: %+v", f)
	}
}

func TestReviewRefusedBrokenAndLargeFiles(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	for name, file := range map[string]string{
		"not YAML":   "services: [canary\n",
		"over limit": "services:\n  web:\n    image: nginx:1\n#" + strings.Repeat("x", MaxFile),
		"refused":    "services:\n  web:\n    image: \"canary:pw@nowhere/x\"\n    privileged: true\n",
		"bind mount": "services:\n  web:\n    image: nginx:1\n    volumes: [\"/canary:/data\"]\n",
		"empty":      "",
	} {
		view, refused := g.review(file)
		if view != nil || len(refused) == 0 {
			t.Errorf("%s: %+v %v", name, view, refused)
		}
		noCanary(t, refused)
	}
}

// build is read in this view only, and control and bidirectional characters do not arrive.
func TestReviewBuildAndUnprintable(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	v, refused := g.review("services:\n  app:\n    build: .\n    command: [echo, \"a\u202eb\"]\n")
	if refused != nil {
		t.Fatal(refused)
	}
	app := diffOfService(v, "app")
	if app == nil || app.Status != DiffAdded || diffOfService(v, "web").Status != DiffRemoved || diffOfField(app, "image", "") != nil {
		t.Fatalf("%+v", v)
	}
	if f := diffOfField(app, "command", ""); f == nil || strings.ContainsAny(f.New, "\u202e\u0007") {
		t.Fatalf("%+v", f)
	}
	if _, err := Load(Inline("services:\n  app:\n    build: .\n"), "shop", nil); err == nil {
		t.Fatal("build was accepted by the ordinary reader")
	}
	// A control character is refused by the reader, and only the place is answered.
	if view, refused := g.review("services:\n  app:\n    image: nginx:1\n    command: [echo, \"a\\u0007\"]\n"); view != nil || !reflect.DeepEqual(refused, []string{"services.app.command"}) {
		t.Fatalf("%+v %v", view, refused)
	}
}

// The view before compose.deploy is the same comparison.
func TestComposeCheckHasTheView(t *testing.T) {
	g := newRig(t)
	g.appliedShop()
	out, err := g.call(admin(), "compose.check", map[string]any{"project": "shop", "variables": []any{diffKey},
		"file": strings.Replace(diffBase, "web:1.0", "web:2.0", 1)})
	if err != nil {
		t.Fatal(err)
	}
	v := out.(CheckOut).Diff
	if v == nil {
		t.Fatal("no view")
	}
	noCanary(t, v)
	f := diffOfField(diffOfService(v, "web"), "image", "")
	if f == nil || f.New != "ghcr.io/acme/web:2.0" || len(v.Services) != 1 || len(v.Unchanged) != 2 {
		t.Fatalf("%+v", v)
	}
}
