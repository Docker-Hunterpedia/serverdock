package uploads

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/uparchive"
)

type ent struct {
	h    tar.Header
	body string
}

func reg(name, body string) ent {
	return ent{tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644}, body}
}
func dir(name string) ent { return ent{h: tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755}} }
func link(name, to string) ent {
	return ent{h: tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: to}}
}

func pack(t testing.TB, entries ...ent) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := e.h
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		h.Format = tar.FormatPAX
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			_, _ = tw.Write([]byte(e.body))
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func take(in []byte, lim limits) ([]byte, error) {
	var out bytes.Buffer
	_, err := rewrite(context.Background(), &out, bytes.NewReader(in), lim)
	return out.Bytes(), err
}

func usual(in []byte) limits {
	return limits{packed: int64(len(in)), unpacked: 1 << 20, entries: 100}
}

func TestRewriteKeepsNamesContentsAndLinksAndNothingElse(t *testing.T) {
	run := reg("bin/run", "#!/bin/sh")
	run.h.Mode, run.h.Uid, run.h.Gid, run.h.Uname = 0o4777, 1000, 1000, "somebody"
	run.h.PAXRecords = map[string]string{"SCHILY.xattr.security.capability": "x"}
	run.h.ModTime = time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)
	in := pack(t, dir("bin/"), run, reg("deep/er/a.txt", "a"), dir("deep/"), link("deep/er/back", "../../bin/run"), link("lib", "bin"))
	out, err := take(in, usual(in))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	tr := tar.NewReader(bytes.NewReader(out))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Mode&^0o777 != 0 || h.ModTime.After(time.Now()) || len(h.PAXRecords) != 0 && h.PAXRecords["SCHILY.xattr.security.capability"] != "" {
			t.Errorf("%s kept more than it may: %+v", h.Name, h)
		}
		got = append(got, h.Name+" "+string(h.Typeflag)+" "+h.Linkname+string(body))
	}
	want := "bin/ 5 |bin/run 0 #!/bin/sh|deep/er/a.txt 0 a|deep/ 5 |deep/er/back 2 ../../bin/run|lib 2 bin"
	if strings.Join(got, "|") != want {
		t.Fatalf("%q", strings.Join(got, "|"))
	}
}

func TestRewriteRefuses(t *testing.T) {
	long := strings.Repeat("a", 256)
	hard := ent{h: tar.Header{Typeflag: tar.TypeLink, Name: "h", Linkname: "a"}}
	dev := ent{h: tar.Header{Typeflag: tar.TypeChar, Name: "null", Devmajor: 1, Devminor: 3}}
	fifo := ent{h: tar.Header{Typeflag: tar.TypeFifo, Name: "p"}}
	block := ent{h: tar.Header{Typeflag: tar.TypeBlock, Name: "sda"}}
	for name, c := range map[string]struct {
		in   []ent
		want string
	}{
		"an absolute name":            {[]ent{reg("/etc/passwd", "x")}, "absolute"},
		"dot dot first":               {[]ent{reg("../x", "x")}, ".."},
		"dot dot inside":              {[]ent{reg("a/../../x", "x")}, ".."},
		"a name of only dot dot":      {[]ent{dir("..")}, ".."},
		"an unclean name":             {[]ent{reg("a//b", "x")}, "plain path"},
		"the root":                    {[]ent{dir("./")}, "plain path"},
		"a long part":                 {[]ent{reg(long, "x")}, "too long"},
		"not UTF-8":                   {[]ent{reg("a\xff", "x")}, "UTF-8"},
		"a device":                    {[]ent{dev}, "devices"},
		"a block device":              {[]ent{block}, "devices"},
		"a fifo":                      {[]ent{fifo}, "devices"},
		"a hard link":                 {[]ent{reg("a", "x"), hard}, "hard links"},
		"an absolute link":            {[]ent{link("l", "/etc")}, "absolute"},
		"a link out":                  {[]ent{link("l", "..")}, "leaves the folder"},
		"a link out from below":       {[]ent{link("a/l", "../../x")}, "leaves the folder"},
		"a link out after going in":   {[]ent{link("l", "a/../../x")}, "leaves the folder"},
		"a link to a link":            {[]ent{link("one", "a"), link("two", "one")}, "another link"},
		"a link through a link":       {[]ent{link("one", "d"), link("two", "one/../x"), dir("d/")}, "another link"},
		"a link sent before its step": {[]ent{link("two", "one/x"), link("one", ".")}, "another link"},
		"an entry below a link":       {[]ent{link("l", "d"), reg("l/x", "x")}, "below a file or a link"},
		"a link over a folder":        {[]ent{reg("l/x", "x"), link("l", "d")}, "more than one"},
		"an entry below a file":       {[]ent{reg("f", "x"), reg("f/x", "x")}, "below a file or a link"},
		"the same file twice":         {[]ent{reg("a", "1"), reg("a", "2")}, "more than one"},
		"the same folder twice":       {[]ent{dir("a/"), dir("a/")}, "more than one"},
		"a folder then a link":        {[]ent{dir("a/"), link("a", "b")}, "more than one"},
	} {
		t.Run(name, func(t *testing.T) {
			var b bytes.Buffer
			gz := gzip.NewWriter(&b)
			tw := tar.NewWriter(gz)
			for _, e := range c.in {
				h := e.h
				if h.Typeflag == tar.TypeReg {
					h.Size = int64(len(e.body))
				}
				h.Format = tar.FormatPAX
				if err := tw.WriteHeader(&h); err != nil {
					t.Skipf("the tar writer itself refuses it: %v", err)
				}
				if h.Typeflag == tar.TypeReg {
					_, _ = tw.Write([]byte(e.body))
				}
			}
			_ = tw.Close()
			_ = gz.Close()
			_, err := take(b.Bytes(), usual(b.Bytes()))
			var r *Refused
			if !errors.As(err, &r) || !strings.Contains(r.Msg, c.want) {
				t.Fatalf("%v", err)
			}
		})
	}
}

// A sparse file says it is larger than what is sent. The tar writer will not make one, so
// its extended header is made by hand.
func TestRewriteRefusesASparseFile(t *testing.T) {
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	rec := "22 GNU.sparse.major=0\n22 GNU.sparse.minor=1\n26 GNU.sparse.numblocks=1\n22 GNU.sparse.map=0,1\n24 GNU.sparse.size=1000\n"
	_ = tw.WriteHeader(&tar.Header{Name: "pax", Mode: 0o644, Size: int64(len(rec)), Format: tar.FormatUSTAR})
	_, _ = tw.Write([]byte(rec))
	_ = tw.WriteHeader(&tar.Header{Name: "s", Mode: 0o644, Size: 1, Format: tar.FormatUSTAR})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	b := raw.Bytes()
	b[156] = tar.TypeXHeader
	copy(b[148:156], "        ")
	sum := 0
	for _, c := range b[:512] {
		sum += int(c)
	}
	copy(b[148:156], fmt.Sprintf("%06o\x00 ", sum))
	var in bytes.Buffer
	gz := gzip.NewWriter(&in)
	_, _ = gz.Write(b)
	_ = gz.Close()
	_, err := take(in.Bytes(), usual(in.Bytes()))
	var r *Refused
	if !errors.As(err, &r) || !strings.Contains(r.Msg, "sparse") {
		t.Fatalf("%v", err)
	}
}

func TestRewriteLimits(t *testing.T) {
	refused := func(name string, in []byte, lim limits, want string) {
		t.Helper()
		_, err := take(in, lim)
		var r *Refused
		if !errors.As(err, &r) || !strings.Contains(r.Msg, want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	in := pack(t, reg("a", "12345"), reg("b", "12345"))
	n := int64(len(in))
	if _, err := take(in, limits{packed: n, unpacked: 10, entries: 2}); err != nil {
		t.Fatalf("at the limits: %v", err)
	}
	refused("files over what was announced", in, limits{packed: n, unpacked: 9, entries: 2}, "larger than announced")
	refused("too many entries", in, limits{packed: n, unpacked: 10, entries: 1}, "files and folders")
	refused("folders that are only implied count", pack(t, reg("a/b/c/d", "")), limits{packed: int64(len(pack(t, reg("a/b/c/d", "")))), entries: 3}, "files and folders")
	refused("more bytes than announced", in, limits{packed: n - 1, unpacked: 10, entries: 2}, "more bytes")
	refused("fewer bytes than announced", in, limits{packed: n + 1, unpacked: 10, entries: 2}, "fewer bytes")
	refused("cut off", in[:n-9], limits{packed: n, unpacked: 10, entries: 2}, "gzip")
	refused("not gzip", []byte("hello, this is no archive"), limits{packed: 25, entries: 2}, "gzip")
	junk := append(append([]byte{}, in...), "junk"...)
	refused("something after the gzip stream", junk, limits{packed: int64(len(junk)), unpacked: 10, entries: 2}, "gzip")

	// A bomb: a few kilobytes that unpack to far more than the files may be, after the tar.
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	_, _ = gz.Write(make([]byte, 1024)) // the end of an empty tar
	zeros := make([]byte, 1<<20)
	for range 8 {
		_, _ = gz.Write(zeros)
	}
	_ = gz.Close()
	refused("a bomb after the end", b.Bytes(), limits{packed: int64(b.Len()), unpacked: 10, entries: 2}, "unpacks to more")
}

func TestALinkOrAFolderNamedTwiceAcrossGzipMembersIsStillOneArchive(t *testing.T) {
	// Two gzip members are one stream: what follows the first tar is thrown away, never written.
	a, b := pack(t, reg("a", "1")), pack(t, reg("/etc/x", "2"))
	in := append(append([]byte{}, a...), b...)
	out, err := take(in, usual(in))
	if err != nil || bytes.Contains(out, []byte("/etc/x")) {
		t.Fatalf("%v", err)
	}
}

func FuzzRewrite(f *testing.F) {
	f.Add(pack(f, dir("a/"), reg("a/b", "c"), link("l", "a/b")))
	f.Add(pack(f, link("l", "../x"), reg("/x", "y")))
	f.Add([]byte("\x1f\x8b"))
	f.Fuzz(func(t *testing.T, in []byte) {
		out, err := take(in, limits{packed: int64(len(in)), unpacked: 1 << 16, entries: 32})
		if err != nil {
			return
		}
		tr := tar.NewReader(bytes.NewReader(out))
		links := map[string]bool{}
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			name := strings.TrimSuffix(h.Name, "/")
			if name == "" || filepath.IsAbs(name) || filepath.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
				t.Fatalf("name %q", h.Name)
			}
			if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeSymlink {
				t.Fatalf("type %q", h.Typeflag)
			}
			for p := filepath.Dir(name); p != "."; p = filepath.Dir(p) {
				if links[p] {
					t.Fatalf("%q lies below a link", name)
				}
			}
			links[name] = h.Typeflag == tar.TypeSymlink
		}
	})
}

// ---- the store ----

type rig struct {
	s    *Store
	dir  string
	now  time.Time
	free uint64
	used map[string]bool
}

func newStore(t *testing.T) *rig {
	t.Helper()
	r := &rig{dir: filepath.Join(t.TempDir(), "uploads"), now: time.Unix(1_700_000_000, 0), free: 1 << 40, used: map[string]bool{}}
	r.s = New(Config{Dir: r.dir, Free: func(string) (uint64, error) { return r.free, nil },
		InUse: func(context.Context) (map[string]bool, error) { return r.used, nil }, Now: func() time.Time { return r.now }})
	return r
}

var alice, bob = Owner{Kind: "token", ID: "1"}, Owner{Kind: "token", ID: "2"}

func (r *rig) begin(t *testing.T, o Owner, service int64, in []byte) string {
	t.Helper()
	id, _, err := r.s.Begin(context.Background(), o, service, int64(len(in)), 100)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (r *rig) files(t *testing.T) []string {
	t.Helper()
	list, err := os.ReadDir(r.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range list {
		out = append(out, f.Name())
	}
	return out
}

func TestReceiveStoresAPlainTarOnlyForItsOwner(t *testing.T) {
	r := newStore(t)
	in := pack(t, reg("Dockerfile", "FROM x"))
	id := r.begin(t, alice, 1, in)
	for name, other := range map[string]Owner{
		"another token": bob, "a session with the same number": {Kind: "user", ID: "1"}, "nobody": {},
	} {
		if err := r.s.Check(other, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Check by %s: %v", name, err)
		}
		if _, err := r.s.Receive(context.Background(), other, id, bytes.NewReader(in)); !errors.Is(err, ErrNotFound) {
			t.Errorf("Receive by %s: %v", name, err)
		}
	}
	sha, err := r.s.Receive(context.Background(), alice, id, bytes.NewReader(in))
	sum := sha256.Sum256(in)
	if err != nil || sha != hex.EncodeToString(sum[:]) {
		t.Fatalf("%s %v", sha, err)
	}
	st, err := os.Stat(filepath.Join(r.dir, id+".tar"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
	raw, _ := os.ReadFile(filepath.Join(r.dir, id+".tar"))
	if h, err := tar.NewReader(bytes.NewReader(raw)).Next(); err != nil || h.Name != "Dockerfile" {
		t.Fatalf("not a plain tar: %v", err)
	}
	if _, err := r.s.Receive(context.Background(), alice, id, bytes.NewReader(in)); !errors.Is(err, ErrState) {
		t.Fatalf("a second PUT: %v", err)
	}
	// Claim: the owner, the app and the checksum.
	if _, _, err := r.s.Claim(bob, id, 1, sha); !errors.Is(err, ErrNotFound) {
		t.Errorf("another's claim: %v", err)
	}
	if _, _, err := r.s.Claim(alice, id, 2, sha); !errors.Is(err, ErrNotFound) {
		t.Errorf("a claim for another app: %v", err)
	}
	if _, _, err := r.s.Claim(alice, id, 1, "00"); !errors.Is(err, ErrNotDone) {
		t.Errorf("another checksum: %v", err)
	}
	size, done, err := r.s.Claim(alice, id, 1, sha)
	// The size is that of the plain tar as written, which the build holds the file to.
	name, _ := r.s.Path(id)
	if st, serr := os.Stat(name); err != nil || serr != nil || size != st.Size() {
		t.Fatalf("%d %v %v", size, err, serr)
	}
	if _, _, err := r.s.Claim(alice, id, 1, sha); err == nil {
		t.Error("claimed twice at once")
	}
	done(false) // the build was not queued: it can be tried again
	_, done, err = r.s.Claim(alice, id, 1, sha)
	if err != nil {
		t.Fatal(err)
	}
	done(true)
	if _, _, err := r.s.Claim(alice, id, 1, sha); !errors.Is(err, ErrNotFound) {
		t.Errorf("used: %v", err)
	}
}

func TestAFailedUploadLeavesNothing(t *testing.T) {
	r := newStore(t)
	for name, body := range map[string]func(in []byte) io.Reader{
		"refused":  func([]byte) io.Reader { return bytes.NewReader(pack(t, reg("/etc/x", "1"))) },
		"cut off":  func(in []byte) io.Reader { return io.MultiReader(bytes.NewReader(in[:20]), failing{}) },
		"too long": func(in []byte) io.Reader { return bytes.NewReader(append(in, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)) },
	} {
		in := pack(t, reg("Dockerfile", "FROM x"))
		if name == "refused" {
			in = pack(t, reg("/etc/x", "1"))
		}
		id := r.begin(t, alice, 1, in)
		if _, err := r.s.Receive(context.Background(), alice, id, body(in)); err == nil {
			t.Fatalf("%s: taken", name)
		}
		if f := r.files(t); len(f) != 0 {
			t.Fatalf("%s left %v", name, f)
		}
		if err := r.s.Check(alice, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: the id lives on: %v", name, err)
		}
	}
}

type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestTwoAtOnceOneForEachApp(t *testing.T) {
	r := newStore(t)
	in := pack(t, reg("a", "1"))
	begin := func(o Owner, service int64) (string, error) {
		id, _, err := r.s.Begin(context.Background(), o, service, int64(len(in)), 1)
		return id, err
	}
	first := r.begin(t, alice, 1, in)
	if _, err := begin(bob, 1); !errors.Is(err, ErrBusy) {
		t.Errorf("a second for one app: %v", err)
	}
	r.begin(t, bob, 2, in)
	if _, err := begin(alice, 3); !errors.Is(err, ErrBusy) {
		t.Errorf("a third: %v", err)
	}
	// The same credential's unused id for the app gives way.
	second, err := begin(alice, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.Check(alice, first); !errors.Is(err, ErrNotFound) {
		t.Errorf("the replaced id: %v", err)
	}
	// Ten minutes later both are gone.
	r.now = r.now.Add(TTL)
	if err := r.s.Check(alice, second); !errors.Is(err, ErrNotFound) {
		t.Errorf("after ten minutes: %v", err)
	}
	if _, err := begin(alice, 3); err != nil {
		t.Errorf("after ten minutes: %v", err)
	}
}

func TestSpace(t *testing.T) {
	r := newStore(t)
	const unpacked = 100 << 20
	r.free = policy.MinFreeBytes + 2*unpacked - 1
	if _, _, err := r.s.Begin(context.Background(), alice, 1, 10, unpacked); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("%v", err)
	}
	r.free++
	if _, _, err := r.s.Begin(context.Background(), alice, 1, 10, unpacked); err != nil {
		t.Fatalf("exactly enough: %v", err)
	}
	// The other upload's room is counted.
	if _, _, err := r.s.Begin(context.Background(), bob, 2, 10, 1); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("beside the first: %v", err)
	}
}

func TestSpaceIsLookedAtWhileItArrives(t *testing.T) {
	r := newStore(t)
	in := pack(t, reg("big", strings.Repeat("\x00", CheckEvery+1)))
	id, _, err := r.s.Begin(context.Background(), alice, 1, int64(len(in)), CheckEvery+1)
	if err != nil {
		t.Fatal(err)
	}
	r.free = policy.MinFreeBytes - 1 // the disk filled up meanwhile
	if _, err := r.s.Receive(context.Background(), alice, id, bytes.NewReader(in)); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("%v", err)
	}
	if f := r.files(t); len(f) != 0 {
		t.Fatalf("left %v", f)
	}
}

func TestSweep(t *testing.T) {
	r := newStore(t)
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// What a killed process left, and what a build still needs.
	stale, needed := strings.Repeat("a", 32), strings.Repeat("b", 32)
	for _, n := range []string{stale + ".tar", needed + ".tar"} {
		if err := os.WriteFile(filepath.Join(r.dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.used[needed] = true
	in := pack(t, reg("a", "1"))
	slow := r.begin(t, alice, 1, in) // Begin sweeps
	if f := r.files(t); len(f) != 1 || f[0] != needed+".tar" {
		t.Fatalf("after begin: %v", f)
	}

	// A sweep during a slow upload, long after its ten minutes, leaves it alone.
	pr, pw := io.Pipe()
	res := make(chan error)
	go func() {
		_, err := r.s.Receive(context.Background(), alice, slow, pr)
		res <- err
	}()
	if _, err := pw.Write(in[:10]); err != nil { // Receive is reading: it is arriving
		t.Fatal(err)
	}
	r.now = r.now.Add(time.Hour)
	if err := r.s.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f := r.files(t); len(f) != 2 {
		t.Fatalf("during the upload: %v", f)
	}
	_, _ = pw.Write(in[10:])
	_ = pw.Close()
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	// It has ten minutes from its arrival.
	if err := r.s.Sweep(context.Background()); err != nil || len(r.files(t)) != 2 {
		t.Fatalf("just arrived: %v %v", err, r.files(t))
	}
	r.now = r.now.Add(TTL)
	if err := r.s.Sweep(context.Background()); err != nil || len(r.files(t)) != 1 {
		t.Fatalf("never built: %v %v", err, r.files(t))
	}
}

func TestSweepKeepsEverythingWhenTheBuildsCannotBeRead(t *testing.T) {
	r := newStore(t)
	_ = os.MkdirAll(r.dir, 0o700)
	_ = os.WriteFile(filepath.Join(r.dir, strings.Repeat("a", 32)+".tar"), nil, 0o600)
	r.s.cfg.InUse = func(context.Context) (map[string]bool, error) { return nil, errors.New("database is closed") }
	if err := r.s.Sweep(context.Background()); err == nil || len(r.files(t)) != 1 {
		t.Fatalf("%v %v", err, r.files(t))
	}
}

// What "serverdock up" writes is what the server takes.
func TestTheWritersArchiveIsTaken(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{"Dockerfile": "FROM x", "src/app/main.go": "package main", "ü.txt": "u", strings.Repeat("n", 200): "long"} {
		p := filepath.Join(root, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("src/app", filepath.Join(root, "app")); err != nil {
		t.Fatal(err)
	}
	var in bytes.Buffer
	rep, err := uparchive.Write(context.Background(), &in, root, uparchive.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := take(in.Bytes(), limits{packed: rep.Packed, unpacked: rep.Unpacked, entries: rep.Entries}); err != nil {
		t.Fatal(err)
	}
}

// A target is judged part by part, and both its parts and a name's are bounded: without
// that a small archive costs minutes.
func TestDeepNamesAndTargetsAreRefused(t *testing.T) {
	ok, deep := strings.Repeat("a/", maxDepth-1)+"a", strings.Repeat("a/", maxDepth)+"a"
	for name, h := range map[string]*tar.Header{
		"a name":   {Typeflag: tar.TypeDir, Name: deep},
		"a target": {Typeflag: tar.TypeSymlink, Name: "l", Linkname: deep},
	} {
		c := &checker{paths: map[string]kind{}, links: map[string]string{}}
		var r *Refused
		if _, _, err := c.entry(h, 50000); !errors.As(err, &r) || !strings.Contains(r.Msg, "parts") {
			t.Errorf("%s: %v", name, err)
		}
	}
	c := &checker{paths: map[string]kind{}, links: map[string]string{}}
	if _, _, err := c.entry(&tar.Header{Typeflag: tar.TypeSymlink, Name: "l", Linkname: ok}, 50000); err != nil {
		t.Fatal(err)
	}
	// The check of the links ends with the upload's context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.judgeLinks(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
}

func TestOneAppTokensNeverHoldEverySlot(t *testing.T) {
	s := New(Config{Dir: t.TempDir(), Free: func(string) (uint64, error) { return 1 << 40, nil },
		InUse: func(context.Context) (map[string]bool, error) { return nil, nil }})
	ctx := context.Background()
	if _, _, err := s.Begin(ctx, Owner{Kind: "token", ID: "1", OneApp: true}, 1, 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Begin(ctx, Owner{Kind: "token", ID: "2", OneApp: true}, 2, 1, 1); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second one-app token: %v", err)
	}
	if _, _, err := s.Begin(ctx, Owner{Kind: "token", ID: "3"}, 3, 1, 1); err != nil {
		t.Fatalf("an administrator's token: %v", err)
	}
}

func TestFreeSpaceIsTheSmallerOfTwoDisks(t *testing.T) {
	disks := map[string]uint64{"data": 100, "docker": 7}
	free := func(dir string) (uint64, error) {
		n, ok := disks[dir]
		if !ok {
			return 0, errors.New("no such disk")
		}
		return n, nil
	}
	for root, want := range map[string]uint64{"docker": 7, "gone": 100, "": 100} {
		got, err := LowestFree(free, func(context.Context) (string, error) { return root, nil })("data")
		if err != nil || got != want {
			t.Errorf("%q: %d %v", root, got, err)
		}
	}
}

func TestAnUploadIsOnTheDiskBeforeItIsAccepted(t *testing.T) {
	r := newStore(t)
	synced := 0
	var syncErr error
	r.s.cfg.Sync = func(*os.File) error { synced++; return syncErr }
	in := pack(t, reg("a", "one"), reg("b", "two"))
	for _, c := range []struct{ sync, want error }{{errors.New("broken"), ErrDir}, {syscall.ENOSPC, ErrNoSpace}} {
		syncErr = c.sync
		id := r.begin(t, alice, 1, in)
		if _, err := r.s.Receive(context.Background(), alice, id, bytes.NewReader(in)); !errors.Is(err, c.want) || len(r.files(t)) != 0 {
			t.Fatalf("a sync that fails with %v: %v, %v", c.sync, err, r.files(t))
		}
	}
	syncErr = nil
	id := r.begin(t, alice, 1, in)
	sum, err := r.s.Receive(context.Background(), alice, id, bytes.NewReader(in))
	if err != nil || synced != 3 {
		t.Fatal(err, synced)
	}
	size, done, err := r.s.Claim(alice, id, 1, sum)
	if err != nil {
		t.Fatal(err)
	}
	done(true)
	if _, err := r.s.Source(context.Background(), 1, id, sum, size); err != nil {
		t.Fatal(err)
	}
	// A file that lost its end, as after a power cut, is not built from.
	name, _ := r.s.Path(id)
	if err := os.Truncate(name, size-1024); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Source(context.Background(), 1, id, sum, size); !errors.Is(err, ErrNotFound) {
		t.Errorf("a shorter file: %v", err)
	}
}

type panics struct{}

func (panics) Read([]byte) (int, error) { panic("the connection's reader") }

func TestAPanicWhileAnUploadArrivesLeavesNothingTaken(t *testing.T) {
	r := newStore(t)
	in := pack(t, reg("a", "one"))
	id := r.begin(t, alice, 1, in)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("no panic")
			}
		}()
		_, _ = r.s.Receive(context.Background(), alice, id, panics{})
	}()
	if files := r.files(t); len(files) != 0 {
		t.Errorf("left: %v", files)
	}
	if _, _, err := r.s.Begin(context.Background(), bob, 1, int64(len(in)), 100); err != nil {
		t.Errorf("the app's slot is still taken: %v", err)
	}
}

type full struct{}

func (full) Write([]byte) (int, error) { return 0, &os.PathError{Op: "write", Err: syscall.ENOSPC} }

func TestAFullDiskWhileWritingIsNoSpace(t *testing.T) {
	_, err := (&spaced{w: full{}}).Write([]byte("x"))
	if !errors.Is(err, ErrNoSpace) || !errors.Is(outErr(err), ErrNoSpace) {
		t.Errorf("%v", err)
	}
}
