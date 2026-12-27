package domaincheck

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// ---- fakes ----

type fakeResolver struct {
	mu       sync.Mutex
	calls    int
	v4, v6   map[string][]string
	nx       map[string]bool
	errA     error
	errAAAA  error
	caa      map[string][]CAA
	caaErr   error
	caaAsked []string
	ns       map[string][]string
	nsErr    error
	nsAsked  []string
}

func (f *fakeResolver) LookupAddrs(_ context.Context, name string, v6 bool) ([]netip.Addr, Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	m, err := f.v4, f.errA
	if v6 {
		m, err = f.v6, f.errAAAA
	}
	if err != nil {
		return nil, StatusOK, err
	}
	if f.nx[name] {
		return nil, StatusNXDomain, nil
	}
	var out []netip.Addr
	for _, s := range m[name] {
		out = append(out, netip.MustParseAddr(s))
	}
	return out, StatusOK, nil
}

func (f *fakeResolver) LookupCAA(_ context.Context, name string) ([]CAA, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.caaAsked = append(f.caaAsked, name)
	return f.caa[name], f.caaErr
}

func (f *fakeResolver) LookupNS(_ context.Context, name string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nsAsked = append(f.nsAsked, name)
	if f.nsErr != nil {
		return nil, f.nsErr
	}
	return f.ns[name], nil
}

func (f *fakeResolver) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// answer is what the fake :80 handler computes for a nonce and host.
func answer(nonce, host string) string {
	s := sha256.Sum256([]byte("k|" + nonce + "|" + host))
	return hex.EncodeToString(s[:])
}

var nonceRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// probeServer is a stand-in for the :80 handler of some server. mode picks what it does.
type probeServer struct {
	*httptest.Server
	mu     sync.Mutex
	reqs   []*http.Request
	nonces []string
	hosts  []string
	mode   string // "answer" (default), "wrong", "redirect", "stall"
	hits   atomic.Int64
}

func newProbeServer(t *testing.T, mode string, redirectTo string) *probeServer {
	t.Helper()
	ps := &probeServer{mode: mode}
	ps.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ps.hits.Add(1)
		n := strings.TrimPrefix(r.URL.Path, ProbePath)
		ps.mu.Lock()
		ps.reqs = append(ps.reqs, r.Clone(context.Background()))
		ps.nonces = append(ps.nonces, n)
		ps.hosts = append(ps.hosts, r.Host)
		ps.mu.Unlock()
		switch ps.mode {
		case "wrong":
			io.WriteString(w, "<html>welcome to nginx</html>")
		case "redirect":
			http.Redirect(w, r, redirectTo, http.StatusFound)
		case "stall":
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		default:
			io.WriteString(w, answer(n, r.Host))
		}
	}))
	t.Cleanup(ps.Close)
	return ps
}

// dialTo sends every dial to one local server and remembers what was asked for.
type dialLog struct {
	mu    sync.Mutex
	addrs []string
	to    string
}

func (d *dialLog) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d.mu.Lock()
	d.addrs = append(d.addrs, addr)
	d.mu.Unlock()
	if d.to == "" {
		return nil, errors.New("connection refused")
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", d.to)
}

func (d *dialLog) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addrs...)
}

const (
	myIP    = "192.0.1.77" // pretend this public address is on an interface
	pubA    = "93.184.216.34"
	pubB    = "64.233.160.5"
	pubC    = "1.1.1.1"
	pubD    = "8.8.8.8"
	pub6A   = "2001:4860:4860::8888"
	pub6B   = "2a00:1450:4001::1"
	pub6C   = "2620:fe::fe"
	cfIP    = "104.16.1.1"
	cfIP6   = "2606:4700::5"
	example = "app.example.com"
)

func checker(r Resolver, d *dialLog) *Checker {
	return &Checker{
		Resolver: r, CAIssuer: "letsencrypt.org", Deadline: 3 * time.Second,
		Env: func(context.Context) (Env, error) {
			return Env{Policy: netpolicy.Policy{Own: []netip.Addr{netip.MustParseAddr(myIP)}}, Complete: true}, nil
		},
		ProbeAnswer: answer, Dial: d.dial,
	}
}

func res(v4, v6 []string) *fakeResolver {
	return &fakeResolver{v4: map[string][]string{example: v4}, v6: map[string][]string{example: v6}, nx: map[string]bool{}, caa: map[string][]CAA{}}
}

// ---- tests ----

func TestCheckTableWithAFakeResolver(t *testing.T) {
	ok := &probeServer{}
	_ = ok
	reach := newProbeServer(t, "answer", "")
	wrong := newProbeServer(t, "wrong", "")
	type row struct {
		name   string
		r      *fakeResolver
		to     string
		code   string
		verdi  map[string]string
		finds  []string
		mutate func(*Checker)
	}
	nx := res(nil, nil)
	nx.nx[example] = true
	dead := res(nil, nil)
	timeout := res(nil, nil)
	timeout.errA, timeout.errAAAA = context.DeadlineExceeded, context.DeadlineExceeded
	partial := res([]string{myIP}, nil)
	partial.errAAAA = errors.New("SERVFAIL <script>")
	caaOther := res([]string{myIP}, nil)
	caaOther.caa["example.com"] = []CAA{{Tag: "issue", Value: "digicert.com"}, {Tag: "issue", Value: "sectigo.com; accounturi=x"}, {Tag: "iodef", Value: "mailto:x@y"}}
	caaOK := res([]string{myIP}, nil)
	caaOK.caa["example.com"] = []CAA{{Tag: "issue", Value: "Letsencrypt.org; validationmethods=http-01"}, {Tag: "issue", Value: "digicert.com"}}
	caaNone := res([]string{myIP}, nil)
	caaNone.caa["example.com"] = []CAA{{Tag: "iodef", Value: "mailto:x@y"}}
	caaSemicolon := res([]string{myIP}, nil)
	caaSemicolon.caa[example] = []CAA{{Tag: "issue", Value: ";"}}
	caaErr := res([]string{myIP}, nil)
	caaErr.caaErr = errors.New("timeout")
	for _, tc := range []row{
		{name: "nxdomain", r: nx, code: "dns_nxdomain"},
		{name: "no records", r: dead, code: "dns_none"},
		{name: "this server", r: res([]string{myIP}, nil), code: "dns_ok", verdi: map[string]string{myIP: VerdictThisServer}},
		{name: "reaches through NAT", r: res([]string{pubA}, nil), to: reach.Listener.Addr().String(), code: "dns_reaches", verdi: map[string]string{pubA: VerdictReaches}},
		{name: "another server answers", r: res([]string{pubA}, nil), to: wrong.Listener.Addr().String(), code: "dns_elsewhere", verdi: map[string]string{pubA: VerdictElsewhere}},
		{name: "nothing answers", r: res([]string{pubA}, nil), code: "reach_unknown", verdi: map[string]string{pubA: VerdictUnknown}},
		{name: "a private address", r: res([]string{"10.0.0.5"}, nil), code: "reach_unknown", verdi: map[string]string{"10.0.0.5": VerdictNotTested}},
		{name: "A is here, AAAA elsewhere", r: res([]string{myIP}, []string{pub6A}), to: wrong.Listener.Addr().String(), code: "dns_aaaa_elsewhere", verdi: map[string]string{myIP: VerdictThisServer, pub6A: VerdictElsewhere}},
		{name: "only AAAA, elsewhere", r: res(nil, []string{pub6A}), to: wrong.Listener.Addr().String(), code: "dns_elsewhere"},
		{name: "A elsewhere beats AAAA", r: res([]string{pubA}, []string{pub6A}), to: wrong.Listener.Addr().String(), code: "dns_elsewhere"},
		{name: "Cloudflare", r: res([]string{cfIP}, []string{cfIP6}), code: "dns_cloudflare", verdi: map[string]string{cfIP: VerdictCloudflare, cfIP6: VerdictCloudflare}},
		{name: "Cloudflare and this server", r: res([]string{cfIP, myIP}, nil), code: "dns_cloudflare", finds: []string{"dns_cloudflare", "dns_ok"}},
		{name: "both lookups time out", r: timeout, code: "dns_unknown"},
		{name: "one lookup fails, the other answers", r: partial, code: "dns_unknown", finds: []string{"dns_unknown", "dns_ok"}},
		{name: "CAA allows only others", r: caaOther, code: "caa_blocks", finds: []string{"caa_blocks", "dns_ok"}},
		{name: "CAA allows Let's Encrypt", r: caaOK, code: "dns_ok"},
		{name: "CAA without issue", r: caaNone, code: "dns_ok"},
		{name: "CAA that allows no CA", r: caaSemicolon, code: "caa_blocks"},
		{name: "CAA lookup fails", r: caaErr, code: "dns_ok"},
		{name: "CAA skipped for a custom directory", r: caaOther, code: "dns_ok", mutate: func(c *Checker) { c.CAIssuer = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &dialLog{to: tc.to}
			c := checker(tc.r, d)
			if tc.mutate != nil {
				tc.mutate(c)
			}
			got, err := c.Check(context.Background(), Input{Name: "App.Example.com."})
			if err != nil {
				t.Fatal(err)
			}
			if got.Name != example || got.Code != tc.code || got.Findings[0].Code != tc.code || got.Message.Code != tc.code {
				t.Fatalf("code %q, want %q: %+v", got.Code, tc.code, got.Findings)
			}
			for addr, v := range tc.verdi {
				found := false
				for _, a := range got.Addrs {
					if a.Addr == addr {
						found = true
						if a.Verdict != v {
							t.Errorf("%s: %s, want %s", addr, a.Verdict, v)
						}
					}
				}
				if !found {
					t.Errorf("%s not listed", addr)
				}
			}
			if tc.finds != nil {
				var gotCodes []string
				for _, f := range got.Findings {
					gotCodes = append(gotCodes, f.Code)
				}
				if !reflect.DeepEqual(gotCodes, tc.finds) {
					t.Errorf("findings %v, want %v", gotCodes, tc.finds)
				}
			}
			for _, f := range got.Findings {
				if all := f.Heading + f.Happened + f.ToDo; strings.Contains(all, "<") || strings.Contains(all, "(unknown)") {
					t.Errorf("an unfilled place in %s: %+v", f.Code, f)
				}
			}
			if tc.code == "caa_blocks" {
				if got.CAA == nil || !got.CAA.Blocked {
					t.Errorf("%+v", got.CAA)
				}
			}
		})
	}
}

// The copy names this server's own public address when there is one.
func TestCheckHintsUseThisServersAddresses(t *testing.T) {
	d := &dialLog{}
	c := checker(res(nil, nil), d)
	c.Env = func(context.Context) (Env, error) {
		return Env{Policy: netpolicy.Policy{Own: []netip.Addr{netip.MustParseAddr("10.0.0.2"), netip.MustParseAddr(pubA), netip.MustParseAddr(pub6A)}}, Complete: true}, nil
	}
	got, _ := c.Check(context.Background(), Input{Name: example})
	if got.Code != "dns_none" || !strings.Contains(got.Message.ToDo, pubA) || !strings.Contains(got.Message.ToDo, pub6A) || strings.Contains(got.Message.ToDo, "10.0.0.2") {
		t.Errorf("%+v", got.Message)
	}
	if !reflect.DeepEqual(got.ServerAddrs, []string{pubA, pub6A}) {
		t.Errorf("%v", got.ServerAddrs)
	}
	// A name that does not exist is most often a new subdomain: the record to add is named.
	nx := res(nil, nil)
	nx.nx[example] = true
	n := checker(nx, d)
	n.Env = c.Env
	got, _ = n.Check(context.Background(), Input{Name: example})
	if got.Code != "dns_nxdomain" || !strings.Contains(got.Message.ToDo, "add an A record for "+example+" pointing to "+pubA) || !strings.Contains(got.Message.ToDo, pub6A) {
		t.Errorf("%+v", got.Message)
	}
	// Behind NAT there is no public address to name: words instead.
	c.Env = func(context.Context) (Env, error) {
		return Env{Policy: netpolicy.Policy{Own: []netip.Addr{netip.MustParseAddr("10.0.0.2")}}, Complete: true}, nil
	}
	got, _ = c.Check(context.Background(), Input{Name: example})
	if !strings.Contains(got.Message.ToDo, "this server's public IP address") {
		t.Errorf("%+v", got.Message)
	}
}

func TestCheckValidatesTheNameBeforeAnyLookup(t *testing.T) {
	r := res([]string{pubA}, nil)
	d := &dialLog{to: "127.0.0.1:1"}
	c := checker(r, d)
	long := strings.Repeat("a", 64) + ".example.com"
	for _, bad := range []string{"", " ", "localhost", "a.localhost", "10.0.0.1", "a b.example.com", "a.*.example.com", "*.com", "exa{mple}.com", "x", "a.internal", long, strings.Repeat("a.", 600) + "com", "app.example.com/../x", "app.example.com:80", "ａ.example.com\x00"} {
		_, err := c.Check(context.Background(), Input{Name: bad})
		var ne *domains.NameError
		if !errors.As(err, &ne) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if r.count() != 0 || len(d.asked()) != 0 {
		t.Errorf("a refused name cost %d lookups and %d dials", r.count(), len(d.asked()))
	}
}

func TestNonceIsGeneratedPerProbe(t *testing.T) {
	// There is no field a caller could put a nonce in.
	for _, typ := range []reflect.Type{reflect.TypeOf(Input{})} {
		for i := 0; i < typ.NumField(); i++ {
			if f := typ.Field(i).Name; f != "Name" && f != "Upload" && f != "Remote" && f != "Cloudflare" {
				t.Errorf("Input has a field %s", f)
			}
		}
	}
	srv := newProbeServer(t, "answer", "")
	d := &dialLog{to: srv.Listener.Addr().String()}
	c := checker(res([]string{pubA, pubB}, []string{pub6A, pub6B}), d)
	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		got, _ := c.Check(context.Background(), Input{Name: example})
		if got.Code != "dns_reaches" {
			t.Fatalf("%s", got.Code)
		}
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.nonces) != 12 {
		t.Fatalf("%d probes", len(srv.nonces))
	}
	for _, n := range srv.nonces {
		if !nonceRe.MatchString(n) || seen[n] {
			t.Errorf("nonce %q is malformed or repeated", n)
		}
		seen[n] = true
	}
	// A failing random source stops the probe: no request is sent.
	c.Rand = failingReader{}
	before := len(d.asked())
	got, _ := c.Check(context.Background(), Input{Name: example})
	if len(d.asked()) != before || got.Code != "reach_unknown" {
		t.Errorf("a failed nonce still probed: %d dials, %s", len(d.asked())-before, got.Code)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("no randomness") }

func TestProbeConfirmsThroughNAT(t *testing.T) {
	srv := newProbeServer(t, "answer", "")
	d := &dialLog{to: srv.Listener.Addr().String()}
	c := checker(res([]string{pubA}, nil), d)
	got, err := c.Check(context.Background(), Input{Name: example})
	if err != nil || got.Code != "dns_reaches" || got.Addrs[0].Verdict != VerdictReaches {
		t.Fatalf("%+v %v", got, err)
	}
	if a := d.asked(); len(a) != 1 || a[0] != pubA+":80" {
		t.Errorf("dialed %v", a)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	r := srv.reqs[0]
	if r.Method != "GET" || srv.hosts[0] != example || !strings.HasPrefix(r.URL.Path, ProbePath) || r.ContentLength > 0 || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
		t.Errorf("%s %s host %s %v", r.Method, r.URL.Path, srv.hosts[0], r.Header)
	}
	// Neither a nonce nor the answer to it is part of what is returned or stored.
	b, _ := json.Marshal(got)
	for _, n := range srv.nonces {
		if strings.Contains(string(b), n) || strings.Contains(string(b), answer(n, example)) {
			t.Errorf("the result holds a nonce or its answer: %s", b)
		}
	}
	// The same name through another server's answer is not "reaches".
	if answer("a", "x") == answer("a", "y") || answer("a", "x") == answer("b", "x") {
		t.Fatal("the fake answer ignores its inputs")
	}
}

func TestProbeRefusesAppSubnetAndDockerNetworks(t *testing.T) {
	srv := newProbeServer(t, "answer", "")
	d := &dialLog{to: srv.Listener.Addr().String()}
	nets := []netip.Prefix{netip.MustParsePrefix("93.184.216.0/24") /* a Docker network */, netip.MustParsePrefix("64.233.160.0/24") /* meta.app_subnet */, netip.MustParsePrefix("2001:4860:4860::/48") /* a project network */}
	c := checker(res([]string{pubA, pubB}, []string{pub6A}), d)
	c.Env = func(context.Context) (Env, error) {
		return Env{Policy: netpolicy.Policy{Own: []netip.Addr{netip.MustParseAddr(myIP)}, Nets: nets}, Complete: true}, nil
	}
	got, _ := c.Check(context.Background(), Input{Name: example})
	if len(d.asked()) != 0 || srv.hits.Load() != 0 {
		t.Fatalf("dialed %v", d.asked())
	}
	for _, a := range got.Addrs {
		if a.Verdict != VerdictNotTested {
			t.Errorf("%+v", a)
		}
	}
	if got.Code != "reach_unknown" || !strings.Contains(got.Message.Happened, "private or special address") {
		t.Errorf("%+v", got.Message)
	}
	// A host whose local networks could not all be read probes nothing.
	c.Env = func(context.Context) (Env, error) {
		return Env{Policy: netpolicy.Policy{Own: []netip.Addr{netip.MustParseAddr(myIP)}}, Complete: false}, errors.New("docker did not answer")
	}
	got, _ = c.Check(context.Background(), Input{Name: example})
	if len(d.asked()) != 0 || got.Code != "reach_unknown" {
		t.Errorf("an incomplete view probed: %v %s", d.asked(), got.Code)
	}
	// Own addresses are still known when part of the view failed.
	c.Resolver = res([]string{myIP}, nil)
	got, _ = c.Check(context.Background(), Input{Name: example})
	if got.Code != "dns_ok" {
		t.Errorf("%s", got.Code)
	}
	// With no view at all (no Env), nothing is probed either.
	c.Env = nil
	c.Resolver = res([]string{pubA}, nil)
	if got, _ = c.Check(context.Background(), Input{Name: example}); len(d.asked()) != 0 || got.Code != "reach_unknown" {
		t.Errorf("%v %s", d.asked(), got.Code)
	}
}

// Whatever a name resolves to, no non-public address is dialed: not by the check made
// before the dial, which these tests keep, and (next test) not by the dialer itself.
func TestProbeNeverDialsNonPublic(t *testing.T) {
	srv := newProbeServer(t, "answer", "")
	var v4, v6 []string
	for _, a := range []string{"0.0.0.0", "10.1.2.3", "100.64.0.1", "127.0.0.1", "169.254.169.254", "172.16.0.9", "192.0.0.192", "192.0.2.1", "192.168.1.1", "198.18.0.1", "198.51.100.5",
		"203.0.113.5", "224.0.0.1", "240.0.0.1", "255.255.255.255", "168.63.129.16", "100.100.100.200", "::ffff:10.0.0.1", "::ffff:127.0.0.1"} {
		if strings.Contains(a, ":") {
			v6 = append(v6, a)
		} else {
			v4 = append(v4, a)
		}
	}
	v6 = append(v6, "::", "::1", "fe80::1", "fc00::1", "fd00:ec2::254", "ff02::1", "64:ff9b::808:808", "64:ff9b::a00:1", "2002:808:808::1", "2001:0:4136:e378:8000:63bf:3fff:fdd2", "2001:db8::1", "::8.8.8.8")
	for _, a := range append(append([]string{}, v4...), v6...) {
		d := &dialLog{to: srv.Listener.Addr().String()}
		r := res(nil, nil)
		if strings.Contains(a, ":") {
			r.v6[example] = []string{a}
		} else {
			r.v4[example] = []string{a}
		}
		got, _ := checker(r, d).Check(context.Background(), Input{Name: example})
		if len(d.asked()) != 0 {
			t.Errorf("%s: dialed %v", a, d.asked())
		}
		if got.Code != "reach_unknown" {
			t.Errorf("%s: %s", a, got.Code)
		}
	}
	if srv.hits.Load() != 0 {
		t.Errorf("%d requests arrived", srv.hits.Load())
	}
}

// The dialer refuses on its own, even when the check made before it is skipped: a
// private address, an IPv4-mapped one, loopback.
func TestProbeDialerRechecksOnItsOwn(t *testing.T) {
	srv := newProbeServer(t, "answer", "")
	for _, a := range []string{"127.0.0.1", "::ffff:127.0.0.1"} {
		r := res(nil, nil)
		if strings.Contains(a, ":") {
			r.v6[example] = []string{a}
		} else {
			r.v4[example] = []string{a}
		}
		c := checker(r, nil)
		c.Dial = nil // the real, policy-checked dialer
		c.noPrecheck = true
		// Point the "address" at the listener's port by probing it on :80 would not
		// connect; the point is that the dial is refused before any connect.
		got, _ := c.Check(context.Background(), Input{Name: example})
		if srv.hits.Load() != 0 || got.Addrs[0].Verdict == VerdictReaches {
			t.Errorf("%s: %+v", a, got.Addrs)
		}
		if got.Addrs[0].Verdict != VerdictUnknown { // the dialer refused: nothing answered
			t.Errorf("%s: verdict %s", a, got.Addrs[0].Verdict)
		}
	}
	// And the dialer a default Checker builds is the policy one: a connect to loopback
	// through it fails with the policy's error.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if conn, err := (netpolicy.Policy{}).Dialer(time.Second).DialContext(context.Background(), "tcp", ln.Addr().String()); err == nil || !errors.Is(err, netpolicy.ErrNotPublic) {
		if conn != nil {
			conn.Close()
		}
		t.Errorf("%v", err)
	}
}

func TestProbeAddressCountCapped(t *testing.T) {
	srv := newProbeServer(t, "answer", "")
	d := &dialLog{to: srv.Listener.Addr().String()}
	r := res([]string{pubA, pubB, pubC, pubD, "9.9.9.9", "208.67.222.222"}, []string{pub6A, pub6B, pub6C, "2a01:4f8::1", "2620:119:35::35"})
	got, _ := checker(r, d).Check(context.Background(), Input{Name: example})
	v4, v6 := 0, 0
	for _, a := range d.asked() {
		if strings.Contains(a, "[") {
			v6++
		} else {
			v4++
		}
	}
	if v4 != 2 || v6 != 2 || srv.hits.Load() != 4 {
		t.Errorf("%d IPv4 and %d IPv6 probes, %d requests", v4, v6, srv.hits.Load())
	}
	probedN, notTested := 0, 0
	for _, a := range got.Addrs {
		switch a.Verdict {
		case VerdictReaches:
			probedN++
		case VerdictNotTested:
			notTested++
		}
	}
	if probedN != 4 || notTested != len(got.Addrs)-4 {
		t.Errorf("%d probed, %d not tested of %d: %+v", probedN, notTested, len(got.Addrs), got.Addrs)
	}
	if got.Code != "reach_unknown" { // the addresses it did not test keep it from saying "reaches"
		t.Errorf("%s", got.Code)
	}
}

// What the check says about a non-public address never depends on what lives there: no
// request is sent, so a live service and an empty address look the same.
func TestPrivateProbeResultIsNotAnOracle(t *testing.T) {
	srv := newProbeServer(t, "answer", "")
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	_ = port
	norm := func(a string) string {
		got, err := (&Checker{
			Resolver: res([]string{a}, nil), Deadline: 2 * time.Second, ProbeAnswer: answer,
			Env: func(context.Context) (Env, error) { return Env{Policy: netpolicy.Policy{}, Complete: true}, nil }, // the real dialer
		}).Check(context.Background(), Input{Name: example})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(got)
		s := strings.ReplaceAll(string(b), a, "ADDR")
		return regexp.MustCompile(`"checked_at":"[^"]*"`).ReplaceAllString(s, "")
	}
	live, dead := norm("127.0.0.1"), norm("10.255.255.1")
	if live != dead {
		t.Errorf("a live and an empty private address differ:\n%s\n%s", live, dead)
	}
	if srv.hits.Load() != 0 {
		t.Errorf("%d requests reached a loopback server", srv.hits.Load())
	}
}

func TestProbeNoRedirectsNoProxyOneDeadline(t *testing.T) {
	// No redirects: a 302 is an answer from some other server, and its target is never fetched.
	target := newProbeServer(t, "answer", "")
	redir := newProbeServer(t, "redirect", target.URL+"/x")
	// No proxy: the environment names one, and it is never used.
	proxied := newProbeServer(t, "answer", "")
	t.Setenv("HTTP_PROXY", proxied.URL)
	t.Setenv("http_proxy", proxied.URL)
	t.Setenv("ALL_PROXY", proxied.URL)
	d := &dialLog{to: redir.Listener.Addr().String()}
	got, _ := checker(res([]string{pubA}, nil), d).Check(context.Background(), Input{Name: example})
	if got.Code != "dns_elsewhere" || target.hits.Load() != 0 || proxied.hits.Load() != 0 {
		t.Errorf("%s, %d redirect hits, %d proxy hits", got.Code, target.hits.Load(), proxied.hits.Load())
	}
	if a := d.asked(); len(a) != 1 || a[0] != pubA+":80" {
		t.Errorf("dialed %v", a)
	}
	// One deadline: four stalled probes and a slow resolver end together, near the limit.
	stall := newProbeServer(t, "stall", "")
	d = &dialLog{to: stall.Listener.Addr().String()}
	c := checker(res([]string{pubA, pubB}, []string{pub6A, pub6B}), d)
	c.Deadline = 400 * time.Millisecond
	start := time.Now()
	got, _ = c.Check(context.Background(), Input{Name: example})
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("the check took %v", el)
	}
	if got.Code != "reach_unknown" {
		t.Errorf("%s", got.Code)
	}
	for _, a := range got.Addrs {
		if a.Verdict != VerdictUnknown {
			t.Errorf("%+v", a)
		}
	}
}

func TestCloudflareRangeDetected(t *testing.T) {
	if d := CloudflareListDate(); len(d) != 10 {
		t.Errorf("date %q", d)
	}
	for _, a := range []string{"104.16.0.1", "104.27.255.254", "172.67.1.1", "173.245.48.1", "131.0.72.1", "162.159.1.1", "2606:4700::1", "2a06:98c0::1", "2c0f:f248::1", "::ffff:104.16.0.1"} {
		if !IsCloudflare(netip.MustParseAddr(a)) {
			t.Errorf("%s is not detected", a)
		}
	}
	for _, a := range []string{"104.28.0.1", "172.63.255.255", "93.184.216.34", "8.8.8.8", "2606:4701::1", "2001:db8::1", "10.0.0.1"} {
		if IsCloudflare(netip.MustParseAddr(a)) {
			t.Errorf("%s is detected", a)
		}
	}
	// A Cloudflare address is never probed.
	srv := newProbeServer(t, "answer", "")
	d := &dialLog{to: srv.Listener.Addr().String()}
	checker(res([]string{cfIP}, nil), d).Check(context.Background(), Input{Name: example})
	if len(d.asked()) != 0 {
		t.Errorf("dialed %v", d.asked())
	}
}

func TestOriginCertNotProxiedIsFlagged(t *testing.T) {
	d := &dialLog{}
	up := &UploadInfo{HasCert: true, CloudflareOrigin: true}
	got, _ := checker(res([]string{myIP}, nil), d).Check(context.Background(), Input{Name: example, Upload: up})
	if got.Code != "byo_origin_not_proxied" || got.Findings[1].Code != "dns_ok" {
		t.Errorf("%s %+v", got.Code, got.Findings)
	}
	// Behind Cloudflare it is fine.
	got, _ = checker(res([]string{cfIP}, nil), d).Check(context.Background(), Input{Name: example, Upload: up})
	if got.Code != "dns_cloudflare" || len(got.Findings) != 1 {
		t.Errorf("%s %+v", got.Code, got.Findings)
	}
	// Not an Origin certificate, or none stored: nothing to say.
	got, _ = checker(res([]string{myIP}, nil), d).Check(context.Background(), Input{Name: example, Upload: &UploadInfo{HasCert: true}})
	if got.Code != "dns_ok" {
		t.Errorf("%s", got.Code)
	}
	got, _ = checker(res([]string{myIP}, nil), d).Check(context.Background(), Input{Name: example, Upload: &UploadInfo{CloudflareOrigin: true}})
	if got.Code != "dns_ok" {
		t.Errorf("%s", got.Code)
	}
}

func TestServedMismatchIsFlagged(t *testing.T) {
	d := &dialLog{}
	cert := func(names ...string) *x509.Certificate { return &x509.Certificate{DNSNames: names} }
	for _, tc := range []struct {
		served *x509.Certificate
		err    error
		code   string
	}{
		{cert("other.example.com", "x.example.com"), nil, "served_mismatch"},
		{cert(example), nil, "dns_ok"},
		{cert("*.example.com"), nil, "dns_ok"},
		{nil, errors.New("handshake failed"), "dns_ok"},
		{cert(), nil, "served_mismatch"},
	} {
		c := checker(res([]string{myIP}, nil), d)
		var asked []string
		c.Served = func(_ context.Context, name string) (*x509.Certificate, error) {
			asked = append(asked, name)
			return tc.served, tc.err
		}
		got, _ := c.Check(context.Background(), Input{Name: example, Upload: &UploadInfo{HasCert: true}})
		if got.Code != tc.code || len(asked) != 1 || asked[0] != example {
			t.Errorf("%v: %s, asked %v", tc.served, got.Code, asked)
		}
		if tc.code == "served_mismatch" && (got.Served == nil || got.Served.Covers || !strings.Contains(got.Message.Happened, example)) {
			t.Errorf("%+v %+v", got.Served, got.Message)
		}
	}
	// Only a name with an uploaded certificate is handshaken: an automatic name that is
	// still being set up serves the panel's leaf, which is not a mistake.
	c := checker(res([]string{myIP}, nil), d)
	c.Served = func(context.Context, string) (*x509.Certificate, error) {
		t.Error("handshake for a name with no upload")
		return nil, nil
	}
	c.Check(context.Background(), Input{Name: example})
	c.Check(context.Background(), Input{Name: example, Upload: &UploadInfo{}})
}

// Everything that came from DNS or a certificate is cleaned and cut before it is shown or
// stored, and a resolver's own words are never shown.
func TestCAAndDNSTextCleanedAndCut(t *testing.T) {
	hostile := "evil.example\x00\n‮<script>alert(1)</script>" + strings.Repeat("x", 500)
	r := res([]string{myIP}, nil)
	r.caa["example.com"] = []CAA{{Tag: "issue", Value: hostile}, {Tag: "issue", Value: "b\r\nSet-Cookie: x"}}
	for i := 0; i < 20; i++ {
		r.caa["example.com"] = append(r.caa["example.com"], CAA{Tag: "issue", Value: fmt.Sprintf("ca%d.example", i)})
	}
	d := &dialLog{}
	c := checker(r, d)
	got, _ := c.Check(context.Background(), Input{Name: example})
	if got.Code != "caa_blocks" || got.CAA == nil || len(got.CAA.CAs) != maxCAAShown {
		t.Fatalf("%+v", got.CAA)
	}
	for _, ca := range got.CAA.CAs {
		if len(ca) > 60 {
			t.Errorf("a CA of %d bytes", len(ca))
		}
	}
	b, _ := json.Marshal(got)
	if regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f]|\\u0000|\\u202e|\\r|\\n`).Match(b) {
		t.Errorf("control characters in %s", b)
	}
	if len(b) > 8<<10 {
		t.Errorf("a result of %d bytes", len(b))
	}
	// A certificate's names are cleaned and cut too.
	c.Served = func(context.Context, string) (*x509.Certificate, error) {
		return &x509.Certificate{DNSNames: []string{"a\nb.example.com", strings.Repeat("y", 300) + ".example.com", "3", "4", "5", "6", "7"}}, nil
	}
	got, _ = c.Check(context.Background(), Input{Name: example, Upload: &UploadInfo{HasCert: true}})
	if got.Served == nil || len(got.Served.SANs) != 5 {
		t.Fatalf("%+v", got.Served)
	}
	for _, s := range got.Served.SANs {
		if len(s) > 80 || strings.ContainsAny(s, "\n\r\x00") {
			t.Errorf("%q", s)
		}
	}
	// A resolver error's text is not shown, only a fixed cause.
	bad := res(nil, nil)
	bad.errA, bad.errAAAA = errors.New("lookup <script>x</script> on 127.0.0.53: server misbehaving"), errors.New("same")
	got, _ = checker(bad, d).Check(context.Background(), Input{Name: example})
	b, _ = json.Marshal(got)
	if got.Code != "dns_unknown" || strings.Contains(string(b), "script") || strings.Contains(string(b), "127.0.0.53") || !strings.Contains(got.Message.Happened, "resolver error") {
		t.Errorf("%s", b)
	}
}

func TestCAAClimbAndEvaluation(t *testing.T) {
	if got := caaParents("a.b.example.co.uk"); !reflect.DeepEqual(got, []string{"a.b.example.co.uk", "b.example.co.uk", "example.co.uk", "co.uk"}) {
		t.Errorf("%v", got)
	}
	if got := caaParents("example.com"); !reflect.DeepEqual(got, []string{"example.com"}) {
		t.Errorf("%v", got)
	}
	long := strings.Repeat("a.", 40) + "example.com"
	if got := caaParents(long); len(got) != maxCAAQueries {
		t.Errorf("%d queries", len(got))
	}
	// The closest record set decides; a parent is not asked when the name has records.
	r := res([]string{myIP}, nil)
	r.caa[example] = []CAA{{Tag: "issue", Value: "letsencrypt.org"}}
	r.caa["example.com"] = []CAA{{Tag: "issue", Value: "digicert.com"}}
	got, _ := checker(r, &dialLog{}).Check(context.Background(), Input{Name: example})
	if got.Code != "dns_ok" || len(r.caaAsked) != 1 {
		t.Errorf("%s %v", got.Code, r.caaAsked)
	}
	// An unknown critical tag gives no verdict.
	r = res([]string{myIP}, nil)
	r.caa["example.com"] = []CAA{{Flag: 128, Tag: "newtag", Value: "x"}}
	if got, _ = checker(r, &dialLog{}).Check(context.Background(), Input{Name: example}); got.Code != "dns_ok" {
		t.Errorf("%s", got.Code)
	}
}

func TestCheckerHasNoBackgroundWork(t *testing.T) {
	before := runtimeGoroutines()
	srv := newProbeServer(t, "answer", "")
	d := &dialLog{to: srv.Listener.Addr().String()}
	for i := 0; i < 5; i++ {
		checker(res([]string{pubA, pubB}, []string{pub6A}), d).Check(context.Background(), Input{Name: example})
	}
	srv.CloseClientConnections()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && runtimeGoroutines() > before+2 {
		time.Sleep(50 * time.Millisecond)
	}
	if after := runtimeGoroutines(); after > before+2 {
		t.Errorf("%d goroutines before, %d after", before, after)
	}
}
