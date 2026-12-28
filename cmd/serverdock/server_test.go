package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// startWait bounds a start or a stop in a test. A start takes about 3 s of CPU time under
// the race detector, so on a busy machine 10 s were not enough; no test measures it.
const startWait = 60 * time.Second

func startServer(t *testing.T, cfg serverConfig) (serverAddrs, func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan serverAddrs, 1)
	done := make(chan error, 1)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() { done <- runServer(ctx, cfg, log, func(a serverAddrs) { ready <- a }) }()
	select {
	case a := <-ready:
		return a, func() error {
			cancel()
			select {
			case err := <-done:
				return err
			case <-time.After(startWait):
				t.Fatal("server did not stop")
				return nil
			}
		}
	case err := <-done:
		cancel()
		t.Fatalf("server exited early: %v", err)
	case <-time.After(startWait):
		cancel()
		t.Fatal("server not ready")
	}
	return serverAddrs{}, nil
}

func TestParseServerFlags(t *testing.T) {
	var buf bytes.Buffer
	c, err := parseServerFlags(nil, &buf)
	if err != nil {
		t.Fatal(err)
	}
	wantSock, _ := filepath.Abs("/var/lib/serverdock/run/cp.sock")
	if c.Listen != ":80" || c.ControlSocket != wantSock || !c.Proxy || c.DebugSocket != "" || c.AgentListen != "" || len(c.AgentSANs) != 0 || c.Data != "/var/lib/serverdock" {
		t.Fatalf("defaults: %+v", c)
	}
	c, err = parseServerFlags([]string{"--proxy=false", "--debug-socket", "/run/sd/d.sock", "--data", "/x",
		"--agent-listen", ":7443", "--agent-san", "hub.example", "--agent-san", "203.0.113.7"}, &buf)
	if err != nil || c.Proxy || c.DebugSocket != "/run/sd/d.sock" || c.Data != "/x" || c.ControlSocket != "/x/run/cp.sock" || c.AgentListen != ":7443" ||
		len(c.AgentSANs) != 2 || c.AgentSANs[1] != "203.0.113.7" {
		t.Fatalf("%+v %v", c, err)
	}
	// The TCP debug listener and its remote override are gone.
	// --internal (the TCP control-plane listener) is gone too.
	for _, gone := range []string{"--debug-listen", "--debug-allow-remote", "--internal"} {
		if _, err := parseServerFlags([]string{gone, "127.0.0.1:1"}, &buf); err == nil {
			t.Errorf("%s still exists", gone)
		}
	}
	if _, err := parseServerFlags([]string{"extra"}, &buf); err == nil {
		t.Error("expected error for positional args")
	}
}

func TestServerDebugOffByDefault(t *testing.T) {
	addrs, stop := startServer(t, serverConfig{Data: newData(t), ControlSocket: shortSock(t)})
	if addrs.Debug != "" {
		t.Fatal("debug listener started without flag")
	}
	resp, err := cpGet(addrs.Control, "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz: %v %v", resp, err)
	}
	resp.Body.Close()
	resp, err = cpGet(addrs.Control, "/debug/mem")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == 200 && resp.Header.Get("Content-Type") == "application/json" {
		t.Error("/debug/mem exposed on the control-plane listener")
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// sockDir returns a short temp dir (unix socket paths are limited to ~104 bytes).
func sockDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "sd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// shortSock returns a control-socket path under a fresh short directory (the
// directory itself is created by the server, 0700).
func shortSock(t *testing.T) string { return filepath.Join(sockDir(t), "cp", "c.sock") }

// xffTransport adds the single X-Forwarded-For value our Caddy always sends, so
// a test can talk to the control socket the way the proxy does.
type xffTransport struct{ http.RoundTripper }

func (x xffTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if r.Header.Get("X-Forwarded-For") == "" {
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
	}
	return x.RoundTripper.RoundTrip(r)
}

// cpClient and cpGet talk to the control socket directly, as Caddy would.
func cpClient(sock string) *http.Client {
	c := unixClient(sock)
	c.Transport = xffTransport{c.Transport}
	return c
}

func cpGet(sock, path string) (*http.Response, error) {
	return cpClient(sock).Get("http://127.0.0.1" + path)
}

// unixClient talks HTTP over the debug socket.
func unixClient(sock string) *http.Client {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}, DisableKeepAlives: true}
	return &http.Client{Transport: tr}
}

func TestServerDebugSocket(t *testing.T) {
	sock := filepath.Join(sockDir(t), "dbg", "d.sock")
	addrs, stop := startServer(t, serverConfig{Data: newData(t), ControlSocket: shortSock(t), DebugSocket: sock})
	if addrs.Debug != sock {
		t.Fatalf("Debug = %q", addrs.Debug)
	}
	st, err := os.Stat(sock)
	if err != nil || st.Mode().Perm() != 0o600 || st.Mode()&os.ModeSocket == 0 {
		t.Fatalf("socket %v %v", st, err)
	}
	if ds, err := os.Stat(filepath.Dir(sock)); err != nil || ds.Mode().Perm() != 0o700 {
		t.Fatalf("socket dir %v %v", ds, err)
	}
	resp, err := unixClient(sock).Get("http://debug/debug/mem")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("debug/mem: %v %v", resp, err)
	}
	resp.Body.Close()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sock); err == nil {
		t.Error("socket file left behind after shutdown")
	}
}

func TestDebugSocketDirRules(t *testing.T) {
	base := sockDir(t)
	// A group/world accessible directory is refused.
	open := filepath.Join(base, "open")
	os.Mkdir(open, 0o755)
	os.Chmod(open, 0o755)
	if _, err := listenPrivateSocket(filepath.Join(open, "d.sock")); err == nil {
		t.Error("0755 directory accepted")
	}
	// A regular file at the socket path is not replaced.
	priv := filepath.Join(base, "priv")
	os.Mkdir(priv, 0o700)
	os.WriteFile(filepath.Join(priv, "d.sock"), []byte("x"), 0o600)
	if _, err := listenPrivateSocket(filepath.Join(priv, "d.sock")); err == nil {
		t.Error("a regular file was replaced")
	}
	// A stale socket from a crash is replaced.
	os.Remove(filepath.Join(priv, "d.sock"))
	stale, _ := net.Listen("unix", filepath.Join(priv, "d.sock"))
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()
	ln, err := listenPrivateSocket(filepath.Join(priv, "d.sock"))
	if err != nil {
		t.Fatalf("stale socket: %v", err)
	}
	ln.Close()
	if _, err := listenPrivateSocket("relative.sock"); err == nil {
		t.Error("relative path accepted")
	}
}

func TestServerWithProxy(t *testing.T) {
	listen, httpsAddr := testbinFree(t), testbinFree(t)
	addrs, stop := startServer(t, serverConfig{Data: newData(t), ControlSocket: shortSock(t), Listen: listen, HTTPSListen: httpsAddr, Proxy: true})
	if addrs.Listen != listen || addrs.HTTPS != httpsAddr {
		t.Fatalf("addrs = %+v", addrs)
	}
	c := insecureClient()
	for _, p := range []string{"/", "/healthz"} {
		resp, err := c.Get("https://" + httpsAddr + p)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("GET %s via the HTTPS panel: %v %v", p, resp, err)
		}
		resp.Body.Close()
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get("https://" + httpsAddr + "/"); err == nil {
		t.Error("proxy still listening after shutdown")
	}
	c.CloseIdleConnections()
}

// insecureClient talks HTTPS to the self-signed panel and never follows a redirect.
func insecureClient() *http.Client {
	return &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func testbinFree(t *testing.T) string {
	t.Helper()
	for {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		a := ln.Addr().String()
		ln.Close()
		// The system can offer a port again as soon as it is closed; a server refuses the same
		// address for two listeners (seen in CI).
		if _, used := freeGiven.LoadOrStore(a, true); !used {
			return a
		}
	}
}

// freeGiven holds the addresses testbinFree has handed out in this run.
var freeGiven sync.Map

// enrollAgent adds name to the running server's registry and enrolls an agent for it over the
// real agent listener. It returns the agent's certificate.
func enrollAgent(t *testing.T, addrs serverAddrs, name string) *tls.Certificate {
	t.Helper()
	add, err := addrs.servers.Add(context.Background(), name, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	if _, err := agent.Enroll(context.Background(), agent.EnrollConfig{URL: "wss://" + addrs.Agent + "/agent/connect", CAFingerprint: addrs.CAFingerprint,
		Token: add.Token, Data: data, Euid: os.Geteuid()}); err != nil {
		t.Fatal(err)
	}
	cert, _, err := agent.LoadIdentity(data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestServerHubLocalAndRemoteAgentsOverTLS(t *testing.T) {
	sock := filepath.Join(sockDir(t), "d.sock")
	data := newData(t)
	addrs, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t), DebugSocket: sock,
		AgentListen: "127.0.0.1:0", AgentSANs: []string{"127.0.0.1"}})
	if addrs.Agent == "" || !strings.HasPrefix(addrs.CAFingerprint, "sha256:") {
		t.Fatalf("agent listener not reported: %+v", addrs)
	}
	dc := unixClient(sock)
	list := func() string {
		resp, err := dc.Get("http://debug/debug/agents")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	waitFor := func(sub string) {
		t.Helper()
		for i := 0; i < 100; i++ {
			if strings.Contains(list(), sub) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("agents list never contained %s: %s", sub, list())
	}
	waitFor(`"local"`) // in-process agent registered over the in-memory pipe

	// Plaintext HTTP and a wrong CA pin never create a session.
	// (Go answers a plaintext request on a TLS port with a bare 400.)
	if resp, err := http.Get("http://" + addrs.Agent + "/agent/connect"); err == nil {
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("plaintext HTTP on the TLS listener got %d, want 400", resp.StatusCode)
		}
	}
	badFP := "sha256:" + strings.Repeat("00", 32)
	ctxBad, cancelBad := context.WithTimeout(context.Background(), 2*time.Second)
	wrongPinCert := enrollAgent(t, addrs, "wrongpin")
	_ = agent.RunClient(ctxBad, agent.ClientConfig{URL: "wss://" + addrs.Agent + "/agent/connect", CAFingerprint: badFP, Cert: wrongPinCert, ID: "wrongpin",
		Logs: noLogs{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	cancelBad()
	if strings.Contains(list(), "wrongpin") {
		t.Fatal("agent with the wrong CA pin connected")
	}

	remoteCert := enrollAgent(t, addrs, "remote1")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = agent.RunClient(ctx, agent.ClientConfig{URL: "wss://" + addrs.Agent + "/agent/connect", CAFingerprint: addrs.CAFingerprint,
			Cert: remoteCert, ID: "remote1", Logs: noLogs{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	}()
	defer func() { cancel(); <-done }()
	waitFor(`"remote1"`)

	// Shutdown must complete promptly even with a hijacked WebSocket session open.
	t0 := time.Now()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 5*time.Second {
		t.Fatalf("shutdown with a connected agent took %v", d)
	}
}

// /agent/connect is not served on the control-plane listener (and so not by
// Caddy on :80): it answers 404, not the SPA fallback.
func TestAgentConnectIs404OnControlPlaneAndProxy(t *testing.T) {
	listen, httpsAddr := testbinFree(t), testbinFree(t)
	addrs, stop := startServer(t, serverConfig{Data: newData(t), ControlSocket: shortSock(t), Listen: listen, HTTPSListen: httpsAddr, Proxy: true,
		AgentListen: "127.0.0.1:0", AgentSANs: []string{"127.0.0.1"}})
	get := map[string]func(string) (*http.Response, error){
		"control socket": func(p string) (*http.Response, error) { return cpGet(addrs.Control, p) },
		"proxy :443":     func(p string) (*http.Response, error) { return insecureClient().Get("https://" + httpsAddr + p) },
	}
	for name, do := range get {
		for _, p := range []string{"/agent/connect", "/agent/", "/agent/anything"} {
			resp, err := do(p)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("GET %s on the %s = %d, want 404", p, name, resp.StatusCode)
			}
		}
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// The 5th concurrent TCP connection from one IP to the agent listener is closed
// by the server in Accept (before any TLS work); the other four stay open.
func TestAgentListenerPerIPConnectionCap(t *testing.T) {
	addrs, stop := startServer(t, serverConfig{Data: newData(t), ControlSocket: shortSock(t),
		AgentListen: "127.0.0.1:0", AgentSANs: []string{"127.0.0.1"}})
	var conns []net.Conn
	for i := 0; i < agentMaxConnsPerIP+1; i++ {
		c, err := net.Dial("tcp", addrs.Agent)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		conns = append(conns, c)
	}
	closed := 0
	for _, c := range conns {
		c.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		if _, err := c.Read(make([]byte, 1)); err != nil {
			if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
				closed++
			}
		}
	}
	if closed != 1 {
		t.Errorf("connections closed by the server = %d, want exactly 1", closed)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestAgentMaxSessionsFlag(t *testing.T) {
	var buf bytes.Buffer
	c, err := parseServerFlags(nil, &buf)
	if err != nil || c.AgentMaxSessions != 16 {
		t.Fatalf("default: %+v %v", c, err)
	}
	if c, err = parseServerFlags([]string{"--agent-max-sessions", "3"}, &buf); err != nil || c.AgentMaxSessions != 3 {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []string{"0", "-1"} {
		if _, err := parseServerFlags([]string{"--agent-max-sessions", bad}, &buf); err == nil {
			t.Errorf("--agent-max-sessions %s accepted", bad)
		}
	}
}

func TestAgentListenNeedsSANAndToken(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	// No SAN: refuses to start, and nothing is bound.
	err := runServer(context.Background(), serverConfig{Data: newData(t), ControlSocket: shortSock(t), AgentListen: "127.0.0.1:0"}, quiet, nil)
	if err == nil || !strings.Contains(err.Error(), "--agent-san") {
		t.Fatalf("agent-listen without SAN: %v", err)
	}
	// SAN without a listener is a mistake, not silently ignored.
	err = runServer(context.Background(), serverConfig{Data: newData(t), ControlSocket: shortSock(t), AgentSANs: []string{"x.example"}}, quiet, nil)
	if err == nil || !strings.Contains(err.Error(), "--agent-listen") {
		t.Fatalf("agent-san without listen: %v", err)
	}
	// Bad listen address / bad SAN.
	for _, c := range []serverConfig{
		{AgentListen: "nope", AgentSANs: []string{"x.example"}},
		{AgentListen: "127.0.0.1:0", AgentSANs: []string{"bad name"}},
	} {
		c.Data, c.ControlSocket = newData(t), shortSock(t)
		if err := runServer(context.Background(), c, quiet, nil); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
}

// TestServerStartsWithOldTokenFlagAndWarns: an existing unit or server.env that still passes
// --agent-token-file, sets SD_AGENT_TOKEN or leaves DATA/agent.token behind starts as before.
// One warning names what is left; the files are never opened and nothing of them is logged
// (plan 0031 D13).
func TestServerStartsWithOldTokenFlagAndWarns(t *testing.T) {
	data := newData(t)
	const leftover = "LEFTOVER-agent-token-content-0123456789abcdef"
	if err := os.WriteFile(filepath.Join(data, "agent.token"), []byte(leftover+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SD_AGENT_TOKEN", "an-old-env-token-0123456789abcdefghijklmnop")
	var logs lockedBuf
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan serverAddrs, 1)
	done := make(chan error, 1)
	go func() {
		done <- runServer(ctx, serverConfig{Data: data, ControlSocket: shortSock(t), AgentTokenFile: "/nonexistent/old-token-file",
			AgentListen: "127.0.0.1:0", AgentSANs: []string{"127.0.0.1"}}, slog.New(slog.NewTextHandler(&logs, nil)), func(a serverAddrs) { ready <- a })
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("the server did not start: %v", err)
	case <-time.After(startWait):
		t.Fatal("not ready")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if n := strings.Count(out, "the shared agent token was removed"); n != 1 {
		t.Fatalf("%d warnings, want 1:\n%s", n, out)
	}
	for _, want := range []string{"--agent-token-file", "SD_AGENT_TOKEN", "DATA/agent.token", "no longer used"} {
		if !strings.Contains(out, want) {
			t.Errorf("the warning lacks %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{leftover, "an-old-env-token", "/nonexistent/old-token-file"} {
		if strings.Contains(out, secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
	// Nothing was rewritten or generated.
	if b, _ := os.ReadFile(filepath.Join(data, "agent.token")); strings.TrimSpace(string(b)) != leftover {
		t.Error("the leftover file was changed")
	}
	// Without any of the three there is no warning.
	t.Setenv("SD_AGENT_TOKEN", "")
	if got := legacyAgentTokenSources("", "", t.TempDir()); len(got) != 0 {
		t.Errorf("sources %v", got)
	}
}

// The server no longer makes DATA/agent.token; the CA files are still private.
func TestNoAgentTokenFileIsGenerated(t *testing.T) {
	data := newData(t)
	var logs bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan serverAddrs, 1)
	done := make(chan error, 1)
	go func() {
		done <- runServer(ctx, serverConfig{Data: data, ControlSocket: shortSock(t), AgentListen: "127.0.0.1:0", AgentSANs: []string{"127.0.0.1"}},
			slog.New(slog.NewTextHandler(&logs, nil)), func(a serverAddrs) { ready <- a })
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(startWait):
		t.Fatal("not ready")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(data, "agent.token")); err == nil {
		t.Error("the server generated an agent token file")
	}
	if strings.Contains(logs.String(), "shared agent token") {
		t.Errorf("a warning without anything to warn about: %s", logs.String())
	}
	for _, name := range []string{"pki/ca.key", "pki/hub.pem"} {
		if st, err := os.Stat(filepath.Join(data, name)); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", name, st, err)
		}
	}
}

func newData(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// A clean stop leaves no unmerged write-ahead log: every start-up goroutine that uses
// the store (the follow-up of interrupted backups, the BuildKit sweep, the scheduler's
// first queueing) is joined before the store's final close. Stopped right after it is
// ready, many times, the server must always leave a database OpenReadOnly can read.
func TestCleanStopLeavesNoUnmergedWAL(t *testing.T) {
	if testing.Short() {
		t.Skip("starts the server 40 times")
	}
	data := newData(t)
	for i := range 40 {
		_, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t)})
		if err := stop(); err != nil {
			t.Fatalf("stop %d: %v", i, err)
		}
		ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{})
		if err != nil {
			t.Fatalf("after stop %d: %v", i, err)
		}
		ro.Close()
	}
}
