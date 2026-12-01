package policy

import (
	"errors"
	"io/fs"
	"path"
	"strings"
	"testing"
	"unicode/utf8"
)

// fakeFS is a host filesystem with owners, groups and modes, which a test
// process cannot create for real.
type fakeFS struct {
	dirs  map[string]BindStat
	links map[string]string
	files map[string]bool
}

func newFakeFS() *fakeFS {
	f := &fakeFS{dirs: map[string]BindStat{}, links: map[string]string{}, files: map[string]bool{}}
	f.dirs["/"] = BindStat{IsDir: true, Mode: 0o755}
	return f
}

// dir adds a directory (and any missing ancestor, root-owned 0755).
func (f *fakeFS) dir(p string, mode fs.FileMode, uid, gid uint32) *fakeFS {
	for a := path.Dir(p); a != "/"; a = path.Dir(a) {
		if _, ok := f.dirs[a]; !ok {
			f.dirs[a] = BindStat{IsDir: true, Mode: 0o755}
		}
	}
	f.dirs[p] = BindStat{IsDir: true, Mode: mode, UID: uid, GID: gid}
	return f
}

func (f *fakeFS) link(from, to string) *fakeFS {
	for a := path.Dir(from); a != "/"; a = path.Dir(a) {
		if _, ok := f.dirs[a]; !ok {
			f.dirs[a] = BindStat{IsDir: true, Mode: 0o755}
		}
	}
	f.links[from] = to
	return f
}

func (f *fakeFS) EvalSymlinks(p string) (string, error) {
	for i := 0; i < 20; i++ {
		changed := false
		for from, to := range f.links {
			if p == from || strings.HasPrefix(p, from+"/") {
				p = to + strings.TrimPrefix(p, from)
				changed = true
				break
			}
		}
		if !changed {
			break
		}
	}
	if _, ok := f.dirs[p]; !ok && !f.files[p] {
		return "", errors.New("no such file")
	}
	return p, nil
}

func (f *fakeFS) Stat(p string) (BindStat, error) {
	st, ok := f.dirs[p]
	if !ok {
		if f.files[p] {
			return BindStat{}, nil
		}
		return BindStat{}, errors.New("no such file")
	}
	return st, nil
}

func (f *fakeFS) Exists(p string) bool {
	_, ok := f.dirs[p]
	return ok || f.files[p]
}

const (
	selfUID = 1000
	selfGID = 1000
)

// host is a plausible Linux host: /run with /var/run pointing at it, Docker's
// data root, ServerDock's data directory and binary.
func host() *fakeFS {
	f := newFakeFS()
	for _, d := range []string{"/etc", "/usr", "/usr/local/bin", "/bin", "/sbin", "/lib", "/root", "/boot", "/proc", "/sys", "/dev", "/run", "/var/lib/containerd", "/var/lib/docker", "/opt/serverdock", "/srv"} {
		f.dir(d, 0o755, 0, 0)
	}
	f.dir("/var/lib/serverdock", 0o700, selfUID, selfGID)
	f.link("/var/run", "/run")
	f.dir("/srv/bind", 0o750, selfUID, selfGID)
	f.dir("/srv/bind/app", 0o750, selfUID, selfGID)
	f.dir("/srv/bind/data", 0o700, selfUID, selfGID)
	return f
}

func cfgFor(f *fakeFS, roots ...string) BindConfig {
	return BindConfig{
		Roots: roots, Data: "/var/lib/serverdock", DockerSocket: "/var/run/docker.sock", ExecDir: "/opt/serverdock",
		DockerRootDir: func() string { return "/var/lib/docker" }, UID: selfUID, GID: selfGID, FS: f,
	}
}

func TestBindRootRefusesAncestorsOfDeniedPaths(t *testing.T) {
	f := host()
	f.dir("/home", 0o755, 0, 0).dir("/opt", 0o755, 0, 0)
	f.link("/srv/etclink", "/etc")
	f.dir("/var/lib/serverdock/sub", 0o700, selfUID, selfGID)
	for name, root := range map[string]string{
		"/ itself":                      "/",
		"/var (ancestor of /var/lib/*)": "/var",
		"/var/lib (ancestor of DATA)":   "/var/lib",
		"DATA itself":                   "/var/lib/serverdock",
		"under DATA":                    "/var/lib/serverdock/sub",
		"/usr":                          "/usr",
		"under /usr":                    "/usr/local/bin",
		"/etc":                          "/etc",
		"/run (the socket's parent)":    "/run",
		"/var/run (a symlink to /run)":  "/var/run",
		"/opt (ancestor of the binary)": "/opt",
		"the binary's directory":        "/opt/serverdock",
		"/var/lib/containerd":           "/var/lib/containerd",
		"/root":                         "/root",
		"/proc":                         "/proc",
		"a link to /etc":                "/srv/etclink",
	} {
		if _, err := NewBindRules(cfgFor(f, root)); err == nil {
			t.Errorf("%s: root %q accepted", name, root)
		}
	}
	// A good one next to them.
	r, err := NewBindRules(cfgFor(f, "/srv/bind"))
	if err != nil {
		t.Fatal(err)
	}
	if !r.On() || len(r.Roots()) != 1 {
		t.Errorf("roots %v", r.Roots())
	}
	// A root that is not a directory, or does not exist, or is relative.
	for _, root := range []string{"/srv/missing", "srv/bind", "/srv/bind/", "/srv/../srv/bind", ""} {
		if _, err := NewBindRules(cfgFor(f, root)); err == nil {
			t.Errorf("root %q accepted", root)
		}
	}
	// No roots at all is allowed: bind mounts are off.
	off, err := NewBindRules(cfgFor(f))
	if err != nil || off.On() {
		t.Fatalf("no roots: %v %v", off, err)
	}
	if err := off.CheckSource("/srv/bind/app"); err == nil {
		t.Error("a bind source was accepted with no bind root")
	}
}

func TestBindSourceUnderRootStillRefusesDataAndDockerRoot(t *testing.T) {
	f := host()
	f.dir("/srv/bind/docker", 0o750, selfUID, selfGID).dir("/srv/bind/docker/volumes", 0o750, selfUID, selfGID)
	dockerRoot := ""
	cfg := cfgFor(f, "/srv/bind")
	cfg.DockerRootDir = func() string { return dockerRoot }
	r, err := NewBindRules(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Docker's data root is not known yet: nothing is judged against a partial set.
	if err := r.CheckSource("/srv/bind/app"); err == nil {
		t.Error("accepted while Docker's data root is unknown")
	}
	// Known, and elsewhere: fine.
	dockerRoot = "/var/lib/docker"
	if err := r.CheckSource("/srv/bind/app"); err != nil {
		t.Errorf("a good source: %v", err)
	}
	// Known, and inside the root: its sources, and the root itself, are refused.
	dockerRoot = "/srv/bind/docker"
	for _, s := range []string{"/srv/bind/docker", "/srv/bind/docker/volumes", "/srv/bind", "/srv/bind/app"} {
		if err := r.CheckSource(s); err == nil {
			t.Errorf("accepted %q with Docker's root at /srv/bind/docker", s)
		}
	}
	// DATA: a root that holds it is refused at start; and a source equal to or
	// under a denied path is refused whichever root it came under.
	for _, root := range []string{"/srv", "/srv/bind/docker"} {
		c := cfgFor(f, root)
		c.Data = "/srv/bind/data"
		c.DockerRootDir = func() string { return "/var/lib/docker" }
		if root == "/srv/bind/docker" {
			c.Data = "/srv/bind/docker/volumes"
		}
		if _, err := NewBindRules(c); err == nil {
			t.Errorf("root %q accepted although it holds DATA", root)
		}
	}
	// The root can also be validated before DATA is known to be inside it: a
	// source that is DATA is refused outright.
	c := cfgFor(f, "/srv/bind")
	c.Data = "/srv/bind/data"
	if _, err := NewBindRules(c); err == nil {
		t.Error("a root above DATA accepted")
	}
	dockerRoot = "/var/lib/docker"
	for _, s := range []string{"/etc", "/var/lib/docker", "/var/lib/docker/volumes", "/", "/var/lib/serverdock", "/usr/local/bin"} {
		if err := r.CheckSource(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestOverlappingBindSourcesRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		candidate, existing []string
		bad                 bool
	}{
		"disjoint":                       {[]string{"/srv/a", "/srv/b"}, []string{"/srv/c"}, false},
		"prefix lookalike":               {[]string{"/srv/a"}, []string{"/srv/ab", "/srv/a-b"}, false},
		"within one service: equal":      {[]string{"/srv/a", "/srv/a"}, nil, true},
		"within one service: ancestor":   {[]string{"/srv/a", "/srv/a/b"}, nil, true},
		"within one service: under":      {[]string{"/srv/a/b", "/srv/a"}, nil, true},
		"across services: equal":         {[]string{"/srv/a"}, []string{"/srv/a"}, true},
		"across services: ancestor":      {[]string{"/srv"}, []string{"/srv/a"}, true},
		"across services: under":         {[]string{"/srv/a/b/c"}, []string{"/srv/x", "/srv/a"}, true},
		"check stage vs a queued deploy": {[]string{"/srv/new"}, []string{"/srv/new/deeper"}, true},
		"existing pairs are not judged":  {[]string{"/srv/z"}, []string{"/srv/a", "/srv/a/b"}, false},
		"nothing":                        {nil, []string{"/srv/a"}, false},
	} {
		err := CheckBindOverlap(tc.candidate, tc.existing)
		if (err != nil) != tc.bad {
			t.Errorf("%s: err=%v", name, err)
		}
	}
	// Sources are compared after they are resolved: two names for one place
	// overlap, and so does a link into another source.
	f := host()
	f.dir("/srv/bind/shared", 0o750, selfUID, selfGID).dir("/srv/bind/shared/x", 0o750, selfUID, selfGID)
	f.link("/srv/bind/alias", "/srv/bind/shared")
	r, err := NewBindRules(cfgFor(f, "/srv/bind"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := r.Resolve("/srv/bind/alias")
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.Resolve("/srv/bind/shared/x")
	if err != nil {
		t.Fatal(err)
	}
	if a != "/srv/bind/shared" {
		t.Fatalf("resolved %q", a)
	}
	if CheckBindOverlap([]string{a, b}, nil) == nil {
		t.Error("a link into another source was not seen as an overlap")
	}
	if CheckBindOverlap([]string{b}, []string{a}) == nil {
		t.Error("an overlap with another service's resolved source was not seen")
	}
}

func TestBindRootRefusedInAContainer(t *testing.T) {
	f := host()
	c := cfgFor(f, "/srv/bind")
	c.InContainer = true
	if _, err := NewBindRules(c); err == nil {
		t.Error("a bind root was accepted inside a container")
	}
	c.Roots = nil
	if _, err := NewBindRules(c); err != nil {
		t.Errorf("no roots, in a container: %v", err)
	}
	if RunningInContainer(f) {
		t.Error("a plain host looks like a container")
	}
	f.files["/.dockerenv"] = true
	if !RunningInContainer(f) {
		t.Error("/.dockerenv not seen")
	}
	g := host()
	g.files["/run/.containerenv"] = true
	if !RunningInContainer(g) {
		t.Error("/run/.containerenv not seen")
	}
	// The real filesystem works too.
	_ = RunningInContainer(OSBindFS())
}

func TestBindRootOwnerAndModeRules(t *testing.T) {
	type tc struct {
		name string
		mod  func(f *fakeFS)
		root string
		bad  bool
	}
	other := uint32(1001)
	for _, c := range []tc{
		{"good: own user, 0750", func(f *fakeFS) {}, "/srv/bind", false},
		{"good: root-owned 0700", func(f *fakeFS) { f.dir("/srv/bind", 0o700, 0, 0) }, "/srv/bind", false},
		{"good: root's group, group-writable", func(f *fakeFS) { f.dir("/srv/bind", 0o770, selfUID, 0) }, "/srv/bind", false},
		{"good: ServerDock's group, group-writable", func(f *fakeFS) { f.dir("/srv/bind", 0o770, selfUID, selfGID) }, "/srv/bind", false},
		{"owned by another user", func(f *fakeFS) { f.dir("/srv/bind", 0o750, other, selfGID) }, "/srv/bind", true},
		{"other read", func(f *fakeFS) { f.dir("/srv/bind", 0o754, selfUID, selfGID) }, "/srv/bind", true},
		{"other execute", func(f *fakeFS) { f.dir("/srv/bind", 0o751, selfUID, selfGID) }, "/srv/bind", true},
		{"other write", func(f *fakeFS) { f.dir("/srv/bind", 0o752, selfUID, selfGID) }, "/srv/bind", true},
		{"0755", func(f *fakeFS) { f.dir("/srv/bind", 0o755, selfUID, selfGID) }, "/srv/bind", true},
		{"0777", func(f *fakeFS) { f.dir("/srv/bind", 0o777, selfUID, selfGID) }, "/srv/bind", true},
		{"group-write, a foreign group (root:staff 0775)", func(f *fakeFS) { f.dir("/srv/bind", 0o770, 0, 20) }, "/srv/bind", true},
		{"group-write, a foreign group, own user", func(f *fakeFS) { f.dir("/srv/bind", 0o770, selfUID, 50) }, "/srv/bind", true},
		{"root: group-read by a foreign group", func(f *fakeFS) { f.dir("/srv/bind", 0o750, selfUID, 50) }, "/srv/bind", true},
		{"root: a POSIX ACL", func(f *fakeFS) { st := f.dirs["/srv/bind"]; st.HasACL = true; f.dirs["/srv/bind"] = st }, "/srv/bind", true},
		{"ancestor with a POSIX ACL", func(f *fakeFS) { st := f.dirs["/srv"]; st.HasACL = true; f.dirs["/srv"] = st }, "/srv/bind", true},

		// ancestors
		{"ancestor writable by other", func(f *fakeFS) { f.dir("/srv", 0o757, 0, 0) }, "/srv/bind", true},
		{"ancestor sticky and writable by other", func(f *fakeFS) { f.dir("/srv", 0o1777, 0, 0) }, "/srv/bind", true},
		{"ancestor readable by other is fine", func(f *fakeFS) { f.dir("/srv", 0o755, 0, 0) }, "/srv/bind", false},
		{"ancestor owned by another user", func(f *fakeFS) { f.dir("/srv", 0o755, other, 0) }, "/srv/bind", true},
		{"ancestor owned by ServerDock's user", func(f *fakeFS) { f.dir("/srv", 0o755, selfUID, 0) }, "/srv/bind", false},
		{"ancestor group-writable, a foreign group (root:staff 0775)", func(f *fakeFS) { f.dir("/srv", 0o775, 0, 20) }, "/srv/bind", true},
		{"ancestor group-writable, root's group", func(f *fakeFS) { f.dir("/srv", 0o775, 0, 0) }, "/srv/bind", false},
		{"ancestor group-writable, ServerDock's group", func(f *fakeFS) { f.dir("/srv", 0o775, 0, selfGID) }, "/srv/bind", false},
		{"/ writable by other", func(f *fakeFS) { f.dirs["/"] = BindStat{IsDir: true, Mode: 0o777} }, "/srv/bind", true},
		{"/ group-writable by a foreign group", func(f *fakeFS) { f.dirs["/"] = BindStat{IsDir: true, Mode: 0o775, GID: 20} }, "/srv/bind", true},
		{"/ owned by another user", func(f *fakeFS) { f.dirs["/"] = BindStat{IsDir: true, Mode: 0o755, UID: other} }, "/srv/bind", true},
		{"a far ancestor", func(f *fakeFS) {
			f.dir("/srv/bind/deep", 0o750, selfUID, selfGID)
			f.dir("/srv/bind/deep/er", 0o750, selfUID, selfGID)
			f.dir("/srv", 0o777, 0, 0)
		}, "/srv/bind/deep/er", true},
	} {
		f := host()
		c.mod(f)
		_, err := NewBindRules(cfgFor(f, c.root))
		if (err != nil) != c.bad {
			t.Errorf("root: %s: err=%v", c.name, err)
		}
	}
	// The same rules apply to each source, and to the directories between the
	// root and the source. The root is fine here; the source or a middle
	// directory is not.
	for _, c := range []tc{
		{"good source", func(f *fakeFS) {}, "/srv/bind/app", false},
		{"source other bits", func(f *fakeFS) { f.dir("/srv/bind/app", 0o755, selfUID, selfGID) }, "/srv/bind/app", true},
		{"source owned by another user", func(f *fakeFS) { f.dir("/srv/bind/app", 0o750, other, selfGID) }, "/srv/bind/app", true},
		{"source group-writable, a foreign group", func(f *fakeFS) { f.dir("/srv/bind/app", 0o770, selfUID, 50) }, "/srv/bind/app", true},
		{"source group-writable, own group", func(f *fakeFS) { f.dir("/srv/bind/app", 0o770, selfUID, selfGID) }, "/srv/bind/app", false},
		{"source group-writable, root's group", func(f *fakeFS) { f.dir("/srv/bind/app", 0o770, 0, 0) }, "/srv/bind/app", false},
		{"middle directory writable by other", func(f *fakeFS) {
			f.dir("/srv/bind/mid", 0o702, selfUID, selfGID)
			f.dir("/srv/bind/mid/app", 0o700, selfUID, selfGID)
		}, "/srv/bind/mid/app", true},
		{"middle directory owned by another user", func(f *fakeFS) {
			f.dir("/srv/bind/mid", 0o750, other, selfGID)
			f.dir("/srv/bind/mid/app", 0o700, selfUID, selfGID)
		}, "/srv/bind/mid/app", true},
		{"middle directory group-writable, a foreign group", func(f *fakeFS) {
			f.dir("/srv/bind/mid", 0o770, selfUID, 50)
			f.dir("/srv/bind/mid/app", 0o700, selfUID, selfGID)
		}, "/srv/bind/mid/app", true},
		{"the root itself as a source", func(f *fakeFS) {}, "/srv/bind", true},
		{"the root opened to other users after start (a container's chmod)", func(f *fakeFS) { f.dir("/srv/bind", 0o755, selfUID, selfGID) }, "/srv/bind/app", true},
		{"the root opened to a foreign group after start", func(f *fakeFS) { f.dir("/srv/bind", 0o750, selfUID, 50) }, "/srv/bind/app", true},
		{"the root with a POSIX ACL after start", func(f *fakeFS) { st := f.dirs["/srv/bind"]; st.HasACL = true; f.dirs["/srv/bind"] = st }, "/srv/bind/app", true},
		{"a source with a POSIX ACL", func(f *fakeFS) { st := f.dirs["/srv/bind/app"]; st.HasACL = true; f.dirs["/srv/bind/app"] = st }, "/srv/bind/app", true},
		{"an ancestor swapped after the root was checked", func(f *fakeFS) {}, "/srv/bind/app", true},
	} {
		f := host()
		r, err := NewBindRules(cfgFor(f, "/srv/bind"))
		if err != nil {
			t.Fatal(err)
		}
		c.mod(f)
		if c.name == "an ancestor swapped after the root was checked" {
			f.dir("/srv", 0o777, 0, 0) // the start check passed; now the check stage sees it
		}
		err = r.CheckSource(c.root)
		if (err != nil) != c.bad {
			t.Errorf("source: %s: err=%v", c.name, err)
		}
	}
}

func TestBindPathRules(t *testing.T) {
	good := []string{"/srv", "/srv/bind/app", "/a", "/srv/with space", "/srv/ünï", "/srv/a-b_c.d", "/" + strings.Repeat("a", 254)}
	for _, p := range good {
		if err := ValidateBindSourceShape(p); err != nil {
			t.Errorf("%q refused: %v", p, err)
		}
	}
	for name, p := range map[string]string{
		"empty": "", "relative": "srv/bind", "dot": ".", "root-relative dotdot": "/srv/../etc", "dotdot": "/..",
		"trailing slash": "/srv/", "double slash": "//srv", "inner double slash": "/srv//bind", "dot component": "/srv/./bind",
		"comma": "/srv/a,b", "colon": "/srv/a:b", "newline": "/srv/a\nb", "tab": "/srv/a\tb", "NUL": "/srv/a\x00b",
		"ESC": "/srv/\x1b[0m", "DEL": "/srv/a\x7fb", "invalid UTF-8": "/srv/\xff", "right-to-left override": "/srv/‮b",
		"zero-width space": "/srv/a​b", "line separator": "/srv/a b", "too long": "/" + strings.Repeat("a", 255),
		"root-only": "",
	} {
		if name == "root-only" {
			continue
		}
		if ValidateBindSourceShape(p) == nil {
			t.Errorf("%s: %q accepted", name, p)
		}
	}
	// Whole-host rules.
	f := host()
	f.dir("/srv/other", 0o750, selfUID, selfGID)
	f.link("/srv/bind/up", "/srv/other")
	f.link("/srv/bind/toetc", "/etc")
	f.link("/srv/bind/inside", "/srv/bind/app")
	f.dirs["/srv/bind/file"] = BindStat{} // not a directory
	r, err := NewBindRules(cfgFor(f, "/srv/bind"))
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{
		"a source under a root":       "/srv/bind/app",
		"a link inside the root":      "/srv/bind/inside",
		"a source with the same name": "/srv/bind/data",
	} {
		real, err := r.Resolve(p)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if p == "/srv/bind/inside" && real != "/srv/bind/app" {
			t.Errorf("the link was not resolved: %q", real)
		}
	}
	for name, p := range map[string]string{
		"outside every root":   "/srv/other",
		"a prefix lookalike":   "/srv/bind2",
		"a link out of a root": "/srv/bind/up",
		"a link to /etc":       "/srv/bind/toetc",
		"missing":              "/srv/bind/missing",
		"not a directory":      "/srv/bind/file",
		"/":                    "/",
		"a denied path":        "/etc",
		"relative":             "srv/bind/app",
		"dotdot":               "/srv/bind/../other",
	} {
		if _, err := r.Resolve(p); err == nil {
			t.Errorf("%s: %q accepted", name, p)
		}
	}
	// CheckSource is for real paths: a path with a symlink in it is not one.
	if err := r.CheckSource("/srv/bind/up"); err == nil {
		t.Error("a symlink was judged as a real path")
	}
	// Errors do not echo a hostile path in full.
	long := "/srv/bind/" + strings.Repeat("x", 200) + "\x1b[31m"
	if _, err := r.Resolve(long); err != nil && strings.Contains(err.Error(), "\x1b") {
		t.Errorf("the error carries a control character: %q", err)
	}
}

func FuzzBindPath(f *testing.F) {
	for _, s := range []string{"/srv/bind", "", "/", "srv", "/srv/../etc", "/srv//a", "/a,b", "/a:b", "/a\x00", "/\xff", "/srv/‮", "/" + strings.Repeat("a", 255), "/srv/bind/app/", "/./a"} {
		f.Add(s)
	}
	fsys := host()
	fsys.link("/srv/bind/link", "/etc")
	rules, err := NewBindRules(cfgFor(fsys, "/srv/bind"))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, p string) {
		if err := ValidateBindSourceShape(p); err == nil {
			if p == "" || p[0] != '/' || path.Clean(p) != p || len(p) > 255 || !utf8.ValidString(p) || strings.ContainsAny(p, ",:") {
				t.Fatalf("accepted %q", p)
			}
			for _, r := range p {
				if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
					t.Fatalf("accepted a control character in %q", p)
				}
			}
			for _, part := range strings.Split(p, "/") {
				if part == ".." {
					t.Fatalf("accepted .. in %q", p)
				}
			}
		}
		// Resolve and CheckSource never panic, and what Resolve accepts is a
		// clean path under the root that is not denied.
		if real, err := rules.Resolve(p); err == nil {
			if !within(real, "/srv/bind") || path.Clean(real) != real {
				t.Fatalf("resolved %q to %q", p, real)
			}
			for _, d := range []string{"/etc", "/var/lib/serverdock", "/var/lib/docker", "/run"} {
				if within(real, d) || within(d, real) {
					t.Fatalf("accepted %q, which touches %s", real, d)
				}
			}
		}
		_ = rules.CheckSource(p)
		_ = CheckBindOverlap([]string{p}, []string{"/srv/bind/app"})
	})
}

func TestMountTargetRules(t *testing.T) {
	for _, p := range []string{"/data", "/srv/app", "/a", "/var/lib/x", "/a-b_c.d", "/processing", "/sysroot", "/devices", "/" + strings.Repeat("a", 254)} {
		if err := ValidateMountTarget(p); err != nil {
			t.Errorf("%q refused: %v", p, err)
		}
	}
	for name, p := range map[string]string{
		"empty": "", "root": "/", "relative": "data", "trailing slash": "/data/", "double slash": "//data", "dot": "/./data",
		"dotdot": "/a/../b", "space": "/my data", "colon": "/a:b", "comma-free but newline": "/a\nb", "DEL": "/a\x7f", "non-ASCII": "/dä",
		"NUL": "/a\x00", "proc": "/proc", "under proc": "/proc/self", "sys": "/sys", "under sys": "/sys/fs", "dev": "/dev", "under dev": "/dev/shm",
		"too long": "/" + strings.Repeat("a", 255),
	} {
		if ValidateMountTarget(p) == nil {
			t.Errorf("%s: %q accepted", name, p)
		}
	}
}

func FuzzMountTarget(f *testing.F) {
	for _, s := range []string{"/data", "/", "", "/proc/x", "/a:b", "/a b", "/a/", "//a", "/dev", "/sys/x", "/\xff", "/" + strings.Repeat("a", 255)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		if ValidateMountTarget(p) != nil {
			return
		}
		if p == "" || p[0] != '/' || p == "/" || len(p) > 255 || path.Clean(p) != p {
			t.Fatalf("accepted %q", p)
		}
		for i := 0; i < len(p); i++ {
			if c := p[i]; c <= ' ' || c >= 0x7f || c == ':' {
				t.Fatalf("accepted byte %#x in %q", c, p)
			}
		}
		for _, bad := range []string{"/proc", "/sys", "/dev"} {
			if p == bad || strings.HasPrefix(p, bad+"/") {
				t.Fatalf("accepted %q under %s", p, bad)
			}
		}
		// The create check agrees: a mount with this target is accepted only if
		// the target rule says so.
		m := m3bTree(t, true)
		mount(m, 0)["Target"] = p
		if err := CheckCreateAgent(enc(m), goodExp()); err != nil && !strings.Contains(err.Error(), "same target") {
			t.Fatalf("the create check refused a valid target %q: %v", p, err)
		}
	})
}

func TestRootItselfIsRefusedAsASource(t *testing.T) {
	r, err := NewBindRules(cfgFor(host(), "/srv/bind"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve("/srv/bind"); err == nil {
		t.Error("a bind root accepted as a source")
	}
	if err := r.CheckSource("/srv/bind"); err == nil {
		t.Error("a bind root accepted by CheckSource")
	}
}

// The control and debug sockets may lie outside DATA; a root that holds the
// directory of either is refused.
func TestBindRootRefusesTheControlAndDebugSocketDirectories(t *testing.T) {
	f := host()
	f.dir("/srv/bind/run", 0o700, selfUID, selfGID)
	f.dir("/srv/bind/dbg", 0o700, selfUID, selfGID)
	for name, mod := range map[string]func(*BindConfig){
		"control socket": func(c *BindConfig) { c.ControlSocket = "/srv/bind/run/cp.sock" },
		"debug socket":   func(c *BindConfig) { c.DebugSocket = "/srv/bind/dbg/debug.sock" },
	} {
		c := cfgFor(f, "/srv/bind")
		mod(&c)
		if _, err := NewBindRules(c); err == nil {
			t.Errorf("%s: a root holding its directory was accepted", name)
		}
		// Sockets elsewhere do not matter, and the directory itself is never a source.
		c = cfgFor(f, "/srv/bind")
		c.ControlSocket, c.DebugSocket = "/var/lib/serverdock/run/cp.sock", "/var/lib/serverdock/d.sock"
		if _, err := NewBindRules(c); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A root next to the socket directory is fine, but a source cannot be it.
	c := cfgFor(f, "/srv/bind/app")
	c.ControlSocket = "/srv/bind/run/cp.sock"
	r, err := NewBindRules(c)
	if err != nil {
		t.Fatal(err)
	}
	f.dir("/srv/bind/app/sub", 0o700, selfUID, selfGID)
	if err := r.CheckSource("/srv/bind/app/sub"); err != nil {
		t.Error(err)
	}
	if err := r.CheckSource("/srv/bind/run"); err == nil {
		t.Error("the control socket directory was accepted as a source")
	}
}
