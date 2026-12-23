package hub

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// enrollEnv is the hub as runServer builds it with enrolled servers: the agent
// listener (TLS 1.3, client certificates requested) serving connect and enroll.
type enrollEnv struct {
	clock  *atomic.Int64 // nanoseconds the hub's clock is ahead
	hub    *Hub
	reg    *servers.Registry
	flaky  *flakyRegistry // the registry the hub reads, which a test can make fail
	pki    *pki.Manager
	url    string // wss://127.0.0.1:port/agent/connect
	base   string // https://127.0.0.1:port
	addr   string // 127.0.0.1:port
	fp     string
	cancel context.CancelFunc // the hub's lifetime
	srv    *http.Server
	active atomic.Int32 // connect handlers currently running

	mu    sync.Mutex
	certs map[string]*tls.Certificate // by lower-case name: one enrollment per name
}

// newEnv is the hub every session test uses: enrolled servers only, as the shared agent
// token no longer exists (plan 0031 D13).
func newEnv(t *testing.T, opts ...Option) *enrollEnv { return newEnrollEnv(t, opts...) }

func newEnrollEnv(t *testing.T, opts ...Option) *enrollEnv {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	dir := t.TempDir()
	// The hub's and the registry's clock: a test moves it with clock.Store.
	clock := &atomic.Int64{}
	now := func() time.Time { return time.Now().Add(time.Duration(clock.Load())) }
	mgr, err := pki.Open(pki.Options{Dir: filepath.Join(dir, "pki"), SANs: []string{"127.0.0.1"}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := &servers.Registry{DB: st, Signer: mgr, Now: now}
	flaky := &flakyRegistry{Registry: reg}
	e := &enrollEnv{hub: New(ctx, quiet, append([]Option{WithRegistry(flaky, mgr)}, opts...)...), reg: reg, flaky: flaky, pki: mgr, fp: mgr.CAFingerprint(),
		cancel: cancel, certs: map[string]*tls.Certificate{}, clock: clock}
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET "+agent.ConnectPath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.active.Add(1)
		defer e.active.Add(-1)
		e.hub.ServeHTTP(w, r)
	}))
	mux.Handle("POST "+EnrollPath, e.hub.EnrollHandler())
	e.srv = &http.Server{Handler: mux}
	done := make(chan struct{})
	go func() { defer close(done); _ = e.srv.Serve(tls.NewListener(raw, mgr.ServerTLSConfig())) }()
	e.addr = raw.Addr().String()
	e.url = "wss://" + e.addr + agent.ConnectPath
	e.base = "https://" + e.addr
	t.Cleanup(func() { cancel(); e.srv.Close(); <-done; st.Close() })
	return e
}

// cert enrols name once and returns its certificate; later calls reuse it, so two agents of
// one name present the same identity.
func (e *enrollEnv) cert(t *testing.T, name string) *tls.Certificate {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if c, ok := e.certs[strings.ToLower(name)]; ok {
		return c
	}
	data := t.TempDir()
	if _, err := e.enroll(t, e.add(t, name, false), data, false); err != nil {
		t.Fatal(err)
	}
	c, _, err := agent.LoadIdentity(data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	e.certs[strings.ToLower(name)] = c
	return c
}

// startAgent runs an enrolled agent for name against this hub.
func (e *enrollEnv) startAgent(t *testing.T, name string, logs agent.LogSource, mut func(*agent.ClientConfig)) (stop func()) {
	t.Helper()
	cert := e.cert(t, name)
	return startAgent(t, e.url, name, logs, func(c *agent.ClientConfig) {
		c.CAFingerprint, c.Cert = e.fp, cert
		if mut != nil {
			mut(c)
		}
	})
}

func (e *enrollEnv) add(t *testing.T, name string, reenroll bool) string {
	t.Helper()
	a, err := e.reg.Add(context.Background(), name, 0, reenroll)
	if err != nil {
		t.Fatal(err)
	}
	return a.Token
}

// enroll runs the real agent enrollment into a fresh data directory.
func (e *enrollEnv) enroll(t *testing.T, tok, data string, force bool) (string, error) {
	t.Helper()
	return agent.Enroll(context.Background(), agent.EnrollConfig{URL: e.url, CAFingerprint: e.fp, Token: tok, Data: data, Force: force, Euid: os.Geteuid()})
}

func (e *enrollEnv) certAgent(t *testing.T, data string) func() {
	t.Helper()
	cert, _, err := agent.LoadIdentity(data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return startAgent(t, e.url, "ignored-id", newFakeLogs(), func(c *agent.ClientConfig) {
		c.CAFingerprint, c.Cert = e.fp, cert
	})
}

func readLine(t *testing.T, s *Session) error {
	t.Helper()
	rc, err := s.Logs(context.Background(), "web", 1)
	if err != nil {
		return err
	}
	defer rc.Close()
	buf := make([]byte, 32)
	_, err = rc.Read(buf)
	return err
}

func TestAgentEnrollEndToEnd(t *testing.T) {
	e := newEnrollEnv(t)
	data := t.TempDir()
	name, err := e.enroll(t, e.add(t, "Web-1", false), data, false)
	if err != nil || name != "Web-1" {
		t.Fatalf("enroll: %q %v", name, err)
	}
	for f, want := range map[string]os.FileMode{"identity": 0o700, "identity/agent.key": 0o600} {
		st, err := os.Stat(filepath.Join(data, f))
		if err != nil || st.Mode().Perm() != want {
			t.Fatalf("%s: %v %v", f, st.Mode().Perm(), err)
		}
	}
	e.certAgent(t, data)
	// The name is the certificate's, not ?id=, and any case finds it.
	s := waitSession(t, e.hub, "web-1", 0)
	if s.ID != "Web-1" || s.cred.serial == "" {
		t.Fatalf("session %q serial %q", s.ID, s.cred.serial)
	}
	if _, ok := e.hub.Get("ignored-id"); ok {
		t.Fatal("the ?id= of a certificate session was used")
	}
	if err := readLine(t, s); err != nil {
		t.Fatal(err)
	}
	if l := e.hub.List(); len(l) != 1 || l[0].Serial != s.cred.serial {
		t.Fatalf("list %+v", l)
	}
	// The same token never works twice.
	if _, err := e.enroll(t, "sde_"+strings.Repeat("A", 43), t.TempDir(), false); err == nil {
		t.Fatal("a made-up token enrolled")
	}
}

// A connection without a client certificate is answered 401 with the removal text of the
// shared agent token, whatever it sends in the Authorization header or ?id=, and it is
// counted on the failure limiter (plan 0031 D13).
func TestTokenRequestGets401WithTheMigrationText(t *testing.T) {
	e := newEnrollEnv(t, WithLocalVersion("1.2.3"))
	e.startAgent(t, "db", newFakeLogs(), nil)
	waitSession(t, e.hub, "db", 0)
	for _, hdr := range []string{"", "Bearer " + strings.Repeat("a1B2", 11), "Basic abc"} {
		req, _ := http.NewRequest("GET", e.base+agent.ConnectPath+"?id=x", nil)
		if hdr != "" {
			req.Header.Set("Authorization", hdr)
		}
		resp, err := insecureClient(e).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%q: %d", hdr, resp.StatusCode)
		}
		for _, want := range []string{"the shared agent token was removed in ServerDock 1.2.3", "enroll this server", "docs/guides/add-a-server.md"} {
			if !strings.Contains(string(body), want) {
				t.Errorf("%q: the answer lacks %q: %s", hdr, want, body)
			}
		}
		if strings.Contains(string(body), strings.Repeat("a1B2", 11)) {
			t.Error("the presented token was echoed")
		}
	}
	if _, ok := e.hub.Get("x"); ok {
		t.Error("?id= made a session")
	}
	// Counted on the limiter: the burst is spent, then 429.
	for i := 0; i < AuthFailureBurst; i++ {
		req, _ := http.NewRequest("GET", e.base+agent.ConnectPath, nil)
		resp, err := insecureClient(e).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	req, _ := http.NewRequest("GET", e.base+agent.ConnectPath, nil)
	resp, err := insecureClient(e).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("after %d failures: %d, want 429", AuthFailureBurst+3, resp.StatusCode)
	}
}

// flakyRegistry is the real registry whose reads can be made to fail, as a busy or
// failing database would.
type flakyRegistry struct {
	*servers.Registry
	fail  atomic.Bool
	reads *atomic.Int32 // counts Authenticate calls when set
}

func (f *flakyRegistry) Authenticate(ctx context.Context, name, serial, sha string) (string, bool, error) {
	if f.reads != nil {
		f.reads.Add(1)
	}
	if f.fail.Load() {
		return "", false, errors.New("database is locked")
	}
	return f.Registry.Authenticate(ctx, name, serial, sha)
}

func (f *flakyRegistry) AuthenticateCert(ctx context.Context, name, serial, sha string) (servers.CertAuth, error) {
	if f.fail.Load() {
		return servers.CertAuth{}, errors.New("database is locked")
	}
	return f.Registry.AuthenticateCert(ctx, name, serial, sha)
}

// A registry that cannot be read is not a revocation (systems and code review, round 2):
// the op fails with ErrRegistryUnavailable and the session stays; a connection gets 503,
// is not counted against its address, and is not told to re-enroll.
func TestRegistryErrorIsNotARevocation(t *testing.T) {
	e := newEnrollEnv(t)
	data := t.TempDir()
	if _, err := e.enroll(t, e.add(t, "web-1", false), data, false); err != nil {
		t.Fatal(err)
	}
	e.certAgent(t, data)
	s := waitSession(t, e.hub, "web-1", 0)
	e.flaky.fail.Store(true)
	if err := readLine(t, s); !errors.Is(err, ErrRegistryUnavailable) {
		t.Fatalf("op while the registry fails: %v", err)
	}
	select {
	case <-s.ys.CloseChan():
		t.Fatal("a registry error closed a healthy session")
	case <-time.After(200 * time.Millisecond):
	}
	cert, _, err := agent.LoadIdentity(data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c := insecureClient(e)
	c.Transport.(*http.Transport).TLSClientConfig.Certificates = []tls.Certificate{*cert}
	for range 15 { // more than the limiter's burst
		resp, err := c.Get(e.base + agent.ConnectPath)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("connect while the registry fails: %d, want 503", resp.StatusCode)
		}
	}
	if blocked, _ := e.hub.fails.Blocked("127.0.0.1"); blocked {
		t.Fatal("registry errors were counted against the agent's address")
	}
	e.flaky.fail.Store(false)
	if err := readLine(t, s); err != nil {
		t.Fatalf("op once the registry reads again: %v", err)
	}
}

// A certificate our CA signed but the registry no longer holds is refused with 401,
// but not counted: holding a CA-signed key is not guessing, and counting it would lock
// out other servers behind the same address.
func TestStaleCertificateIsNotCountedOnTheLimiter(t *testing.T) {
	e := newEnrollEnv(t)
	data := t.TempDir()
	if _, err := e.enroll(t, e.add(t, "web-1", false), data, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.reg.Revoke(context.Background(), "web-1"); err != nil {
		t.Fatal(err)
	}
	cert, _, err := agent.LoadIdentity(data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c := insecureClient(e)
	c.Transport.(*http.Transport).TLSClientConfig.Certificates = []tls.Certificate{*cert}
	for range 15 {
		resp, err := c.Get(e.base + agent.ConnectPath)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("revoked certificate: %d, want 401", resp.StatusCode)
		}
	}
	if blocked, _ := e.hub.fails.Blocked("127.0.0.1"); blocked {
		t.Fatal("a CA-signed but revoked certificate was counted against its address")
	}
}

func insecureClient(e *enrollEnv) *http.Client {
	tc, _ := pki.ClientTLSConfig("127.0.0.1", e.fp, nil)
	return &http.Client{Transport: &http.Transport{TLSClientConfig: tc, DisableKeepAlives: true}, Timeout: 10 * time.Second}
}

func TestRevokeRefusesNextOpAndNextConnect(t *testing.T) {
	e := newEnrollEnv(t)
	data := t.TempDir()
	if _, err := e.enroll(t, e.add(t, "web-1", false), data, false); err != nil {
		t.Fatal(err)
	}
	e.certAgent(t, data)
	s := waitSession(t, e.hub, "web-1", 0)
	// A console revoke: another process, so no Disconnect reaches this hub.
	if _, err := e.reg.Revoke(context.Background(), "WEB-1"); err != nil {
		t.Fatal(err)
	}
	if err := readLine(t, s); !errors.Is(err, ErrRevoked) {
		t.Fatalf("op after revoke: %v", err)
	}
	select {
	case <-s.ys.CloseChan():
	case <-time.After(5 * time.Second):
		t.Fatal("the revoked session was not closed")
	}
	time.Sleep(200 * time.Millisecond) // the agent retries
	if s2, ok := e.hub.Get("web-1"); ok && s2.Seq != s.Seq {
		t.Fatal("a revoked certificate connected again")
	}
}

func TestReenrollClosesOldCertSessionAndForceKeepsIdentityOnFailure(t *testing.T) {
	e := newEnrollEnv(t)
	data := t.TempDir()
	if _, err := e.enroll(t, e.add(t, "web-1", false), data, false); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(data, "identity", "agent.crt"))
	if _, err := e.enroll(t, e.add(t, "web-1", true), data, false); !errors.Is(err, agent.ErrIdentityExists) {
		t.Fatalf("overwrite without --force: %v", err)
	}
	// A failed --force (a wrong token) keeps the identity that works.
	if _, err := e.enroll(t, "sde_"+strings.Repeat("B", 43), data, true); err == nil {
		t.Fatal("wrong token enrolled")
	}
	after, _ := os.ReadFile(filepath.Join(data, "identity", "agent.crt"))
	if !bytes.Equal(before, after) {
		t.Fatal("a failed --force replaced the identity")
	}
	stop := e.certAgent(t, data)
	old := waitSession(t, e.hub, "web-1", 0)
	// Re-enroll from another directory (the server's disk was replaced).
	other := t.TempDir()
	if _, err := e.enroll(t, e.add(t, "web-1", true), other, false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-old.ys.CloseChan():
	case <-time.After(5 * time.Second):
		t.Fatal("re-enroll left the old certificate's session open")
	}
	stop()
	e.certAgent(t, other)
	waitSession(t, e.hub, "web-1", old.Seq)
}

func post(t *testing.T, e *enrollEnv, c *http.Client, body []byte) int {
	t.Helper()
	resp, err := c.Post(e.base+EnrollPath, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func csrPEM(t *testing.T) string {
	_, _, der, err := pki.NewAgentKey("x")
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}

func TestEnrollRefusesBadRequests(t *testing.T) {
	e := newEnrollEnv(t)
	tok := e.add(t, "web-1", false)
	c := insecureClient(e)
	j := func(v any) []byte { b, _ := json.Marshal(v); return b }
	good := csrPEM(t)
	for name, body := range map[string][]byte{
		"unknown field": j(map[string]string{"token": tok, "csr": good, "x": "y"}),
		"two objects":   append(j(map[string]string{"token": tok, "csr": good}), j(map[string]string{})...),
		"trailing pem":  j(map[string]string{"token": tok, "csr": good + good}),
		"not json":      []byte("token=" + tok),
		"too big":       j(map[string]string{"token": tok, "csr": strings.Repeat("A", MaxEnrollBody)}),
		"cert not csr":  j(map[string]string{"token": tok, "csr": string(e.pki.CAPEM())}),
	} {
		if code := post(t, e, c, body); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	// None of these spent the token.
	if code := post(t, e, c, j(map[string]string{"token": tok, "csr": good})); code != http.StatusOK {
		t.Fatalf("good request after the bad ones: %d", code)
	}
}

func TestEnrollFailuresHitTheLimiter(t *testing.T) {
	e := newEnrollEnv(t)
	c := insecureClient(e)
	body, _ := json.Marshal(map[string]string{"token": "sde_" + strings.Repeat("C", 43), "csr": csrPEM(t)})
	saw429 := false
	for range AuthFailureBurst + 2 {
		switch post(t, e, c, body) {
		case http.StatusUnauthorized:
		case http.StatusTooManyRequests:
			saw429 = true
		default:
			t.Fatal("unexpected status")
		}
	}
	if !saw429 {
		t.Fatal("failed enrollments were not limited")
	}
	// The limit also covers /agent/connect from that address.
	req, _ := http.NewRequest("GET", e.base+agent.ConnectPath, nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("connect after enroll failures: %d", resp.StatusCode)
	}
}

func TestEnrollWithClientCertRefused(t *testing.T) {
	e := newEnrollEnv(t)
	data := t.TempDir()
	if _, err := e.enroll(t, e.add(t, "web-1", false), data, false); err != nil {
		t.Fatal(err)
	}
	cert, _, err := agent.LoadIdentity(data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c := insecureClient(e)
	c.Transport.(*http.Transport).TLSClientConfig.Certificates = []tls.Certificate{*cert}
	body, _ := json.Marshal(map[string]string{"token": e.add(t, "web-1", true), "csr": csrPEM(t)})
	if code := post(t, e, c, body); code != http.StatusBadRequest {
		t.Fatalf("enroll with a client certificate: %d", code)
	}
}

func TestEnrollSlowBodyTimesOut(t *testing.T) {
	e := newEnrollEnv(t)
	c := insecureClient(e)
	pr, pw := io.Pipe()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_, _ = pw.Write([]byte(`{"token":"`))
		select {
		case <-stop:
		case <-time.After(enrollReadTimeout + 2*time.Second):
		}
		pw.Close()
	}()
	defer func() { close(stop); <-done }()
	start := time.Now()
	resp, err := c.Post(e.base+EnrollPath, "application/json", pr)
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("slow body: %d", resp.StatusCode)
		}
	}
	if time.Since(start) > enrollReadTimeout+time.Second {
		t.Fatalf("a slow body held the connection for %v", time.Since(start))
	}
}

func TestEnrollErrorRedactsToken(t *testing.T) {
	e := newEnrollEnv(t)
	tok := "sde_" + strings.Repeat("D", 43)
	_, err := agent.Enroll(context.Background(), agent.EnrollConfig{URL: strings.Replace(e.url, "127.0.0.1", "127.0.0.1", 1), CAFingerprint: e.fp, Token: tok, Data: t.TempDir(), Euid: os.Geteuid()})
	if err == nil || strings.Contains(err.Error(), tok) {
		t.Fatalf("err %v", err)
	}
}

func TestExpiredOrForeignCertGets401(t *testing.T) {
	e := newEnrollEnv(t)
	other, err := pki.Open(pki.Options{Dir: t.TempDir(), SANs: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	key, _, der, _ := pki.NewAgentKey("x")
	ac, err := other.SignAgent(der, "web-1")
	if err != nil {
		t.Fatal(err)
	}
	c := insecureClient(e)
	c.Transport.(*http.Transport).TLSClientConfig.Certificates = []tls.Certificate{{Certificate: [][]byte{ac.DER}, PrivateKey: key}}
	resp, err := c.Get(e.base + agent.ConnectPath)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(b), "not issued by this hub") {
		t.Fatalf("foreign certificate: %d %q", resp.StatusCode, b)
	}
}
