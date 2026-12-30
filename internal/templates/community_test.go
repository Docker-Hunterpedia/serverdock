package templates

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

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
	var g *rig
	for i, e := range idx.Templates {
		if i%25 == 0 { // a store that holds them all gets slow
			g = newRig(t)
			g.session()
		}
		project := fmt.Sprintf("p%d", i)
		out, err := g.call("templates.install", m{"template": e.ID, "project": project, "domain": project + ".example.com",
			"login_user": "owner", "login_password": login, "deploy": true})
		if err != nil {
			t.Errorf("%s: %v", e.ID, err)
			continue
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
}

// What the list says of a template is what the template itself says, nobody tried it, and
// its first account is nobody's.
func TestCommunityTemplatesReadAsTheIndexSays(t *testing.T) {
	z, idx, done, err := community(catalogfiles.FS)
	defer done()
	if err != nil {
		t.Fatal(err)
	}
	texts := allTexts(t, z)
	seen := map[string]bool{"index.json": true}
	for n := 0; n*idx.PartSize < len(idx.Templates); n++ {
		seen[PartName(n)] = true
	}
	for _, e := range idx.Templates {
		x, err := CheckCommunity(texts, e.ID)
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
		seen[e.ID+"/logo.webp"] = e.Logo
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
	// Nor in a part of the texts.
	if len(texts) != 2*len(idx.Templates) {
		t.Errorf("%d texts for %d templates", len(texts), len(idx.Templates))
	}
	for _, id := range idx.Logos {
		if _, err := fs.Stat(z, id+"/logo.webp"); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
}

func allTexts(t *testing.T, z *zip.Reader) fstest.MapFS {
	t.Helper()
	all, err := Texts(z)
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	for name, data := range all {
		out[name] = &fstest.MapFile{Data: data}
	}
	return out
}

// The repacking of commit 9e71cec into parts changed no byte of a template, a picture or the
// index: the digest was taken of the archive as it was before, one entry per file. An import
// of another commit has nothing to compare with.
func TestTheRepackedCatalogIsTheImportedOne(t *testing.T) {
	z, idx, done, err := community(catalogfiles.FS)
	defer done()
	if err != nil {
		t.Fatal(err)
	}
	if idx.Commit != "9e71cec" {
		t.Logf("commit %s was not repacked", idx.Commit)
		return
	}
	files := allTexts(t, z)
	for _, f := range z.File {
		if strings.HasSuffix(f.Name, ".webp") {
			data, err := fs.ReadFile(z, f.Name)
			if err != nil {
				t.Fatal(err)
			}
			files[f.Name] = &fstest.MapFile{Data: data}
		}
	}
	partSize := idx.PartSize
	idx.PartSize = 0
	raw, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	files["index.json"] = &fstest.MapFile{Data: raw}
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", name, len(files[name].Data))
		h.Write(files[name].Data)
	}
	const before = "b4676392322e92f353acf706d7cb0a0d5d26a63c3ebedb17d250cd596c0a3fb7"
	if got := hex.EncodeToString(h.Sum(nil)); got != before || len(files) != 1308 {
		t.Errorf("%d files, %s", len(files), got)
	}
	// One template as the server opens it is the same as in the whole.
	idx.PartSize = partSize
	for i, e := range idx.Templates {
		meta, file, err := texts(z, idx, i)
		if err != nil || !bytes.Equal(meta, files[e.ID+"/template.toml"].Data) || !bytes.Equal(file, files[e.ID+"/compose.yaml"].Data) {
			t.Fatalf("%s: %v", e.ID, err)
		}
	}
}

// A damaged archive is an error: not a panic, not a large read and not another text.
func TestADamagedArchiveIsRefused(t *testing.T) {
	tarred := func(name string, data []byte) []byte {
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		_ = w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data))})
		_, _ = w.Write(data)
		_ = w.Close()
		return b.Bytes()
	}
	// open makes an archive of one template and reads it and its picture.
	open := func(partSize int, part, logo []byte) error {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		index := marshalled(Index{Templates: []Entry{{ID: "a", Logo: true}}, PartSize: partSize})
		for name, data := range map[string][]byte{"index.json": []byte(index), PartName(0): part, "a/logo.webp": logo} {
			f, err := w.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.Write(data)
		}
		_ = w.Close()
		fsys := fstest.MapFS{CommunityFile: {Data: b.Bytes()}, lockFile: {Data: []byte("[images]\n")}}
		if _, _, err := Logo(fsys, "a"); err != nil {
			return err
		}
		_, err := lookup(fsys, "a")
		return err
	}
	small := tarred("a/template.toml", []byte("x"))
	for what, err := range map[string]error{
		"no part size":    open(0, small, nil),
		"a missing text":  open(1, small, nil),
		"not a tar":       open(1, bytes.Repeat([]byte("x"), 2048), nil),
		"a cut off tar":   open(1, tarred("a/compose.yaml", make([]byte, 4096))[:1000], nil),
		"a large text":    open(1, tarred("a/compose.yaml", make([]byte, maxText+1)), nil),
		"a large part":    open(1, tarred("b/compose.yaml", make([]byte, maxPart)), nil),
		"a large picture": open(1, small, make([]byte, maxLogo+1)),
	} {
		if err == nil {
			t.Errorf("%s is read", what)
		}
	}
}

// TestAChangedByteInAPartIsRefused: the tar itself is whole, only the checksum of the part tells.
func TestAChangedByteInAPartIsRefused(t *testing.T) {
	var part, b bytes.Buffer
	tw := tar.NewWriter(&part)
	for _, name := range []string{"a/compose.yaml", "a/template.toml"} {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: 9})
		_, _ = tw.Write([]byte("unchanged"))
	}
	_ = tw.Close()
	w := zip.NewWriter(&b)
	f, err := w.CreateHeader(&zip.FileHeader{Name: PartName(0), Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(part.Bytes())
	index, _ := w.Create("index.json")
	_, _ = index.Write([]byte(marshalled(Index{Templates: []Entry{{ID: "a"}}, PartSize: 1})))
	_ = w.Close()
	texts := func(data []byte) error {
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		_, err = Texts(z)
		return err
	}
	if err := texts(b.Bytes()); err != nil {
		t.Fatalf("the whole archive: %v", err)
	}
	if err := texts(bytes.Replace(b.Bytes(), []byte("unchanged"), []byte("unchanGed"), 1)); err == nil {
		t.Error("a changed byte is read")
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
