package proxy

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// socketDo sends one request to the tunnel's socket, as cloudflared would.
func (s *site) socketDo(t *testing.T, host, path string, hdr map[string]string) (*http.Response, string, error) {
	t.Helper()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", datadir.TunnelSocket(s.cfg.DataDir))
	}}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequest("GET", "http://"+host+path, nil)
	req.Host = host
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	c := &http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b), nil
}

func tunnelDomains(upstream string) []Domain {
	return []Domain{
		{Host: "direct.example.com", Upstream: upstream},
		{Host: "tunnel.example.com", Upstream: upstream, Via: proxyspec.ViaTunnel},
		{Host: "moving.example.com", Upstream: upstream, Via: proxyspec.ViaMoving},
		{Host: "shut.example.com", Upstream: upstream, Via: proxyspec.ViaTunnel, Guard: 7, Closed: true},
		{Host: "*.wild.example.com", Upstream: upstream, Via: proxyspec.ViaTunnel},
		{Host: "off.wild.example.com", Block: true},
		{Host: "*.open.example.com", Upstream: upstream},
	}
}

func TestTunnelSocketServesOnlyTunnelNames(t *testing.T) {
	seen := make(chan http.Header, 16)
	app := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		_, _ = io.WriteString(w, "app:"+r.Host)
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = app.Serve(ln) }()
	t.Cleanup(func() { _ = app.Close() })

	s := newSite(t, TLSPart{}, nil)
	waitTickers(t, 1)
	part := TLSPart{Tunnel: true, PanelDomain: "panel.example.com", ACME: ACME{Issuer: IssuerInternal}, Domains: tunnelDomains(ln.Addr().String())}
	s.apply(t, Desired{TLS: part})
	// Tunnel only: the panel's ticker and the socket's.
	// (The :443 server's app proxy exists because of the domains.)
	waitTickers(t, 3)

	st, err := os.Lstat(datadir.TunnelSocket(s.cfg.DataDir))
	if err != nil || st.Mode()&os.ModeSocket == 0 || st.Mode().Perm() != 0o200 {
		t.Fatalf("socket: %v %v", st, err)
	}

	for _, c := range []struct {
		host string
		code int
	}{
		{"tunnel.example.com", 200},
		{"moving.example.com", 200},
		{"a.wild.example.com", 200},
		{"direct.example.com", 421},
		{"a.open.example.com", 421},
		{"panel.example.com", 421},
		{"panel.lan.example", 421},
		{"127.0.0.1", 421},
		{"localhost", 421},
		{"nobody.example.com", 421},
	} {
		resp, body, err := s.socketDo(t, c.host, "/x", map[string]string{"CF-Connecting-IP": "93.184.216.34"})
		if err != nil {
			t.Fatalf("%s: %v", c.host, err)
		}
		if resp.StatusCode != c.code {
			t.Errorf("%s: %d %q, want %d", c.host, resp.StatusCode, body, c.code)
		}
	}
	for len(seen) > 0 {
		h := <-seen
		if h.Get("X-Forwarded-For") != "93.184.216.34" || h.Get("X-Forwarded-Proto") != "https" || h.Get("X-Forwarded-Host") == "" {
			t.Errorf("headers to the app: %v", h)
		}
	}
	if s.cpHits.Load() != 0 {
		t.Error("the socket reached the control plane")
	}

	// A block row under a wildcard is "not running", and an app whose protection is closed
	// stays closed through the tunnel. Neither reaches the app.
	for host, want := range map[string]string{"off.wild.example.com": "not running", "shut.example.com": "closed until its protection rules"} {
		resp, body, err := s.socketDo(t, host, "/", map[string]string{"CF-Connecting-IP": "93.184.216.34"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 503 || !strings.Contains(body, want) {
			t.Errorf("%s through the tunnel: %d %q", host, resp.StatusCode, body)
		}
	}

	// A visitor who used plain http is sent to https; the app sees nothing.
	for len(seen) > 0 {
		<-seen
	}
	resp, _, err := s.socketDo(t, "tunnel.example.com", "/p%20q?x=1", map[string]string{"X-Forwarded-Proto": "http"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 308 || resp.Header.Get("Location") != "https://tunnel.example.com/p%20q?x=1" || len(seen) != 0 {
		t.Errorf("redirect: %d %q, app saw %d", resp.StatusCode, resp.Header.Get("Location"), len(seen))
	}
	// A name the socket does not serve is not redirected either.
	if resp, _, err = s.socketDo(t, "direct.example.com", "/", map[string]string{"X-Forwarded-Proto": "http"}); err != nil || resp.StatusCode != 421 {
		t.Errorf("direct name over http: %v %v", resp, err)
	}

	// All four: the panel, the public ports, :443 and the socket.
	s.apply(t, Desired{TLS: part, Routes: []AppRoute{{Port: freePort(t), Static: NotRunning()}}})
	waitTickers(t, 4)

	// Without a tunnel there is no socket and no extra ticker.
	part.Tunnel = false
	s.apply(t, Desired{TLS: part})
	waitTickers(t, 2)
	if _, _, err := s.socketDo(t, "tunnel.example.com", "/", nil); err == nil {
		t.Error("the socket still answers without a tunnel")
	}
	if _, err := os.Stat(filepath.Dir(datadir.TunnelSocket(s.cfg.DataDir))); err != nil {
		t.Error("the mounted directory was removed:", err)
	}
}

// A stale socket file (the process was killed, or the machine rebooted) does not stop the
// proxy from starting with the tunnel.
func TestTunnelServerStartsOverAStaleSocket(t *testing.T) {
	var sock string
	s := newSite(t, TLSPart{Tunnel: true, Domains: []Domain{{Host: "t.example.com", Via: proxyspec.ViaTunnel}}}, func(c *Config) {
		sock = datadir.TunnelSocket(c.DataDir)
		if err := (Config{DataDir: c.DataDir, TLS: TLSPart{Tunnel: true}}).prepareTunnel(); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		_ = ln.Close()
	})
	resp, _, err := s.socketDo(t, "t.example.com", "/", nil)
	if err != nil || resp.StatusCode != 503 {
		t.Fatalf("%v %v", resp, err)
	}
}

func TestTunnelServerOnlyWithATunnelAndAShortEnoughPath(t *testing.T) {
	id := func(x m) m { return x }
	c := Config{DataDir: "/var/lib/serverdock"}
	if c.tunnelServer(id) != nil {
		t.Error("a server without a tunnel")
	}
	c.TLS.Tunnel = true
	if c.tunnelServer(id) == nil {
		t.Error("no server with a tunnel")
	}
	c.DataDir = "/" + strings.Repeat("d", datadir.MaxSocketPath)
	if c.tunnelServer(id) != nil {
		t.Error("a socket path that cannot be bound would fail every site")
	}
}
