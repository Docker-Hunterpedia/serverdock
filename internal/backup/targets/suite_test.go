package targets

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets/sftptest"
)

func plainDial(bool) stream.DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
}

func allowDir(string) error { return nil }

// subject is one target and what a test can see behind it.
type subject struct {
	t stream.Target
	// files lists what is stored, by key, unfinished uploads included.
	files func() []string
	// unmount takes the storage away: nothing can be told about a copy then.
	unmount func()
}

func walk(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() != markerName {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func localSubject(t testing.TB) (subject, *Local, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "disk")
	marker, err := Mark(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLocal(dir, marker, allowDir)
	return subject{t: l, files: func() []string { return walk(dir) }, unmount: func() {
		// What an unmounted disk looks like: the folder is there and empty.
		if err := os.Rename(dir, dir+".away"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}}, l, dir
}

func sftpServer(t testing.TB, mod func(*sftptest.Server)) (*sftptest.Server, agentops.SFTPTarget) {
	t.Helper()
	private, line, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, _, opts, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil || strings.Join(opts, ",") != `restrict,command="internal-sftp"` {
		t.Fatalf("%q: %v %v", line, opts, err)
	}
	s := &sftptest.Server{Dir: t.TempDir(), Authorized: pub}
	if mod != nil {
		mod(s)
	}
	if _, err := sftptest.Start(s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, agentops.SFTPTarget{Host: s.Host, Port: s.Port, User: "backup", HostKey: s.HostKey, PrivateKey: agentops.Hide(private)}
}

func newSFTP(t testing.TB, cfg agentops.SFTPTarget) *SFTP {
	t.Helper()
	if cfg.Marker == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cfg.Marker, _ = MarkSFTP(ctx, cfg, plainDial(false)) // a refused sign-in is the test's to see
	}
	s, err := NewSFTP(cfg, plainDial(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func subjects() map[string]func(t *testing.T) subject {
	return map[string]func(t *testing.T) subject{
		"local": func(t *testing.T) subject { s, _, _ := localSubject(t); return s },
		"sftp": func(t *testing.T) subject {
			srv, cfg := sftpServer(t, nil)
			if err := os.Mkdir(filepath.Join(srv.Dir, "backups"), 0o700); err != nil {
				t.Fatal(err)
			}
			cfg.Folder = "backups"
			dir := filepath.Join(srv.Dir, "backups")
			return subject{t: newSFTP(t, cfg), files: func() []string { return walk(dir) }, unmount: func() {
				if err := os.Rename(dir, dir+".away"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}}
		},
		"s3": func(t *testing.T) subject {
			fake := s3test.New()
			srv := httptest.NewServer(fake)
			t.Cleanup(srv.Close)
			s, err := stream.NewS3(stream.S3Config{Endpoint: srv.URL, Region: "r", Bucket: "b", AccessKey: "a", SecretKey: "s", PathStyle: true, AllowHTTP: true}, plainDial(false))
			if err != nil {
				t.Fatal(err)
			}
			return subject{t: s, files: fake.Keys, unmount: srv.Close}
		},
	}
}

const key = "serverdock/shop-db/20261224T000000Z-manual-0011.sdbk"

func put(t *testing.T, target stream.Target, k string, data []byte) {
	t.Helper()
	up, err := target.NewUpload(context.Background(), k)
	if err != nil {
		t.Fatal(err)
	}
	for len(data) > 0 {
		n := min(100_000, len(data))
		if _, err := up.Write(data[:n]); err != nil {
			t.Fatal(err)
		}
		data = data[n:]
	}
	if err := up.Close(); err != nil {
		t.Fatal(err)
	}
}

// Every kind of target behaves the same.
func TestTargets(t *testing.T) {
	ctx := context.Background()
	for name, make_ := range subjects() {
		t.Run(name, func(t *testing.T) {
			s := make_(t)
			data := make([]byte, 3<<20+17)
			_, _ = rand.Read(data)
			if found, err := s.t.HeadObject(ctx, key); found || err != nil {
				t.Fatalf("missing: %v %v", found, err)
			}
			if _, _, err := s.t.GetObject(ctx, key); err == nil {
				t.Fatal("a missing copy was opened")
			}
			put(t, s.t, key, data)
			if found, err := s.t.HeadObject(ctx, key); !found || err != nil {
				t.Fatalf("there: %v %v", found, err)
			}
			r, size, err := s.t.GetObject(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(r)
			_ = r.Close()
			if err != nil || !bytes.Equal(got, data) || size != -1 && size != int64(len(data)) {
				t.Fatalf("read: %d of %d bytes, size %d, %v", len(got), len(data), size, err)
			}
			// An aborted upload leaves nothing.
			other := strings.Replace(key, "0011", "0022", 1)
			up, err := s.t.NewUpload(ctx, other)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = up.Write(data)
			up.Abort()
			if found, err := s.t.HeadObject(ctx, other); found || err != nil {
				t.Fatalf("aborted: %v %v", found, err)
			}
			if f := s.files(); len(f) != 1 || f[0] != key {
				t.Fatalf("stored: %q", f)
			}
			for range 2 { // a missing one is not an error
				if err := s.t.DeleteObject(ctx, key); err != nil {
					t.Fatal(err)
				}
			}
			if found, err := s.t.HeadObject(ctx, key); found || err != nil {
				t.Fatalf("deleted: %v %v", found, err)
			}
			if n, err := s.t.AbortIncomplete(ctx, key); n != 0 || err != nil {
				t.Fatalf("nothing left: %d %v", n, err)
			}
			put(t, s.t, key, data[:10])
			s.unmount()
			if found, err := s.t.HeadObject(ctx, key); err == nil {
				t.Fatalf("a storage that is away said found=%v", found)
			}
			if _, _, err := s.t.GetObject(ctx, key); err == nil {
				t.Fatal("a storage that is away was read")
			}
		})
	}
}

// Leftovers of an upload that was cut off are found by the key, and nothing but ServerDock's
// own names is touched.
func TestLeftoversAndForeignNames(t *testing.T) {
	ctx := context.Background()
	for name, make_ := range subjects() {
		if name == "s3" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			s := make_(t)
			up, err := s.t.NewUpload(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = up.Write(make([]byte, 1<<20))
			if f := s.files(); len(f) != 1 || f[0] != key+".partial" {
				t.Fatalf("an unfinished upload: %q", f)
			}
			if n, err := s.t.AbortIncomplete(ctx, key); n != 1 || err != nil || len(s.files()) != 0 {
				t.Fatalf("%d %v %q", n, err, s.files())
			}
			for _, bad := range []string{"", "/etc/passwd", "../x", "serverdock/../../x", "other/file.sdbk", "serverdock//x", "serverdock-test-a/b", "serverdock/x\n"} {
				if err := s.t.DeleteObject(ctx, bad); err == nil {
					t.Errorf("delete %q", bad)
				}
				if _, err := s.t.NewUpload(ctx, bad); err == nil {
					t.Errorf("upload %q", bad)
				}
				if _, _, err := s.t.GetObject(ctx, bad); err == nil {
					t.Errorf("get %q", bad)
				}
			}
		})
	}
}

func TestLocalRefusesLinksAndAMissingDisk(t *testing.T) {
	ctx := context.Background()
	s, l, dir := localSubject(t)
	outside := filepath.Join(t.TempDir(), "secret.sdbk")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A link where a copy should be, one leading out and one staying inside.
	if err := os.MkdirAll(filepath.Join(dir, "serverdock/shop-db"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{outside, "../../" + markerName} {
		p := filepath.Join(dir, key)
		_ = os.Remove(p)
		if err := os.Symlink(to, p); err != nil {
			t.Fatal(err)
		}
		if _, _, err := l.GetObject(ctx, key); err == nil {
			t.Errorf("%s: read through a link", to)
		}
		if err := l.DeleteObject(ctx, key); err == nil {
			t.Errorf("%s: a link was deleted as a copy", to)
		}
		if _, err := l.HeadObject(ctx, key); err == nil {
			t.Errorf("%s: a link counted", to)
		}
	}
	// A folder on the way that is a link.
	if err := os.RemoveAll(filepath.Join(dir, "serverdock")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "elsewhere"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(dir, "serverdock")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.NewUpload(ctx, key); err == nil {
		t.Error("wrote through a link")
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" || walk(filepath.Join(dir, "elsewhere")) != nil {
		t.Error("something was written or deleted through a link")
	}
	if err := os.Remove(filepath.Join(dir, "serverdock")); err != nil {
		t.Fatal(err)
	}
	// Without the marker nothing is read, written, deleted or counted as gone.
	put(t, l, key, []byte("x"))
	s.unmount()
	check := func(what string, err error) {
		if !errors.Is(err, ErrNoMarker) || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err := l.HeadObject(ctx, key)
	check("head", err)
	_, _, err = l.GetObject(ctx, key)
	check("get", err)
	_, err = l.NewUpload(ctx, key)
	check("upload", err)
	check("delete", l.DeleteObject(ctx, key))
	_, err = l.AbortIncomplete(ctx, key)
	check("abort", err)
	if walk(dir) != nil {
		t.Errorf("written to the empty folder: %q", walk(dir))
	}
	// Another target's marker is as good as none.
	if _, err := Mark(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	_, err = l.HeadObject(ctx, key)
	check("another marker", err)
	// The folder gone altogether: still no "gone".
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if found, err := l.HeadObject(ctx, key); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no folder: %v %v", found, err)
	}
	// The check of the folder's place comes before all.
	l.check = func(string) error { return errors.New("not below a backup root") }
	if _, err := l.NewUpload(ctx, key); err == nil || !strings.Contains(err.Error(), "backup root") {
		t.Error(err)
	}
}

func TestLocalFullDisk(t *testing.T) {
	_, l, dir := localSubject(t)
	l.free = func(*os.File) (uint64, error) { return 0, nil }
	if _, err := l.NewUpload(context.Background(), key); err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatal(err)
	}
	room := uint64(1 << 40)
	l.free = func(*os.File) (uint64, error) { return room, nil }
	up, err := l.NewUpload(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	room = 0
	chunk := make([]byte, 8<<20)
	for range spaceEvery / len(chunk) {
		if _, err = up.Write(chunk); err != nil {
			break
		}
	}
	if err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatal(err)
	}
	if err := up.Close(); err == nil {
		t.Fatal("closed a copy that was not written")
	}
	up.Abort()
	if walk(dir) != nil {
		t.Errorf("left: %q", walk(dir))
	}
}
