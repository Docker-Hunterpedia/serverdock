package statuspage

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
	"github.com/Docker-Hunterpedia/serverdock/internal/uptime"
)

var update = flag.Bool("update", false, "write the golden page again")

var now = time.Date(2026, 12, 2, 13, 20, 0, 0, time.UTC)

// days gives n days, the last ones good, with one outage two days ago.
func days() ([]uptime.Day, string) {
	var out []uptime.Day
	bars := ""
	for i := range 5 {
		d := uptime.Day{Day: now.AddDate(0, 0, i-4).Format("2006-01-02")}
		switch i {
		case 0:
			bars += "-"
		case 2:
			d.Good, d.Failed, d.DownS = 100, 10, 600
			bars += "d"
		default:
			d.Good = 100
			bars += "u"
		}
		out = append(out, d)
	}
	return out, bars
}

func checksNow(state string) map[int64]uptime.Public {
	d, bars := days()
	share := 99.5
	return map[int64]uptime.Public{
		1: {Name: "shop-web", Address: "https://shop.example.com", State: state, Days: d, Bars: bars, Share: &share},
		2: {Name: "mail", Address: "mail.example.com:25", State: uptime.StateUp},
		3: {Name: "internal-db", Address: "10.0.0.5:5432", State: uptime.StateDown},
	}
}

func TestGoldenPage(t *testing.T) {
	d := data{
		page: Page{Title: "Example status", Intro: "How our services are doing.", Zone: "Europe/Berlin",
			Items: []Item{{CheckID: 1, Group: "Shop", Name: "Web shop", ShowAddress: true}, {CheckID: 2, Name: "Mail"}}},
		checks: checksNow(uptime.StateDown),
		incidents: []Incident{{ID: 1, Title: "Slow pages", Checks: []int64{1, 3}, Updates: []Update{
			{"investigating", "We look into it.", now.Add(-time.Hour)}, {"identified", "A full disk.\nWe clear it.", now.Add(-time.Minute)}}},
			{ID: 2, Title: "Long gone", Updates: []Update{{"resolved", "old", now.Add(-20 * 24 * time.Hour)}}}},
		maintenance: []Maintenance{{Title: "New mail server", Start: now.Add(48 * time.Hour), End: now.Add(50 * time.Hour), Checks: []int64{2}},
			{Title: "Far away", Start: now.Add(30 * 24 * time.Hour), End: now.Add(31 * 24 * time.Hour), Checks: []int64{2}}},
		now: now,
	}
	got, err := render(d)
	if err != nil {
		t.Fatal(err)
	}
	// The style is exactly the sheet the policy names, and nothing else styles or runs.
	_, rest, _ := strings.Cut(string(got), "<style>")
	sheet, _, _ := strings.Cut(rest, "</style>")
	if sheet != proxyspec.StatusStyle {
		t.Errorf("the style sheet is not the hashed one:\n%q", sheet)
	}
	for _, bad := range []string{"<script", "style=", "<img", "src=", "href=", "internal-db", "10.0.0.5", "Long gone", "Far away", "shop-web"} {
		if strings.Contains(string(got), bad) {
			t.Errorf("the page has %q", bad)
		}
	}
	golden := filepath.Join("testdata", "page.golden.html")
	page := strings.Replace(string(got), proxyspec.StatusStyle, "STYLE", 1)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(page), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil || string(want) != page {
		t.Errorf("the page changed (go test -update):\n%s\n%v", page, err)
	}
}

func TestHarmfulTextStaysText(t *testing.T) {
	bad := `"><script>alert(1)</script><img src=x onerror=alert(2)></style>{{.}}`
	got, err := render(data{
		page:        Page{Title: bad, Intro: bad, Zone: "UTC", Indexable: true, Items: []Item{{CheckID: 1, Group: bad, Name: bad, ShowAddress: true}}},
		checks:      map[int64]uptime.Public{1: {Address: "https://" + bad, State: uptime.StateUp}},
		incidents:   []Incident{{ID: 1, Title: bad, Checks: []int64{1}, Updates: []Update{{"resolved", bad, now}}}},
		maintenance: []Maintenance{{Title: bad, Start: now, End: now.Add(time.Hour), Checks: []int64{1}}},
		now:         now,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"<script", "<img", "onerror=alert(2)>"} {
		if strings.Contains(string(got), s) {
			t.Errorf("the page has %q", s)
		}
	}
	if strings.Count(string(got), "</style>") != 1 || strings.Contains(string(got), "noindex") {
		t.Errorf("%s", got)
	}
}

type rig struct {
	t      *testing.T
	s      *Service
	reg    *actions.Registry
	dir    string
	checks map[int64]uptime.Public
	routed int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db := storetest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(db, log)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	for id, name := range map[int64]string{1: "shop-web", 2: "mail", 3: "internal-db"} {
		if _, err := db.W.Exec(`INSERT INTO uptime_checks(id, name, kind, interval_s, state_since, created_at) VALUES (?, ?, 'http', 60, 0, 0)`, id, name); err != nil {
			t.Fatal(err)
		}
	}
	g := &rig{t: t, dir: t.TempDir(), checks: checksNow(uptime.StateUp)}
	ds := domainstore.New(db, box)
	ds.Now = func() time.Time { return now }
	g.s = New(Config{DB: db, Dir: g.dir, Domains: ds, Log: log, Now: func() time.Time { return now },
		Checks:     func(context.Context) (map[int64]uptime.Public, error) { return g.checks, nil },
		Apply:      func(_ context.Context, mutate func() error) error { g.routed++; return mutate() },
		PanelHosts: func() []string { return []string{"admin.example.com"} }})
	t.Cleanup(g.s.Close)
	g.reg = actions.New(al, log, actions.WithClock(func() time.Time { return now }))
	Register(g.reg, g.s)
	return g
}

var admin = actions.UserSessionActor("1", "sess", actions.RoleAdmin, actions.ScopeAdmin, now.Add(time.Hour)).WithCode(now.Add(time.Hour))

func (g *rig) call(a actions.Actor, name string, in any, opts actions.Options) (any, error) {
	g.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		g.t.Fatal(err)
	}
	res, err := g.reg.Invoke(context.Background(), a, name, raw, opts)
	return res.Out, err
}

func (g *rig) must(name string, in any) any {
	g.t.Helper()
	out, err := g.call(admin, name, in, actions.Options{})
	if err != nil {
		g.t.Fatalf("%s: %v", name, err)
	}
	return out
}

func (g *rig) file(page int64) string {
	b, err := os.ReadFile(filepath.Join(proxy.StatusDir(g.dir, page), "index.html"))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		g.t.Fatal(err)
	}
	return string(b)
}

func (g *rig) checkedDNS(name string) {
	if _, err := g.s.cfg.Domains.SetDNSCheck(context.Background(), name, `{"code":"dns_ok"}`); err != nil {
		g.t.Fatal(err)
	}
}

// A page is published only with a checked domain and with everything it shows confirmed; after
// that nothing new goes public unless it is confirmed too; unpublishing removes the file.
func TestNothingNewIsPublicUnseen(t *testing.T) {
	g := newRig(t)
	save := SaveIn{Title: "Example", Domain: "status.example.com", Checks: []ItemIn{{Check: "shop-web", Name: "Web shop"}}}
	id := g.must("status_pages.save", save).(SavedOut).ID
	save.ID = id
	if g.routed != 1 || g.file(id) != "" {
		t.Fatalf("routed %d; a file before publishing: %q", g.routed, g.file(id))
	}
	publish := PublishIn{ID: id, Published: true, Public: []string{"Web shop"}}
	if _, err := g.call(admin, "status_pages.publish", publish, actions.Options{}); err == nil || !strings.Contains(err.Error(), "check the DNS") {
		t.Errorf("without a DNS check: %v", err)
	}
	g.checkedDNS("status.example.com")
	if _, err := g.call(admin, "status_pages.publish", PublishIn{ID: id, Published: true}, actions.Options{}); err == nil || !strings.Contains(err.Error(), "Web shop") {
		t.Errorf("without the list: %v", err)
	}
	g.must("status_pages.publish", publish)
	if page := g.file(id); !strings.Contains(page, "Web shop") || strings.Contains(page, "shop.example.com") {
		t.Fatalf("the published page: %s", page)
	}

	for what, items := range map[string][]ItemIn{
		"another check":   {{Check: "shop-web", Name: "Web shop"}, {Check: "mail", Name: "Mail"}},
		"another name":    {{Check: "shop-web", Name: "Shop (prod-7)"}},
		"the address":     {{Check: "shop-web", Name: "Web shop", ShowAddress: true}},
		"a swapped check": {{Check: "internal-db", Name: "Web shop"}},
	} {
		in := save
		in.Checks = items
		if _, err := g.call(admin, "status_pages.save", in, actions.Options{}); !errors.Is(err, actions.ErrConflict) {
			t.Errorf("%s was accepted unseen: %v", what, err)
		}
	}
	in := save
	in.Checks = []ItemIn{{Check: "shop-web", Name: "Web shop", ShowAddress: true}}
	in.Public = []string{"Web shop: https://shop.example.com"}
	g.must("status_pages.save", in)
	if !strings.Contains(g.file(id), "https://shop.example.com") {
		t.Error("the confirmed address is not shown")
	}
	// Another host behind the check: the address goes until a person turns it on again.
	note, err := g.s.HostChanged(context.Background(), 1)
	if err != nil || note == "" {
		t.Fatalf("%q %v", note, err)
	}
	g.must("status_pages.save", save)
	if strings.Contains(g.file(id), "shop.example.com") {
		t.Error("the address is still shown")
	}
	for what, x := range map[string]SaveIn{"another domain": {ID: id, Title: "Example", Domain: "other.example.com", Checks: save.Checks},
		"no check": {ID: id, Title: "Example", Domain: save.Domain}} {
		if _, err := g.call(admin, "status_pages.save", x, actions.Options{}); !errors.Is(err, actions.ErrConflict) {
			t.Errorf("%s while published: %v", what, err)
		}
	}

	g.must("status_pages.publish", PublishIn{ID: id})
	if g.file(id) != "" {
		t.Error("the file is still there")
	}
	if preview := g.must("status_pages.preview", PageRef{id}).(PreviewOut); !strings.Contains(preview.HTML, "Web shop") {
		t.Error("no preview")
	}
	g.must("status_pages.publish", publish)
	if _, err := g.call(admin, "status_pages.remove", RemoveIn{ID: id, Title: "Example"}, actions.Options{Confirm: "Example"}); err != nil {
		t.Fatal(err)
	}
	if name, _ := g.s.domain(context.Background(), id); name != "" || g.file(id) != "" {
		t.Errorf("left after removal: %q %q", name, g.file(id))
	}
}

func TestIncidentsAndPlannedWork(t *testing.T) {
	g := newRig(t)
	id := g.must("status_pages.save", SaveIn{Title: "Example", Domain: "status.example.com", Checks: []ItemIn{{Check: "shop-web", Name: "Web shop"}}}).(SavedOut).ID
	g.checkedDNS("status.example.com")
	g.must("status_pages.publish", PublishIn{ID: id, Published: true, Public: []string{"Web shop"}})

	if _, err := g.call(admin, "status_pages.incident_add", IncidentAddIn{Page: id, Title: "x", Checks: []string{"internal-db"}, Stage: "investigating", Body: "x"}, actions.Options{}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Errorf("a check that is not on the page: %v", err)
	}
	for _, body := range []string{"", strings.Repeat("a", 2001), "a\x00b", "a‮b"} {
		if _, err := g.call(admin, "status_pages.incident_add", IncidentAddIn{Page: id, Title: "x", Stage: "investigating", Body: body}, actions.Options{}); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("body of %d: %v", len(body), err)
		}
	}
	inc := g.must("status_pages.incident_add", IncidentAddIn{Page: id, Title: "Slow", Checks: []string{"SHOP-WEB"}, Stage: "investigating", Body: "We look."}).(SavedOut).ID
	g.must("status_pages.incident_update", IncidentUpdateIn{ID: inc, Stage: "resolved", Body: "Fixed."})
	work := g.must("status_pages.maintenance_add", WorkAddIn{Page: id, Title: "Move", Start: stamp(now.Add(-time.Minute)), End: stamp(now.Add(time.Hour)), Checks: []string{"shop-web"}}).(SavedOut).ID
	if !g.s.Held(1, now) || g.s.Held(2, now) || g.s.Held(1, now.Add(time.Hour)) {
		t.Error("the alerts are not held for exactly the work")
	}
	page := g.file(id)
	for _, want := range []string{"Slow", "We look.", "Fixed.", "Move", "Planned work"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %q", want)
		}
	}
	got := g.must("status_pages.get", PageRef{id}).(PageOut)
	if len(got.Incidents) != 1 || len(got.Incidents[0].Updates) != 2 || len(got.Maintenance) != 1 || got.Domain != "status.example.com" {
		t.Errorf("%+v", got)
	}
	g.must("status_pages.maintenance_remove", ID{work})
	g.must("status_pages.incident_remove", ID{inc})
	if g.s.Held(1, now) || strings.Contains(g.file(id), "Slow") {
		t.Error("still there")
	}
}

// Every change is an administrator's session; a read token reads; the address of a check is
// only ever its scheme, host and port here.
func TestWhoMayDoWhat(t *testing.T) {
	g := newRig(t)
	id := g.must("status_pages.save", SaveIn{Title: "Example", Checks: []ItemIn{{Check: "mail", Name: "Mail", ShowAddress: true}}}).(SavedOut).ID
	token := actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead)
	member := actions.UserSessionActor("2", "s2", actions.RoleMember, actions.ScopeAdmin, now.Add(time.Hour)).WithCode(now.Add(time.Hour))
	if _, err := g.call(token, "status_pages.list", struct{}{}, actions.Options{}); err != nil {
		t.Errorf("a read token: %v", err)
	}
	for name, in := range map[string]any{"status_pages.preview": PageRef{id}, "status_pages.save": SaveIn{Title: "x"}, "status_pages.publish": PublishIn{ID: id}} {
		if _, err := g.call(token, name, in, actions.Options{}); err == nil {
			t.Errorf("a token may %s", name)
		}
		if _, err := g.call(member, name, in, actions.Options{}); err == nil {
			t.Errorf("a member may %s", name)
		}
	}
	mcp, err := g.call(actions.MCPActor("1", actions.RoleAdmin), "status_pages.get", PageRef{id}, actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(mcp); strings.Contains(string(raw), "example.com") {
		t.Errorf("an AI client got an address: %s", raw)
	}
	if _, err := g.call(member, "status_pages.list", struct{}{}, actions.Options{}); err == nil {
		t.Error("a member may list")
	}
}

// After a write, the next one waits: any number of changes make one pending write.
func TestPokeWaitsAfterAWrite(t *testing.T) {
	g := newRig(t)
	g.must("status_pages.save", SaveIn{Title: "Example"}) // a write at "now", which stands still
	g.s.Poke()
	g.s.mu.Lock()
	first := g.s.timer
	g.s.mu.Unlock()
	g.s.Poke()
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	if first == nil || g.s.timer != first {
		t.Fatalf("pending writes: %p %p", first, g.s.timer)
	}
	if !g.s.timer.Stop() {
		t.Error("the write did not wait")
	}
}

// A page whose file cannot be written raises an alert, which ends with the next good write.
func TestAFileThatCannotBeWrittenIsSaid(t *testing.T) {
	g := newRig(t)
	var raised, resolved []string
	g.s.cfg.Raise = func(a alerts.Alert) { raised = append(raised, a.Key) }
	g.s.cfg.Resolve = func(k string) { resolved = append(resolved, k) }
	id := g.must("status_pages.save", SaveIn{Title: "Example", Domain: "status.example.com", Checks: []ItemIn{{Check: "mail", Name: "Mail"}}}).(SavedOut).ID
	g.checkedDNS("status.example.com")
	good := g.s.cfg.Dir
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	g.s.cfg.Dir = blocked
	out := g.must("status_pages.publish", PublishIn{ID: id, Published: true, Public: []string{"Mail"}}).(SavedOut)
	if out.Note == "" || len(raised) != 1 {
		t.Errorf("note %q, alerts %v", out.Note, raised)
	}
	g.s.cfg.Dir = good
	g.s.writeAll(context.Background())
	if len(resolved) != 1 || g.file(id) == "" {
		t.Errorf("resolved %v", resolved)
	}
}
