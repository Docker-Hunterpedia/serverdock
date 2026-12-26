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
	"sync/atomic"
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

// hang makes the next call of one kind block until release, which waits until what was
// left behind has returned.
func hang(t *testing.T, kind string) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	var once atomic.Bool
	DiskCall = func(k string) {
		if k == kind && once.CompareAndSwap(false, true) {
			<-gate
		}
	}
	return func() {
		t.Helper()
		close(gate)
		for range 500 {
			stuckMu.Lock()
			n := jobHangs.total + lookHangs.total
			stuckMu.Unlock()
			if n == 0 {
				DiskCall = func(string) {}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal(kind, ": still counted as stuck")
	}
}

// A hung disk cannot be interrupted: every kind of call is given up at its bound, nothing
// more is started there meanwhile, and what comes back late leaves no copy.
func TestLocalHungDisk(t *testing.T) {
	old := lookLimit
	t.Cleanup(func() { lookLimit = old })
	ctx := context.Background()
	const short = 100 * time.Millisecond
	other := strings.Replace(key, "0011", "0022", 1)
	upload := func(l *Local) error {
		up, err := l.NewUpload(ctx, other)
		if err != nil {
			return err
		}
		if _, err = up.Write([]byte("new")); err == nil {
			err = up.Close()
		}
		if err != nil {
			up.Abort()
		}
		return err
	}
	read := func(l *Local) error {
		r, _, err := l.GetObject(ctx, key)
		if err != nil {
			return err
		}
		_, err = io.ReadAll(r)
		return errors.Join(err, r.Close())
	}
	for kind, call := range map[string]func(l *Local, dir string) error{
		"stat":    func(l *Local, _ string) error { _, err := l.HeadObject(ctx, key); return err },
		"open":    func(l *Local, _ string) error { return read(l) },
		"read":    func(l *Local, _ string) error { return read(l) },
		"remove":  func(l *Local, _ string) error { return l.DeleteObject(ctx, key) },
		"create":  func(l *Local, _ string) error { return upload(l) },
		"write":   func(l *Local, _ string) error { return upload(l) },
		"sync":    func(l *Local, _ string) error { return upload(l) },
		"rename":  func(l *Local, _ string) error { return upload(l) },
		"dirsync": func(l *Local, _ string) error { return upload(l) },
		"statfs":  func(_ *Local, dir string) error { _, err := FreeBytes(ctx, dir); return err },
		"mark":    func(_ *Local, dir string) error { _, err := Mark(ctx, dir); return err },
		"look":    func(_ *Local, dir string) error { _, err := Look(ctx, dir, dir, allowDir); return err },
		"mkdir":   func(_ *Local, dir string) error { return Dirs{Data: dir}.Prepare(ctx, dir) },
		"abort": func(l *Local, _ string) error {
			up, err := l.NewUpload(ctx, other)
			if err != nil {
				return err
			}
			up.Abort()
			_, err = l.HeadObject(ctx, key) // the folder is reported as not answering
			return err
		},
	} {
		t.Run(kind, func(t *testing.T) {
			// The short bounds hold for the hung call alone: a busy disk may take longer over the rest.
			lookLimit = old
			_, l, dir := localSubject(t)
			put(t, l, key, []byte("copy"))
			looks := kind == "look" || kind == "mark" || kind == "mkdir"
			lookLimit = short
			if !looks {
				l.stall, l.finish = short, short
			}
			release := hang(t, kind)
			start := time.Now()
			if err := call(l, dir); !errors.Is(err, errHung) {
				t.Error("given up:", err)
			}
			// A hung look refuses the next look at once and no job; a hung call of a job
			// refuses both.
			if _, err := Look(ctx, dir, dir, allowDir); !errors.Is(err, errHung) {
				t.Error("a look while one hangs:", err)
			}
			if _, err := l.HeadObject(ctx, key); errors.Is(err, errHung) == looks {
				t.Error("a job while one hangs:", err)
			}
			if time.Since(start) > 3*time.Second {
				t.Error("waited", time.Since(start))
			}
			release()
			if _, err := os.Stat(filepath.Join(dir, other)); !errors.Is(err, fs.ErrNotExist) {
				t.Error("a copy that was reported as failed is there")
			}
		})
	}
}

// What a late write cleans up is its own: a file of a newer attempt stays.
func TestLocalLateWriteLeavesANewerFile(t *testing.T) {
	_, l, dir := localSubject(t)
	up, err := l.NewUpload(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	l.stall = 100 * time.Millisecond // for the hung write alone
	release := hang(t, "write")
	if _, err := up.Write([]byte("old")); !errors.Is(err, errHung) {
		t.Fatal(err)
	}
	partial := filepath.Join(dir, key+".partial")
	if err := os.WriteFile(partial+".new", []byte("newer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(partial+".new", partial); err != nil {
		t.Fatal(err)
	}
	up.Abort()
	release()
	if b, err := os.ReadFile(partial); err != nil || string(b) != "newer" {
		t.Fatal(string(b), err)
	}
}

// A slow look, and one whose page was closed, leave a running upload alone.
func TestLooksDoNotFailAnUpload(t *testing.T) {
	old := lookLimit
	t.Cleanup(func() { lookLimit = old })
	for name, c := range map[string]struct {
		limit  time.Duration
		cancel bool
		want   error
	}{"slow": {50 * time.Millisecond, false, errHung}, "cancelled": {time.Minute, true, context.Canceled}} {
		t.Run(name, func(t *testing.T) {
			lookLimit = old
			_, l, dir := localSubject(t)
			up, err := l.NewUpload(context.Background(), key)
			if err != nil {
				t.Fatal(err)
			}
			lookLimit = c.limit // for the look alone
			release := hang(t, "look")
			defer release()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.cancel {
				time.AfterFunc(50*time.Millisecond, cancel)
			}
			if _, err := Look(ctx, dir, dir, allowDir); !errors.Is(err, c.want) {
				t.Fatal(err)
			}
			if _, err := up.Write([]byte("copy")); err != nil {
				t.Fatal("write:", err)
			}
			if err := up.Close(); err != nil {
				t.Fatal("close:", err)
			}
			if _, err := l.HeadObject(context.Background(), key); err != nil {
				t.Fatal("head:", err)
			}
		})
	}
}
