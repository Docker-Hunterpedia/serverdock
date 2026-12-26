// Package testpebble runs Pebble (a test ACME CA) and its challenge test server for the
// tests that need real issuance (plan 0006 step 11). Test-only: nothing outside
// *_test.go files imports it, and it adds nothing to the shipped binary.
package testpebble

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Pebble (a test ACME CA) for the tests that need real issuance (plan 0006 step 11).
// Two ways to run it, both test-only:
//
//   - binaries: PEBBLE_BIN, CHALLTESTSRV_BIN and PEBBLE_CERTS (a flat directory with
//     Pebble's test cert.pem, key.pem and pebble.minica.pem). CI extracts them from the
//     official images pinned by digest (.github/workflows/ci.yml, the pebble job);
//     spike/m4a/README.md says how to build them from the module cache.
//   - images: PEBBLE_IMAGE and CHALLTESTSRV_IMAGE (digest references) as well as
//     PEBBLE_CERTS. The two containers run on the host network, so Pebble's validations
//     reach the test's listeners on 127.0.0.1. When both are set the images are used.
//
// Every test that needs Pebble skips, with the reason, when neither is set.

type logEntry struct {
	at   time.Time
	text string
}

// syncBuf is Pebble's log: the text, and when each write (one log line) arrived.
type syncBuf struct {
	mu      sync.Mutex
	b       bytes.Buffer
	entries []logEntry
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, logEntry{time.Now(), string(p)})
	return s.b.Write(p)
}
func (s *syncBuf) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
func (s *syncBuf) lines() []logEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]logEntry(nil), s.entries...)
}

type Pebble struct {
	t       testing.TB
	log     *syncBuf
	DirURL  string
	Root    string // pebble.minica.pem
	ChalMgm string
	MgmtURL string // Pebble's management API (the root and intermediate certificates)
	DNS     string // the challenge DNS server Pebble resolves with
}

type Opts struct {
	Validity   int // seconds; 0 = 90 days
	HTTPPort   int // where Pebble's HTTP-01 validation connects
	TLSPort    int // where Pebble's TLS-ALPN-01 validation connects
	RetryAfter int
	// NoIPv6 starts the challenge DNS with no AAAA answer, so Pebble dials the IPv4 loopback even on a
	// host that has ::1 (it resolves AAAA first and does not fall back). For a test whose proxy listens
	// on 127.0.0.1 only (plan 0036 D4). Without it the answer is dropped only on a host with no IPv6.
	NoIPv6 bool
}

// Images are the digest references of the two images, when the tests are to use
// them (both set).
func Images() (pebbleImg, chalImg string) {
	pebbleImg, chalImg = os.Getenv("PEBBLE_IMAGE"), os.Getenv("CHALLTESTSRV_IMAGE")
	if pebbleImg == "" || chalImg == "" {
		return "", ""
	}
	return
}

// Required is true when the run must not skip a Pebble test (SD_PEBBLE_REQUIRED=1, set by
// the pebble CI job): a missing image, binary or certificate directory then fails the
// test instead of letting the job pass with nothing run.
func Required() bool { return os.Getenv("SD_PEBBLE_REQUIRED") == "1" }

// SkipOrFail skips the test, or fails it when Pebble is required.
func SkipOrFail(t testing.TB, msg string) {
	t.Helper()
	if Required() {
		t.Fatalf("required by SD_PEBBLE_REQUIRED=1, but: %s", msg)
	}
	t.Skip(msg)
}

func Need(t testing.TB) (pebbleBin, chalBin, certs string) {
	t.Helper()
	pebbleBin, chalBin, certs = os.Getenv("PEBBLE_BIN"), os.Getenv("CHALLTESTSRV_BIN"), os.Getenv("PEBBLE_CERTS")
	if img, _ := Images(); img != "" {
		if certs == "" {
			SkipOrFail(t, "Pebble images are set but PEBBLE_CERTS is not (the test root, pebble.minica.pem)")
		}
		return
	}
	if pebbleBin == "" || chalBin == "" || certs == "" {
		SkipOrFail(t, "Pebble is not available: set PEBBLE_BIN, CHALLTESTSRV_BIN and PEBBLE_CERTS, or PEBBLE_IMAGE, CHALLTESTSRV_IMAGE and PEBBLE_CERTS (the pebble CI job does)")
	}
	return
}

// Start runs Pebble and its challenge server until the test ends.
func Start(t testing.TB, o Opts) *Pebble {
	t.Helper()
	pebbleBin, chalBin, certs := Need(t)
	// A port is free only when it is picked: another process may take it before the child
	// binds it. For exactly that, and nothing else, the pair is started again on new ports.
	for attempt := 1; ; attempt++ {
		p, err := start(t, o, pebbleBin, chalBin, certs)
		switch {
		case err == nil:
			return p
		case !errors.Is(err, errPortTaken) || attempt == 3:
			t.Fatal(err)
		}
	}
}

var errPortTaken = errors.New("a port of Pebble or its challenge server was taken")

func start(t testing.TB, o Opts, pebbleBin, chalBin, certs string) (*Pebble, error) {
	t.Helper()
	dir := t.TempDir()
	ports := freePorts(t, 4, 2, o.HTTPPort, o.TLSPort)
	api, mgmt, dns, chal := ports[0], ports[1], ports[2], ports[3]
	if o.RetryAfter == 0 {
		o.RetryAfter = 1
	}
	validity := 7776000
	if o.Validity > 0 {
		validity = o.Validity
	}
	certFile, keyFile := filepath.Join(certs, "cert.pem"), filepath.Join(certs, "key.pem")
	pebbleImg, chalImg := Images()
	if pebbleImg != "" { // the image's own copy of the same test certificate
		certFile, keyFile = "/test/certs/localhost/cert.pem", "/test/certs/localhost/key.pem"
	}
	cfg := map[string]any{"pebble": map[string]any{
		"listenAddress":                  fmt.Sprintf("127.0.0.1:%d", api),
		"managementListenAddress":        fmt.Sprintf("127.0.0.1:%d", mgmt),
		"certificate":                    certFile,
		"privateKey":                     keyFile,
		"httpPort":                       o.HTTPPort,
		"tlsPort":                        o.TLSPort,
		"ocspResponderURL":               "",
		"externalAccountBindingRequired": false,
		"retryAfter":                     map[string]any{"authz": o.RetryAfter, "order": o.RetryAfter},
		"keyAlgorithm":                   "ecdsa",
		"profiles":                       map[string]any{"default": map[string]any{"description": "d", "validityPeriod": validity}},
	}}
	b, _ := json.Marshal(cfg)
	cfgPath := filepath.Join(dir, "pebble.json")
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	p := &Pebble{t: t, log: &syncBuf{}, Root: filepath.Join(certs, "pebble.minica.pem"),
		DirURL: fmt.Sprintf("https://localhost:%d/dir", api), ChalMgm: fmt.Sprintf("127.0.0.1:%d", chal),
		MgmtURL: fmt.Sprintf("https://localhost:%d", mgmt), DNS: fmt.Sprintf("127.0.0.1:%d", dns)}
	args := []string{"-http01", "", "-https01", "", "-tlsalpn01", "", "-doh", "",
		"-dnsserver", fmt.Sprintf("127.0.0.1:%d", dns), "-management", p.ChalMgm}
	// SD_PEBBLE_KEEP_IPV6=1 keeps the default AAAA answer (::1) even on a host with no IPv6,
	// to reproduce what a CI runner with ::1 does: Pebble resolves AAAA first and dials ONLY
	// the first address (va.go fetchHTTP, no fall-back to IPv4), so an IPv4-only listener fails.
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err == nil {
		ln.Close()
	}
	if o.NoIPv6 {
		args = append(args, "-defaultIPv6", "")
	} else if err != nil && os.Getenv("SD_PEBBLE_KEEP_IPV6") != "1" {
		// No IPv6 on this host: do not hand Pebble a default AAAA record (::1) it cannot reach.
		args = append(args, "-defaultIPv6", "")
	}
	var cs, pb *exec.Cmd
	var names []string // containers to remove at the end
	if pebbleImg != "" {
		suffix := make([]byte, 4)
		_, _ = rand.Read(suffix)
		csName, pbName := "sd-test-chal-"+hex.EncodeToString(suffix), "sd-test-pebble-"+hex.EncodeToString(suffix)
		names = []string{csName, pbName}
		cs = exec.Command("docker", append([]string{"run", "--rm", "--name", csName, "--network", "host", chalImg}, args...)...)
		pb = exec.Command("docker", "run", "--rm", "--name", pbName, "--network", "host",
			"-e", "PEBBLE_VA_NOSLEEP=1", "-e", "PEBBLE_WFE_NONCEREJECT=0", "-e", "PEBBLE_AUTHZREUSE=0", "-v", dir+":/cfg:ro",
			pebbleImg, "-config", "/cfg/pebble.json", "-dnsserver", fmt.Sprintf("127.0.0.1:%d", dns))
	} else {
		cs = exec.Command(chalBin, args...)
		pb = exec.Command(pebbleBin, "-config", cfgPath, "-dnsserver", fmt.Sprintf("127.0.0.1:%d", dns))
		pb.Env = append(os.Environ(), "PEBBLE_VA_NOSLEEP=1", "PEBBLE_WFE_NONCEREJECT=0", "PEBBLE_AUTHZREUSE=0")
	}
	chalLog := &syncBuf{}
	cs.Stdout, cs.Stderr = chalLog, chalLog
	pb.Stdout, pb.Stderr = p.log, p.log
	var running []*child
	stop := func() {
		for _, c := range running {
			_ = c.cmd.Process.Kill()
			<-c.done
		}
		for _, n := range names { // killing the docker client does not stop the container
			_ = exec.Command("docker", "rm", "-f", n).Run()
		}
	}
	for _, c := range []*child{{cmd: cs, out: chalLog}, {cmd: pb, out: p.log}} {
		if err := c.cmd.Start(); err != nil {
			stop()
			return nil, err
		}
		c.done = make(chan struct{})
		go func() {
			_ = c.cmd.Wait()
			close(c.done)
		}()
		running = append(running, c)
	}
	if err := p.waitReady(running); err != nil {
		stop()
		return nil, err
	}
	t.Cleanup(stop)
	return p, nil
}

type child struct {
	cmd  *exec.Cmd
	out  *syncBuf
	done chan struct{} // closed when it has exited
}

// waitReady waits until Pebble answers with its own certificate (another program that holds
// its port cannot) and the challenge server takes connections, both children still running.
func (p *Pebble) waitReady(running []*child) error {
	ca, err := os.ReadFile(p.Root)
	if err != nil {
		return err
	}
	trust := x509.NewCertPool()
	trust.AppendCertsFromPEM(ca)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: trust}, DisableKeepAlives: true}}
	var last error
	for i := 0; i < 300; i++ {
		for _, c := range running {
			// Read first: the challenge server keeps running when its DNS port is taken.
			if out := c.out.String(); strings.Contains(out, "address already in use") {
				return fmt.Errorf("%w: %s", errPortTaken, out)
			}
			select {
			case <-c.done:
				return fmt.Errorf("%s exited: %s", c.cmd.Path, c.out.String())
			default:
			}
		}
		resp, err := client.Get(p.DirURL)
		if err == nil {
			resp.Body.Close()
			var conn net.Conn
			if conn, err = net.DialTimeout("tcp", p.ChalMgm, 100*time.Millisecond); err == nil {
				conn.Close()
				return nil
			}
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("Pebble is not ready: %w", last)
}

func (p *Pebble) Mgmt(path string, body map[string]any) {
	p.t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post("http://"+p.ChalMgm+"/"+path, "application/json", bytes.NewReader(b))
	if err != nil {
		p.t.Fatal(err)
	}
	resp.Body.Close()
	// A redirect (a doubled slash is enough) may repeat the call as a GET without its body: the
	// record is then not set and nothing says so.
	if resp.StatusCode != http.StatusOK || resp.Request.Method != http.MethodPost {
		p.t.Fatalf("the challenge server did not take %s: %s after a %s", path, resp.Status, resp.Request.Method)
	}
}

// unreachable makes host resolve to addresses nothing listens on, so every
// validation fails with a connection problem.
func (p *Pebble) Unreachable(host string) {
	p.Mgmt("add-aaaa", map[string]any{"host": host, "addresses": []string{"::2"}})
	p.Mgmt("add-a", map[string]any{"host": host, "addresses": []string{"127.0.0.2"}})
}

// failedValidations is how many validations Pebble ran for the name. Every name the
// tests make fail fails every time, so each one is a failed validation of that
// identifier at the CA (plan 0006 V19: two per load restart, one per challenge type).
func (p *Pebble) FailedValidations(name string) int { return len(p.ValidationTimes(name)) }

// validationTimes are the arrival times of the validations Pebble started for name.
func (p *Pebble) ValidationTimes(name string) []time.Time {
	var out []time.Time
	want := fmt.Sprintf("Value:%q", name)
	for _, e := range p.log.lines() {
		if strings.Contains(e.text, "Pulled a task") && strings.Contains(e.text, want) {
			out = append(out, e.at)
		}
	}
	return out
}

// issuanceRoot fetches the root certificate Pebble issues under (not the test CA of its
// own TLS listener) and returns it as a pool: what the tests make "the system roots".
func (p *Pebble) IssuanceRoot() *x509.CertPool {
	p.t.Helper()
	ca, err := os.ReadFile(p.Root)
	if err != nil {
		p.t.Fatal(err)
	}
	trust := x509.NewCertPool()
	trust.AppendCertsFromPEM(ca)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: trust}}}
	resp, err := client.Get(p.MgmtURL + "/roots/0")
	if err != nil {
		p.t.Fatalf("the issuance root: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		p.t.Fatalf("no certificate in the root answer: %q", b)
	}
	return pool
}

func (p *Pebble) Count(sub string) int { return strings.Count(p.log.String(), sub) }
func (p *Pebble) Issued() int          { return p.Count("Issued certificate serial") }
func (p *Pebble) Invalid() int         { return p.Count("set INVALID") }

// FreePort returns a TCP port that was free a moment ago.
func FreePort(t testing.TB) int {
	t.Helper()
	return FreePorts(t, 1)[0]
}

// FreePorts returns n different TCP ports that were free a moment ago: all are held until
// the last one is picked.
func FreePorts(t testing.TB, n int) []int {
	t.Helper()
	return freePorts(t, n, -1)
}

// freePorts picks n ports, none of them in not; the one at index udp is free for UDP too.
func freePorts(t testing.TB, n, udp int, not ...int) []int {
	t.Helper()
	var held []io.Closer
	defer func() {
		for _, c := range held {
			_ = c.Close()
		}
	}()
	var out []int
	for tries := 0; len(out) < n; tries++ {
		if tries > 100 {
			t.Fatal("no free ports")
		}
		ln, err := net.Listen("tcp", ":0")
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, ln) // a port that is not wanted stays held, so it is not picked again
		port := ln.Addr().(*net.TCPAddr).Port
		if slices.Contains(not, port) {
			continue
		}
		if len(out) == udp {
			pc, err := net.ListenPacket("udp", fmt.Sprintf(":%d", port))
			if err != nil {
				continue
			}
			held = append(held, pc)
		}
		out = append(out, port)
	}
	return out
}

// Log is Pebble's log so far (its own lines, not the challenge test server's).
func (p *Pebble) Log() string { return p.log.String() }

// Lines are the log lines with the time each arrived.
func (p *Pebble) Lines() (at []time.Time, text []string) {
	for _, e := range p.log.lines() {
		at, text = append(at, e.at), append(text, e.text)
	}
	return
}
