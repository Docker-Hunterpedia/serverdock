package targets

// The cases of the track A reviews.

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets/sftptest"
)

func passwordServer(t *testing.T, srv *sftptest.Server) (*sftptest.Server, agentops.SFTPTarget) {
	t.Helper()
	srv.Dir, srv.Password = t.TempDir(), "review-password"
	if _, err := sftptest.Start(srv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return srv, agentops.SFTPTarget{Host: srv.Host, Port: srv.Port, User: "backup", HostKey: srv.HostKey, Password: agentops.Hide(srv.Password)}
}

// A remote disk that is not mounted: nothing is made there, and no copy counts as gone.
func TestSFTPDiskNotMounted(t *testing.T) {
	ctx := context.Background()
	srv, cfg := passwordServer(t, &sftptest.Server{})
	s := newSFTP(t, cfg)
	put(t, s, key, []byte("copy"))
	// The disk goes; the empty folder underneath stays.
	away := srv.Dir + ".away"
	if err := os.Rename(srv.Dir, away); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(away) })
	if err := os.Mkdir(srv.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	found, err := s.HeadObject(ctx, key)
	if found || !errors.Is(err, ErrNoMarker) || errors.Is(err, fs.ErrNotExist) {
		t.Error("head:", found, err)
	}
	if _, err := s.NewUpload(ctx, strings.Replace(key, "0011", "0022", 1)); !errors.Is(err, ErrNoMarker) {
		t.Error("upload:", err)
	}
	if err := s.DeleteObject(ctx, key); !errors.Is(err, ErrNoMarker) {
		t.Error("delete:", err)
	}
	if left, _ := os.ReadDir(srv.Dir); len(left) != 0 {
		t.Error("made on the disk underneath:", left)
	}
}

// Saving a large copy takes minutes: it has its own bound, and ends with the job.
func TestSFTPSlowFinish(t *testing.T) {
	_, cfg := passwordServer(t, &sftptest.Server{})
	var err error
	if cfg.Marker, err = MarkSFTP(context.Background(), cfg, plainDial(false)); err != nil {
		t.Fatal(err)
	}
	srv, slow := passwordServer(t, &sftptest.Server{Delay: map[byte]time.Duration{200: 1500 * time.Millisecond}}) // fsync and posix-rename
	if err := os.WriteFile(filepath.Join(srv.Dir, markerName), []byte(cfg.Marker), 0o600); err != nil {
		t.Fatal(err)
	}
	slow.Marker = cfg.Marker
	for _, c := range []struct {
		finish, job time.Duration
		ok          bool
	}{{20 * time.Second, time.Minute, true}, {500 * time.Millisecond, time.Minute, false}, {20 * time.Second, time.Second, false}} {
		s, err := NewSFTP(slow, plainDial(false))
		if err != nil {
			t.Fatal(err)
		}
		// A request may take 1.2 s here: less than the delayed one.
		s.stall, s.finish = 1200*time.Millisecond, c.finish
		ctx, cancel := context.WithTimeout(context.Background(), c.job)
		k := strings.Replace(key, "0011", c.finish.String()+c.job.String(), 1)
		up, err := s.NewUpload(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = up.Write([]byte("x"))
		start := time.Now()
		if err := up.Close(); (err == nil) != c.ok {
			t.Errorf("finish %v, job %v: %v", c.finish, c.job, err)
		}
		if time.Since(start) > 10*time.Second {
			t.Error("not given up")
		}
		cancel()
		s.Close()
	}
}

// A server that only asks by keyboard-interactive accepts every new connection.
func TestSFTPInteractiveReconnect(t *testing.T) {
	_, cfg := passwordServer(t, &sftptest.Server{Interactive: true})
	s := newSFTP(t, cfg)
	for i := range 3 {
		if _, err := s.HeadObject(context.Background(), key); err != nil {
			t.Fatal(i, err)
		}
		s.kill()
	}
}

// Only modern methods are spoken, and a server with old ones is told what is missing.
func TestSFTPOldMethodsRefused(t *testing.T) {
	for name, old := range map[string]func(*ssh.ServerConfig){
		"key exchange": func(c *ssh.ServerConfig) { c.KeyExchanges = []string{ssh.InsecureKeyExchangeDH14SHA1} },
		"MAC": func(c *ssh.ServerConfig) {
			c.MACs, c.Ciphers = []string{ssh.InsecureHMACSHA196}, []string{ssh.CipherAES128CTR}
		},
		"cipher": func(c *ssh.ServerConfig) { c.Ciphers = []string{ssh.InsecureCipherAES128CBC} },
	} {
		_, cfg := passwordServer(t, &sftptest.Server{Config: old})
		_, err := MarkSFTP(context.Background(), cfg, plainDial(false))
		if err == nil || !strings.Contains(err.Error(), "outdated methods") || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A read of a hung disk cannot be interrupted: it is given up, and only so many may hang.
func TestLocalHungRead(t *testing.T) {
	_, l, _ := localSubject(t)
	put(t, l, key, []byte("copy"))
	release := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		for i := 0; stuck.Load() != 0 && i < 200; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		if n := stuck.Load(); n != 0 {
			t.Error("still counted:", n)
		}
	})
	l.read = func(*os.File, []byte) (int, error) { <-release; return 0, io.EOF }
	l.stall = time.Minute
	open := func(ctx context.Context) io.ReadCloser {
		r, _, err := l.GetObject(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	r := open(ctx)
	if _, err := r.Read(make([]byte, 8)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("cancel:", err)
	}
	_ = r.Close()
	l.stall = 100 * time.Millisecond
	for range maxStuck - 1 {
		r = open(context.Background())
		if _, err := r.Read(make([]byte, 8)); !errors.Is(err, errHung) {
			t.Fatal("bound:", err)
		}
		_ = r.Close()
	}
	if _, _, err := l.GetObject(context.Background(), key); !errors.Is(err, errHung) {
		t.Fatal("more may hang:", err)
	}
}
