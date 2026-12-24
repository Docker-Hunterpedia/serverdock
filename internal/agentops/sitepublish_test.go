package agentops

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// fakeArchive stands in for Docker's archive of a container (plan 0042's ArchiveGet).
type fakeArchive struct {
	open func() (io.ReadCloser, error)
	ids  []string
}

func (f *fakeArchive) ArchiveGet(_ context.Context, id, _ string) (io.ReadCloser, error) {
	f.ids = append(f.ids, id)
	return f.open()
}

func useArchive(t testing.TB, open func() (io.ReadCloser, error)) *fakeArchive {
	a := &fakeArchive{open: open}
	old := archiverOf
	archiverOf = func(*dockerapi.Client) (imageArchiver, bool) { return a, true }
	t.Cleanup(func() { archiverOf = old })
	return a
}

type ent struct {
	name, link string
	typ        byte
	body       string
}

func dirEnt(n string) ent     { return ent{name: n + "/", typ: tar.TypeDir} }
func fileEnt(n, b string) ent { return ent{name: n, typ: tar.TypeReg, body: b} }

func siteTar(t testing.TB, entries ...ent) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Linkname: e.link, Size: int64(len(e.body)), Mode: 0o777}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func bytesArchive(b []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
}

func siteRig(t *testing.T, mods ...func(*Deps)) (*rig, string) {
	t.Helper()
	data := t.TempDir()
	r := newRig(t, append([]func(*Deps){func(d *Deps) { d.Data = data }}, mods...)...)
	r.fd.addImage("shop:1", imgID)
	return r, data
}

var putArgs = SitePutArgs{Service: 7, Deploy: 3, ImageID: imgID, Dir: "/usr/share/nginx/html"}

// left is every path below the sites folder.
func left(t testing.TB, data string) []string {
	t.Helper()
	var out []string
	root := filepath.Join(data, "sites")
	_ = filepath.WalkDir(root, func(p string, _ fs.DirEntry, _ error) error {
		if rel, _ := filepath.Rel(root, p); rel != "." {
			out = append(out, rel)
		}
		return nil
	})
	return out
}

func siteContainers(f *fakeDocker) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.containers {
		if _, ok := c.Labels[policy.LabelSite]; ok {
			out = append(out, c.Name)
		}
	}
	return out
}

// nothingKept is the state after a refused or failed site_put: no folder of the deploy, no
// temporary file, no helper.
func nothingKept(t *testing.T, r *rig, data string) {
	t.Helper()
	for _, p := range left(t, data) {
		if strings.Contains(p, "/") {
			t.Errorf("left behind: %s", p)
		}
	}
	if c := siteContainers(r.fd); len(c) != 0 {
		t.Errorf("helpers left: %v", c)
	}
}

func TestSitePut(t *testing.T) {
	r, data := siteRig(t)
	a := useArchive(t, bytesArchive(siteTar(t,
		dirEnt("html"), fileEnt("html/index.html", "home"), dirEnt("html/css"), fileEnt("html/css/a.css", "a{}"),
		fileEnt("html/implicit/deeper/x.txt", "x"), dirEnt("html/empty"),
		ent{name: "html/link", typ: tar.TypeSymlink, link: "/etc/passwd"}, ent{name: "html/up", typ: tar.TypeSymlink, link: "../../.."},
		ent{name: "html/hard", typ: tar.TypeLink, link: "html/index.html"},
		ent{name: "html/nowhere", typ: tar.TypeLink, link: "other/file"},
		ent{name: "html/to-a-link", typ: tar.TypeLink, link: "html/link"},
		ent{name: "html/pipe", typ: tar.TypeFifo}, ent{name: "html/null", typ: tar.TypeChar}, ent{name: "html/disk", typ: tar.TypeBlock},
	)))
	res, err := r.cl.SitePut(context.Background(), putArgs)
	if err != nil {
		t.Fatal(err)
	}
	if res != (SitePutResult{Files: 4, Bytes: 12, Links: 4, Special: 3, Index: true}) {
		t.Errorf("%+v", res)
	}
	want := "s7 s7/d3 s7/d3/css s7/d3/css/a.css s7/d3/empty s7/d3/hard s7/d3/implicit s7/d3/implicit/deeper s7/d3/implicit/deeper/x.txt s7/d3/index.html"
	if got := strings.Join(left(t, data), " "); got != want {
		t.Errorf("published:\n%s", got)
	}
	for _, p := range left(t, data) {
		info, err := os.Lstat(filepath.Join(data, "sites", p))
		if err != nil {
			t.Fatal(err)
		}
		mode := fs.FileMode(0o644)
		if info.IsDir() {
			mode = 0o755 | fs.ModeDir
		}
		if info.Mode() != mode {
			t.Errorf("%s: %v", p, info.Mode())
		}
	}
	// The helper is read and removed with its volumes; it was made with exactly what the
	// policy allows.
	if len(siteContainers(r.fd)) != 0 || len(a.ids) != 1 || len(r.fd.createBodies) != 1 {
		t.Fatalf("helpers %v, reads %v", siteContainers(r.fd), a.ids)
	}
	if q := r.fd.deleteQueries; len(q) != 1 || !strings.Contains(q[0], a.ids[0]) || !strings.Contains(q[0], "v=1") {
		t.Errorf("remove: %v", q)
	}
	var body struct{ Labels map[string]string }
	_ = json.Unmarshal(r.fd.createBodies[0], &body)
	if len(body.Labels) != 3 || body.Labels[policy.LabelSite] != "7" || body.Labels[LabelInstance] != testInstance || body.Labels[LabelManaged] != "1" {
		t.Errorf("labels: %v", body.Labels)
	}
	if r.fd.called("POST /containers/"+a.ids[0]+"/start") != 0 {
		t.Error("the helper was started")
	}
	// A deploy's folder that is there is whole: it is not read again.
	res, err = r.cl.SitePut(context.Background(), putArgs)
	if err != nil || res != (SitePutResult{Existed: true, Index: true}) || len(a.ids) != 1 {
		t.Errorf("again: %+v %v", res, err)
	}
}

func TestSitePutRefusesAndKeepsNothing(t *testing.T) {
	deep := "html/" + strings.Repeat("d/", MaxSiteDepth) + "f"
	for name, c := range map[string]struct {
		tar  []byte
		code string
	}{
		"parent name":        {siteTar(t, dirEnt("html"), fileEnt("html/../../escaped", "x")), agent.CodePolicy},
		"absolute name":      {siteTar(t, dirEnt("html"), fileEnt("/etc/escaped", "x")), agent.CodePolicy},
		"beside the folder":  {siteTar(t, dirEnt("html"), fileEnt("other/escaped", "x")), agent.CodePolicy},
		"not a folder":       {siteTar(t, fileEnt("html", "x")), agent.CodeInvalid},
		"a link as folder":   {siteTar(t, ent{name: "html", typ: tar.TypeSymlink, link: "/etc"}), agent.CodeInvalid},
		"nothing":            {siteTar(t), agent.CodeInvalid},
		"too deep":           {siteTar(t, dirEnt("html"), fileEnt(deep, "x")), agent.CodePolicy},
		"path too long":      {siteTar(t, dirEnt("html"), fileEnt("html/"+strings.Repeat("abcdefghij/", 20)+strings.Repeat("a", 250)+"/"+strings.Repeat("b", 250)+"/"+strings.Repeat("c", 250)+"/"+strings.Repeat("e", 100), "x")), agent.CodePolicy},
		"name too long":      {siteTar(t, dirEnt("html"), fileEnt("html/"+strings.Repeat("a", 256), "x")), agent.CodePolicy},
		"file twice":         {siteTar(t, dirEnt("html"), fileEnt("html/a", "1"), fileEnt("html/a", "2")), agent.CodePolicy},
		"cut off":            {siteTar(t, dirEnt("html"), fileEnt("html/a", strings.Repeat("x", 4000)))[:2000], agent.CodeDocker},
		"no end mark":        {siteTar(t, dirEnt("html"), fileEnt("html/a", "x"))[:1536], agent.CodeDocker},
		"file and folder":    {siteTar(t, dirEnt("html"), fileEnt("html/a", "1"), fileEnt("html/a/b", "2")), agent.CodeDocker},
		"hard link escaping": {siteTar(t, dirEnt("html"), ent{name: "html/h", typ: tar.TypeLink, link: "../../x"}), agent.CodePolicy},
	} {
		t.Run(name, func(t *testing.T) {
			r, data := siteRig(t)
			useArchive(t, bytesArchive(c.tar))
			_, err := r.cl.SitePut(context.Background(), putArgs)
			if opCode(err) != c.code {
				t.Errorf("%v", err)
			}
			nothingKept(t, r, data)
			if m, _ := filepath.Glob(filepath.Join(data, "*escaped*")); len(m) != 0 {
				t.Errorf("escaped: %v", m)
			}
		})
	}
}

// A few bytes of archive must not become gigabytes of copies.
func TestSitePutHardLinkCopiesCount(t *testing.T) {
	r, data := siteRig(t)
	useArchive(t, endless(t, func(i int) *tar.Header {
		if i == 0 {
			return &tar.Header{Name: "html/big", Typeflag: tar.TypeReg, Size: MaxSiteBytes/2 + 1}
		}
		return &tar.Header{Name: "html/l" + strconv.Itoa(i), Typeflag: tar.TypeLink, Linkname: "html/big"}
	}))
	_, err := r.cl.SitePut(context.Background(), putArgs)
	if opCode(err) != agent.CodePolicy || !strings.Contains(err.Error(), "too large") {
		t.Errorf("%v", err)
	}
	nothingKept(t, r, data)
}

// endless is a tar made as it is read: the helper's folder, then what next says, for ever.
func endless(t *testing.T, next func(i int) *tar.Header) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) {
		pr, pw := io.Pipe()
		go func() {
			w := tar.NewWriter(pw)
			err := w.WriteHeader(&tar.Header{Name: "html/", Typeflag: tar.TypeDir})
			for i := 0; err == nil; i++ {
				h := next(i)
				if err = w.WriteHeader(h); err == nil && h.Size > 0 {
					_, err = io.CopyN(w, zeros{}, h.Size)
				}
			}
		}()
		return pr, nil
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestSitePutLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 50,000 folders")
	}
	for name, next := range map[string]func(i int) *tar.Header{
		// A million folders.
		"folders": func(i int) *tar.Header {
			return &tar.Header{Name: "html/" + strconv.Itoa(i) + "/", Typeflag: tar.TypeDir}
		},
		// Few entries, many folders that have none of their own.
		"folders without entries": func(i int) *tar.Header {
			return &tar.Header{Name: "html/" + strconv.Itoa(i) + strings.Repeat("/d", 25) + "/f", Typeflag: tar.TypeReg}
		},
		"links": func(i int) *tar.Header {
			return &tar.Header{Name: "html/l" + strconv.Itoa(i), Typeflag: tar.TypeSymlink, Linkname: "x"}
		},
		"devices": func(i int) *tar.Header {
			return &tar.Header{Name: "html/c" + strconv.Itoa(i), Typeflag: tar.TypeChar}
		},
		"one huge file": func(int) *tar.Header {
			return &tar.Header{Name: "html/big", Typeflag: tar.TypeReg, Size: MaxSiteBytes + 1}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, data := siteRig(t)
			useArchive(t, endless(t, next))
			_, err := r.cl.SitePut(context.Background(), putArgs)
			if opCode(err) != agent.CodePolicy || !strings.Contains(err.Error(), "too large") {
				t.Errorf("%v", err)
			}
			nothingKept(t, r, data)
		})
	}
}

func TestSitePutFullDisk(t *testing.T) {
	big := siteTar(t, dirEnt("html"), fileEnt("html/a", "x"), fileEnt("html/b", strings.Repeat("x", siteCheckBytes+1)))
	for name, c := range map[string]struct {
		free   []uint64 // one for each look, the last one stays
		inodes uint64
		reads  int
	}{
		"full before":             {[]uint64{policy.MinFreeBytes - 1}, 1 << 20, 0},
		"full while writing":      {[]uint64{100 << 30, policy.MinFreeBytes + siteCheckBytes}, 1 << 20, 1},
		"no file entries left":    {[]uint64{100 << 30}, siteFreeInodes - 1, 0},
		"space cannot be read":    {nil, 1 << 20, 0},
		"entries cannot be read ": {[]uint64{100 << 30}, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			looks := 0
			r, data := siteRig(t, func(d *Deps) {
				d.freeBytes = func(string) (uint64, error) {
					if len(c.free) == 0 {
						return 0, errors.New("no statfs")
					}
					looks++
					return c.free[min(looks, len(c.free))-1], nil
				}
			})
			old := freeInodes
			freeInodes = func(string) (uint64, bool, error) {
				if c.inodes == 0 {
					return 0, false, errors.New("no statfs")
				}
				return c.inodes, true, nil
			}
			t.Cleanup(func() { freeInodes = old })
			a := useArchive(t, bytesArchive(big))
			_, err := r.cl.SitePut(context.Background(), putArgs)
			if opCode(err) != agent.CodeDiskFull || len(a.ids) != c.reads {
				t.Errorf("%v, %d reads", err, len(a.ids))
			}
			nothingKept(t, r, data)
		})
	}
}

func TestSitePutRefusals(t *testing.T) {
	good := bytesArchive(siteTar(t, dirEnt("html")))
	t.Run("arguments", func(t *testing.T) {
		r, data := siteRig(t)
		useArchive(t, good)
		for _, edit := range []func(*SitePutArgs){
			func(a *SitePutArgs) { a.Service = 0 }, func(a *SitePutArgs) { a.Deploy = -1 },
			func(a *SitePutArgs) { a.ImageID = "nginx:latest" }, func(a *SitePutArgs) { a.Dir = "/" },
			func(a *SitePutArgs) { a.Dir = "html" }, func(a *SitePutArgs) { a.Dir = "/a/../etc" },
			func(a *SitePutArgs) { a.Dir = "/a\n" },
		} {
			a := putArgs
			edit(&a)
			if _, err := r.cl.SitePut(context.Background(), a); opCode(err) != agent.CodeInvalid {
				t.Errorf("%+v: %v", a, err)
			}
		}
		if _, err := r.rawCall(agent.OpSitePut, map[string]any{"service": 1, "deploy": 1, "image_id": imgID, "dir": "/site", "labels": "x"}); opCode(err) != agent.CodeInvalid {
			t.Errorf("an unknown field: %v", err)
		}
		if len(r.fd.createBodies) != 0 {
			t.Error("a container was made")
		}
		nothingKept(t, r, data)
	})
	t.Run("image with our labels", func(t *testing.T) {
		r, data := siteRig(t)
		useArchive(t, good)
		b, _ := json.Marshal(map[string]any{"Id": imgID, "Config": map[string]any{"Labels": map[string]string{"serverdock.service": "1"}}})
		r.fd.images[imgID] = string(b)
		if _, err := r.cl.SitePut(context.Background(), putArgs); opCode(err) != agent.CodePolicy {
			t.Errorf("%v", err)
		}
		nothingKept(t, r, data)
	})
	t.Run("no image, no folder", func(t *testing.T) {
		r, data := siteRig(t)
		useArchive(t, func() (io.ReadCloser, error) { return nil, dockerapi.ErrNotFound })
		if _, err := r.cl.SitePut(context.Background(), putArgs); opCode(err) != agent.CodeNotFound || !strings.Contains(err.Error(), "no folder") {
			t.Errorf("%v", err)
		}
		a := putArgs
		a.ImageID = otherImgID
		if _, err := r.cl.SitePut(context.Background(), a); opCode(err) != agent.CodeNotFound {
			t.Errorf("%v", err)
		}
		nothingKept(t, r, data)
	})
	t.Run("docker error", func(t *testing.T) {
		r, data := siteRig(t)
		useArchive(t, func() (io.ReadCloser, error) { return nil, errors.New("secret words of docker") })
		if _, err := r.cl.SitePut(context.Background(), putArgs); opCode(err) != agent.CodeDocker || strings.Contains(err.Error(), "secret") {
			t.Errorf("%v", err)
		}
		nothingKept(t, r, data)
	})
	t.Run("no data folder", func(t *testing.T) {
		r := newRig(t)
		useArchive(t, good)
		if _, err := r.cl.SitePut(context.Background(), putArgs); opCode(err) != agent.CodeInvalid {
			t.Errorf("%v", err)
		}
		if err := r.cl.SiteRemove(context.Background(), 1, 0); opCode(err) != agent.CodeInvalid {
			t.Errorf("%v", err)
		}
		if _, err := r.cl.SiteList(context.Background()); opCode(err) != agent.CodeInvalid {
			t.Errorf("%v", err)
		}
	})
}

// Only our own helpers that never ran are removed: a container that has the label from its
// image, another install's helper and one that was started all stay.
func TestSiteSweepLeavesForeignContainers(t *testing.T) {
	own := map[string]string{LabelManaged: "1", LabelInstance: testInstance, policy.LabelSite: "7"}
	with := func(k, v string) map[string]string {
		l := map[string]string{}
		for key, val := range own {
			l[key] = val
		}
		if v == "" {
			delete(l, k)
		} else {
			l[k] = v
		}
		return l
	}
	for _, how := range []string{"site_list", "site_put"} {
		t.Run(how, func(t *testing.T) {
			r, data := siteRig(t)
			useArchive(t, bytesArchive(siteTar(t, dirEnt("html"), fileEnt("html/index.html", "x"))))
			for name, c := range map[string]*fakeContainer{
				"left":          {Labels: own},
				"foreign":       {Labels: map[string]string{policy.LabelSite: "7"}},
				"other-install": {Labels: with(LabelInstance, strings.Repeat("9", 32))},
				"a-service":     {Labels: with(LabelService, "7")},
				"no-managed":    {Labels: with(LabelManaged, "")},
				"ran":           {Labels: own, State: "exited"},
				"runs":          {Labels: own, State: "running"},
			} {
				c.Name = name
				if c.State == "" {
					c.State = "created"
				}
				r.fd.add(c)
			}
			tmp := filepath.Join(data, "sites", "s9", siteTmp+"abc")
			if err := os.MkdirAll(tmp, 0o755); err != nil {
				t.Fatal(err)
			}
			var err error
			if how == "site_list" {
				var l SiteListResult
				if l, err = r.cl.SiteList(context.Background()); len(l.Sites) != 0 {
					t.Errorf("a temporary folder is listed: %+v", l)
				}
			} else {
				_, err = r.cl.SitePut(context.Background(), putArgs)
			}
			if err != nil {
				t.Fatal(err)
			}
			got := siteContainers(r.fd)
			if len(got) != 6 || strings.Contains(" "+strings.Join(got, " ")+" ", " left ") {
				t.Errorf("containers left: %v", got)
			}
			if _, err := os.Stat(tmp); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("temporary folder: %v", err)
			}
		})
	}
}

func TestSiteListAndRemove(t *testing.T) {
	r, data := siteRig(t)
	useArchive(t, bytesArchive(siteTar(t, dirEnt("html"), dirEnt("html/a"), fileEnt("html/a/x", "x"))))
	ctx := context.Background()
	if l, err := r.cl.SiteList(ctx); err != nil || len(l.Sites) != 0 {
		t.Fatalf("%+v %v", l, err)
	}
	if err := r.cl.SiteRemove(ctx, 7, 0); err != nil {
		t.Fatalf("nothing to remove: %v", err)
	}
	for _, p := range [][2]int64{{7, 4}, {7, 3}, {2, 9}} {
		a := putArgs
		a.Service, a.Deploy = p[0], p[1]
		res, err := r.cl.SitePut(ctx, a)
		if err != nil || res.Index {
			t.Fatalf("%+v %v", res, err)
		}
	}
	// What is not a site's folder is not listed.
	for _, d := range []string{"other", "s07", "s2/d09", "s2/dx"} {
		_ = os.MkdirAll(filepath.Join(data, "sites", d), 0o755)
	}
	l, err := r.cl.SiteList(ctx)
	if b, _ := json.Marshal(l); err != nil || string(b) != `{"sites":[{"service":2,"deploys":[9]},{"service":7,"deploys":[3,4]}],"truncated":false}` {
		t.Errorf("%s %v", b, err)
	}
	for _, p := range [][2]int64{{7, 3}, {7, 99}, {2, 0}} {
		if err := r.cl.SiteRemove(ctx, p[0], p[1]); err != nil {
			t.Errorf("%v: %v", p, err)
		}
	}
	got := strings.Join(left(t, data), " ")
	if !strings.HasPrefix(got, "other s07 s7 s7/d4 s7/d4/a s7/d4/a/x") || strings.Contains(got, "s2") || strings.Contains(got, siteTmp) {
		t.Errorf("left: %s", got)
	}
	for _, p := range [][2]int64{{0, 1}, {1, -1}} {
		if err := r.cl.SiteRemove(ctx, p[0], p[1]); opCode(err) != agent.CodeInvalid {
			t.Errorf("%v: %v", p, err)
		}
	}
}

// Without an archive reader (plan 0042's ArchiveGet) the agent says so instead of trying.
func TestSitePutWithoutArchiveReader(t *testing.T) {
	r, data := siteRig(t)
	old := archiverOf
	archiverOf = func(*dockerapi.Client) (imageArchiver, bool) { return nil, false }
	t.Cleanup(func() { archiverOf = old })
	if _, err := r.cl.SitePut(context.Background(), putArgs); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Errorf("%v", err)
	}
	if len(r.fd.createBodies) != 0 {
		t.Error("a container was made")
	}
	nothingKept(t, r, data)
}

// Whatever the archive holds, only plain files and folders appear, all of them below the
// temporary folder.
func FuzzExtractSite(f *testing.F) {
	f.Add(siteTar(f, dirEnt("html"), fileEnt("html/index.html", "x")))
	f.Add(siteTar(f, dirEnt("html"), fileEnt("html/../../x", "x")))
	f.Add(siteTar(f, dirEnt("html"), ent{name: "html/a", typ: tar.TypeSymlink, link: "/"}, fileEnt("html/a/x", "x")))
	f.Add(siteTar(f, dirEnt("."), fileEnt("./x", "x")))
	f.Add(siteTar(f, dirEnt("html"), ent{name: "html/a", typ: tar.TypeLink, link: "html/a"}, fileEnt("html//b/./c", "x")))
	f.Fuzz(func(t *testing.T, raw []byte) {
		data := t.TempDir()
		if err := os.Mkdir(filepath.Join(data, "tmp"), 0o755); err != nil {
			t.Fatal(err)
		}
		site, err := os.OpenRoot(data)
		if err != nil {
			t.Fatal(err)
		}
		defer site.Close()
		h := &handlers{Deps: Deps{Data: data, Log: quiet, freeBytes: func(string) (uint64, error) { return 100 << 30, nil }}}
		_, _ = h.extractSite(context.Background(), &fakeArchive{open: bytesArchive(raw)}, "id", "/html", data, site, "tmp")
		_ = filepath.WalkDir(data, func(p string, d fs.DirEntry, _ error) error {
			if !d.IsDir() && (!d.Type().IsRegular() || !strings.HasPrefix(p, filepath.Join(data, "tmp")+"/")) {
				t.Fatalf("%s %v", p, d.Type())
			}
			return nil
		})
	})
}
