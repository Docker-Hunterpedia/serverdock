package deploy

import (
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// fakeSources plays check.torproject.org and download.db-ip.com.
type fakeSources struct {
	mu       sync.Mutex
	tor      string
	country  map[string]string // month -> CSV
	status   int               // answer everything with this instead
	location string
	asked    []string
	files    map[string]string // path -> body
}

func (s *fakeSources) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, r.URL.Path)
	switch {
	case s.location != "" && r.URL.Path != "/elsewhere":
		http.Redirect(w, r, s.location, http.StatusFound)
	case s.status != 0:
		w.WriteHeader(s.status)
	case s.files[r.URL.Path] != "":
		_, _ = io.WriteString(w, s.files[r.URL.Path])
	case r.URL.Path == "/tor":
		_, _ = io.WriteString(w, s.tor)
	default:
		csv, ok := s.country[strings.TrimPrefix(r.URL.Path, "/country/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if !strings.HasPrefix(csv, "raw:") {
			gz := gzip.NewWriter(w)
			_, _ = io.WriteString(gz, csv)
			_ = gz.Close()
			return
		}
		_, _ = io.WriteString(w, csv[4:])
	}
}

func torText(n int) string {
	var b strings.Builder
	b.WriteString("# exits\n")
	for i := range n {
		fmt.Fprintf(&b, "45.%d.%d.%d\n", i>>16, i>>8&255, i&255)
	}
	return b.String()
}

func countryCSV(n int, cc string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "2.%d.%d.0,2.%d.%d.9,%s\n", i>>8, i&255, i>>8, i&255, cc)
	}
	return b.String()
}

type netRig struct {
	t    *testing.T
	st   *store.Store
	h    *netdataHub
	src  *fakeSources
	reg  *actions.Registry
	sys  *actions.SystemInvoker
	jobs *jobs.Store
	now  time.Time
}

func newNetRig(t *testing.T, st *store.Store, ss *ServerSync) *netRig {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	js := jobs.NewStore(st, nil)
	sched, err := jobs.NewScheduler(jobs.Config{Store: js, Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	g := &netRig{t: t, st: st, jobs: js, src: &fakeSources{country: map[string]string{}}, now: time.Now()}
	srv := httptest.NewTLSServer(g.src)
	t.Cleanup(srv.Close)
	g.h = newNetdataHub(&GuardDeps{DB: st, Data: t.TempDir(), Log: log, Servers: ss, Jobs: sched})
	g.h.client = func(context.Context, time.Duration) *http.Client {
		c := srv.Client()
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return c
	}
	g.h.torURL, g.h.countryURL = srv.URL+"/tor", srv.URL+"/country/%s"
	g.src.files = map[string]string{}
	for i := range g.h.hosting {
		g.h.hosting[i].url, g.h.hosting[i].lim.Min = srv.URL+"/"+g.h.hosting[i].key, 2
	}
	g.h.minTor, g.h.minCountry = 5, 5
	g.h.now = func() time.Time { return g.now }
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	g.reg = actions.New(al, log)
	g.h.register(g.reg)
	g.sys = g.reg.SystemInvoker()
	return g
}

func (g *netRig) call(a actions.Actor, name string, in any) (any, error) {
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), a, name, raw, actions.Options{})
	return res.Out, err
}

// press runs an action as an admin and then the job it queued.
func (g *netRig) press(name string, in any) {
	g.t.Helper()
	if _, err := g.call(adminActor(), name, in); err != nil {
		g.t.Fatal(name, err)
	}
	g.run()
}

func (g *netRig) run() {
	g.t.Helper()
	mustExec(g.t, g.st, `DELETE FROM jobs`)
	if _, err := g.sys.Invoke(context.Background(), "netdata.run_refresh", []byte(`{}`), actions.Options{}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *netRig) row(k netdata.Kind) netdataRow {
	g.t.Helper()
	r, err := g.h.row(context.Background(), k)
	if err != nil {
		g.t.Fatal(err)
	}
	return r
}

// queued is when the next job runs, zero when none is queued.
func (g *netRig) queued() time.Time {
	g.t.Helper()
	at, _, err := g.jobs.QueuedSystem(context.Background(), jobs.KindNetdataRefresh)
	if err != nil {
		g.t.Fatal(err)
	}
	return at
}

func TestNetdataTorDownloadRules(t *testing.T) {
	g := newNetRig(t, openStore(t), nil)
	// Off: nothing is fetched and nothing is queued.
	g.run()
	if len(g.src.asked) != 0 || !g.queued().IsZero() {
		t.Fatal(g.src.asked, g.queued())
	}
	g.src.tor = torText(100)
	g.press("netdata.set", m{"kind": "tor", "auto": true})
	r := g.row(netdata.Tor)
	if r.entries != 100 || r.sha == "" || r.lastError != "" || g.h.master(r) == 0 {
		t.Fatalf("%+v", r)
	}
	if d := g.queued().Sub(g.now); d < 23*time.Hour || d > 25*time.Hour {
		t.Error("next run in", d)
	}
	files := netdata.Shared(g.h.dir())
	if got, err := files.Lookup(netdata.Tor, netip.MustParseAddr("45.0.0.3")); err != nil || !got.Listed {
		t.Fatal(got, err)
	}
	// Not due again the same day.
	n := len(g.src.asked)
	g.run()
	if len(g.src.asked) != n {
		t.Error("fetched again")
	}
	before := r
	for name, c := range map[string]struct {
		set  func()
		want string
	}{
		"redirect": {func() { g.src.location = "/elsewhere" }, "redirect"},
		"500":      {func() { g.src.status = 500 }, "answered 500"},
		"bad line": {func() { g.src.tor = torText(200) + "10.0.0.1\n" }, "not a public address"},
		"html":     {func() { g.src.tor = "<html>\n" }, "not a public address"},
		"too big":  {func() { g.src.tor = torText(200) + strings.Repeat("#aaaaaaaaaaaaaaaaaaaaaaaa\n", 30_000) }, "larger than"},
		"too many": {func() { g.src.tor = torText(netdata.MaxTorEntries + 1) }, "more than"},
	} {
		g.src.location, g.src.status, g.src.tor = "", 0, torText(100)
		c.set()
		g.press("netdata.refresh", m{"kind": "tor"})
		r := g.row(netdata.Tor)
		if !strings.Contains(r.lastError, c.want) || r.sha != before.sha || r.entries != 100 {
			t.Errorf("%s: %+v", name, r)
		}
		if ref, _ := g.h.refused(); ref != nil {
			t.Errorf("%s: can be accepted", name)
		}
	}
	g.src.location, g.src.status = "", 0
	for _, a := range g.src.asked {
		if a == "/elsewhere" {
			t.Error("the redirect was followed")
		}
	}
	// Refused for its size only: the old list stays, and an admin may accept it.
	g.src.tor = torText(40)
	g.press("netdata.refresh", m{"kind": "tor"})
	if r := g.row(netdata.Tor); r.sha != before.sha || !strings.Contains(r.lastError, "shrank") {
		t.Fatalf("%+v", r)
	}
	out, err := g.call(adminActor(), "netdata.status", m{})
	if err != nil {
		t.Fatal(err)
	}
	tor := out.(NetdataStatus).Items[1]
	if tor.Refused == nil || tor.Refused.Entries != 40 || tor.Entries != 100 || !tor.Present {
		t.Fatalf("%+v", tor)
	}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
	var denied *actions.DeniedError
	seen := m{"sha256": tor.Refused.SHA256}
	if _, err := g.call(stale, "netdata.tor_accept", seen); !errors.As(err, &denied) || denied.Code != "mfa_required" {
		t.Fatal(err)
	}
	// Another list is refused meanwhile: the one the admin saw is not what would be installed.
	g.src.tor = torText(30)
	g.press("netdata.refresh", m{"kind": "tor"})
	if _, err := g.call(adminActor(), "netdata.tor_accept", seen); !errors.Is(err, actions.ErrConflict) {
		t.Fatal(err)
	}
	if r := g.row(netdata.Tor); r.sha != before.sha {
		t.Fatal("installed")
	}
	g.src.tor = torText(40)
	g.press("netdata.refresh", m{"kind": "tor"})
	ref, _ := g.h.refused()
	g.press("netdata.tor_accept", m{"sha256": ref.SHA256})
	if r := g.row(netdata.Tor); r.entries != 40 || r.lastError != "" || r.sha == before.sha {
		t.Fatalf("%+v", r)
	}
	if _, err := g.call(adminActor(), "netdata.tor_accept", m{"sha256": ref.SHA256}); !errors.Is(err, actions.ErrConflict) {
		t.Error(err)
	}
	// The minimum count.
	g.src.tor = torText(4)
	if err := g.h.change(context.Background(), netdata.Tor, func(r *netdataRow) { r.entries = 1 }); err != nil {
		t.Fatal(err)
	}
	g.press("netdata.refresh", m{"kind": "tor"})
	if r := g.row(netdata.Tor); !strings.Contains(r.lastError, "fewer than") || r.entries != 1 {
		t.Fatalf("%+v", r)
	}
	g.press("netdata.remove", m{"kind": "tor"})
	if r := g.row(netdata.Tor); r.auto || r.sha != "" || r.lastError != "" || !g.queued().IsZero() {
		t.Fatalf("%+v %v", r, g.queued())
	}
	if _, err := os.Stat(netdata.Path(g.h.dir(), netdata.Tor)); !os.IsNotExist(err) {
		t.Error(err)
	}
}

func TestNetdataCountryDownloadRules(t *testing.T) {
	g := newNetRig(t, openStore(t), nil)
	month := g.now.UTC().Format("2006-01")
	last := g.now.UTC().AddDate(0, 0, -g.now.UTC().Day()).Format("2006-01")
	// This month's file is not there yet: last month's is taken.
	g.src.country[last] = countryCSV(20, "DE")
	g.press("netdata.set", m{"kind": "country", "auto": true})
	r := g.row(netdata.Country)
	if r.listDate != last || r.entries != 20 || r.lastError != "" {
		t.Fatalf("%+v %v", r, g.src.asked)
	}
	g.now = g.now.Add(25 * time.Hour)
	month = g.now.UTC().Format("2006-01")
	before := r
	for name, c := range map[string]struct{ file, want string }{
		"one bad line": {countryCSV(20, "DE") + "x\n", "line 21"},
		"not gzip":     {"raw:<html>", "gzip"},
		"cut off":      {"raw:\x1f\x8b\x08\x00\x00\x00\x00\x00\x00\x03abc", "refused"},
		"shrank":       {countryCSV(9, "DE"), "shrank"},
		"too few":      {countryCSV(4, "DE"), "fewer than"},
		"order":        {countryCSV(20, "DE") + "1.0.0.0,1.0.0.1,DE\n", "out of order"},
	} {
		g.src.country = map[string]string{month: c.file}
		g.press("netdata.refresh", m{"kind": "country"})
		if r := g.row(netdata.Country); !strings.Contains(r.lastError, c.want) || r.sha != before.sha {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if left, _ := os.ReadDir(g.h.dir()); len(left) != 1 {
		t.Error("temporary files stay:", left)
	}
	g.src.country = map[string]string{month: countryCSV(30, "SY")}
	g.press("netdata.refresh", m{"kind": "country"})
	if r := g.row(netdata.Country); r.listDate != month || r.entries != 30 {
		t.Fatalf("%+v", r)
	}
	// With this month's file nothing is fetched again this month; a run stays queued.
	n := len(g.src.asked)
	g.now = g.now.Add(25 * time.Hour)
	if g.now.UTC().Format("2006-01") == month {
		g.run()
		if len(g.src.asked) != n || g.queued().IsZero() {
			t.Error("fetched again, or no next run", g.src.asked[n:], g.queued())
		}
	}
}

// The client that is really used reaches public addresses only, and follows no redirect.
func TestNetdataClientIsGuarded(t *testing.T) {
	h := newNetdataHub(&GuardDeps{Outbound: func(context.Context) netpolicy.Policy { return netpolicy.Policy{} }})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("reached") }))
	defer srv.Close()
	err := h.fetch(context.Background(), srv.URL, time.Second, 100, func(io.Reader) error { return nil })
	if err == nil || err.Error() != "the source could not be reached" {
		t.Error(err)
	}
	c := h.client(context.Background(), time.Second)
	if c.CheckRedirect(nil, nil) != http.ErrUseLastResponse || c.Transport.(*http.Transport).Proxy != nil || c.Timeout != time.Second {
		t.Error("redirects, proxy or timeout")
	}
	for i, src := range hostingSources() {
		if h.hosting[i].url != src.url || !strings.HasPrefix(src.url, "https://") || src.lim.Min < 10 || src.lim.Download < 1 {
			t.Error("hosting source", src.name)
		}
	}
	if h.torURL != torListURL || h.countryURL != countryListURL || h.minCountry != netdata.MinCountryRows || h.minTor != netdata.MinTorEntries {
		t.Error("defaults")
	}
}

func TestNetdataActionsAreForAdminSessions(t *testing.T) {
	g := newNetRig(t, openStore(t), nil)
	for name, in := range map[string]any{"netdata.status": m{}, "netdata.set": m{"kind": "tor", "auto": true},
		"netdata.refresh": m{"kind": "tor"}, "netdata.remove": m{"kind": "tor"}, "netdata.tor_accept": m{"sha256": strings.Repeat("a", 64)}, "netdata.run_refresh": m{}} {
		member := actions.UserActor("2", actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour))
		for _, a := range []actions.Actor{adminTok, readTok, actions.MCPActor("1", actions.RoleAdmin), member} {
			if _, err := g.call(a, name, in); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s as %s: %v", name, a.Kind(), err)
			}
		}
	}
	for _, bad := range []any{m{"kind": "azure"}, m{"kind": "../tor"}, m{}} {
		if _, err := g.call(adminActor(), "netdata.refresh", bad); !errors.Is(err, actions.ErrInvalidInput) {
			t.Error(bad, err)
		}
	}
}

// netAgent is the netdata side of an enrolled server.
type netAgent struct {
	files  *netdata.Files
	mu     sync.Mutex
	pieces int
	failAt int // the piece that breaks the transfer
	every  int // and every so manyth after it, when set
}

func (a *netAgent) handler(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var p netdata.PutArgs
	if err := agent.DecodeArgs(raw, &p); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(p.Data) > 0 {
		a.pieces++
		if a.pieces == a.failAt || (a.every > 0 && a.pieces%a.every == 0) {
			return nil, &agent.OpError{Code: agent.CodeUnavailable, Msg: "cut off"}
		}
	}
	return a.files.Put(p)
}

func TestNetdataReachesServers(t *testing.T) {
	sr := newSyncRig(t)
	g := newNetRig(t, sr.DB, sr.ss)
	g.src.country[g.now.UTC().Format("2006-01")] = countryCSV(25_000, "DE") // several pieces
	// web1 uses country data; web2 has no guarded app and is left alone.
	svc := sr.service(t, "web1", "shop", "web")
	sr.service(t, "web2", "blog", "web")
	mustExec(t, sr.DB, `INSERT INTO app_guard(service_id, log_country, created_at, updated_at) VALUES (?, 1, 1, 1)`, svc)

	// web1 is not enrolled at the download: nothing is lost and no retry loop starts.
	g.press("netdata.refresh", m{"kind": "country"})
	r := g.row(netdata.Country)
	if r.sha == "" || !g.queued().IsZero() {
		t.Fatalf("%+v %v", r, g.queued())
	}
	if got := g.h.onServer(context.Background(), "web1", r); got.State != "offline" {
		t.Error(got)
	}

	// It connects, and the transfer is cut off in the middle.
	a := &netAgent{files: netdata.Shared(t.TempDir()), failAt: 3}
	sr.box.extra = map[string]agent.Handler{agent.OpNetdataPut: a.handler}
	sr.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapGuard}
	sr.start(t, "web1")
	if need, err := g.h.needs(context.Background(), netdata.Country); err != nil || strings.Join(need, ",") != ",web1" {
		t.Fatal(need, err)
	}
	if err := g.h.g.QueueNetdata(context.Background()); err != nil || g.queued().IsZero() {
		t.Fatal("not queued after a sync", err)
	}
	g.run()
	got := g.h.onServer(context.Background(), "web1", r)
	if got.State != "sending" || got.Have != 2*netdata.PieceBytes || got.Size <= got.Have {
		t.Fatalf("%+v", got)
	}
	if d := g.queued().Sub(g.now); d < time.Minute || d > time.Hour {
		t.Error("no retry:", d)
	}
	// The next job goes on where it stopped.
	before := a.pieces
	g.run()
	got = g.h.onServer(context.Background(), "web1", r)
	if got.State != "ready" || a.files.Hash(netdata.Country) != r.sha {
		t.Fatalf("%+v", got)
	}
	if sent, all := a.pieces-before, int((got.Size+netdata.PieceBytes-1)/netdata.PieceBytes); sent != all-2 {
		t.Errorf("sent %d of %d pieces again", sent, all)
	}
	if !g.queued().IsZero() {
		t.Error("something is still queued", g.queued())
	}
	// An agent without a file is sent nothing twice.
	before = a.pieces
	g.run()
	if a.pieces != before {
		t.Error("sent again")
	}
	g.press("netdata.remove", m{"kind": "country"})
	if a.files.Hash(netdata.Country) != "" {
		t.Error("the file stays on the server")
	}
}

// This server's agent shares the hub's directory: the probe makes it read the new file.
func TestNetdataThisServer(t *testing.T) {
	g := newNetRig(t, openStore(t), nil)
	files := netdata.Shared(g.h.dir())
	a := &netAgent{files: files}
	h := map[string]agent.Handler{agent.OpNetdataPut: a.handler}
	g.h.g.Ops = agentops.NewClient(localCall(t, h, agent.CapGuard))
	month := g.now.UTC().Format("2006-01")
	g.src.country[month] = countryCSV(10, "DE")
	g.press("netdata.refresh", m{"kind": "country"})
	addr := netip.MustParseAddr("2.0.0.1")
	lookup := func() string {
		got, err := files.Lookup(netdata.Country, addr)
		if err != nil {
			t.Fatal(err)
		}
		return got.Country
	}
	if lookup() != "DE" {
		t.Fatal(lookup())
	}
	g.src.country[month] = countryCSV(10, "SY")
	g.press("netdata.refresh", m{"kind": "country"})
	if lookup() != "SY" || a.pieces != 0 {
		t.Error(lookup(), a.pieces)
	}
	if got := g.h.onServer(context.Background(), "", g.row(netdata.Country)); got.State != "ready" {
		t.Error(got)
	}
}

// inProcess calls handlers as this server's agent does.
type inProcess map[string]agent.Handler

func (p inProcess) Call(ctx context.Context, op string, args any, _ func(agent.Line)) (json.RawMessage, error) {
	h, ok := p[op]
	if !ok {
		return nil, &agent.OpError{Code: agent.CodeInvalid, Msg: "unknown op"}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	res, err := h(ctx, raw, nil)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

func localCall(t *testing.T, h map[string]agent.Handler, caps ...string) inProcess {
	t.Helper()
	h[agent.OpServerInfo] = hubtest.InfoHandler(hubtest.Instance, caps...)
	return h
}

// prefixes is a list of n /24 networks from 45.first.0.0 on, in each source's own shape.
func prefixes(shape string, first, n int) string {
	var e []string
	for i := range n {
		p := fmt.Sprintf("45.%d.%d.0/24", first, i*2)
		switch shape {
		case "aws":
			e = append(e, fmt.Sprintf(`{"ip_prefix":%q,"service":"EC2"}`, p))
		case "oracle":
			e = append(e, fmt.Sprintf(`{"cidr":%q}`, p))
		default:
			e = append(e, fmt.Sprintf(`{"ipv4Prefix":%q}`, p))
		}
	}
	list := strings.Join(e, ",")
	switch shape {
	case "aws":
		return `{"prefixes":[` + list + `],"ipv6_prefixes":[]}`
	case "oracle":
		return `{"regions":[{"cidrs":[` + list + `]}]}`
	}
	return `{"prefixes":[` + list + `]}`
}

func TestNetdataHostingSources(t *testing.T) {
	g := newNetRig(t, openStore(t), nil)
	good := map[string]string{"/aws": prefixes("aws", 1, 10), "/gcloud": prefixes("list", 2, 10), "/oracle": prefixes("oracle", 3, 10), "/bing": prefixes("list", 4, 10)}
	// Off: nothing is asked, not by the job and not by the daily run.
	g.h.g.NetdataDaily(context.Background())
	g.run()
	if len(g.src.asked) != 0 || !g.queued().IsZero() {
		t.Fatal(g.src.asked, g.queued())
	}
	// One source is broken from the start: the others are not spoiled, and it is named.
	g.src.files = map[string]string{"/aws": good["/aws"], "/gcloud": "<html>", "/oracle": good["/oracle"], "/bing": good["/bing"]}
	g.press("netdata.set", m{"kind": "hosting", "auto": true})
	r := g.row(netdata.Hosting)
	if r.entries != 30 || !strings.HasPrefix(r.lastError, "Google Cloud: refused") || strings.Contains(r.lastError, "AWS") || r.sha == "" {
		t.Fatalf("%+v", r)
	}
	files := netdata.Shared(g.h.dir())
	listed := func(k netdata.Kind, a string) bool {
		t.Helper()
		got, err := files.Lookup(k, netip.MustParseAddr(a))
		if err != nil {
			t.Fatal(a, err)
		}
		return got.Listed
	}
	// The probe of the server makes it read the new file.
	reload := func() {
		files.Release(netdata.Hosting)
	}
	if !listed(netdata.Hosting, "45.1.0.1") || listed(netdata.Hosting, "45.2.0.1") || !listed(netdata.Search, "45.4.0.1") || listed(netdata.Hosting, "45.4.0.1") {
		t.Fatal("the lists")
	}
	g.src.files = good
	g.press("netdata.refresh", m{"kind": "hosting"})
	reload()
	before := g.row(netdata.Hosting)
	if before.entries != 40 || before.lastError != "" || !listed(netdata.Hosting, "45.2.0.1") {
		t.Fatalf("%+v", before)
	}
	// Weekly: the daily run queues nothing for six days, then does.
	g.now = g.now.Add(6 * 24 * time.Hour)
	mustExec(t, g.st, `DELETE FROM jobs`)
	g.h.g.NetdataDaily(context.Background())
	if !g.queued().IsZero() {
		t.Error("queued after 6 days")
	}
	// (NetdataDaily reads the real clock; make the stored try a week old.)
	old := sql.NullInt64{Int64: time.Now().Add(-7 * 24 * time.Hour).Unix(), Valid: true}
	if err := g.h.change(context.Background(), netdata.Hosting, func(r *netdataRow) { r.tried = old }); err != nil {
		t.Fatal(err)
	}
	g.h.g.NetdataDaily(context.Background())
	if g.queued().IsZero() {
		t.Error("not queued after a week")
	}
	// Each failing way keeps that source's last list.
	for name, c := range map[string]struct {
		body, want string
	}{
		"shrank":   {prefixes("aws", 1, 4), "AWS: refused: shrank"},
		"too few":  {prefixes("aws", 1, 1), "AWS: refused: the list has 1 ranges"},
		"bad line": {strings.Replace(prefixes("aws", 1, 20), "45.1.0.0/24", "10.0.0.0/8", 1), "AWS: refused"},
		"too big":  {prefixes("aws", 1, 20) + strings.Repeat(" ", int(netdata.LimitsAWS.Download)), "AWS: refused: the list is larger"},
	} {
		g.src.files = map[string]string{"/aws": c.body, "/gcloud": good["/gcloud"], "/oracle": good["/oracle"], "/bing": good["/bing"]}
		g.press("netdata.refresh", m{"kind": "hosting"})
		reload()
		r := g.row(netdata.Hosting)
		if !strings.HasPrefix(r.lastError, c.want) || r.entries != 40 || r.sha != before.sha || !listed(netdata.Hosting, "45.1.18.1") {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// A redirect and a source that is gone, all at once: everything stays.
	g.src.location = "/elsewhere"
	g.press("netdata.refresh", m{"kind": "hosting"})
	g.src.location = ""
	r = g.row(netdata.Hosting)
	if r.sha != before.sha || !strings.Contains(r.lastError, "Bing: refused: the source answered with a redirect") || r.fetchedAt == 0 {
		t.Fatalf("%+v", r)
	}
	// A kept part is parsed again.
	if err := os.WriteFile(g.h.partPath(g.h.hosting[1]), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.src.files = map[string]string{"/aws": good["/aws"], "/oracle": good["/oracle"], "/bing": good["/bing"]}
	g.press("netdata.refresh", m{"kind": "hosting"})
	if r := g.row(netdata.Hosting); !strings.Contains(r.lastError, "Google Cloud: the kept list was damaged") || r.entries != 30 {
		t.Fatalf("%+v", r)
	}
	out, err := g.call(adminActor(), "netdata.status", m{})
	if err != nil {
		t.Fatal(err)
	}
	it := out.(NetdataStatus).Items[2]
	if it.Kind != "hosting" || !it.Present || fmt.Sprint(it.NotIncluded) != "[Microsoft Azure]" || len(it.Parts) != 4 || it.Parts[1].Name != "Google Cloud" || it.Parts[1].Error == "" || it.Parts[0].Entries != 10 {
		t.Fatalf("%+v", it)
	}
	g.press("netdata.remove", m{"kind": "hosting"})
	if left, _ := os.ReadDir(g.h.dir()); len(left) != 0 {
		t.Error("files stay", left)
	}
	if r := g.row(netdata.Hosting); r.auto || r.sha != "" || len(r.parts) != 0 {
		t.Fatalf("%+v", r)
	}
}

// NETDATA_SRC=/dir: the saved files of the publishers through the whole download.
func TestNetdataRealSources(t *testing.T) {
	dir := os.Getenv("NETDATA_SRC")
	if dir == "" {
		t.Skip("NETDATA_SRC is not set")
	}
	g := newNetRig(t, openStore(t), nil)
	for i, src := range hostingSources() {
		g.h.hosting[i].lim = src.lim
	}
	for key, file := range map[string]string{"aws": "aws.json", "gcloud": "gcloud.json", "oracle": "oracle.json", "bing": "bingbot.json"} {
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		g.src.files["/"+key] = string(b)
	}
	g.press("netdata.refresh", m{"kind": "hosting"})
	r := g.row(netdata.Hosting)
	if r.lastError != "" || r.sha == "" {
		t.Fatalf("%+v", r)
	}
	t.Logf("%d prefixes %+v, file %d bytes", r.entries, r.parts, g.h.master(r))
}

// A bloated list is refused before it replaces the good one, and the others stay fresh.
func TestNetdataBloatedSourceKeepsTheGoodList(t *testing.T) {
	g := newNetRig(t, openStore(t), nil)
	good := map[string]string{"/aws": prefixes("aws", 1, 10), "/gcloud": prefixes("list", 2, 10), "/oracle": prefixes("oracle", 3, 10), "/bing": prefixes("list", 4, 10)}
	g.src.files = good
	g.press("netdata.refresh", m{"kind": "hosting"})
	before := g.row(netdata.Hosting)
	// Bing's stored list may take 4 KiB: 600 scattered addresses take more, and cover little.
	var e []string
	for i := range 600 {
		e = append(e, fmt.Sprintf(`{"ipv4Prefix":"45.9.%d.%d/32"}`, i/100, i%100*2))
	}
	g.src.files = map[string]string{"/aws": good["/aws"], "/gcloud": good["/gcloud"], "/oracle": good["/oracle"], "/bing": `{"prefixes":[` + strings.Join(e, ",") + `]}`}
	g.press("netdata.refresh", m{"kind": "hosting"})
	r := g.row(netdata.Hosting)
	if !strings.HasPrefix(r.lastError, "Bing: refused: the list takes more than") || r.sha != before.sha || r.parts["bing"].Entries != 10 {
		t.Fatalf("%+v", r)
	}
	// The honest list is taken again, not refused as shrunk.
	g.src.files = good
	g.press("netdata.refresh", m{"kind": "hosting"})
	if r := g.row(netdata.Hosting); r.lastError != "" {
		t.Fatalf("%+v", r)
	}
}

// The stored lists of all sources fit the server's file together.
func TestNetdataSourceSizesFitTheFile(t *testing.T) {
	sum := 64 // the headers
	for _, s := range hostingSources() {
		if s.lim.List <= 0 {
			t.Error(s.name, "has no size cap")
		}
		sum += s.lim.List
	}
	if sum > netdata.MaxHostingBytes {
		t.Error("together", sum)
	}
}

// Removing data switches protection off and forgets what a new list is held against.
func TestNetdataRemoveNeedsAFreshSecondFactor(t *testing.T) {
	g := newNetRig(t, openStore(t), nil)
	g.src.tor = torText(20)
	g.press("netdata.refresh", m{"kind": "tor"})
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
	var denied *actions.DeniedError
	if _, err := g.call(stale, "netdata.remove", m{"kind": "tor"}); !errors.As(err, &denied) || denied.Code != "mfa_required" {
		t.Fatal(err)
	}
	if r := g.row(netdata.Tor); r.sha == "" {
		t.Error("removed without it")
	}
}

// A hub that stops during "Download now" leaves a visible error; while it runs there is none.
func TestNetdataStopDuringADownload(t *testing.T) {
	g := newNetRig(t, openStore(t), nil)
	g.src.tor = torText(20)
	if _, err := g.call(adminActor(), "netdata.refresh", m{"kind": "tor"}); err != nil {
		t.Fatal(err)
	}
	item := func() NetdataItem {
		out, err := g.call(adminActor(), "netdata.status", m{})
		if err != nil {
			t.Fatal(err)
		}
		return out.(NetdataStatus).Items[1]
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	client := g.h.client
	g.h.client = func(c context.Context, d time.Duration) *http.Client {
		if it := item(); it.Error != "" || !it.Pending {
			t.Errorf("while it runs: %+v", it)
		}
		stop()
		return client(c, d)
	}
	if err := g.h.download(ctx); err == nil {
		t.Fatal("the stopped download ended well")
	}
	if it := item(); it.Error != "the download did not finish" || it.Pending {
		t.Fatalf("%+v", it)
	}
	g.h.client = client
	g.press("netdata.refresh", m{"kind": "tor"})
	if it := item(); it.Error != "" || !it.Present {
		t.Fatalf("%+v", it)
	}
}

// Data removed while a server was away is removed there after its next sync.
func TestNetdataRemovedWhileAServerWasAway(t *testing.T) {
	sr := newSyncRig(t)
	g := newNetRig(t, sr.DB, sr.ss)
	g.src.country[g.now.UTC().Format("2006-01")] = countryCSV(10, "DE")
	svc := sr.service(t, "web1", "shop", "web")
	mustExec(t, sr.DB, `INSERT INTO app_guard(service_id, log_country, created_at, updated_at) VALUES (?, 1, 1, 1)`, svc)
	// web1 holds the file from before; the data is removed while it is away.
	a := &netAgent{files: netdata.Shared(t.TempDir())}
	g.press("netdata.refresh", m{"kind": "country"})
	r := g.row(netdata.Country)
	b, err := os.ReadFile(netdata.Path(g.h.dir(), netdata.Country))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := a.files.Put(netdata.PutArgs{Kind: "country", SHA256: r.sha, Size: int64(len(b)), Data: b}); err != nil || !res.Done {
		t.Fatal(res, err)
	}
	g.press("netdata.remove", m{"kind": "country"})
	// And the app's setting is off before web1 returns.
	mustExec(t, sr.DB, `UPDATE app_guard SET log_country = 0`)
	sr.box.extra = map[string]agent.Handler{agent.OpNetdataPut: a.handler}
	sr.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapGuard}
	sr.start(t, "web1")
	mustExec(t, sr.DB, `DELETE FROM jobs`)
	if err := g.h.g.QueueNetdata(context.Background()); err != nil || g.queued().IsZero() {
		t.Fatal("not queued after the sync", err)
	}
	g.run()
	if a.files.Hash(netdata.Country) != "" {
		t.Error("the file stays on the server")
	}
}

// A run sends for a bounded time, and a server that does not get its file is retried ever later.
func TestNetdataSendingIsBoundedAndBacksOff(t *testing.T) {
	g := newNetRig(t, openStore(t), nil)
	a := &netAgent{files: netdata.Shared(t.TempDir())}
	broken := true
	g.h.g.Ops = agentops.NewClient(localCall(t, map[string]agent.Handler{agent.OpNetdataPut: func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
		if broken {
			return nil, &agent.OpError{Code: agent.CodeUnavailable, Msg: "no"}
		}
		return a.handler(ctx, raw, out)
	}}, agent.CapGuard))
	g.src.tor = torText(20)
	wait := func() time.Duration { return g.queued().Sub(g.now).Round(time.Minute) }
	g.press("netdata.refresh", m{"kind": "tor"})
	for _, want := range []time.Duration{30 * time.Minute, time.Hour} {
		g.run()
		if wait() != want {
			t.Error(wait(), "want", want)
		}
	}
	for range 10 {
		g.run()
	}
	if wait() != 24*time.Hour {
		t.Error("the cap", wait())
	}
	broken = false
	g.run()
	if !g.queued().IsZero() || a.files.Hash(netdata.Tor) == "" {
		t.Fatal("did not get through", g.queued())
	}
	// No time left: nothing is sent, and the job comes again.
	g.h.sendFor = 0
	before := a.pieces
	g.src.tor = torText(21)
	g.press("netdata.refresh", m{"kind": "tor"})
	if a.pieces != before || wait() != 15*time.Minute {
		t.Error("sent", a.pieces-before, "next", wait())
	}
}

// A list that doubled is refused like one that shrank; removing is the way to take it.
func TestNetdataDoubledSourceIsRefused(t *testing.T) {
	g := newNetRig(t, openStore(t), nil)
	lists := func(aws, bing string) map[string]string {
		return map[string]string{"/aws": aws, "/gcloud": prefixes("list", 2, 10), "/oracle": prefixes("oracle", 3, 10), "/bing": bing}
	}
	g.src.files = lists(prefixes("aws", 1, 100), prefixes("list", 4, 10))
	g.press("netdata.refresh", m{"kind": "hosting"})
	// An honest 10 to 25 passes.
	g.src.files = lists(prefixes("aws", 1, 100), prefixes("list", 4, 25))
	g.press("netdata.refresh", m{"kind": "hosting"})
	before := g.row(netdata.Hosting)
	if before.lastError != "" || before.parts["bing"].Entries != 25 {
		t.Fatalf("%+v", before)
	}
	// More than twice the entries (Bing), and the same entries over more than twice the
	// addresses (AWS: /22 for /24).
	var e []string
	for i := range 100 {
		e = append(e, fmt.Sprintf(`{"ip_prefix":"45.%d.%d.0/22","service":"EC2"}`, 11+i/32, i%32*8))
	}
	wider := `{"prefixes":[` + strings.Join(e, ",") + `],"ipv6_prefixes":[]}`
	g.src.files = lists(wider, prefixes("list", 4, 60))
	g.press("netdata.refresh", m{"kind": "hosting"})
	r := g.row(netdata.Hosting)
	if !strings.Contains(r.lastError, "AWS: refused: grew") || !strings.Contains(r.lastError, "Bing: refused: grew") ||
		r.sha != before.sha || r.parts["bing"].Entries != 25 {
		t.Fatalf("%+v", r)
	}
	g.press("netdata.remove", m{"kind": "hosting"})
	g.press("netdata.refresh", m{"kind": "hosting"})
	if r := g.row(netdata.Hosting); r.lastError != "" || r.parts["bing"].Entries != 60 {
		t.Fatalf("%+v", r)
	}
}

// A slow link that gets some pieces through in every run does not wait ever longer.
func TestNetdataProgressDoesNotBackOff(t *testing.T) {
	g := newNetRig(t, openStore(t), nil)
	a := &netAgent{files: netdata.Shared(t.TempDir()), every: 1} // nothing gets through
	g.h.g.Ops = agentops.NewClient(localCall(t, map[string]agent.Handler{agent.OpNetdataPut: a.handler}, agent.CapGuard))
	g.src.country[g.now.UTC().Format("2006-01")] = countryCSV(40_000, "DE")
	g.press("netdata.refresh", m{"kind": "country"})
	g.run()
	if d := g.queued().Sub(g.now).Round(time.Minute); d != 2*netdataRetry {
		t.Fatal("without progress it waits", d)
	}
	a.every, a.pieces = 3, 0 // two pieces in three get through
	g.run()
	for range 2 {
		if d := g.queued().Sub(g.now).Round(time.Minute); d != netdataRetry {
			t.Fatal("waits", d)
		}
		g.run()
	}
}

// A server that hangs costs one run's time and no more, and the next run begins elsewhere.
func TestNetdataHungServer(t *testing.T) {
	sr := newSyncRig(t)
	g := newNetRig(t, sr.DB, sr.ss)
	svc := sr.service(t, "web1", "shop", "web")
	mustExec(t, sr.DB, `INSERT INTO app_guard(service_id, sensitive_tor, created_at, updated_at) VALUES (?, 1, 1, 1)`, svc)
	a := &netAgent{files: netdata.Shared(t.TempDir())}
	sr.box.extra = map[string]agent.Handler{agent.OpNetdataPut: a.handler}
	sr.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapGuard}
	sr.start(t, "web1")
	release := make(chan struct{})
	defer close(release)
	g.h.g.Ops = agentops.NewClient(localCall(t, map[string]agent.Handler{agent.OpNetdataPut: func(ctx context.Context, _ json.RawMessage, _ *agent.Out) (any, error) {
		select {
		case <-ctx.Done():
		case <-release:
		}
		return nil, &agent.OpError{Code: agent.CodeUnavailable, Msg: "hung"}
	}}, agent.CapGuard))
	g.h.sendFor = 2 * time.Second
	g.src.tor = torText(20)
	run := func(press bool) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			if press {
				_, _ = g.call(adminActor(), "netdata.refresh", m{"kind": "tor"})
			}
			_, _ = g.sys.Invoke(context.Background(), "netdata.run_refresh", []byte(`{}`), actions.Options{})
		}()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("the run did not end with its time")
		}
	}
	run(true)
	if a.files.Hash(netdata.Tor) != "" {
		t.Fatal("web1 came before the server that hangs: the test shows nothing")
	}
	run(false)
	if a.files.Hash(netdata.Tor) == "" {
		t.Error("web1 is still kept out")
	}
}

// A sync of a server that needs a file queues the job, once.
func TestASyncQueuesTheNetdataJobOnce(t *testing.T) {
	sr := newSyncRig(t)
	g := newNetRig(t, sr.DB, sr.ss)
	g.src.country[g.now.UTC().Format("2006-01")] = countryCSV(100, "DE")
	svc := sr.service(t, "web1", "shop", "web")
	mustExec(t, sr.DB, `INSERT INTO app_guard(service_id, log_country, created_at, updated_at) VALUES (?, 1, 1, 1)`, svc)
	g.press("netdata.refresh", m{"kind": "country"})
	if g.row(netdata.Country).sha == "" || !g.queued().IsZero() {
		t.Fatal("no file, or a job before any server is there")
	}
	sr.ss.cfg.QueueNetdata = g.h.g.AfterSync
	sr.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapGuard}
	sr.start(t, "web1")
	if g.queued().IsZero() {
		t.Fatal("not queued by the sync")
	}
	if _, err := sr.ss.CheckNow(context.Background(), "web1"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := sr.DB.R.QueryRow(`SELECT COUNT(*) FROM jobs WHERE kind = ?`, jobs.KindNetdataRefresh).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
