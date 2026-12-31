package templates

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	catalogfiles "github.com/Docker-Hunterpedia/serverdock/templates"
)

func index(t *testing.T) Index {
	t.Helper()
	_, idx, done, err := community(catalogfiles.FS)
	defer done()
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

// Every community template is installed as a person would, with its deploys queued and
// none run: the Compose reader, the variables, the database records, the login and the
// domain all take it.
func TestEveryCommunityTemplateInstalls(t *testing.T) {
	if testing.Short() {
		t.Skip("installs the whole catalog")
	}
	idx := index(t)
	if len(idx.Templates) < 300 || idx.Commit == "" {
		t.Fatalf("%d templates of commit %q", len(idx.Templates), idx.Commit)
	}
	const each = 25 // a store that holds them all gets slow, and the stores can be filled side by side
	for from := 0; from < len(idx.Templates); from += each {
		t.Run(fmt.Sprintf("from %d", from), func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			g.session()
			for i, e := range idx.Templates[from:min(from+each, len(idx.Templates))] {
				installs(t, g, from+i, e)
			}
		})
	}
}

func installs(t *testing.T, g *rig, i int, e Entry) {
	t.Helper()
	project := fmt.Sprintf("p%d", i)
	out, err := g.call("templates.install", m{"template": e.ID, "project": project, "domain": project + ".example.com",
		"login_user": "owner", "login_password": login, "deploy": true})
	if err != nil {
		t.Errorf("%s: %v", e.ID, err)
		return
	}
	res := out.(InstallOut)
	if res.Account != "unclaimed" {
		t.Errorf("%s: account %q", e.ID, res.Account)
	}
	for _, s := range res.Services {
		if s.Job == 0 {
			t.Errorf("%s: %s has no deploy queued: %s", e.ID, s.Service, s.Note)
		}
	}
	for _, db := range e.Databases {
		var n int
		if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM databases d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`,
			project, db.Service).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s: %s is not recorded as a database: %v", e.ID, db.Service, err)
		}
	}
}

// What the list says of a template is what the template itself says, nobody tried it, and
// its first account is nobody's.
func TestCommunityTemplatesReadAsTheIndexSays(t *testing.T) {
	z, idx, done, err := community(catalogfiles.FS)
	defer done()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{"index.json": true}
	for _, e := range idx.Templates {
		x, err := CheckCommunity(z, e.ID)
		if err != nil {
			t.Errorf("%s: %v", e.ID, err)
			continue
		}
		x.Logo = e.Logo
		if a, b := marshalled(x.entry()), marshalled(e); a != b {
			t.Errorf("%s: the index says %s, the template %s", e.ID, b, a)
		}
		if x.FirstAccount.Kind != AccountSetup || !strings.Contains(x.FirstAccount.Note, "has not checked") || x.Origin != OriginCommunity {
			t.Errorf("%s: %+v", e.ID, x.FirstAccount)
		}
		// Nothing about where it came from reaches a page.
		if words := strings.ToLower(x.Name + x.Summary + x.Description + x.FirstAccount.Note); strings.Contains(words, "dokploy") || strings.Contains(words, "\ufffd") {
			t.Errorf("%s: %q", e.ID, words)
		}
		if len([]rune(e.Summary)) > 160 || strings.ContainsAny(e.Summary, "\n\r\t") {
			t.Errorf("%s: summary %q", e.ID, e.Summary)
		}
		seen[e.ID+"/compose.yaml"], seen[e.ID+"/template.toml"], seen[e.ID+"/logo.webp"] = true, true, e.Logo
	}
	for _, id := range idx.Logos {
		seen[id+"/logo.webp"] = true
	}
	// No file in the archive that nothing reads.
	for _, f := range z.File {
		if !seen[f.Name] {
			t.Errorf("nothing reads %s", f.Name)
		}
	}
	for _, id := range idx.Logos {
		if _, err := fs.Stat(z, id+"/logo.webp"); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
}

func marshalled(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestTheListHoldsBothAndStaysSmall(t *testing.T) {
	all, err := listed(catalogfiles.FS)
	if err != nil {
		t.Fatal(err)
	}
	tested := 0
	for i, e := range all {
		if e.Origin == OriginServerDock {
			tested++
			if !e.Logo {
				t.Errorf("%s has no logo", e.ID)
			}
		}
		if i > 0 && all[i-1].ID >= e.ID {
			t.Errorf("%s stands after %s", e.ID, all[i-1].ID)
		}
	}
	if tested != 8 || len(all) != 8+len(index(t).Templates) {
		t.Errorf("%d tested of %d", tested, len(all))
	}
	raw := marshalled(ListOut{Templates: all, Installed: []Installed{}})
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte(raw))
	_ = z.Close()
	t.Logf("templates.list: %d entries, %d bytes, %d gzip", len(all), len(raw), b.Len())
	if b.Len() > 64<<10 {
		t.Errorf("the list is %d bytes compressed", b.Len())
	}
}

// A community template is shut like any app whose first account is nobody's.
func TestACommunityTemplateStaysShutUntilClaimed(t *testing.T) {
	g := newRig(t)
	g.session()
	g.refused("templates.install", m{"template": "grafana", "project": "g", "domain": "g.example.com"}, "site login")
	g.must("templates.install", m{"template": "grafana", "project": "g"})
	if g.account("g") != "unclaimed" {
		t.Fatal("not marked")
	}
	g.refused("domains.add", m{"service": "g/grafana", "name": "g.example.com"}, "not claimed")
	g.refused("services.set_public_port", m{"service": "g/grafana", "public_port": 18080}, "not claimed")
	g.refused("ports.set", m{"service": "g/grafana", "ports": []m{{"container": 3000, "public": 18081, "protocol": "tcp"}}}, "")
	g.refused("templates.claimed", m{"project": "g"}, "never run")
}

// An id is looked up in the index and nothing else; it is never a path.
func TestAnIDIsNeverAPath(t *testing.T) {
	g := newRig(t)
	for _, id := range []string{"../images.lock", "grafana/../n8n", "n8n/", "index.json", ".", "..", "/etc/passwd", "no-such-app"} {
		if _, err := g.call("templates.get", m{"template": id}); err == nil {
			t.Errorf("templates.get takes %q", id)
		}
		if data, ok, err := Logo(catalogfiles.FS, id); ok || err != nil || data != nil {
			t.Errorf("a logo for %q: %v %v", id, ok, err)
		}
		if x, err := lookup(catalogfiles.FS, id); x != nil || err != nil {
			t.Errorf("a template for %q: %v", id, err)
		}
	}
	for _, id := range []string{"actual", "gitea", "n8n"} {
		if data, ok, err := Logo(catalogfiles.FS, id); !ok || err != nil || !bytes.HasPrefix(data, []byte("RIFF")) {
			t.Errorf("no logo for %s: %v", id, err)
		}
	}
	got := g.must("templates.get", m{"template": "n8n"}).(Template)
	if got.Origin != OriginCommunity || got.Images[0].Digest != "" || !slices.Contains([]string{"Automation"}, got.Category) || len(got.Volumes) == 0 {
		t.Errorf("%+v", got)
	}
}

// Without an older ServerDock's lock there is nothing to pin: a community deploy takes the tag.
func TestACommunityTemplatePinsNothing(t *testing.T) {
	x, err := lookup(catalogfiles.FS, "grafana")
	if err != nil || x == nil {
		t.Fatal(err)
	}
	if pins := x.pins("p"); len(pins) != 0 {
		t.Errorf("%+v", pins)
	}
}

func TestShapesOfGeneratedValues(t *testing.T) {
	for _, v := range []Variable{
		{Generate: 24}, {Generate: 32, Shape: "base64"}, {Generate: 7, Shape: "hex"}, {Generate: 20, Shape: "password"},
		{Generate: 16, Shape: "uuid"}, {Generate: 32, Shape: "jwt"},
	} {
		got, err := v.value(random)
		again, _ := v.value(random)
		if err != nil || got == again {
			t.Fatalf("%+v: %q %q %v", v, got, again, err)
		}
		want := map[string]int{"": 48, "base64": 44, "hex": 7, "password": 20, "uuid": 36}[v.Shape]
		if v.Shape != "jwt" && len(got) != want || v.Shape == "jwt" && strings.Count(got, ".") != 2 || v.Shape == "password" && got != strings.ToLower(got) {
			t.Errorf("%+v: %q", v, got)
		}
	}
}
