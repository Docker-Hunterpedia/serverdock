//go:build m4aspike

package m4a

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
)

// V15: ports (plain HTTP) and domains (TLS) in one server; and one reverse_proxy
// shared by the panel (unix socket) and an app (tcp) in the TLS server.
func TestV15OneServerOneReverseProxy(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	// upstreams
	tcpLn, _ := net.Listen("tcp", "127.0.0.1:0")
	sock := filepath.Join(t.TempDir(), "cp.sock")
	unixLn, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	for name, ln := range map[string]net.Listener{"app-tcp": tcpLn, "panel-unix": unixLn} {
		name, ln := name, ln
		go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, name) }))
	}
	t.Cleanup(func() { tcpLn.Close(); unixLn.Close() })

	const mixed = 28090
	mixedPlain := mixed
	mixedTLS := mixed + 1
	cfgMixed := func(servers m) {
		servers["mixed"] = m{"listen": []string{fmt.Sprintf(":%d", mixedPlain), fmt.Sprintf(":%d", mixedTLS)}, "automatic_https": m{"disable": true},
			"tls_connection_policies": []m{{"default_sni": "localhost", "fallback_sni": "localhost"}},
			"routes":                  []m{{"handle": []m{{"handler": "static_response", "body": "mixed"}}}}}
	}
	if _, err := s.load(cfgOpts{Storage: filepath.Join(s.dir, "caddy"), ExtraHTTP: cfgMixed}); err != nil {
		t.Logf("V15a: Caddy refuses plain and TLS listeners in one server at load: %v", err)
	} else {
		get := func(url string) string {
			c := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
			r, err := c.Get(url)
			if err != nil {
				return "ERR " + err.Error()
			}
			defer r.Body.Close()
			b, _ := io.ReadAll(r.Body)
			return string(b)
		}
		t.Logf("V15a plain GET on the server's first listener: %q", get(fmt.Sprintf("http://127.0.0.1:%d/", mixedPlain)))
		t.Logf("V15a https GET on the second listener:        %q", get(fmt.Sprintf("https://127.0.0.1:%d/", mixedTLS)))
	}

	// V15b: one reverse_proxy, dial {http.vars.sd_upstream}, set per route by a vars handler
	rp := m{"handler": "reverse_proxy", "upstreams": []m{{"dial": "{http.vars.sd_upstream}"}},
		"transport": m{"protocol": "http", "network_proxy": m{"from": "none"}}}
	shared := func(servers m) {
		https := servers["https"].(m)
		https["routes"] = []m{
			{"match": []m{{"host": []string{"127.0.0.1", "localhost"}}}, "handle": []m{
				{"handler": "vars", "sd_upstream": "unix/" + sock}, rp}, "terminal": true},
			{"handle": []m{{"handler": "vars", "sd_upstream": tcpLn.Addr().String()}, rp}},
		}
	}
	d, err := s.load(cfgOpts{Storage: filepath.Join(s.dir, "caddy"), ExtraHTTP: shared})
	if err != nil {
		t.Fatalf("V15b: load: %v (%v)", err, d)
	}
	hc := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"}}}
	for _, host := range []string{"127.0.0.1", "app.example.com"} {
		req, _ := http.NewRequestWithContext(context.Background(), "GET", fmt.Sprintf("https://127.0.0.1:%d/", httpsPort), nil)
		req.Host = host
		r, err := hc.Do(req)
		if err != nil {
			t.Logf("V15b Host=%s: ERR %v", host, err)
			continue
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		t.Logf("V15b Host=%-16s -> %d %q (one reverse_proxy, dial {http.vars.sd_upstream}, unix socket and tcp)", host, r.StatusCode, b)
	}
	_ = os.Remove
	_ = caddy.Version
}

// V17: Go's wildcard TCP listener is dual-stack (IPV6_V6ONLY=0), checked on the socket.
func TestV17WildcardListenerDualStack(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	rc, _ := ln.(*net.TCPListener).SyscallConn()
	var v6only int
	var gerr error
	rc.Control(func(fd uintptr) {
		v6only, gerr = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY)
	})
	port := ln.Addr().(*net.TCPAddr).Port
	t.Logf("V17 %s/%s: listener %s IPV6_V6ONLY=%d (err=%v)", runtime.GOOS, runtime.GOARCH, ln.Addr(), v6only, gerr)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	for _, a := range []string{"127.0.0.1", "[::1]"} {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", a, port), time.Second)
		if err == nil {
			c.Close()
		}
		t.Logf("V17 dial %s: err=%v", a, err)
	}
	if v6only != 0 {
		t.Errorf("IPV6_V6ONLY=%d", v6only)
	}
}
