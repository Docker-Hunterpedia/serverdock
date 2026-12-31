package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/coder/websocket"
)

// Caddy keeps global state, so tests here must not run in parallel.

// freeAddr is 127.0.0.1 with a port from freePort (below the ephemeral range, never repeated).
func freeAddr(t *testing.T) string {
	t.Helper()
	return "127.0.0.1:" + strconv.Itoa(freePort(t))
}

func hostPort(s *httptest.Server) string { return strings.TrimPrefix(s.URL, "http://") }

// freshConn opens a new connection for every request. A kept-alive connection belongs to the
// server that accepted it, so right after a reload it can still be answered by the old config
// while that server drains; a visitor's next connection is what the test means to check.
var freshConn = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

func body(t *testing.T, url string) string {
	t.Helper()
	var last error
	for i := 0; i < 50; i++ {
		resp, err := freshConn.Get(url)
		if err == nil {
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return string(b)
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("GET %s: %v", url, last)
	return ""
}

func TestBuildConfig(t *testing.T) {
	b, err := BuildConfig(Config{DataDir: "/data", Listen: ":80", Upstream: "127.0.0.1:7070"})
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["admin"].(map[string]any)["disabled"] != true {
		t.Error("admin not disabled")
	}
	st := cfg["storage"].(map[string]any)
	if st["module"] != "file_system" || st["root"] != "/data/caddy" {
		t.Errorf("storage: %v", st)
	}
	cfgAdmin := cfg["admin"].(map[string]any)
	if cfgAdmin["config"].(map[string]any)["persist"] != false {
		t.Error("admin.config.persist must be false")
	}
	s := string(b)
	for _, want := range []string{`"grace_period":"10s"`, `"automatic_https":{"disable":true}`, `"read_header_timeout":"10s"`, `"idle_timeout":"2m"`, `"max_header_bytes":65536`, `"dial":"127.0.0.1:7070"`} {
		if !strings.Contains(s, want) {
			t.Errorf("config missing %s", want)
		}
	}
	// The agent route and its stream_close_delay are gone: the hub serves
	// /agent/connect on its own TLS listener (ADR 0009).
	for _, gone := range []string{"/agent/connect", "stream_close_delay", "flush_interval"} {
		if strings.Contains(s, gone) {
			t.Errorf("config still contains %q", gone)
		}
	}
}

func TestLoadDoesNotAutosave(t *testing.T) {
	before, beforeErr := os.Stat(caddy.ConfigAutosavePath)
	addr := freeAddr(t)
	up := httptest.NewServer(http.NotFoundHandler())
	defer up.Close()
	if err := Load(Config{DataDir: t.TempDir(), Listen: addr, Upstream: hostPort(up)}); err != nil {
		t.Fatal(err)
	}
	defer Stop()
	after, afterErr := os.Stat(caddy.ConfigAutosavePath)
	if (beforeErr == nil) != (afterErr == nil) || (beforeErr == nil && !before.ModTime().Equal(after.ModTime())) {
		t.Fatalf("autosave file touched at %s (before %v, after %v)", caddy.ConfigAutosavePath, beforeErr, afterErr)
	}
}

func TestBuildConfigValidation(t *testing.T) {
	bad := []Config{
		{Listen: ":80", Upstream: "127.0.0.1:1"},
		{DataDir: "/d", Listen: "80", Upstream: "127.0.0.1:1"},
		{DataDir: "/d", Listen: ":0", Upstream: "127.0.0.1:1"},
		{DataDir: "/d", Listen: ":80", Upstream: "nohost"},
	}
	for _, c := range bad {
		if _, err := BuildConfig(c); err == nil {
			t.Errorf("expected error for %+v", c)
		}
	}
}

func TestProxyServesSPAWebSocketAndReload(t *testing.T) {
	// Upstream 1: SPA + WebSocket echo at /agent/connect.
	mux := http.NewServeMux()
	mux.HandleFunc("/agent/connect", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		typ, msg, err := c.Read(ctx)
		if err != nil {
			return
		}
		_ = c.Write(ctx, typ, append([]byte("echo:"), msg...))
		c.Close(websocket.StatusNormalClosure, "")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "SPA-ONE ", r.URL.Path)
	})
	up1 := httptest.NewServer(mux)
	defer up1.Close()
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "SPA-TWO ", r.URL.Path)
	}))
	defer up2.Close()

	dir := t.TempDir()
	addr := freeAddr(t)
	cfg := Config{DataDir: dir, Listen: addr, Upstream: hostPort(up1)}
	if err := Load(cfg); err != nil {
		t.Fatalf("first Load: %v", err)
	}
	t.Cleanup(func() { Stop() })

	// SPA through the proxy.
	if got := body(t, "http://"+addr+"/some/route"); got != "SPA-ONE /some/route" {
		t.Fatalf("SPA via proxy: %q", got)
	}

	// A WebSocket upgrade passes through the proxy (future panel sockets).
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://"+addr+"/agent/connect", nil)
	if err != nil {
		t.Fatalf("websocket dial through proxy: %v", err)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	_, msg, err := c.Read(ctx)
	if err != nil || string(msg) != "echo:hi" {
		t.Fatalf("websocket echo: %q %v", msg, err)
	}
	c.CloseNow()

	// SECOND caddy.Load in-process with admin disabled: change the upstream.
	cfg.Upstream = hostPort(up2)
	if err := Load(cfg); err != nil {
		t.Fatalf("second Load (reload with admin disabled): %v", err)
	}
	if got := body(t, "http://"+addr+"/after"); got != "SPA-TWO /after" {
		t.Fatalf("after reload: %q", got)
	}

	// A reload may also move the listener.
	addr2 := freeAddr(t)
	cfg.Listen = addr2
	if err := Load(cfg); err != nil {
		t.Fatalf("third Load (new listener): %v", err)
	}
	if got := body(t, "http://"+addr2+"/moved"); got != "SPA-TWO /moved" {
		t.Fatalf("after listener move: %q", got)
	}
}

// The remote agent's own Caddy config must not change when the server learns to
// proxy to a unix socket: this golden was generated before that change (plan
// 0003, M2 step 2; the S4 footprint depends on it).
func TestAgentBuildConfigGolden(t *testing.T) {
	b, err := BuildConfig(Config{DataDir: "/data", Listen: ":8080", Upstream: "sdbench-srv:80"})
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := json.Indent(&got, b, "", "  "); err != nil {
		t.Fatal(err)
	}
	got.WriteByte('\n')
	want, err := os.ReadFile("testdata/agent_config.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Fatalf("agent proxy config changed:\n%s", got.String())
	}
}

func TestUnixUpstreamConfig(t *testing.T) {
	up := UnixUpstream("/var/lib/serverdock/run/cp.sock")
	if up != "unix//var/lib/serverdock/run/cp.sock" {
		t.Fatal(up)
	}
	b, err := BuildConfig(Config{DataDir: "/data", Listen: ":80", Upstream: up})
	if err != nil || !strings.Contains(string(b), `"dial":"unix//var/lib/serverdock/run/cp.sock"`) {
		t.Fatalf("%s %v", b, err)
	}
	for _, bad := range []string{"unix/relative.sock", "unix/"} {
		if _, err := BuildConfig(Config{DataDir: "/data", Listen: ":80", Upstream: bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPanelConfig(t *testing.T) {
	build := func(https string) map[string]any {
		b, err := BuildConfig(Config{DataDir: "/data", Listen: ":80", Upstream: UnixUpstream("/data/run/cp.sock"),
			Panel: &Panel{Listen: https, CertFile: "/data/pki/panel.pem"}})
		if err != nil {
			t.Fatal(err)
		}
		var cfg map[string]any
		if err := json.Unmarshal(b, &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := build(":443")
	apps := cfg["apps"].(map[string]any)
	servers := apps["http"].(map[string]any)["servers"].(map[string]any)
	panel, main := servers["panel"].(map[string]any), servers["main"].(map[string]any)

	// :443: TLS policy with both SNI defaults, limits, automatic HTTPS off, proxied to the socket.
	pol := panel["tls_connection_policies"].([]any)[0].(map[string]any)
	if pol["default_sni"] != "localhost" || pol["fallback_sni"] != "localhost" || pol["protocol_min"] != "tls1.2" {
		t.Errorf("policy %v", pol)
	}
	if panel["listen"].([]any)[0] != ":443" || panel["read_header_timeout"] != "10s" || panel["idle_timeout"] != "2m" || panel["max_header_bytes"] != float64(64<<10) {
		t.Errorf("panel server %v", panel)
	}
	if panel["automatic_https"].(map[string]any)["disable"] != true {
		t.Error("automatic https is on")
	}
	handle := panel["routes"].([]any)[0].(map[string]any)["handle"].([]any)
	if handle[0].(map[string]any)["handler"] != connHandlerName {
		t.Errorf("the panel does not record when a connection was accepted: %v", handle[0])
	}
	h := handle[1].(map[string]any)
	if h["handler"] != "reverse_proxy" || h["upstreams"].([]any)[0].(map[string]any)["dial"] != "unix//data/run/cp.sock" {
		t.Errorf("panel handler %v", h)
	}
	tls := apps["tls"].(map[string]any)
	lf := tls["certificates"].(map[string]any)["load_files"].([]any)[0].(map[string]any)
	if lf["certificate"] != "/data/pki/panel.pem" || lf["key"] != "/data/pki/panel.pem" || tls["disable_ocsp_stapling"] != true {
		t.Errorf("tls app %v", tls)
	}
	// No managed certificates, so no storage clean-up pass.
	if tls["disable_storage_clean"] != true {
		t.Errorf("tls app %v: storage clean is on", tls)
	}
	// HTTP/1.1 and HTTP/2 only: no HTTP/3 (no UDP listener, no Alt-Svc).
	if got := panel["protocols"].([]any); len(got) != 2 || got[0] != "h1" || got[1] != "h2" {
		t.Errorf("panel protocols %v, want [h1 h2]", got)
	}
	if _, ok := main["protocols"]; ok {
		t.Error(":80 sets protocols; it is plain HTTP and needs none")
	}

	// :80: one route, the serverdock_http handler (M4a step 4: the redirects are Go
	// code now, tested through a real listener in http_test.go); never a reverse
	// proxy. Caddy logs at WARN.
	routes := main["routes"].([]any)
	if len(routes) != 1 {
		t.Fatalf("main routes %v", routes)
	}
	hh := routes[0].(map[string]any)["handle"].([]any)[0].(map[string]any)
	if hh["handler"] != "serverdock_http" || hh["https_port"] != nil {
		t.Errorf(":80 handler %v", hh)
	}
	if strings.Contains(string(mustJSON(t, main)), "reverse_proxy") {
		t.Error(":80 reaches the control plane")
	}
	if cfg["logging"].(map[string]any)["logs"].(map[string]any)["default"].(map[string]any)["level"] != "WARN" {
		t.Error("Caddy is not at WARN")
	}

	// A non-443 HTTPS port is part of Location (the handler gets it).
	hh = build("127.0.0.1:8443")["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)["main"].(map[string]any)["routes"].([]any)[0].(map[string]any)["handle"].([]any)[0].(map[string]any)
	if hh["https_port"] != ":8443" {
		t.Errorf("https_port %v", hh)
	}

	for _, bad := range []Config{
		{DataDir: "/d", Listen: ":80", Upstream: "127.0.0.1:1", Panel: &Panel{Listen: "nope", CertFile: "/x"}},
		{DataDir: "/d", Listen: ":80", Upstream: "127.0.0.1:1", Panel: &Panel{Listen: ":443", CertFile: "relative.pem"}},
		{DataDir: "/d", Listen: ":80", Upstream: "127.0.0.1:1", Panel: &Panel{Listen: ":80", CertFile: "/x"}},
	} {
		if _, err := BuildConfig(bad); err == nil {
			t.Errorf("%+v accepted", bad.Panel)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProxyLogLevel(t *testing.T) {
	level := func(l string) any {
		b, err := BuildConfig(Config{DataDir: "/data", Listen: ":80", Upstream: "127.0.0.1:1", LogLevel: l})
		if err != nil {
			t.Fatal(err)
		}
		var cfg map[string]any
		json.Unmarshal(b, &cfg)
		return cfg["logging"].(map[string]any)["logs"].(map[string]any)["default"].(map[string]any)["level"]
	}
	for in, want := range map[string]string{"": "WARN", "DEBUG": "DEBUG", "INFO": "INFO", "ERROR": "ERROR", "warn": "WARN", "TRACE": "WARN", "debug": "WARN"} {
		if got := level(in); got != want {
			t.Errorf("%q: %v, want %s", in, got, want)
		}
	}
}
