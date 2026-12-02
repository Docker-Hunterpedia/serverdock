package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A local Pebble (a test ACME CA) for the tests that need real issuance. It is
// not part of CI yet: step 11 adds the pinned container harness. These tests
// skip, with the reason, unless all of PEBBLE_BIN, CHALLTESTSRV_BIN and
// PEBBLE_CERTS are set (a directory with Pebble's test cert.pem, key.pem and
// pebble.minica.pem). Build them from the module cache source go.sum already
// pins, as spike/m4a/README.md says.

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type pebble struct {
	t       *testing.T
	log     *syncBuf
	dirURL  string
	root    string // pebble.minica.pem
	chalMgm string
}

type pebbleOpts struct {
	validity   int // seconds; 0 = 90 days
	httpPort   int // where Pebble's HTTP-01 validation connects
	tlsPort    int // where Pebble's TLS-ALPN-01 validation connects
	retryAfter int
}

func needPebble(t *testing.T) (pebbleBin, chalBin, certs string) {
	t.Helper()
	pebbleBin, chalBin, certs = os.Getenv("PEBBLE_BIN"), os.Getenv("CHALLTESTSRV_BIN"), os.Getenv("PEBBLE_CERTS")
	if pebbleBin == "" || chalBin == "" || certs == "" {
		t.Skip("Pebble is not available: set PEBBLE_BIN, CHALLTESTSRV_BIN and PEBBLE_CERTS (CI gets the pinned image in plan 0006 step 11)")
	}
	return
}

func startPebble(t *testing.T, o pebbleOpts) *pebble {
	t.Helper()
	pebbleBin, chalBin, certs := needPebble(t)
	dir := t.TempDir()
	api, mgmt, dns, chal := freePort(t), freePort(t), freePort(t), freePort(t)
	if o.retryAfter == 0 {
		o.retryAfter = 1
	}
	validity := 7776000
	if o.validity > 0 {
		validity = o.validity
	}
	cfg := map[string]any{"pebble": map[string]any{
		"listenAddress":                  fmt.Sprintf("127.0.0.1:%d", api),
		"managementListenAddress":        fmt.Sprintf("127.0.0.1:%d", mgmt),
		"certificate":                    filepath.Join(certs, "cert.pem"),
		"privateKey":                     filepath.Join(certs, "key.pem"),
		"httpPort":                       o.httpPort,
		"tlsPort":                        o.tlsPort,
		"ocspResponderURL":               "",
		"externalAccountBindingRequired": false,
		"retryAfter":                     map[string]any{"authz": o.retryAfter, "order": o.retryAfter},
		"keyAlgorithm":                   "ecdsa",
		"profiles":                       map[string]any{"default": map[string]any{"description": "d", "validityPeriod": validity}},
	}}
	b, _ := json.Marshal(cfg)
	cfgPath := filepath.Join(dir, "pebble.json")
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	p := &pebble{t: t, log: &syncBuf{}, root: filepath.Join(certs, "pebble.minica.pem"),
		dirURL: fmt.Sprintf("https://localhost:%d/dir", api), chalMgm: fmt.Sprintf("127.0.0.1:%d", chal)}
	args := []string{"-http01", "", "-https01", "", "-tlsalpn01", "", "-doh", "",
		"-dnsserver", fmt.Sprintf("127.0.0.1:%d", dns), "-management", p.chalMgm}
	if ln, err := net.Listen("tcp6", "[::1]:0"); err != nil {
		// No IPv6 on this host: do not hand Pebble a default AAAA record (::1) it cannot reach.
		args = append(args, "-defaultIPv6", "")
	} else {
		ln.Close()
	}
	cs := exec.Command(chalBin, args...)
	cs.Stdout, cs.Stderr = io.Discard, io.Discard
	if err := cs.Start(); err != nil {
		t.Fatal(err)
	}
	pb := exec.Command(pebbleBin, "-config", cfgPath, "-dnsserver", fmt.Sprintf("127.0.0.1:%d", dns))
	pb.Env = append(os.Environ(), "PEBBLE_VA_NOSLEEP=1", "PEBBLE_WFE_NONCEREJECT=0", "PEBBLE_AUTHZREUSE=0")
	pb.Stdout, pb.Stderr = p.log, p.log
	if err := pb.Start(); err != nil {
		_ = cs.Process.Kill()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = pb.Process.Kill()
		_ = cs.Process.Kill()
		_ = pb.Wait()
		_ = cs.Wait()
	})
	waitDial(t, fmt.Sprintf("127.0.0.1:%d", api))
	waitDial(t, p.chalMgm)
	return p
}

func waitDial(t *testing.T, addr string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond); err == nil {
			c.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s never opened", addr)
}

func (p *pebble) mgmt(path string, body map[string]any) {
	p.t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post("http://"+p.chalMgm+"/"+path, "application/json", bytes.NewReader(b))
	if err != nil {
		p.t.Fatal(err)
	}
	resp.Body.Close()
}

// unreachable makes host resolve to addresses nothing listens on, so every
// validation fails with a connection problem.
func (p *pebble) unreachable(host string) {
	p.mgmt("add-aaaa", map[string]any{"host": host, "addresses": []string{"::2"}})
	p.mgmt("add-a", map[string]any{"host": host, "addresses": []string{"127.0.0.2"}})
}

func (p *pebble) count(sub string) int { return strings.Count(p.log.String(), sub) }
func (p *pebble) issued() int          { return p.count("Issued certificate serial") }
func (p *pebble) invalid() int         { return p.count("set INVALID") }
