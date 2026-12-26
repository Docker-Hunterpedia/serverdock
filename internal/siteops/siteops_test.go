package siteops

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

const (
	testInstance = "0123456789abcdef0123456789abcdef"
	imgID        = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherImgID   = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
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

type fakeContainer struct {
	id, name, state string
	labels          map[string]string
	mounts          []dockerapi.ContainerMount
}

// fakeDocker is Docker as far as the ops need it. Like Docker, it makes a volume for every
// folder the image declares and no mount covers.
type fakeDocker struct {
	mu           sync.Mutex
	images       map[string]dockerapi.ImageInfo
	containers   []*fakeContainer
	createBodies [][]byte
	removed      []string
	// createErr is answered by a create that Docker has carried out all the same.
	createErr error
	// copies makes a volume for each declared folder whatever is mounted over it.
	copies bool
}

func (f *fakeDocker) ImageInspect(_ context.Context, ref string) (dockerapi.ImageInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i, ok := f.images[ref]
	if !ok {
		return i, dockerapi.ErrNotFound
	}
	return i, nil
}

func (f *fakeDocker) ContainerCreate(_ context.Context, name string, spec dockerapi.CreateSpec, verify func([]byte) error) (string, error) {
	body, err := spec.Marshal()
	if err != nil {
		return "", err
	}
	if err := verify(body); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createBodies = append(f.createBodies, body)
	sum := sha256.Sum256([]byte(name))
	c := &fakeContainer{id: hex.EncodeToString(sum[:]), name: name, state: "created", labels: spec.Labels}
	covered := map[string]bool{}
	for _, m := range spec.HostConfig.Mounts {
		covered[m.Target] = true
		c.mounts = append(c.mounts, dockerapi.ContainerMount{Target: m.Target})
	}
	for _, v := range f.images[spec.Image].Volumes {
		if f.copies || !covered[path.Clean(v)] {
			c.mounts = append(c.mounts, dockerapi.ContainerMount{Target: v, Name: strings.Repeat("e", 64), Anonymous: true})
		}
	}
	f.containers = append(f.containers, c)
	if f.createErr != nil {
		return "", f.createErr
	}
	return c.id, nil
}

func (f *fakeDocker) ContainerInspect(_ context.Context, id string) (dockerapi.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.containers {
		if c.id == id {
			return dockerapi.ContainerInfo{ID: c.id, Name: c.name, Labels: c.labels, Mounts: c.mounts}, nil
		}
	}
	return dockerapi.ContainerInfo{}, dockerapi.ErrNotFound
}

func (f *fakeDocker) ContainerList(_ context.Context, o dockerapi.ListOptions) ([]dockerapi.ContainerSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []dockerapi.ContainerSummary
next:
	for _, c := range f.containers {
		for _, l := range o.Labels {
			k, v, hasV := strings.Cut(l, "=")
			if got, ok := c.labels[k]; !ok || hasV && got != v {
				continue next
			}
		}
		out = append(out, dockerapi.ContainerSummary{ID: c.id, Names: []string{c.name}, State: c.state, Labels: c.labels})
	}
	return out, nil
}

func (f *fakeDocker) ContainerRemove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, c := range f.containers {
		if c.id == id {
			f.containers = slices.Delete(f.containers, i, i+1)
			f.removed = append(f.removed, id)
			return nil
		}
	}
	return dockerapi.ErrNotFound
}

type rig struct {
	fd    *fakeDocker
	sites *Sites
	sess  *hub.Session
	cl    *agentops.Client
}

var quiet = slog.New(slog.DiscardHandler)

// newRig serves the ops as the server's own agent does, over a real session.
func newRig(t *testing.T, arch Archiver, mods ...func(*Deps)) *rig {
	t.Helper()
	fd := &fakeDocker{images: map[string]dockerapi.ImageInfo{imgID: {ID: imgID}}}
	d := Deps{Docker: fd, Instance: testInstance, Data: t.TempDir(), Log: quiet, Archive: arch,
		Space: func(string) (uint64, uint64, bool, error) { return 100 << 30, 1 << 20, true, nil }}
	for _, m := range mods {
		m(&d)
	}
	sites := New(d)
	ctx, cancel := context.WithCancel(context.Background())
	h := hub.New(ctx, quiet)
	a, b := net.Pipe()
	var wg sync.WaitGroup
	wg.Go(func() { _ = h.Attach(ctx, hub.LocalID, a, 0) })
	wg.Go(func() {
		_ = agent.Serve(ctx, b, agent.Config{Version: "t", Mode: agent.ModeLocal, Ops: sites.Handlers()}, 0, quiet)
	})
	t.Cleanup(func() { cancel(); wg.Wait() })
	var sess *hub.Session
	for i := 0; i < 500 && sess == nil; i++ {
		if s, ok := h.Get(hub.LocalID); ok {
			sess = s
		} else {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if sess == nil {
		t.Fatal("agent did not attach")
	}
	<-sess.HelloDone()
	return &rig{fd: fd, sites: sites, sess: sess, cl: agentops.NewClient(sess)}
}

func (r *rig) rawCall(op string, args any) (json.RawMessage, error) {
	return r.sess.Call(context.Background(), op, args, nil)
}

func opCode(err error) string {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return oe.Code
	}
	return ""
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

func siteRig(t *testing.T, open func() (io.ReadCloser, error), mods ...func(*Deps)) (*rig, string, *fakeArchive) {
	t.Helper()
	a := &fakeArchive{open: open}
	r := newRig(t, a, mods...)
	return r, r.sites.Data, a
}

var putArgs = agentops.SitePutArgs{Service: 7, Deploy: 3, ImageID: imgID, Dir: "/usr/share/nginx/html"}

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
		if _, ok := c.labels[policy.LabelSite]; ok {
			out = append(out, c.name)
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
	r, data, a := siteRig(t, bytesArchive(siteTar(t,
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
	if res != (agentops.SitePutResult{Files: 4, Bytes: 12, Links: 4, Special: 3, Index: true}) {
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
	if !slices.Equal(r.fd.removed, a.ids) {
		t.Errorf("removed: %v", r.fd.removed)
	}
	var body struct{ Labels map[string]string }
	_ = json.Unmarshal(r.fd.createBodies[0], &body)
	if len(body.Labels) != 3 || body.Labels[policy.LabelSite] != "7" || body.Labels[agentops.LabelInstance] != testInstance || body.Labels[agentops.LabelManaged] != "1" {
		t.Errorf("labels: %v", body.Labels)
	}
	// A deploy's folder that is there is whole: it is not read again.
	res, err = r.cl.SitePut(context.Background(), putArgs)
	if err != nil || res != (agentops.SitePutResult{Existed: true, Index: true}) || len(a.ids) != 1 {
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
			r, data, _ := siteRig(t, bytesArchive(c.tar))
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
	r, data, _ := siteRig(t, endless(t, func(i int) *tar.Header {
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
			r, data, _ := siteRig(t, endless(t, next))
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
			r, data, a := siteRig(t, bytesArchive(big), func(d *Deps) {
				d.Space = func(string) (uint64, uint64, bool, error) {
					if len(c.free) == 0 || c.inodes == 0 {
						return 0, 0, false, errors.New("no statfs")
					}
					looks++
					return c.free[min(looks, len(c.free))-1], c.inodes, true, nil
				}
			})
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
		r, data, _ := siteRig(t, good)
		for _, edit := range []func(*agentops.SitePutArgs){
			func(a *agentops.SitePutArgs) { a.Service = 0 }, func(a *agentops.SitePutArgs) { a.Deploy = -1 },
			func(a *agentops.SitePutArgs) { a.ImageID = "nginx:latest" }, func(a *agentops.SitePutArgs) { a.Dir = "/" },
			func(a *agentops.SitePutArgs) { a.Dir = "html" }, func(a *agentops.SitePutArgs) { a.Dir = "/a/../etc" },
			func(a *agentops.SitePutArgs) { a.Dir = "/a\n" },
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
		r, data, _ := siteRig(t, good)
		r.fd.images[imgID] = dockerapi.ImageInfo{ID: imgID, HasReservedLabel: true}
		if _, err := r.cl.SitePut(context.Background(), putArgs); opCode(err) != agent.CodePolicy {
			t.Errorf("%v", err)
		}
		nothingKept(t, r, data)
	})
	t.Run("no image, no folder", func(t *testing.T) {
		r, data, _ := siteRig(t, func() (io.ReadCloser, error) { return nil, dockerapi.ErrNotFound })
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
		r, data, _ := siteRig(t, func() (io.ReadCloser, error) { return nil, errors.New("secret words of docker") })
		if _, err := r.cl.SitePut(context.Background(), putArgs); opCode(err) != agent.CodeDocker || strings.Contains(err.Error(), "secret") {
			t.Errorf("%v", err)
		}
		nothingKept(t, r, data)
	})
}

// Only our own helpers that never ran are removed: a container that has the label from its
// image, another install's helper and one that was started all stay.
func TestSiteSweepLeavesForeignContainers(t *testing.T) {
	own := map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: testInstance, policy.LabelSite: "7"}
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
	for _, how := range []string{"site_list", "site_put", "start"} {
		t.Run(how, func(t *testing.T) {
			r, data, _ := siteRig(t, bytesArchive(siteTar(t, dirEnt("html"), fileEnt("html/index.html", "x"))))
			for name, c := range map[string]*fakeContainer{
				"left":          {labels: own},
				"foreign":       {labels: map[string]string{policy.LabelSite: "7"}},
				"other-install": {labels: with(agentops.LabelInstance, strings.Repeat("9", 32))},
				"a-service":     {labels: with(agentops.LabelService, "7")},
				"no-managed":    {labels: with(agentops.LabelManaged, "")},
				"ran":           {labels: own, state: "exited"},
				"runs":          {labels: own, state: "running"},
			} {
				c.id, c.name = name, name
				if c.state == "" {
					c.state = "created"
				}
				r.fd.containers = append(r.fd.containers, c)
			}
			tmp := filepath.Join(data, "sites", "s9", siteTmp+"abc")
			if err := os.MkdirAll(tmp, 0o755); err != nil {
				t.Fatal(err)
			}
			var err error
			switch how {
			case "site_list":
				var l agentops.SiteListResult
				if l, err = r.cl.SiteList(context.Background()); len(l.Sites) != 0 {
					t.Errorf("a temporary folder is listed: %+v", l)
				}
			case "site_put":
				_, err = r.cl.SitePut(context.Background(), putArgs)
			case "start":
				r.sites.Sweep(context.Background())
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
	r, data, _ := siteRig(t, bytesArchive(siteTar(t, dirEnt("html"), dirEnt("html/a"), fileEnt("html/a/x", "x"))))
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
	r := newRig(t, nil)
	if _, err := r.cl.SitePut(context.Background(), putArgs); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Errorf("%v", err)
	}
	if len(r.fd.createBodies) != 0 {
		t.Error("a container was made")
	}
	nothingKept(t, r, r.sites.Data)
}

// The image's VOLUME folders get an empty mount each, so Docker copies nothing; what cannot be
// matched exactly, and a Docker that makes volumes all the same, are refused.
func TestSitePutImageVolumes(t *testing.T) {
	tar := siteTar(t, dirEnt("html"), fileEnt("html/index.html", "x"))
	many := make([]string, MaxSiteVolumes+1)
	for i := range many {
		many[i] = "/v" + strconv.Itoa(i)
	}
	for name, c := range map[string]struct {
		volumes []string
		altered bool
		copies  bool
		mounts  []string // nil: refused
	}{
		"nested and twice": {volumes: []string{"/v", "/v/a", "/v/a/b", "/v//", "/html/data"}, mounts: []string{"/html/data", "/v", "/v/a", "/v/a/b"}},
		"the most":         {volumes: many[:MaxSiteVolumes], mounts: slices.Sorted(slices.Values(many[:MaxSiteVolumes]))},
		"too many":         {volumes: many},
		"cut or cleaned":   {volumes: []string{"/v"}, altered: true},
		"relative":         {volumes: []string{"data"}},
		"the root":         {volumes: []string{"/v/.."}},
		"copies anyway":    {volumes: []string{"/v"}, copies: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, data, a := siteRig(t, bytesArchive(tar))
			r.fd.images[imgID] = dockerapi.ImageInfo{ID: imgID, Volumes: c.volumes, VolumesAltered: c.altered}
			r.fd.copies = c.copies
			_, err := r.cl.SitePut(context.Background(), putArgs)
			if c.mounts == nil {
				if opCode(err) != agent.CodePolicy || !strings.Contains(err.Error(), "VOLUME") || len(a.ids) != 0 {
					t.Errorf("%v, %d reads", err, len(a.ids))
				}
				if !c.copies && len(r.fd.createBodies) != 0 {
					t.Error("a container was made")
				}
				nothingKept(t, r, data)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				HostConfig struct{ Mounts []dockerapi.Mount }
			}
			_ = json.Unmarshal(r.fd.createBodies[0], &body)
			var got []string
			for _, m := range body.HostConfig.Mounts {
				if m.Type != "tmpfs" || m.Source != "" {
					t.Errorf("%+v", m)
				}
				got = append(got, m.Target)
			}
			if !slices.Equal(got, c.mounts) {
				t.Errorf("mounts %v", got)
			}
		})
	}
}

// A create whose answer is lost has still made the container: it is found and removed.
func TestSitePutRemovesAHelperOfALostCreate(t *testing.T) {
	r, data, _ := siteRig(t, bytesArchive(siteTar(t, dirEnt("html"))))
	r.fd.createErr = context.DeadlineExceeded
	if _, err := r.cl.SitePut(context.Background(), putArgs); opCode(err) != agent.CodeTimeout {
		t.Errorf("%v", err)
	}
	if len(r.fd.removed) != 1 {
		t.Errorf("removed: %v", r.fd.removed)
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
		h := New(Deps{Data: data, Log: quiet, Archive: &fakeArchive{open: bytesArchive(raw)},
			Space: func(string) (uint64, uint64, bool, error) { return 100 << 30, 0, false, nil }})
		_, _ = h.extractSite(context.Background(), "id", "/html", data, site, "tmp")
		_ = filepath.WalkDir(data, func(p string, d fs.DirEntry, _ error) error {
			if !d.IsDir() && (!d.Type().IsRegular() || !strings.HasPrefix(p, filepath.Join(data, "tmp")+"/")) {
				t.Fatalf("%s %v", p, d.Type())
			}
			return nil
		})
	})
}

// A server without a site asks Docker nothing at its start.
func TestSweepWithoutSitesAsksNothing(t *testing.T) {
	// A nil Docker: any call panics.
	New(Deps{Data: t.TempDir(), Instance: testInstance}).Sweep(context.Background())
}

// A publish that takes long does not hold up the removal of another folder.
func TestSiteRemoveDoesNotWaitForAPublish(t *testing.T) {
	tarball := siteTar(t, dirEnt("html"), fileEnt("html/index.html", "x"))
	var block atomic.Bool
	blocked, release := make(chan struct{}), make(chan struct{})
	r, data, _ := siteRig(t, func() (io.ReadCloser, error) {
		if block.Load() {
			close(blocked)
			<-release
		}
		return bytesArchive(tarball)()
	})
	ctx := context.Background()
	if _, err := r.cl.SitePut(ctx, putArgs); err != nil {
		t.Fatal(err)
	}
	block.Store(true)
	done := make(chan error, 1)
	go func() {
		a := putArgs
		a.Deploy++
		_, err := r.cl.SitePut(ctx, a)
		done <- err
	}()
	<-blocked
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, p := range [][2]int64{{putArgs.Service + 1, 1}, {putArgs.Service + 1, 0}, {putArgs.Service, putArgs.Deploy}} {
		if _, err := r.sess.Call(short, agent.OpSiteRemove, agentops.SiteRemoveArgs{Service: p[0], Deploy: p[1]}, nil); err != nil {
			t.Fatalf("%v: %v", p, err)
		}
	}
	if got := strings.Join(left(t, data), " "); strings.Contains(got, "d"+strconv.FormatInt(putArgs.Deploy, 10)+" ") {
		t.Errorf("left: %s", got)
	}
}
