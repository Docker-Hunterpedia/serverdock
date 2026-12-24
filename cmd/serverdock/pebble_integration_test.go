package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/testpebble"
)

// Plan 0006 step 11, the control-plane half of the Pebble suite: the whole server in
// this process (real Caddy, real certmagic, real database, the real restart budget) over
// a real ACME CA. The tests skip, with the reason, when Pebble is not available
// (internal/testpebble; the pebble CI job runs the official images pinned by digest).

const pebbleDeadline = 90 * time.Second

type pebbleRig struct {
	t           *testing.T
	p           *testpebble.Pebble
	data        string
	listen      int // :80 in production; Pebble's HTTP-01 validation connects here
	https       int // :443 in production; and TLS-ALPN-01
	dockerSock  string
	addrs       serverAddrs
	stop        func() error
	tokenActor  actions.Actor
	cancelFakes func()
}

// newPebbleRig starts Pebble and prepares a data directory with one service ("p/web",
// container port 8080). The server is not running yet: seed first, then start.
func newPebbleRig(t *testing.T, opts testpebble.Opts) *pebbleRig {
	t.Helper()
	testpebble.Need(t)
	ports := testpebble.FreePorts(t, 2)
	r := &pebbleRig{t: t, listen: ports[0], https: ports[1], tokenActor: actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin)}
	opts.HTTPPort, opts.TLSPort = r.listen, r.https
	r.p = testpebble.Start(t, opts)
	r.data = newData(t)
	if err := datadir.Prepare(r.data); err != nil {
		t.Fatal(err)
	}
	r.seed(func(st *store.Store) {
		for _, q := range []string{
			`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`,
			`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
				VALUES (1, 1, 'web', 'nginx:1', 8080, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
			// An account address: certmagic keeps the contact "default" for the whole process once
			// one test's server has met it, and Pebble refuses that contact in every later test.
			`INSERT INTO meta(key, value) VALUES ('acme_email', 'ops@mailer.dev')`,
		} {
			if _, err := st.W.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	})
	sock, _ := startFakeEngine(t, `[]`)
	r.dockerSock = sock
	return r
}

// seed opens the data directory's database (the server is not running) and runs f.
func (r *pebbleRig) seed(f func(*store.Store)) {
	r.t.Helper()
	st, err := store.Open(context.Background(), r.data)
	if err != nil {
		r.t.Fatal(err)
	}
	f(st)
	if err := st.Close(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *pebbleRig) addDomain(name string) { r.addDomainOn(1, name) }

// moreServices makes services 2..n (p/web2 ...): a service holds at most 10 domains.
func (r *pebbleRig) moreServices(n int) {
	r.t.Helper()
	r.seed(func(st *store.Store) {
		for i := 2; i <= n; i++ {
			if _, err := st.W.Exec(`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
				VALUES (?, 1, ?, 'nginx:1', 8080, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, i, fmt.Sprintf("web%d", i)); err != nil {
				r.t.Fatal(err)
			}
		}
	})
}

func (r *pebbleRig) addDomainOn(svc int64, name string) {
	r.t.Helper()
	r.seed(func(st *store.Store) {
		if _, err := domainstore.New(st, nil).Add(context.Background(), domainstore.AddIn{Raw: name, ServiceID: svc}); err != nil {
			r.t.Fatal(err)
		}
	})
}

// restarts writes n restart rows for name inside the window.
func (r *pebbleRig) restarts(name string, n int) {
	r.t.Helper()
	r.seed(func(st *store.Store) {
		for i := 0; i < n; i++ {
			at := time.Now().UTC().Add(-time.Duration(i+1) * time.Minute).Format(domainstore.TimeLayout)
			if _, err := st.W.Exec(`INSERT INTO acme_restart_log(name, at) VALUES (?, ?)`, name, at); err != nil {
				r.t.Fatal(err)
			}
		}
	})
}

func (r *pebbleRig) config() serverConfig {
	return serverConfig{Data: r.data, ControlSocket: shortSock(r.t), Proxy: true, Listen: ":" + strconv.Itoa(r.listen), HTTPSListen: ":" + strconv.Itoa(r.https),
		DockerSocket: r.dockerSock, ACME: acmeFlags{Directory: r.p.DirURL, CARootFile: r.p.Root}}
}

func (r *pebbleRig) start() {
	r.t.Helper()
	r.startWith(r.config())
}

func (r *pebbleRig) startWith(cfg serverConfig) {
	r.t.Helper()
	r.addrs, r.stop = startServer(r.t, cfg)
	stop := r.stop
	r.stop = func() error { r.stop = nil; return stop() }
	r.t.Cleanup(func() {
		if r.stop != nil {
			_ = r.stop()
		}
	})
}

func (r *pebbleRig) stopServer() {
	r.t.Helper()
	if r.stop != nil {
		if err := r.stop(); err != nil {
			r.t.Fatalf("the server stopped with %v", err)
		}
	}
}

// invoke runs an action as an admin token, the way a script would.
func (r *pebbleRig) invoke(name string, in any) (any, error) {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	res, err := r.addrs.reg.Invoke(context.Background(), r.tokenActor, name, raw, actions.Options{})
	return res.Out, err
}

func (r *pebbleRig) must(name string, in any) any {
	r.t.Helper()
	out, err := r.invoke(name, in)
	if err != nil {
		r.t.Fatalf("%s: %v", name, err)
	}
	return out
}

func (r *pebbleRig) addViaAction(name string) {
	r.t.Helper()
	r.must("domains.add", map[string]any{"service": "p/web", "name": name})
}

// served is the leaf the HTTPS listener presents for sni.
func (r *pebbleRig) served(sni string) (issuer string, names []string, ok bool) {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", "127.0.0.1:"+strconv.Itoa(r.https), &tls.Config{ServerName: sni, InsecureSkipVerify: true})
	if err != nil {
		return "", nil, false
	}
	defer c.Close()
	leaf := c.ConnectionState().PeerCertificates[0]
	return leaf.Issuer.CommonName, leaf.DNSNames, true
}

func (r *pebbleRig) hasCert(name string) bool {
	_, names, ok := r.served(name)
	for _, n := range names {
		if ok && n == name {
			return true
		}
	}
	return false
}

func (r *pebbleRig) waitCert(name string) {
	r.t.Helper()
	r.waitFor("a certificate for "+name, pebbleDeadline, func() bool { return r.hasCert(name) })
}

func (r *pebbleRig) waitFor(what string, d time.Duration, f func() bool) {
	r.t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.t.Fatalf("timed out waiting for %s", what)
}

// settle waits until Pebble has seen no new validation of the names for quiet.
func (r *pebbleRig) settle(quiet time.Duration, names ...string) {
	r.t.Helper()
	count := func() int {
		n := 0
		for _, x := range names {
			n += r.p.FailedValidations(x)
		}
		return n
	}
	last, since := count(), time.Now()
	for time.Since(since) < quiet {
		time.Sleep(200 * time.Millisecond)
		if c := count(); c != last {
			last, since = c, time.Now()
		}
	}
}

func (r *pebbleRig) httpsGet(host, path string) (int, http.Header, string) {
	r.t.Helper()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(r.https))
	}, TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: hostOnly(host)}}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequest("GET", "https://"+host+path, nil)
	cl := &http.Client{Transport: tr, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var last error
	for i := 0; i < 30; i++ {
		resp, err := cl.Do(req)
		if err == nil {
			defer resp.Body.Close()
			var b strings.Builder
			buf := make([]byte, 4096)
			for {
				n, rerr := resp.Body.Read(buf)
				b.Write(buf[:n])
				if rerr != nil {
					break
				}
			}
			return resp.StatusCode, resp.Header, b.String()
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
	r.t.Fatalf("GET https://%s%s: %v", host, path, last)
	return 0, nil, ""
}

func hostOnly(h string) string {
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h[i:], "]") {
		return h[:i]
	}
	return h
}

type domainList struct {
	Domains []struct {
		Name  string `json:"name"`
		State string `json:"state"`
		Code  string `json:"code"`
	} `json:"domains"`
}

func (r *pebbleRig) states() map[string][2]string {
	r.t.Helper()
	out := r.must("domains.list", map[string]any{})
	b, _ := json.Marshal(out)
	var l domainList
	if err := json.Unmarshal(b, &l); err != nil {
		r.t.Fatal(err)
	}
	m := map[string][2]string{}
	for _, d := range l.Domains {
		m[d.Name] = [2]string{d.State, d.Code}
	}
	return m
}

func (r *pebbleRig) row(name string) (paused bool, restarts int) {
	r.t.Helper()
	var p int
	if err := r.addrs.db.R.QueryRow(`SELECT acme_paused FROM domains WHERE name = ?`, name).Scan(&p); err != nil {
		r.t.Fatal(err)
	}
	_ = r.addrs.db.R.QueryRow(`SELECT count(*) FROM acme_restart_log WHERE name = ?`, name).Scan(&restarts)
	return p == 1, restarts
}

// ---- the tests ----

// Two failing names and a published-port service: the server makes two loads at start (the
// base config, then the port set), which restart both names twice; the next load, an admin
// change, pauses both in that load. Pebble sees at most 4 failed validations per name. The
// time from the second boot load to a name's last validation is the lag that decides W
// (D10a: W = 70 min holds while the lag is at most W - 60 min = 10 min).
func TestBackToBackLoadsWithTwoFailingNamesStayWithinBudget(t *testing.T) {
	r := newPebbleRig(t, testpebble.Opts{})
	a, b := "a.example.com", "b.example.com"
	r.p.Unreachable(a)
	r.p.Unreachable(b)
	r.addDomain(a)
	r.addDomain(b)
	r.moreServices(2)
	r.seed(func(st *store.Store) { // a service with a published port: the second boot load
		if _, err := st.W.Exec(`UPDATE services SET public_port = ? WHERE id = 2`, testpebble.FreePort(t)); err != nil {
			t.Fatal(err)
		}
	})
	t0 := time.Now()
	r.start() // load 1: the base config; load 2: the port set, once the routes are ready
	r.waitFor("both boot loads to be counted for both names", 60*time.Second, func() bool {
		_, ra := r.row(a)
		_, rb := r.row(b)
		return ra >= 2 && rb >= 2
	})
	secondBoot := time.Now()
	r.addViaAction("good1.example.com") // load 3: both names are over the budget and are paused in it
	r.waitCert("good1.example.com")
	r.settle(4*time.Second, a, b)
	var worst time.Duration
	for _, n := range []string{a, b} {
		vs := r.p.ValidationTimes(n)
		if len(vs) > 4 {
			t.Errorf("%s: Pebble counted %d failed validations, the budget allows 4", n, len(vs))
		}
		if paused, rs := r.row(n); !paused || rs != 2 {
			t.Errorf("%s: paused=%v restarts=%d, want paused with 2 restarts in the window", n, paused, rs)
		}
		lag := time.Duration(0)
		if len(vs) > 0 {
			lag = vs[len(vs)-1].Sub(secondBoot)
		}
		t.Logf("LAG name=%s validations=%d second_boot_load_at_ms=%d last_validation_after_it_ms=%d", n, len(vs), secondBoot.Sub(t0).Milliseconds(), lag.Milliseconds())
		if lag > worst {
			worst = lag
		}
	}
	const w, hour = 70 * time.Minute, 60 * time.Minute
	if worst > w-hour {
		t.Errorf("the lag %s is above W - 60 min = %s: W must grow to %s (plan 0006 D10a)", worst, w-hour, hour+worst+5*time.Minute)
	}
	t.Logf("LAG worst=%s (W - 60 min = %s)", worst.Round(time.Millisecond), (w - hour))
}

// Boot, admin loads and crash-loop restarts: a failing name costs at most 4 failed
// validations in the hour, however many loads and restarts there are.
func TestFailingNameAuthorizationsStayUnderTheLimitAcrossReloadsAndBoot(t *testing.T) {
	r := newPebbleRig(t, testpebble.Opts{})
	bad := "bad.example.com"
	r.p.Unreachable(bad)
	r.addDomain(bad)
	var total []int
	for boot := 1; boot <= 3; boot++ { // a crash loop: three starts on the same data directory
		r.start()
		if boot == 1 {
			r.waitFor("the first validations", 60*time.Second, func() bool { return r.p.FailedValidations(bad) >= 2 })
		}
		for i := 0; i < 2; i++ {
			r.addViaAction(fmt.Sprintf("x%d-%d.example.com", boot, i)) // admin loads between and after the boots
		}
		r.settle(3*time.Second, bad)
		r.stopServer()
		total = append(total, r.p.FailedValidations(bad))
	}
	t.Logf("failed validations of %s after each start: %v", bad, total)
	for i, n := range total {
		if n > 4 {
			t.Errorf("after start %d: %d failed validations, want at most 4", i+1, n)
		}
	}
	if total[0] < 2 {
		t.Error("the name was never validated: the test did not exercise the failure")
	}
	if paused, _ := r.rowAfterStop(bad); !paused {
		t.Error("the name is not paused at the end")
	}
}

func (r *pebbleRig) rowAfterStop(name string) (paused bool, restarts int) {
	r.t.Helper()
	r.seed(func(st *store.Store) {
		var p int
		if err := st.R.QueryRow(`SELECT acme_paused FROM domains WHERE name = ?`, name).Scan(&p); err != nil {
			r.t.Fatal(err)
		}
		_ = st.R.QueryRow(`SELECT count(*) FROM acme_restart_log WHERE name = ?`, name).Scan(&restarts)
		paused = p == 1
	})
	return
}

// One name that cannot be validated does not stop the rest from being issued, and the
// panel keeps serving.
func TestBootWithAFailingDomainServesTheRest(t *testing.T) {
	r := newPebbleRig(t, testpebble.Opts{})
	good, bad := "ok.example.com", "nope.example.com"
	r.p.Unreachable(bad)
	r.addDomain(good)
	r.addDomain(bad)
	r.start()
	r.waitCert(good)
	r.waitFor("the failing name's first validations", 30*time.Second, func() bool { return r.p.FailedValidations(bad) >= 2 })
	if r.hasCert(bad) {
		t.Error("the failing name has a certificate")
	}
	if code, _, body := r.httpsGet("127.0.0.1", "/healthz"); code != 200 || !strings.Contains(body, "ok") {
		t.Errorf("the panel: %d %q", code, body)
	}
	if code, _, _ := r.httpsGet(good, "/"); code != 503 && code != 200 {
		t.Errorf("the good name answers %d", code) // "not running": the fake Docker lists no container
	}
}

// With Docker not answering at all, the panel domain still gets its certificate and
// serves, and the control plane accepts its Host once the load that carries it is committed.
func TestPanelDomainServedWithDockerDown(t *testing.T) {
	r := newPebbleRig(t, testpebble.Opts{})
	r.seed(func(st *store.Store) {
		ds := domainstore.New(st, nil)
		if err := st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			_, _, err := ds.SetPanelTx(context.Background(), tx, "panel.example.com", nil)
			return err
		}); err != nil {
			r.t.Fatal(err)
		}
	})
	cfg := r.config()
	cfg.DockerSocket = filepath.Join(t.TempDir(), "no-docker.sock") // nothing listens
	r.startWith(cfg)
	r.waitCert("panel.example.com")
	r.waitFor("the control plane to accept the panel domain's Host", 30*time.Second, func() bool {
		code, hdr, body := r.httpsGet("panel.example.com", "/healthz")
		return code == 200 && strings.Contains(body, "ok") && hdr.Get("Strict-Transport-Security") == "max-age=31536000"
	})
	if got := r.addrs.routes.PanelDomain(); got != "panel.example.com" {
		t.Errorf("the committed panel domain is %q", got)
	}
	// An unknown name is 421 from the proxy and never reaches the control plane.
	if code, _, _ := r.httpsGet("unknown.example.com", "/healthz"); code != http.StatusMisdirectedRequest {
		t.Errorf("an unknown host answers %d", code)
	}
}

// A name that cannot be validated shows as "Needs action" with the connection copy,
// which is what the Overview's "Needs attention" list reads (domains.list).
func TestCertFailureShowsInNeedsAttention(t *testing.T) {
	r := newPebbleRig(t, testpebble.Opts{})
	bad := "attention.example.com"
	r.p.Unreachable(bad)
	r.addDomain(bad)
	r.start()
	// Pebble reports a failed TLS-ALPN-01 connect as "unauthorized" and a failed HTTP-01
	// connect as "connection", and which one Caddy records depends on which challenge it
	// tried last: either is a correct "needs action" for an unreachable name.
	var st [2]string
	r.waitFor("the failure to be recorded", pebbleDeadline, func() bool {
		st = r.states()[bad]
		return st[0] == domains.StateNeedsAction
	})
	if st[1] != domains.CodeConnection && st[1] != domains.CodeUnauthorized {
		t.Errorf("state %v, want needs_action with %s or %s", st, domains.CodeConnection, domains.CodeUnauthorized)
	}
	out := r.must("domains.list", map[string]any{})
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), "Let's Encrypt couldn't connect") && !strings.Contains(string(b), "Another server answered") {
		t.Errorf("the list has no copy for the failure: %s", b)
	}
}

// The base config cannot load (the ACME contact the agent refuses): Start falls back
// to the panel alone, the panel keeps serving and says why.
func TestBaseConfigFailureFallsBackToPanelOnly(t *testing.T) {
	sock, _ := startFakeEngine(t, `[]`)
	https := testpebble.FreePort(t)
	addrs, stop := startServer(t, serverConfig{Data: seedDomains(t, true), ControlSocket: shortSock(t), Proxy: true,
		Listen: ":" + strconv.Itoa(testpebble.FreePort(t)), HTTPSListen: ":" + strconv.Itoa(https), DockerSocket: sock})
	defer stop()
	st := addrs.routes.DomainStatus()
	if st.BootError == "" || len(st.Applied) != 0 {
		t.Fatalf("boot error %q, applied %v: Start did not fall back to the panel alone", st.BootError, st.Applied)
	}
	cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := cl.Get("https://127.0.0.1:" + strconv.Itoa(https) + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("the panel answers %d", resp.StatusCode)
	}
}

// The panel domain goes through the restart budget like an app name: a failing panel domain
// over three starts of the server (a crash loop) gets at most 4 failed validations, and is
// paused when the third start comes (and the IP panel keeps working throughout).
func TestFailingPanelDomainStaysWithinTheBudgetAcrossRestarts(t *testing.T) {
	r := newPebbleRig(t, testpebble.Opts{})
	name := "failing-panel.example.com"
	r.p.Unreachable(name)
	r.seed(func(st *store.Store) {
		if err := st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			_, _, err := domainstore.New(st, nil).SetPanelTx(context.Background(), tx, name, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
	var totals []int
	for boot := 1; boot <= 3; boot++ {
		r.start()
		if boot < 3 {
			want := 2 * boot
			r.waitFor(fmt.Sprintf("%d validations of the panel name", want), 60*time.Second, func() bool { return r.p.FailedValidations(name) >= want })
		}
		r.settle(3*time.Second, name)
		if code, _, body := r.httpsGet("127.0.0.1", "/healthz"); code != 200 || !strings.Contains(body, "ok") {
			t.Errorf("start %d: the IP panel answers %d %q", boot, code, body)
		}
		r.stopServer()
		totals = append(totals, r.p.FailedValidations(name))
	}
	t.Logf("failed validations of the panel name after each start: %v", totals)
	if totals[2] > 4 {
		t.Errorf("%d failed validations over three starts, want at most 4", totals[2])
	}
	if totals[2] != totals[1] {
		t.Errorf("the third start still ordered: %v", totals)
	}
	if paused, _ := r.rowAfterStop(name); !paused {
		t.Error("the panel name is not paused after the third start")
	}
}

// A restart on the SAME data directory heals the contact "default": the real binary issues a
// certificate, is killed, and a registration left half-made (a folder with no registration
// in it) makes the next start order as mailto:default, which Pebble refuses; setting a
// contact e-mail and starting again issues. (A leftover that is empty is removed by the agent
// at start: TestEmptyUsersDefaultFolderIsRemovedAtStart.)
func TestRestartHealsContactDefault(t *testing.T) {
	r := newPebbleRig(t, testpebble.Opts{})
	r.seed(func(st *store.Store) { // this one is about an account without an address
		if _, err := st.W.Exec(`DELETE FROM meta WHERE key = 'acme_email'`); err != nil {
			t.Fatal(err)
		}
	})
	first, second := "heal1.example.com", "heal2.example.com"
	r.addDomain(first)
	p1, _ := r.procServer()
	r.waitCert(first)
	kill9(t, p1)
	dirs, _ := filepath.Glob(filepath.Join(r.data, "caddy", "acme", "*", "users", "default"))
	if len(dirs) != 1 {
		t.Fatalf("account folders after the first issuance: %v", dirs)
	}
	ents, _ := os.ReadDir(dirs[0])
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") { // the registration: what a half-made account lacks
			if err := os.Remove(filepath.Join(dirs[0], e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dirs[0], "leftover"), []byte("x"), 0o600); err != nil { // not empty: the agent's heal leaves it
		t.Fatal(err)
	}
	r.addDomain(second)
	p2, _ := r.procServer()
	// The first start registered once; the poisoned start must register again (as the
	// contact default) for this test to prove anything.
	r.waitFor("the account to be registered as the contact default", 60*time.Second, func() bool { return strings.Count(r.p.Log(), "POST /sign-me-up") >= 2 })
	r.settle(6*time.Second, second)
	if r.hasCert(second) {
		t.Fatal("the second name was issued although its account contact is the refused one")
	}
	kill9(t, p2)
	r.seed(func(st *store.Store) {
		if _, err := st.W.Exec(`INSERT INTO meta(key, value) VALUES ('acme_email', 'ops@mailer.dev') ON CONFLICT(key) DO UPDATE SET value = excluded.value`); err != nil {
			t.Fatal(err)
		}
	})
	_, _ = r.procServer()
	r.waitCert(second)
}
