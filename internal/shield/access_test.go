package shield

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)} }
func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// recAudit records audit rows.
type recAudit struct {
	mu   sync.Mutex
	rows []audit.Entry
}

func (r *recAudit) Append(_ context.Context, e audit.Entry) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, e)
	return int64(len(r.rows)), nil
}

func (r *recAudit) actions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, e := range r.rows {
		if e.Phase == audit.PhaseIntent {
			out = append(out, e.Action)
		}
	}
	return out
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.Open(t)
	return st
}

type rig struct {
	st  *store.Store
	clk *clock
	aud *recAudit
	eps *Episodes
	acc *Access
	run string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{st: openStore(t), clk: newClock(), aud: &recAudit{}}
	r.run = filepath.Join(r.st.Dir, "run")
	if err := os.MkdirAll(r.run, 0o700); err != nil {
		t.Fatal(err)
	}
	r.reboot(t)
	return r
}

// reboot builds the parts again from the same store, as a server start does.
func (r *rig) reboot(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	r.eps = NewEpisodes(ctx, EpisodesDeps{Store: r.st, Audit: r.aud, Now: r.clk.now})
	r.acc = NewAccess(ctx, AccessDeps{Store: r.st, Audit: r.aud, Now: r.clk.now, Episodes: r.eps, RunDir: r.run, Hooks: true})
}

func req(host, peer string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "https://"+host+"/api/v1/actions/x", nil)
	r.Host = host
	r.RemoteAddr = addrPort(peer)
	return r
}

func addrPort(peer string) string {
	a := netip.MustParseAddr(peer)
	return netip.AddrPortFrom(a, 40000).String()
}

func entries(t *testing.T, now time.Time, cidrs ...string) []AccessEntry {
	t.Helper()
	var in []AccessInEntry
	for _, c := range cidrs {
		in = append(in, AccessInEntry{CIDR: c, Label: "office"})
	}
	out, err := ValidateEntries(in, now, domaincheck.CloudflareOverlaps)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (r *rig) enable(t *testing.T, requester string, cidrs ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := r.acc.Propose(ctx, entries(t, r.clk.now(), cidrs...), netip.MustParseAddr(requester)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.acc.Confirm(ctx, netip.MustParseAddr(requester)); err != nil {
		t.Fatal(err)
	}
}

func TestLoopbackAlwaysPasses(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.7")
	for _, host := range []string{"localhost:18990", "127.0.0.1", "[::1]:18990"} {
		peer := "127.0.0.1"
		if strings.Contains(host, "::1") {
			peer = "::1"
		}
		if !r.acc.Allowed(req(host, peer)) {
			t.Errorf("loopback %s from %s was denied", host, peer)
		}
	}
	// A remote peer that only says "Host: localhost" is not loopback.
	if r.acc.Allowed(req("localhost", "198.51.100.9")) {
		t.Error("a remote peer with Host: localhost passed")
	}
	if !r.acc.Allowed(req("panel.example.com", "203.0.113.7")) {
		t.Error("the allowed address was denied")
	}
	if r.acc.Allowed(req("panel.example.com", "198.51.100.9")) {
		t.Error("an address not on the list passed")
	}
}

func TestEnableRequiresRequesterOnList(t *testing.T) {
	r := newRig(t)
	_, err := r.acc.Propose(context.Background(), entries(t, r.clk.now(), "198.51.100.0/24"), netip.MustParseAddr("203.0.113.7"))
	if err != ErrRequesterNotOnList {
		t.Fatalf("got %v", err)
	}
	if r.acc.cur.Load() != nil {
		t.Fatal("a refused list was applied")
	}
	// An unknown requester is refused too.
	if _, err := r.acc.Propose(context.Background(), entries(t, r.clk.now(), "198.51.100.0/24"), netip.Addr{}); err != ErrPeerUnknown {
		t.Fatalf("got %v", err)
	}
	// Over the SSH tunnel (loopback), any list can be set: loopback always passes.
	if _, err := r.acc.Propose(context.Background(), entries(t, r.clk.now(), "198.51.100.0/24"), netip.MustParseAddr("127.0.0.1")); err != nil {
		t.Fatal(err)
	}
}

func TestCDNRangeRefused(t *testing.T) {
	now := time.Now()
	for _, c := range []string{"104.16.0.0/13", "104.16.1.1", "2606:4700::/32", "104.0.0.0/8"} {
		if _, err := ValidateEntries([]AccessInEntry{{CIDR: c}}, now, domaincheck.CloudflareOverlaps); err == nil || !strings.Contains(err.Error(), "Cloudflare") {
			t.Errorf("%s: %v", c, err)
		}
	}
	bad := []AccessInEntry{{CIDR: "0.0.0.0/0"}, {CIDR: "::/0"}, {CIDR: "not an ip"}, {CIDR: "fe80::1%eth0"}, {CIDR: "10.0.0.1", Label: "a\x1bb"}, {CIDR: "10.0.0.1", Label: strings.Repeat("x", 65)}}
	for _, b := range bad {
		if _, err := ValidateEntries([]AccessInEntry{b}, now, domaincheck.CloudflareOverlaps); err == nil {
			t.Errorf("%+v accepted", b)
		}
	}
	if _, err := ValidateEntries([]AccessInEntry{{CIDR: "10.0.0.1"}, {CIDR: "10.0.0.1/32"}}, now, nil); err == nil {
		t.Error("a duplicate was accepted")
	}
	many := make([]AccessInEntry, MaxAccessEntries+1)
	for i := range many {
		many[i] = AccessInEntry{CIDR: netip.AddrFrom4([4]byte{10, 0, byte(i), 1}).String()}
	}
	if _, err := ValidateEntries(many, now, nil); err == nil {
		t.Error("65 entries were accepted")
	}
	got, err := ValidateEntries([]AccessInEntry{{CIDR: " 203.0.113.9/24 "}, {CIDR: "2001:db8::1"}, {CIDR: "::ffff:192.0.2.1"}}, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].CIDR != "203.0.113.0/24" || got[1].CIDR != "2001:db8::1/128" || got[2].CIDR != "192.0.2.1/32" {
		t.Fatalf("not canonical: %+v", got)
	}
}

func TestPendingPastDeadlineFallsBackPerRequest(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.0/24")
	// A new list that leaves the old address out (set over the tunnel) is live at once...
	if _, err := r.acc.Propose(context.Background(), entries(t, r.clk.now(), "198.51.100.0/24"), netip.MustParseAddr("127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	if r.acc.Allowed(req("p.example", "203.0.113.7")) || !r.acc.Allowed(req("p.example", "198.51.100.5")) {
		t.Fatal("the pending list is not the one in force")
	}
	// ...and after the deadline the very next request is judged against the old one,
	// with no timer involved.
	r.clk.add(AccessWindow)
	if !r.acc.Allowed(req("p.example", "203.0.113.7")) {
		t.Fatal("the old list did not come back after the deadline")
	}
	if r.acc.Allowed(req("p.example", "198.51.100.5")) {
		t.Fatal("the expired list still lets people in")
	}
	if _, err := r.acc.Confirm(context.Background(), netip.MustParseAddr("198.51.100.5")); err != ErrNoPending {
		t.Fatalf("confirming after the deadline: %v", err)
	}
}

func TestAllowlistRevertAlerts(t *testing.T) {
	r := newRig(t)
	if _, err := r.acc.Propose(context.Background(), entries(t, r.clk.now(), "198.51.100.0/24"), netip.MustParseAddr("198.51.100.5")); err != nil {
		t.Fatal(err)
	}
	r.clk.add(AccessWindow + time.Second)
	// The first request after the deadline raises the alert (once), and the expired
	// list is dropped from the store.
	for range 3 {
		r.acc.Allowed(req("p.example", "203.0.113.7"))
	}
	waitFor(t, func() bool { return len(r.eps.Open()) == 1 })
	ep := r.eps.Open()[0]
	if ep.Source != SourceAllowlistReverted || !ep.Event {
		t.Fatalf("episode: %+v", ep)
	}
	waitFor(t, func() bool { return countAction(r.aud.actions(), "access.reverted") == 1 })
	// The two audit rows are written by the same background step in no fixed order: wait for
	// the alert row too, then check below that three requests opened it once only.
	waitFor(t, func() bool { return countAction(r.aud.actions(), "shield.alert_opened") >= 1 })
	waitFor(t, func() bool { return r.acc.cur.Load() == nil })
	if n := countAction(r.aud.actions(), "shield.alert_opened"); n != 1 {
		t.Fatalf("alert opened %d times", n)
	}
	var n int
	_ = r.st.R.QueryRow(`SELECT count(*) FROM meta WHERE key = ?`, MetaPanelAccess).Scan(&n)
	if n != 0 {
		t.Fatal("the expired list is still stored")
	}
	// Closes after a quiet hour, when somebody looks.
	r.clk.add(EpisodeQuiet)
	r.eps.Sweep(context.Background())
	if len(r.eps.Open()) != 0 || countAction(r.aud.actions(), "shield.alert_closed") != 1 {
		t.Fatalf("not closed: %v %v", r.eps.Open(), r.aud.actions())
	}
}

func countAction(list []string, a string) int {
	n := 0
	for _, x := range list {
		if x == a {
			n++
		}
	}
	return n
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestConfirmOnlyFromAllowedAddress(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.acc.Propose(ctx, entries(t, r.clk.now(), "198.51.100.0/24", "203.0.113.7"), netip.MustParseAddr("203.0.113.7")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.acc.Confirm(ctx, netip.MustParseAddr("192.0.2.1")); err != ErrConfirmNotAllowed {
		t.Fatalf("got %v", err)
	}
	// The page named another list than the one on trial: nothing is kept.
	if _, err := r.acc.Confirm(ctx, netip.MustParseAddr("198.51.100.20"), "203.0.113.0/24"); err != ErrPendingChanged {
		t.Fatal(err)
	}
	var seen []string
	for _, e := range r.acc.State().Pending {
		seen = append(seen, e.CIDR)
	}
	active, err := r.acc.Confirm(ctx, netip.MustParseAddr("198.51.100.20"), seen...)
	if err != nil || len(active) != 2 {
		t.Fatalf("%v %v", active, err)
	}
	// Confirmed survives the deadline and a restart.
	r.clk.add(time.Hour)
	r.reboot(t)
	if !r.acc.Allowed(req("p.example", "198.51.100.20")) || r.acc.Allowed(req("p.example", "192.0.2.1")) {
		t.Fatal("the confirmed list is not in force after a restart")
	}
}

func TestBootDropsPending(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.7")
	if _, err := r.acc.Propose(context.Background(), entries(t, r.clk.now(), "198.51.100.0/24"), netip.MustParseAddr("127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	r.reboot(t)
	st := r.acc.State()
	if len(st.Pending) != 0 || len(st.Active) != 1 {
		t.Fatalf("after boot: %+v", st)
	}
	if !r.acc.Allowed(req("p.example", "203.0.113.7")) || r.acc.Allowed(req("p.example", "198.51.100.5")) {
		t.Fatal("the pending list survived a restart")
	}
	var raw string
	_ = r.st.R.QueryRow(`SELECT value FROM meta WHERE key = ?`, MetaPanelAccess).Scan(&raw)
	if strings.Contains(raw, "198.51.100.0") {
		t.Fatalf("the pending list is still stored: %s", raw)
	}
}

func TestUnreadableStateDeniesExceptLoopback(t *testing.T) {
	r := newRig(t)
	if err := r.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO meta(key, value) VALUES (?, ?)`, MetaPanelAccess, `{"active":[{"cidr":"bogus"}]}`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.reboot(t)
	if !r.acc.Unreadable() {
		t.Fatal("not marked unreadable")
	}
	if r.acc.Allowed(req("p.example", "203.0.113.7")) {
		t.Fatal("an unreadable state let a remote address in")
	}
	if !r.acc.Allowed(req("localhost", "127.0.0.1")) {
		t.Fatal("loopback was denied")
	}
	if _, err := r.acc.Propose(context.Background(), entries(t, r.clk.now(), "203.0.113.7"), netip.MustParseAddr("203.0.113.7")); err != ErrStateUnreadable {
		t.Fatalf("got %v", err)
	}
	// The console reset clears it.
	if err := r.acc.Reset(context.Background(), "test"); err != nil {
		t.Fatal(err)
	}
	if !r.acc.Allowed(req("p.example", "203.0.113.7")) {
		t.Fatal("still denied after a reset")
	}
}

func TestAccessResetFileWhenServerRuns(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.7")
	if err := os.WriteFile(filepath.Join(r.run, ResetFileName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !r.acc.Allowed(req("p.example", "198.51.100.9")) {
		t.Fatal("the reset file did not clear the list on a denied request")
	}
	if _, err := os.Stat(filepath.Join(r.run, ResetFileName)); !os.IsNotExist(err) {
		t.Fatal("the reset file was not deleted")
	}
	if countAction(r.aud.actions(), "access.reset") != 1 {
		t.Fatalf("audit: %v", r.aud.actions())
	}
	if len(r.eps.Open()) != 1 || r.eps.Open()[0].Source != SourceAllowlistReset {
		t.Fatalf("alert: %+v", r.eps.Open())
	}
	if r.acc.cur.Load() != nil {
		t.Fatal("the list is still in force")
	}
}

func TestResetFileCheckedOnlyOnDenyAtMostOncePerSecond(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.7")
	// An allowed request never looks for the file.
	if err := os.WriteFile(filepath.Join(r.run, ResetFileName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		r.acc.Allowed(req("p.example", "203.0.113.7"))
	}
	if r.acc.lastReset.Load() != 0 {
		t.Fatal("an allowed request looked for the reset file")
	}
	os.Remove(filepath.Join(r.run, ResetFileName))
	// A denied request looks once; within the same second no other denied request does.
	if r.acc.Allowed(req("p.example", "198.51.100.9")) {
		t.Fatal("denied address passed")
	}
	first := r.acc.lastReset.Load()
	if first == 0 {
		t.Fatal("a denied request did not look")
	}
	if err := os.WriteFile(filepath.Join(r.run, ResetFileName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.clk.add(500 * time.Millisecond)
	if r.acc.Allowed(req("p.example", "198.51.100.9")) {
		t.Fatal("looked again within a second")
	}
	r.clk.add(600 * time.Millisecond)
	if !r.acc.Allowed(req("p.example", "198.51.100.9")) {
		t.Fatal("did not look again after a second")
	}
	// A link in its place is ignored.
	r.enable(t, "203.0.113.7", "203.0.113.7")
	target := filepath.Join(t.TempDir(), "t")
	_ = os.WriteFile(target, nil, 0o600)
	if err := os.Symlink(target, filepath.Join(r.run, ResetFileName)); err != nil {
		t.Fatal(err)
	}
	r.clk.add(2 * time.Second)
	if r.acc.Allowed(req("p.example", "198.51.100.9")) {
		t.Fatal("a link was taken for the reset file")
	}
}

func TestDisableIsImmediate(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.7")
	n, err := r.acc.Disable(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if !r.acc.Allowed(req("p.example", "198.51.100.9")) || r.acc.cur.Load() != nil {
		t.Fatal("still in force")
	}
}

func TestDeniedResponse(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.7")
	h := r.acc.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { t.Error("the handler ran for a denied request") }))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req("p.example", "198.51.100.9"))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"code":"ip_not_allowed"`) || !strings.Contains(w.Body.String(), "access reset") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	page := httptest.NewRequest(http.MethodGet, "https://p.example/", nil)
	page.RemoteAddr = addrPort("198.51.100.9")
	h.ServeHTTP(w, page)
	if w.Code != http.StatusForbidden || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("%d %s", w.Code, w.Header())
	}
}

func TestOffCostsOneAtomicLoad(t *testing.T) {
	a := NewAccess(context.Background(), AccessDeps{})
	r := req("p.example", "198.51.100.9")
	if n := testing.AllocsPerRun(1000, func() { a.Allowed(r) }); n != 0 {
		t.Fatalf("off allocates %v per request", n)
	}
}

func BenchmarkAccessOff(b *testing.B) {
	a := NewAccess(context.Background(), AccessDeps{})
	r := req("p.example", "198.51.100.9")
	b.ReportAllocs()
	for b.Loop() {
		a.Allowed(r)
	}
}

func TestNoTimer(t *testing.T) {
	r := newRig(t) // the store's own connection goroutines are not ShieldDock's
	time.Sleep(20 * time.Millisecond)
	before := runtime.NumGoroutine()
	r.enable(t, "203.0.113.7", "203.0.113.7")
	_ = NewHostChecks(HostChecksDeps{FS: emptyFS{}}).Get(context.Background())
	for range 10 {
		r.acc.Allowed(req("p.example", "198.51.100.9"))
	}
	time.Sleep(50 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines %d -> %d: ShieldDock must not leave anything running", before, after)
	}
}

// A signed webhook delivery passes the allowlist on its signature (only the two exact
// routes, POST, in plain form); an action does not; with "webhooks must also pass the
// allowlist" on, a delivery is judged like everything else, and the setting survives a
// restart.
func TestSignedWebhooksPassTheAllowlist(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.7")
	post := func(target string) *http.Request {
		q := httptest.NewRequest(http.MethodPost, "https://panel.example.com"+target, nil)
		q.Host = "panel.example.com"
		q.RemoteAddr = addrPort("140.82.112.1")
		return q
	}
	const id = "0123456789abcdef01234567"
	for _, p := range []string{"/api/v1/hooks/github", "/api/v1/hooks/" + id} {
		if !r.acc.Allowed(post(p)) {
			t.Errorf("POST %s from a GitHub address was denied", p)
		}
	}
	for _, p := range []string{"/api/v1/actions/system.info", "/api/v1/hooks/" + id + "/x", "/api/v1/hooks/" + strings.ToUpper(id), "/api/v1/hooks/abc",
		"/api/v1/hooks//github", "/api/v1/hooks/%67ithub", "/api/v1/hooks/../actions/system.info", "/api/v1/github/manifest/callback", "/api/v1/hooks/github/"} {
		if r.acc.Allowed(post(p)) {
			t.Errorf("POST %s passed the allowlist", p)
		}
	}
	get := post("/api/v1/hooks/github")
	get.Method = http.MethodGet
	if r.acc.Allowed(get) {
		t.Error("a GET to the hook route passed")
	}
	if err := r.acc.SetHooksStrict(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if r.acc.Allowed(post("/api/v1/hooks/github")) {
		t.Error("with the setting on, a delivery from an address not on the list passed")
	}
	r.reboot(t)
	if !r.acc.HooksStrict() || r.acc.Allowed(post("/api/v1/hooks/github")) {
		t.Error("the setting did not survive a restart")
	}
	// Without the hook routes (no webhook config) nothing is exempt.
	r.acc.hooks = false
	_ = r.acc.SetHooksStrict(context.Background(), false)
	if r.acc.Allowed(post("/api/v1/hooks/github")) {
		t.Error("a delivery passed on a server without the hook routes")
	}
}

// A request and the daily housekeeping sweep both see an expired trial: "reverted" is
// raised exactly once, whichever gets there first (the shared compare-and-swap).
func TestSweepAndRequestRaiseRevertedOnce(t *testing.T) {
	for round := range 10 {
		r := newRig(t)
		if _, err := r.acc.Propose(context.Background(), entries(t, r.clk.now(), "198.51.100.0/24"), netip.MustParseAddr("198.51.100.5")); err != nil {
			t.Fatal(err)
		}
		r.clk.add(AccessWindow + time.Second)
		var wg sync.WaitGroup
		var swept sync.Map
		for i := range 8 {
			wg.Add(2)
			go func() { defer wg.Done(); r.acc.Allowed(req("p.example", "203.0.113.7")) }()
			go func() {
				defer wg.Done()
				if r.acc.SweepExpired(context.Background()) {
					swept.Store(i, true)
				}
			}()
		}
		wg.Wait()
		waitFor(t, func() bool { return countAction(r.aud.actions(), "access.reverted") >= 1 })
		time.Sleep(30 * time.Millisecond)
		if n := countAction(r.aud.actions(), "access.reverted"); n != 1 {
			t.Fatalf("round %d: reverted %d times", round, n)
		}
		if n := countAction(r.aud.actions(), "shield.alert_opened"); n != 1 {
			t.Fatalf("round %d: alert opened %d times", round, n)
		}
		n := 0
		swept.Range(func(_, _ any) bool { n++; return true })
		if n > 1 {
			t.Fatalf("round %d: %d sweeps reported a revert", round, n)
		}
		if r.acc.SweepExpired(context.Background()) {
			t.Fatal("a second sweep reverted again")
		}
	}
}

// With nothing for a request to notice, the sweep alone reverts the trial and drops it
// from the store.
func TestSweepRevertsWithoutARequest(t *testing.T) {
	r := newRig(t)
	if _, err := r.acc.Propose(context.Background(), entries(t, r.clk.now(), "198.51.100.0/24"), netip.MustParseAddr("198.51.100.5")); err != nil {
		t.Fatal(err)
	}
	if r.acc.SweepExpired(context.Background()) {
		t.Fatal("swept before the deadline")
	}
	r.clk.add(AccessWindow + time.Second)
	if !r.acc.SweepExpired(context.Background()) {
		t.Fatal("did not sweep")
	}
	var n int
	_ = r.st.R.QueryRow(`SELECT count(*) FROM meta WHERE key = ?`, MetaPanelAccess).Scan(&n)
	if n != 0 || len(r.eps.Open()) != 1 || r.eps.Open()[0].Source != SourceAllowlistReverted {
		t.Fatalf("stored %d, episodes %+v", n, r.eps.Open())
	}
}
