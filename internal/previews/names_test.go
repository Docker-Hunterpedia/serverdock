package previews

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

func TestPreviewNames(t *testing.T) {
	long := strings.Repeat("a", 30)
	for got, want := range map[string]string{
		projectName("shop", 1, 7):                   "shop-pr-7",
		projectName(long, 12, 7):                    strings.Repeat("a", 22) + "-12-pr-7",
		addressName(7, "web", "shop", "pr.acme.de"): "pr-7-web-shop.pr.acme.de",
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	a, _, _ := strings.Cut(addressName(1, strings.Repeat("s", 40), long, "d.io"), ".")
	b, _, _ := strings.Cut(addressName(1, strings.Repeat("s", 40), long[1:]+"b", "d.io"), ".")
	if len(a) != 63 || a == b {
		t.Errorf("cut labels: %q %q", a, b)
	}
}

// A fork gets no secret, an unknown placeholder is never passed on as text, and a
// database's password is the preview's own.
func TestPreviewVariables(t *testing.T) {
	listed := []envVar{{Name: "MODE", Value: "preview"}, {Name: "KEY", Value: "key-of-preview", Secret: true},
		{Name: "URL", Value: "pg://{{db.POSTGRES_PASSWORD}}@db"}, {Name: "BAD", Value: "x{{nodb.NAME}}"}, {Name: "WORSE", Value: "{{ db }}"}}
	dbs := map[string][]deploy.PreviewVar{"db": {{Name: "POSTGRES_PASSWORD", Value: "own", Secret: true}}}
	if got, want := serviceVars(listed, dbs, false), []deploy.PreviewVar{{Name: "MODE", Value: "preview"}, {Name: "KEY", Value: "key-of-preview", Secret: true},
		{Name: "URL", Value: "pg://own@db", Secret: true}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	// The filled URL holds the preview's own password, which a fork's own database may give it.
	if got := serviceVars(listed, dbs, true); len(got) != 2 || got[0].Name != "MODE" || got[1].Name != "URL" {
		t.Errorf("a fork: %+v", got)
	}
	// What the database image does not read is not copied, listed once or never.
	own := []deploy.PreviewVar{{Name: "POSTGRES_PASSWORD", Value: "own", Secret: true}, {Name: "TZ", Value: "UTC"}, {Name: "PLAIN_OF_PRODUCTION", Value: "v"}, {Name: "OLD_SECRET", Value: "o", Secret: true}, {Name: "POSTGRES_DB", Value: "app"}}
	got := databaseVars(own, "postgres", []envVar{{Name: "POSTGRES_PASSWORD", Value: "listed", Secret: true}, {Name: "TZ", Value: "Europe/Amsterdam"}, {Name: "TOKEN", Value: "t0ken-t0ken", Secret: true}}, true)
	if want := []deploy.PreviewVar{own[0], own[4], {Name: "TZ", Value: "Europe/Amsterdam"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestPreviewBuildHook(t *testing.T) {
	s := newSettleRig(t, m{"variables": []m{
		{"service": "web", "name": "TICKED", "value": "ticked-value", "secret": true, "build": true},
		{"service": "web", "name": "UNTICKED", "value": "unticked-value", "secret": true},
	}})
	s.activate()
	var h deploy.PreviewHooks
	s.p.Hooks(&h)
	web := s.id("web")
	for name, wants := range map[string]string{"TICKED": "", "UNTICKED": "not ticked", "OTHER": "not ticked"} {
		req := &build.Request{Config: &build.ConfigStep{Use: func(_ []byte, _ bool, q *build.Request) error {
			q.BuildSecrets = []build.BuildSecret{{Name: name}}
			return nil
		}}}
		if err := h.BeforeBuild(context.Background(), web, req); err != nil {
			t.Fatal(err)
		}
		err := req.Config.Use(nil, true, req)
		if (err == nil) != (wants == "") || err != nil && !strings.Contains(err.Error(), wants) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The original's build is left alone.
	req := &build.Request{Token: "kept"}
	if err := h.BeforeBuild(context.Background(), 1, req); err != nil || req.Token != "kept" {
		t.Error(err)
	}
	s.exec(`UPDATE previews SET fork = 1, approved_sha = head_sha, approved_by = 1, approved_at = 'x'`)
	req = &build.Request{Token: "secret-token", Username: "u"}
	if err := h.BeforeBuild(context.Background(), web, req); err == nil || req.Token != "" || req.Username != "" {
		t.Error("a fork was built: ", err)
	}
	if got, err := h.NoCredential(context.Background(), web, "postgres:17"); !got || err != nil {
		t.Error("a fork gets a stored credential")
	}
}
