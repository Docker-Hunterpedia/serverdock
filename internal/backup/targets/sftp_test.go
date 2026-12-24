package targets

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets/sftptest"
)

const password = "sftp-password-canary-93"

func head(t *testing.T, s *SFTP) error {
	t.Helper()
	_, err := s.HeadObject(context.Background(), key)
	return err
}

func TestSFTPSignInAndTheHostKey(t *testing.T) {
	srv, cfg := sftpServer(t, func(s *sftptest.Server) { s.Password = password })
	if err := os.MkdirAll(filepath.Join(srv.Dir, "serverdock"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The key, the password, and wrong ones: no secret in any error or print.
	pw := cfg
	pw.PrivateKey, pw.Password = agentops.Hidden[string]{}, agentops.Hide(password)
	for name, c := range map[string]agentops.SFTPTarget{"key": cfg, "password": pw} {
		if err := head(t, newSFTP(t, c)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	wrong := pw
	wrong.Password = agentops.Hide("not-" + password)
	err := head(t, newSFTP(t, wrong))
	if err == nil || !strings.Contains(err.Error(), "did not accept") || strings.Contains(err.Error(), "canary") {
		t.Error(err)
	}
	// Another key than the pinned one stops everything, before anything is sent.
	other, _ := sftpServer(t, nil)
	changed := cfg
	changed.HostKey = other.HostKey
	before := srv.Sessions
	s := newSFTP(t, changed)
	if err := head(t, s); !errors.Is(err, ErrHostKey) {
		t.Error(err)
	}
	if _, err := s.NewUpload(context.Background(), key); !errors.Is(err, ErrHostKey) || srv.Sessions != before {
		t.Error(err, srv.Sessions-before)
	}
	for _, bad := range []string{"", "ssh-ed25519", "ssh-dss AAAA", "ssh-rsa " + strings.SplitN(cfg.HostKey, " ", 2)[1]} {
		c := cfg
		c.HostKey = bad
		if _, err := NewSFTP(c, plainDial(false)); err == nil {
			t.Errorf("host key %q", bad)
		}
	}
	// The probe reads the key and never signs in.
	before = srv.Sessions
	k, err := Probe(context.Background(), plainDial(false), srv.Host, srv.Port)
	if err != nil || HostKeyText(k) != srv.HostKey || srv.Sessions != before {
		t.Fatal(err, srv.Sessions-before)
	}
}

// Its one error says nothing about the address.
func TestProbeIsNoPortScanner(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, "220 secret-banner ESMTP\r\n")
			_ = c.Close()
		}
	}()
	_, err = Probe(context.Background(), plainDial(false), "127.0.0.1", ln.Addr().(*net.TCPAddr).Port)
	if err == nil || err.Error() != "no host key could be read from that address" {
		t.Fatal(err)
	}
}

func TestSFTPCutAndStalled(t *testing.T) {
	ctx := context.Background()
	srv, cfg := sftpServer(t, nil)
	s := newSFTP(t, cfg)
	up, err := s.NewUpload(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := up.Write(make([]byte, 2<<20)); err != nil {
		t.Fatal(err)
	}
	srv.Cut()
	_, err = up.Write(make([]byte, 2<<20))
	if err == nil {
		err = up.Close()
	}
	if err == nil {
		t.Fatal("a cut connection was not noticed")
	}
	up.Abort() // on a new connection
	if f := walk(srv.Dir); len(f) != 0 {
		t.Errorf("left: %q", f)
	}

	// A server that accepts and then says nothing, at each stage.
	_, sc := sftpServer(t, func(s *sftptest.Server) {
		s.Handle = func(ch io.ReadWriteCloser) { _, _ = io.Copy(io.Discard, ch) }
	})
	sc.Marker = strings.Repeat("0", 32) // nothing to set up on a server that says nothing
	q := newSFTP(t, sc)
	q.stall = 300 * time.Millisecond
	start := time.Now()
	if err := head(t, q); err == nil || time.Since(start) > 5*time.Second {
		t.Fatal(err, time.Since(start))
	}
	cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	q.stall = time.Minute
	start = time.Now()
	ln, err := net.Listen("tcp", "127.0.0.1:0") // says nothing, not even SSH
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	sc.Port = ln.Addr().(*net.TCPAddr).Port
	if _, err := newSFTP(t, sc).HeadObject(cctx, key); err == nil || time.Since(start) > 5*time.Second {
		t.Fatal(err, time.Since(start))
	}
}

// hostile answers the handshake of SFTP as a server does, then each request with what reply
// makes of it: the request's id is filled in unless reply is raw.
func hostile(ch io.ReadWriteCloser, answers []byte, raw bool) {
	read := func() (byte, []byte, bool) {
		var n [4]byte
		if _, err := io.ReadFull(ch, n[:]); err != nil {
			return 0, nil, false
		}
		b := make([]byte, min(binary.BigEndian.Uint32(n[:]), 1<<20))
		if _, err := io.ReadFull(ch, b); err != nil || len(b) == 0 {
			return 0, nil, false
		}
		return b[0], b[1:], true
	}
	send := func(typ byte, body []byte) {
		out := binary.BigEndian.AppendUint32(nil, uint32(len(body)+1))
		_, _ = ch.Write(append(append(out, typ), body...))
	}
	if _, _, ok := read(); !ok { // init
		return
	}
	send(2, binary.BigEndian.AppendUint32(nil, 3)) // version
	// answers: a list of (type, length, body), used in turn.
	for {
		_, body, ok := read()
		if !ok || len(answers) < 2 {
			_ = ch.Close()
			return
		}
		typ, n := answers[0], min(int(answers[1]), len(answers)-2)
		reply := append([]byte(nil), answers[2:2+n]...)
		answers = answers[2+n:]
		if raw {
			_, _ = ch.Write(append([]byte{typ}, reply...))
			continue
		}
		if len(body) >= 4 {
			reply = append(append([]byte(nil), body[:4]...), reply...)
		}
		send(typ, reply)
	}
}

// drive uses every operation against a server that answers as answers say. Nothing may
// crash, hang or take much.
func drive(t testing.TB, answers []byte, raw bool) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	_, cfg := sftpServer(t, func(s *sftptest.Server) { s.Handle = func(ch io.ReadWriteCloser) { hostile(ch, answers, raw) } })
	cfg.Marker = strings.Repeat("0", 32)
	s := newSFTP(t, cfg)
	s.stall, s.finish, s.unmarked = 300*time.Millisecond, time.Second, true
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = s.HeadObject(ctx, key)
	if up, err := s.NewUpload(ctx, key); err == nil {
		_, _ = up.Write(make([]byte, 600<<10))
		if up.Close() != nil {
			up.Abort()
		}
	}
	if r, _, err := s.GetObject(ctx, key); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(r, 4<<20))
		_ = r.Close()
	}
	_ = s.DeleteObject(ctx, key)
	_, _ = s.AbortIncomplete(ctx, key)
}

// Seeds: statuses, attributes, handles and data, whole, short and lying.
func hostileSeeds() [][]byte {
	attrs := []byte{105, 16, 0, 0, 0, 5, 0, 0, 0, 0, 0, 0, 0, 9, 0, 0, 0x81, 0xa4}
	dir := []byte{105, 8, 0, 0, 0, 4, 0, 0, 0x41, 0xed}
	handle := []byte{102, 5, 0, 0, 0, 1, 'h'}
	ok := []byte{101, 4, 0, 0, 0, 0}
	return [][]byte{
		{}, {101}, {101, 0}, {101, 2, 0, 0}, {105, 0}, {105, 4, 0xff, 0xff, 0xff, 0xff},
		{105, 8, 0x80, 0, 0, 0, 0xff, 0xff, 0xff, 0xff},                    // 4 billion attributes
		{102, 4, 0xff, 0xff, 0xff, 0xff}, {103, 4, 0xff, 0xff, 0xff, 0xff}, // a handle and data longer than sent
		{104, 4, 0xff, 0xff, 0xff, 0xff}, {200, 0}, {1, 1, 1},
		append(append(append([]byte{}, dir...), attrs...), handle...),
		append(append(append(append([]byte{}, attrs...), handle...), 103, 8, 0, 0, 0, 200, 1, 2, 3, 4), ok...),
		append(append(append([]byte{}, ok...), ok...), handle...),
	}
}

func TestHostileServer(t *testing.T) {
	for _, seed := range hostileSeeds() {
		drive(t, seed, false)
	}
	for _, seed := range [][]byte{{0xff, 0xff, 0xff, 0xff}, {0, 0, 0, 0}, {0, 3, 0, 0, 1}, {0, 8, 0, 0, 5, 101, 9, 9, 9, 9}} {
		drive(t, seed, true)
	}
}

func FuzzSFTPServer(f *testing.F) {
	for _, seed := range hostileSeeds() {
		f.Add(seed, false)
	}
	f.Add([]byte{0, 3, 0, 0, 1}, true)
	f.Fuzz(func(t *testing.T, answers []byte, raw bool) {
		drive(t, answers[:min(len(answers), 4<<10)], raw)
	})
}
