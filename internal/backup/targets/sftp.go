package targets

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// SFTP (plan 0042, "What a hostile SFTP server can do"). The server is not trusted: the
// client runs in the process that serves every app's traffic. The library bounds a packet at
// 256 KiB and never takes more data than it asked for; deadlines, host key algorithms and
// the number of requests in flight are bounded here. Nothing the server says is repeated in
// an error.

const (
	// stall ends a connection when a dial, a handshake or one request makes no progress.
	stall = 60 * time.Second
	// finishLimit is the time to save an upload: an fsync of a large copy takes minutes.
	finishLimit = 15 * time.Minute
	// sftpPacket and inFlight bound what is asked at once.
	sftpPacket = 32 << 10
	inFlight   = 16
)

// ErrHostKey is a server that shows another key than the pinned one.
var ErrHostKey = errors.New("The server's key changed. Nothing was sent.") //nolint:staticcheck // the sentence a person reads

// SFTP is a target on an SFTP server. It connects at its first use and reconnects after a
// connection was ended.
type SFTP struct {
	cfg    agentops.SFTPTarget
	dial   stream.DialFunc
	auth   func() []ssh.AuthMethod // a fresh one for each connection
	key    ssh.PublicKey           // pinned
	stall  time.Duration
	finish time.Duration
	// unmarked lets the hostile-server test reach what lies behind the marker.
	unmarked bool

	mu     sync.Mutex
	client *sftp.Client
	conn   net.Conn
	dead   bool
}

// NewSFTP checks the key and the pinned host key.
func NewSFTP(cfg agentops.SFTPTarget, dial stream.DialFunc) (*SFTP, error) {
	key, err := ParseHostKey(cfg.HostKey)
	if err != nil {
		return nil, err
	}
	s := &SFTP{cfg: cfg, dial: dial, key: key, stall: stall, finish: finishLimit}
	if k := cfg.PrivateKey.Get(); k != "" {
		signer, err := ssh.ParsePrivateKey([]byte(k))
		if err != nil {
			return nil, errors.New("the stored SSH key cannot be read")
		}
		s.auth = func() []ssh.AuthMethod { return []ssh.AuthMethod{ssh.PublicKeys(signer)} }
		return s, nil
	}
	pw := cfg.Password.Get()
	s.auth = func() []ssh.AuthMethod {
		answered := false
		return []ssh.AuthMethod{ssh.Password(pw), ssh.KeyboardInteractive(func(_, _ string, questions []string, echo []bool) ([]string, error) {
			switch {
			case len(questions) == 0:
				return nil, nil
			case len(questions) == 1 && !echo[0] && !answered:
				answered = true
				return []string{pw}, nil
			}
			return nil, errors.New("the server asks more than a password")
		})}
	}
	return s, nil
}

// ParseHostKey reads a pinned host key, "<type> <base64>". DSA is not accepted.
func ParseHostKey(s string) (ssh.PublicKey, error) {
	bad := errors.New("that is not a host key ServerDock accepts (ed25519, ECDSA or RSA)")
	typ, b64, ok := strings.Cut(s, " ")
	raw, err := base64.StdEncoding.DecodeString(b64)
	if !ok || err != nil || len(s) > 2048 {
		return nil, bad
	}
	key, err := ssh.ParsePublicKey(raw)
	if err != nil || key.Type() != typ || algorithms(typ) == nil {
		return nil, bad
	}
	return key, nil
}

// algorithms are the signature algorithms accepted for a key type: never SHA-1.
func algorithms(typ string) []string {
	switch typ {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
		return []string{typ}
	case ssh.KeyAlgoRSA:
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return nil
}

// sshConfig is the modern set of methods: no SHA-1 anywhere, no CBC.
func sshConfig() ssh.Config {
	a := ssh.SupportedAlgorithms()
	return ssh.Config{KeyExchanges: a.KeyExchanges, Ciphers: a.Ciphers,
		MACs: []string{ssh.HMACSHA256ETM, ssh.HMACSHA512ETM, ssh.HMACSHA256, ssh.HMACSHA512}}
}

// NewKey makes a key pair: the private half to seal, and the line a person adds to the
// storage's authorized_keys, which allows file transfer only.
func NewKey() (private, authorized string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, "serverdock")
	if err != nil {
		return "", "", err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp)))
	return string(pem.EncodeToMemory(block)), `restrict,command="internal-sftp" ` + line + " serverdock", nil
}

// deadlineConn gives every write a deadline. Reads wait between requests, so they are
// bounded by the request's own timer (see do).
type deadlineConn struct {
	net.Conn
	d time.Duration
}

func (c deadlineConn) Write(p []byte) (int, error) {
	if err := c.SetWriteDeadline(time.Now().Add(c.d)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

// handshake dials and runs the SSH handshake. The deadline stays set on the connection: the
// caller clears it.
func handshake(ctx context.Context, dial stream.DialFunc, host string, port int, cfg *ssh.ClientConfig, d time.Duration) (net.Conn, *ssh.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	raw, err := dial(ctx, "tcp", addr)
	if err != nil {
		if errors.Is(err, netpolicy.ErrNotPublic) {
			return nil, nil, errors.New("ServerDock does not connect to that address (a private address needs allow_private; loopback never)")
		}
		return nil, nil, errors.New("the server could not be reached")
	}
	conn := deadlineConn{raw, d}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	_ = raw.SetDeadline(time.Now().Add(d))
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		_ = raw.Close()
		return nil, nil, err
	}
	// NewClient refuses every channel and request the server opens.
	return raw, ssh.NewClient(c, chans, reqs), nil
}

// Probe reads the host key of a server and hangs up before any sign-in. Its one error says
// nothing about the address, so it is no port scanner.
func Probe(ctx context.Context, dial stream.DialFunc, host string, port int) (ssh.PublicKey, error) {
	var got ssh.PublicKey
	hangUp := errors.New("seen")
	var algos []string
	for _, t := range []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSA} {
		algos = append(algos, algorithms(t)...)
	}
	_, client, err := handshake(ctx, dial, host, port, &ssh.ClientConfig{User: "serverdock", HostKeyAlgorithms: algos,
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			got = k
			return hangUp
		}}, 20*time.Second)
	if err == nil {
		_ = client.Close()
	}
	if got == nil || algorithms(got.Type()) == nil {
		return nil, errors.New("no host key could be read from that address")
	}
	return got, nil
}

// HostKeyText writes a key as it is stored.
func HostKeyText(k ssh.PublicKey) string {
	return k.Type() + " " + base64.StdEncoding.EncodeToString(k.Marshal())
}

func (s *SFTP) connect(ctx context.Context) (*sftp.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil && !s.dead {
		return s.client, nil
	}
	s.closeLocked()
	changed := false
	cfg := &ssh.ClientConfig{Config: sshConfig(), User: s.cfg.User, Auth: s.auth(), HostKeyAlgorithms: algorithms(s.key.Type()),
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if string(k.Marshal()) != string(s.key.Marshal()) {
				changed = true
				return ErrHostKey
			}
			return nil
		}}
	raw, client, err := handshake(ctx, s.dial, s.cfg.Host, s.cfg.Port, cfg, s.stall)
	var old *ssh.AlgorithmNegotiationError
	switch {
	case changed:
		return nil, ErrHostKey
	case err != nil && strings.Contains(err.Error(), "unable to authenticate"):
		return nil, errors.New("the server did not accept the sign-in: check the user name and the key or password")
	case errors.As(err, &old) && strings.Contains(old.What, "host key"):
		return nil, ErrHostKey // it no longer has a key of the pinned type
	case errors.As(err, &old):
		// What is our own list's name for the step, never the server's words.
		return nil, fmt.Errorf("the server offers only outdated methods (%s): ServerDock needs curve25519 or ECDH key exchange, an AES-GCM, AES-CTR or ChaCha20 cipher and an HMAC-SHA2 MAC", old.What)
	case err != nil && strings.HasPrefix(err.Error(), "ssh:"):
		return nil, errors.New("the SSH handshake with the server failed")
	case err != nil:
		return nil, err
	}
	timer := time.AfterFunc(s.stall, func() { _ = raw.Close() })
	defer timer.Stop()
	sc, err := sftp.NewClient(client, sftp.MaxPacket(sftpPacket), sftp.MaxConcurrentRequestsPerFile(inFlight), sftp.UseConcurrentWrites(true))
	if err != nil {
		_ = raw.Close()
		return nil, errors.New("the server does not offer SFTP to this user")
	}
	_ = raw.SetDeadline(time.Time{})
	s.client, s.conn, s.dead = sc, raw, false
	return sc, nil
}

func (s *SFTP) closeLocked() {
	if s.conn != nil {
		_ = s.conn.Close() // first: closing the client would otherwise wait for the server
		_ = s.client.Close()
		s.client, s.conn = nil, nil
	}
}

func (s *SFTP) kill() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		s.dead = true
		_ = s.conn.Close()
	}
}

// Close ends the connection.
func (s *SFTP) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeLocked()
}

// do runs requests on the connection. They end when ctx does, or after stall without an
// answer. what names the step in the error.
func (s *SFTP) do(ctx context.Context, what string, fn func(c *sftp.Client) error) error {
	return s.within(ctx, s.stall, what, fn)
}

// within is do with its own bound.
func (s *SFTP) within(ctx context.Context, limit time.Duration, what string, fn func(c *sftp.Client) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	c, err := s.connect(ctx)
	if err != nil {
		return err
	}
	timer := time.AfterFunc(limit, s.kill)
	stop := context.AfterFunc(ctx, s.kill)
	defer func() {
		timer.Stop()
		stop()
		if recover() != nil { // a reply the library cannot parse
			s.kill()
			err = fmt.Errorf("sftp: %s: the server's answer could not be read", what)
		}
	}()
	return s.clean(ctx, what, fn(c))
}

// clean keeps what an error means and drops the server's words.
func (s *SFTP) clean(ctx context.Context, what string, err error) error {
	s.mu.Lock()
	dead := s.dead
	s.mu.Unlock()
	var status *sftp.StatusError
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case dead:
		return fmt.Errorf("sftp: %s: the connection stalled and was ended", what)
	case errors.Is(err, ErrNoMarker):
		return fmt.Errorf("sftp: %s: %w If the target was first set up while its disk was away, remove it and add it again", what, ErrNoMarker)
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("sftp: %s: %w", what, fs.ErrNotExist)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("sftp: %s: the server refused: permission denied", what)
	case errors.As(err, &status):
		return fmt.Errorf("sftp: %s: the server refused (code %d): is its disk full?", what, status.Code)
	}
	var own ownError
	if errors.As(err, &own) {
		return fmt.Errorf("sftp: %s: %s", what, string(own))
	}
	s.kill() // whatever it was, the next request starts on a new connection
	return fmt.Errorf("sftp: %s: the connection was lost", what)
}

// ownError is an error in our own words, which clean keeps.
type ownError string

func (e ownError) Error() string { return string(e) }

func (s *SFTP) folder() string {
	if s.cfg.Folder == "" {
		return "."
	}
	return s.cfg.Folder
}

func (s *SFTP) path(key string) string { return path.Join(s.folder(), key) }

func isDir(c *sftp.Client, p string) bool {
	st, err := c.Stat(p)
	return err == nil && st.IsDir()
}

func regularRemote(c *sftp.Client, p string) (os.FileInfo, error) {
	st, err := c.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, ownError("what is there is not a file")
	}
	return st, nil
}

// readRemoteMarker returns the marker in the folder, or ErrNoMarker.
func (s *SFTP) readRemoteMarker(c *sftp.Client) (string, error) {
	p := s.path(markerName)
	if st, err := c.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		return "", ErrNoMarker
	} else if err != nil {
		return "", err
	} else if !st.Mode().IsRegular() {
		return "", ErrNoMarker
	}
	f, err := c.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close() //nolint:errcheck // read only
	b, err := io.ReadAll(io.LimitReader(f, 64))
	if err != nil {
		return "", err
	}
	m := strings.TrimSpace(string(b))
	if !markerRe().MatchString(m) {
		return "", ErrNoMarker
	}
	return m, nil
}

// mounted proves that the folder is the one that was set up: a server whose disk is not
// mounted shows another, and nothing is written to it or called gone there.
func (s *SFTP) mounted(c *sftp.Client) error {
	if s.unmarked {
		return nil
	}
	m, err := s.readRemoteMarker(c)
	if err == nil && m != s.cfg.Marker {
		return ErrNoMarker
	}
	return err
}

// marking lets one folder be set up at a time: an empty marker may be another call's, half
// made.
var marking sync.Mutex

// MarkSFTP sets the folder of a new target up and returns the marker in it: the one already
// there (a removed target's folder used again), else a new one. It is called while the
// target has no marker, so while no copy of it exists.
func MarkSFTP(ctx context.Context, cfg agentops.SFTPTarget, dial stream.DialFunc) (string, error) {
	s, err := NewSFTP(cfg, dial)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	marker := hex.EncodeToString(b[:])
	marking.Lock()
	defer marking.Unlock()
	err = s.do(ctx, "set the folder up", func(c *sftp.Client) error {
		if !isDir(c, s.folder()) {
			return ownError("the folder is not on the server: create it there first")
		}
		m, err := s.readRemoteMarker(c)
		if err == nil {
			marker = m
			return nil
		}
		if !errors.Is(err, ErrNoMarker) {
			return err
		}
		// An empty file is a marker that was never written (a full disk, a cut connection):
		// it is written now. Anything else there is not ours to change.
		p := s.path(markerName)
		flags, made := os.O_WRONLY|os.O_CREATE|os.O_EXCL, true
		if st, lerr := c.Lstat(p); lerr == nil {
			if !st.Mode().IsRegular() || st.Size() != 0 {
				return ownError("there is already a " + markerName + " in the folder that ServerDock did not write: remove it, or use another folder")
			}
			flags, made = os.O_WRONLY, false
		}
		f, err := c.OpenFile(p, flags)
		if err != nil {
			// Another process may just have written it.
			if m, rerr := s.readRemoteMarker(c); rerr == nil {
				marker = m
				return nil
			}
			return err
		}
		_ = f.Chmod(0o600) // not every server allows it
		_, werr := f.Write([]byte(marker + "\n"))
		err = errors.Join(werr, f.Close())
		if err != nil && made {
			_ = c.Remove(p)
		}
		return err
	})
	if err != nil {
		return "", err
	}
	return marker, nil
}

type sftpUpload struct {
	s    *SFTP
	ctx  context.Context
	key  string
	f    *sftp.File
	buf  []byte
	err  error
	done bool
}

// NewUpload writes key to "<key>.partial"; Close renames it. The configured folder must be
// there already; ServerDock makes only what is below it.
func (s *SFTP) NewUpload(ctx context.Context, key string) (stream.ObjectWriter, error) {
	if err := checkKey(key); err != nil {
		return nil, err
	}
	u := &sftpUpload{s: s, ctx: ctx, key: key, buf: make([]byte, 0, sftpPacket*inFlight)}
	err := s.do(ctx, "start the upload", func(c *sftp.Client) error {
		if !isDir(c, s.folder()) {
			return ownError("the folder is not on the server: create it there first")
		}
		if err := s.mounted(c); err != nil {
			return err
		}
		if err := c.MkdirAll(path.Dir(s.path(key))); err != nil {
			return err
		}
		if _, err := c.Lstat(s.path(key)); err == nil {
			return ownError("a copy of that name is already there")
		}
		_ = c.Remove(s.path(key) + ".partial")
		f, err := c.OpenFile(s.path(key)+".partial", os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		if err != nil {
			return err
		}
		_ = f.Chmod(0o600) // not every server allows it
		u.f = f
		return nil
	})
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (u *sftpUpload) flush() error {
	if len(u.buf) == 0 {
		return nil
	}
	err := u.s.do(u.ctx, "write", func(*sftp.Client) error {
		_, err := u.f.Write(u.buf)
		return err
	})
	u.buf = u.buf[:0]
	return err
}

func (u *sftpUpload) Write(p []byte) (int, error) {
	total := len(p)
	for u.err == nil && len(p) > 0 {
		n := min(cap(u.buf)-len(u.buf), len(p))
		u.buf = append(u.buf, p[:n]...)
		p = p[n:]
		if len(u.buf) == cap(u.buf) {
			u.err = u.flush()
		}
	}
	if u.err != nil {
		return 0, u.err
	}
	return total, nil
}

func (u *sftpUpload) Close() error {
	if u.done {
		return errors.New("the upload is over")
	}
	if u.err == nil {
		u.err = u.flush()
	}
	if u.err != nil {
		return u.err
	}
	u.err = u.s.within(u.ctx, u.s.finish, "finish the upload", func(c *sftp.Client) error {
		// The disk may have gone while the copy was written.
		if err := u.s.mounted(c); err != nil {
			return err
		}
		if _, ok := c.HasExtension("fsync@openssh.com"); ok {
			if err := u.f.Sync(); err != nil {
				return err
			}
		}
		if err := u.f.Close(); err != nil {
			return err
		}
		from, to := u.s.path(u.key)+".partial", u.s.path(u.key)
		if _, ok := c.HasExtension("posix-rename@openssh.com"); ok {
			return c.PosixRename(from, to)
		}
		return c.Rename(from, to)
	})
	u.done = u.err == nil
	return u.err
}

// Abort drops the partial file, on a new connection if the old one is gone.
func (u *sftpUpload) Abort() {
	if u.done {
		return
	}
	u.done = true
	ctx, cancel := context.WithTimeout(context.WithoutCancel(u.ctx), 30*time.Second)
	defer cancel()
	_, _ = u.s.AbortIncomplete(ctx, u.key)
}

type sftpReader struct {
	s   *SFTP
	ctx context.Context
	f   *sftp.File
}

func (r sftpReader) Read(p []byte) (n int, err error) {
	p = p[:min(len(p), sftpPacket*inFlight)]
	eof := false
	err = r.s.do(r.ctx, "read", func(*sftp.Client) error {
		var rerr error
		n, rerr = r.f.Read(p)
		if errors.Is(rerr, io.EOF) {
			eof = true
			return nil
		}
		return rerr
	})
	if err == nil && eof {
		err = io.EOF
	}
	return n, err
}

func (r sftpReader) Close() error {
	return r.s.do(context.WithoutCancel(r.ctx), "close", func(*sftp.Client) error { return r.f.Close() })
}

// GetObject opens a copy. The size is what the server claims: the format above proves the
// content.
func (s *SFTP) GetObject(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if err := checkKey(key); err != nil {
		return nil, 0, err
	}
	r := sftpReader{s: s, ctx: ctx}
	var size int64
	err := s.do(ctx, "open the copy", func(c *sftp.Client) error {
		if err := s.mounted(c); err != nil {
			return err
		}
		st, err := regularRemote(c, s.path(key))
		if err != nil {
			return err
		}
		size = st.Size()
		r.f, err = c.Open(s.path(key))
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return r, size, nil
}

// HeadObject says whether a copy is there. "Gone" needs the folder's marker.
func (s *SFTP) HeadObject(ctx context.Context, key string) (found bool, err error) {
	if err := checkKey(key); err != nil {
		return false, err
	}
	err = s.do(ctx, "look for the copy", func(c *sftp.Client) error {
		if err := s.mounted(c); err != nil {
			return err
		}
		_, err := regularRemote(c, s.path(key))
		if err == nil {
			found = true
			return nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return s.mounted(c) // still the folder that was looked at
	})
	return found, err
}

func (s *SFTP) remove(ctx context.Context, what, p string) (removed bool, err error) {
	err = s.do(ctx, what, func(c *sftp.Client) error {
		if err := s.mounted(c); err != nil {
			return err
		}
		if _, err := regularRemote(c, p); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		removed = true
		return c.Remove(p)
	})
	return removed && err == nil, err
}

// DeleteObject removes a copy.
func (s *SFTP) DeleteObject(ctx context.Context, key string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	_, err := s.remove(ctx, "delete the copy", s.path(key))
	return err
}

// AbortIncomplete removes what an upload of key left.
func (s *SFTP) AbortIncomplete(ctx context.Context, key string) (int, error) {
	if err := checkKey(key); err != nil {
		return 0, err
	}
	removed, err := s.remove(ctx, "delete an unfinished copy", s.path(key)+".partial")
	if removed {
		return 1, err
	}
	return 0, err
}

var _ stream.Target = (*SFTP)(nil)
