package targets

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets/sftptest"
)

func TestSFTPEmptyMarkerIsWritten(t *testing.T) {
	srv, cfg := sftpServer(t, nil)
	p := filepath.Join(srv.Dir, markerName)
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := MarkSFTP(context.Background(), cfg, plainDial(false))
	got, rerr := os.ReadFile(p)
	if err != nil || rerr != nil || strings.TrimSpace(string(got)) != m || !markerRe().MatchString(m) {
		t.Fatalf("%q %q %v %v", m, got, err, rerr)
	}
}

// What ServerDock did not write is refused and left, and a link is not followed.
func TestSFTPForeignMarkerIsRefused(t *testing.T) {
	srv, cfg := sftpServer(t, nil)
	p := filepath.Join(srv.Dir, markerName)
	refused := func(name string) {
		t.Helper()
		if _, err := MarkSFTP(context.Background(), cfg, plainDial(false)); err == nil || !strings.Contains(err.Error(), "did not write") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := os.WriteFile(p, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("a file")
	if got, _ := os.ReadFile(p); string(got) != "theirs" {
		t.Errorf("changed: %q", got)
	}
	other := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, p); err != nil {
		t.Fatal(err)
	}
	refused("a link")
	if got, _ := os.ReadFile(other); len(got) != 0 {
		t.Errorf("written through the link: %q", got)
	}
}

// badWrites makes every write fail, as a full disk does.
type badWrites struct {
	io.ReadWriteCloser
	rest []byte
}

func (b *badWrites) Read(p []byte) (int, error) {
	if len(b.rest) == 0 {
		var n [4]byte
		if _, err := io.ReadFull(b.ReadWriteCloser, n[:]); err != nil {
			return 0, err
		}
		body := make([]byte, min(binary.BigEndian.Uint32(n[:]), 1<<20))
		if _, err := io.ReadFull(b.ReadWriteCloser, body); err != nil {
			return 0, err
		}
		if len(body) > 9 && body[0] == 6 { // write: a handle the server does not know
			body[9] ^= 0xff
		}
		b.rest = append(n[:], body...)
	}
	n := copy(p, b.rest)
	b.rest = b.rest[n:]
	return n, nil
}

func TestSFTPMarkerThatCannotBeWrittenIsRemoved(t *testing.T) {
	var dir string
	srv, cfg := sftpServer(t, func(s *sftptest.Server) {
		dir = s.Dir
		s.Handle = func(ch io.ReadWriteCloser) {
			if sv, err := sftp.NewServer(&badWrites{ReadWriteCloser: ch}, sftp.WithServerWorkingDirectory(dir)); err == nil {
				_ = sv.Serve()
			}
		}
	})
	if _, err := MarkSFTP(context.Background(), cfg, plainDial(false)); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Lstat(filepath.Join(srv.Dir, markerName)); !os.IsNotExist(err) {
		t.Fatalf("the file is left: %v", err)
	}
}

// Two that set a folder up at once agree: neither takes the other's half-made file.
func TestSFTPMarkerSetUpByTwoAtOnce(t *testing.T) {
	srv, cfg := sftpServer(t, func(s *sftptest.Server) { s.Delay = map[byte]time.Duration{6: 300 * time.Millisecond} })
	got := make(chan string, 2)
	for range 2 {
		go func() {
			m, err := MarkSFTP(context.Background(), cfg, plainDial(false))
			if err != nil {
				m = err.Error()
			}
			got <- m
		}()
	}
	a, b := <-got, <-got
	file, _ := os.ReadFile(filepath.Join(srv.Dir, markerName))
	if a != b || a != strings.TrimSpace(string(file)) {
		t.Fatalf("%q %q, in the folder %q", a, b, file)
	}
}
