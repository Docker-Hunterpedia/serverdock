package security

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/child"
	"github.com/Docker-Hunterpedia/serverdock/internal/fetch"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
	"github.com/Docker-Hunterpedia/serverdock/internal/vuln"
)

type rig struct {
	d        *Deps
	mu       sync.Mutex
	hits     []string
	files    map[string][]byte
	modified string
	clock    time.Time
	queued   []jobs.SecurityPayload
	pending  []checks.PendingPackage
	alerts   []shield.Transition
}

func (r *rig) EnqueueSecurity(_ context.Context, p jobs.SecurityPayload) error {
	r.queued = append(r.queued, p)
	return nil
}

func (r *rig) Active(context.Context, string) (bool, error) { return false, nil }

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	list, err := os.ReadFile("../vuln/testdata/noble.xml.bz2")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{clock: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC), modified: "Mon, 28 Dec 2026 06:09:07 GMT", files: map[string][]byte{
		"/noble": list,
		"/cisa":  []byte(`{"dateReleased":"2026-12-28T18:50:00.000Z","vulnerabilities":[{"cveID":"CVE-2020-12351","vulnerabilityName":"Linux Bluetooth"}]}`),
		"/eol":   []byte(`{"generated_at":"2026-12-29T00:00:00Z","result":[{"name":"ubuntu","releases":[{"name":"24.04","eolFrom":"2029-05-31"}]},{"name":"debian","releases":[{"name":"12","eolFrom":"2028-06-30"}]},{"name":"docker-engine","releases":[{"name":"29","eolFrom":null},{"name":"28","eolFrom":"2025-11-10"}]}]}`),
	}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.hits = append(r.hits, q.URL.Path)
		body, ok := r.files[q.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if q.Header.Get("If-Modified-Since") == r.modified {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Last-Modified", r.modified)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	st := storetest.Open(t)
	r.d = &Deps{DB: st, Data: t.TempDir(), Queue: r, Jobs: r,
		Client: func(context.Context, time.Duration) *http.Client {
			c := *srv.Client()
			c.CheckRedirect = fetch.NoRedirect
			return &c
		},
		URLs: URLs{Ubuntu: srv.URL + "/%s", Debian: srv.URL + "/%s", CISA: srv.URL + "/cisa", EOL: srv.URL + "/eol"},
		Read: func(_ context.Context, task vuln.Task) (vuln.Answer, error) { return vuln.Run(task) },
		Paths: Paths{
			Status:    write("status", "Package: libssl3t64\nStatus: install ok installed\nVersion: 3.0.13-0ubuntu3.4\nSource: openssl\n\nPackage: linux-image-6.8.0-31-generic\nStatus: install ok installed\nVersion: 6.8.0-31.31\nSource: linux-signed\n"),
			AptDir:    t.TempDir(),
			Unit:      write("unit", "[Service]\nOOMScoreAdjust=-500\nOOMPolicy=continue\n"),
			Cgroup:    write("cgroup", "0::/system.slice/serverdock.service\n"),
			OSRelease: write("os-release", "ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\n"),
		},
		Kernel: func() string { return "6.8.0-31-generic" },
		Now:    func() time.Time { return r.clock },
		Docker: func(context.Context) (string, bool) { return "29.10.1", true },
		Updates: func() (*checks.HostUpdates, error) {
			return &checks.HostUpdates{LastCheck: &checks.CheckResult{At: r.clock.Add(-time.Hour), Packages: r.pending}}, nil
		},
	}
	r.d.Episodes = shield.NewEpisodes(context.Background(), shield.EpisodesDeps{Now: r.d.Now, Notify: func(_ context.Context, tr shield.Transition) { r.alerts = append(r.alerts, tr) }})
	return r
}

func (r *rig) run(t *testing.T, download bool) Vuln {
	t.Helper()
	payload := []byte(`{"download":false}`)
	if download {
		payload = []byte(`{"download":true}`)
	}
	if err := r.d.Run(context.Background(), jobs.Job{Payload: payload}); err != nil {
		t.Fatal(err)
	}
	return r.status(t).Vulns
}

func (r *rig) status(t *testing.T) Status {
	t.Helper()
	s, err := r.d.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (r *rig) on(t *testing.T) {
	t.Helper()
	if _, err := r.d.set(context.Background(), true); err != nil {
		t.Fatal(err)
	}
}

// A database without the key, as after an update from an older version, makes no request.
func TestOffMakesNoRequest(t *testing.T) {
	r := newRig(t)
	if _, err := r.d.Task(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.d.AfterUpdates(context.Background())
	v := r.run(t, true)
	if v.State != StateOff || v.Counts != nil || len(r.hits) != 0 || len(r.queued) != 0 {
		t.Fatalf("%+v hits %v queued %v", v, r.hits, r.queued)
	}
	// The dates in the program work all the same.
	if s := r.status(t); len(s.Support) < 2 || s.Support[0].State != "supported" || s.Support[0].Date == "" {
		t.Fatalf("%+v", s.Support)
	}
}

func TestCheckFindsAndSaysWhatToDo(t *testing.T) {
	r := newRig(t)
	r.on(t)
	v := r.run(t, true)
	if v.State != StateOK || v.Counts == nil || v.Counts.Total == 0 || !v.UsedKnown || v.Counts.Used == nil || *v.Counts.Used != 1 {
		t.Fatalf("%+v %+v", v, v.Counts)
	}
	l, err := r.d.List(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	// The one used in attacks comes first; its kernel update is not among the waiting ones.
	if l.Items[0].ID != "CVE-2020-12351" || !l.Items[0].Used || l.Items[0].Action != ActNotYet {
		t.Fatalf("%+v", l.Items[0])
	}
	find := func() Item {
		l, err := r.d.List(context.Background(), 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range l.Items {
			if i.Source == "openssl" {
				return i
			}
		}
		t.Fatal("no openssl finding")
		return Item{}
	}
	if i := find(); i.Action != ActNotYet {
		t.Fatalf("%+v", i)
	}
	r.pending = []checks.PendingPackage{{Name: "libssl3t64", To: "3.0.13-0ubuntu3.11"}, {Name: "linux-image-generic", To: "6.8.0-45.45"}}
	if i := find(); i.Action != ActUpdate {
		t.Fatalf("%+v", i)
	}
	// One episode, one alert, also after a second check.
	r.alerts = nil
	r.run(t, true)
	r.run(t, true)
	if n := len(r.alerts); n != 0 {
		t.Fatalf("%d alerts: %+v", n, r.alerts)
	}
	if len(r.d.Episodes.Open()) == 0 {
		t.Fatal("no episode")
	}
}

func TestNeverNoneWithoutAGoodList(t *testing.T) {
	for name, spoil := range map[string]func(*testing.T, *rig){
		"download fails for four days": func(t *testing.T, r *rig) {
			delete(r.files, "/noble")
			r.clock = r.clock.Add(96 * time.Hour)
		},
		"304 for eight days": func(t *testing.T, r *rig) { r.clock = r.clock.Add(8 * 24 * time.Hour) },
		"packages changed": func(t *testing.T, r *rig) {
			if err := os.WriteFile(r.d.Paths.Status, []byte("Package: x\nStatus: install ok installed\nVersion: 1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"old service file": func(t *testing.T, r *rig) {
			if err := os.WriteFile(r.d.Paths.Unit, []byte("[Service]\n# OOMPolicy=continue\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"release without a list": func(t *testing.T, r *rig) {
			if err := os.WriteFile(r.d.Paths.OSRelease, []byte("ID=ubuntu\nVERSION_ID=\"27.04\"\nVERSION_CODENAME=next\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.on(t)
			if v := r.run(t, true); v.State != StateOK {
				t.Fatalf("%+v", v)
			}
			open := len(r.d.Episodes.Open())
			spoil(t, r)
			v := r.status(t).Vulns
			if name == "304 for eight days" || name == "download fails for four days" {
				v = r.run(t, true)
			}
			for range 3 {
				r.clock = r.clock.Add(24 * time.Hour)
				r.d.vulnAlerts(context.Background())
			}
			v = r.status(t).Vulns
			if v.State == StateOK || v.Reason == "" || (v.Counts != nil && !v.Old) {
				t.Fatalf("%+v", v)
			}
			// The quiet "no current answer" alert is another matter.
			if n := len(r.d.Episodes.Open()); n != open && !(r.open("stale") && n == open+1) {
				t.Fatal("unknown opened or closed an episode")
			}
		})
	}
}

func TestOlderAndShorterListsAreRefused(t *testing.T) {
	r := newRig(t)
	r.on(t)
	r.run(t, true)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		if err := r.d.DB.WriteTx(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, q, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	row := func() source {
		s, err := r.d.source(ctx, sourceList)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// A step backwards.
	exec(`UPDATE security_sources SET content_date = '2027-01-01T00:00:00Z', last_modified = '' WHERE source = 'list'`)
	r.run(t, true)
	if s := row(); s.err != whyOlder {
		t.Fatalf("%+v", s)
	}
	// Much shorter: an error, however long it stays so, and the last result is kept.
	exec(`UPDATE security_sources SET content_date = '', entries = 1000 WHERE source = 'list'`)
	for day := range 4 {
		r.clock = r.clock.Add(24 * time.Hour)
		r.run(t, true)
		if s := row(); s.err != whyShorter || s.entries != 1000 {
			t.Fatalf("day %d: %+v", day, s)
		}
	}
	// Off and on again forgets what was there before.
	if _, err := r.d.set(ctx, false); err != nil {
		t.Fatal(err)
	}
	r.on(t)
	r.run(t, true)
	if s := row(); s.err != "" || s.entries == 0 || s.entries == 1000 {
		t.Fatalf("%+v", s)
	}
}

// A list whose names changed form is not a list of nothing.
func TestAListOfAttackedProblemsOfAnotherFormKeepsTheLastOne(t *testing.T) {
	r := newRig(t)
	r.on(t)
	r.run(t, true)
	ctx := context.Background()
	before, known := r.d.UsedInAttacks(ctx)
	if !known {
		t.Fatal("the first list was not taken")
	}
	for day, body := range []string{
		`{"dateReleased":"2026-12-29T00:00:00Z","vulnerabilities":[{"cve_id":"CVE-2020-12351","vulnerabilityName":"x"}]}`,
		`{"dateReleased":"2026-12-29T00:00:00Z","vulnerabilities":[{"cveID":"12351","vulnerabilityName":"x"}]}`,
		`{"dateReleased":"2026-12-29T00:00:00Z","vulnerabilities":[{"cveID":"CVE-2020-12351","name":"x"}]}`,
	} {
		r.files["/cisa"] = []byte(body)
		if err := r.d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE security_sources SET last_modified = '' WHERE source = 'cisa'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		r.clock = r.clock.Add(24 * time.Hour)
		r.run(t, true)
		s, err := r.d.source(ctx, sourceCISA)
		if err != nil || s.err == "" || s.entries != 1 {
			t.Fatalf("list %d: %+v %v", day, s, err)
		}
		if after, known := r.d.UsedInAttacks(ctx); !known || fmt.Sprint(after) != fmt.Sprint(before) {
			t.Fatalf("list %d: %v, was %v", day, after, before)
		}
	}
}

// A child killed for memory is not tried again before the next daily run.
func TestNoSecondTryAfterAKill(t *testing.T) {
	r := newRig(t)
	r.on(t)
	r.run(t, true)
	reads := 0
	r.d.Read = func(context.Context, vuln.Task) (vuln.Answer, error) { reads++; return vuln.Answer{}, errMemory }
	v := r.run(t, false)
	r.run(t, false)
	if reads != 1 || v.State == StateOK || !strings.Contains(v.Reason, "memory") {
		t.Fatal(reads, v.Reason)
	}
	r.d.MemAvailable = func() (uint64, bool) { return 100 << 20, true }
	if err := r.d.MayRead(); err != ErrLowMemory {
		t.Fatal(err)
	}
}

// A reading that ran out of time is not tried a second time in the same run, and the limits
// of one run fit the job's.
func TestNoSecondReadingAfterOneRanOutOfTime(t *testing.T) {
	if sum, job := 3*downloadTime+readTime, time.Duration(jobs.SecurityTimeoutS)*time.Second; sum > job {
		t.Fatalf("the limits of a run are %s, the job has %s", sum, job)
	}
	r := newRig(t)
	r.on(t)
	r.run(t, true)
	reads := 0
	r.d.Read = func(context.Context, vuln.Task) (vuln.Answer, error) { reads++; return vuln.Answer{}, child.ErrTime }
	r.modified = "Wed, 30 Dec 2026 00:00:00 GMT" // a new list
	r.run(t, true)
	if reads != 1 {
		t.Fatalf("%d readings", reads)
	}
}

func TestOffRemovesTheFiles(t *testing.T) {
	r := newRig(t)
	r.on(t)
	r.run(t, true)
	if _, err := r.d.set(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	left, err := os.ReadDir(r.d.dir())
	if err != nil || len(left) != 0 {
		t.Fatal(left, err)
	}
}

// The end-of-support list names the apps of all projects: no member may run the reads.
func TestMembersAreRefused(t *testing.T) {
	for _, name := range []string{"security.status", "security.vulnerabilities", "security.check", "security.set_daily"} {
		if actions.MemberMay(name) {
			t.Error(name, "is in a member's list")
		}
	}
}

func TestAnOldCISAListIsNotKnown(t *testing.T) {
	r := newRig(t)
	r.on(t)
	r.run(t, true)
	if _, known := r.d.UsedInAttacks(context.Background()); !known {
		t.Fatal("not known after a check")
	}
	r.clock = r.clock.Add(31 * 24 * time.Hour)
	if _, known := r.d.UsedInAttacks(context.Background()); known {
		t.Fatal("a list of 31 days is called known")
	}
}

func TestAListFromTheFutureIsRefused(t *testing.T) {
	r := newRig(t)
	r.files["/cisa"] = []byte(`{"dateReleased":"2099-01-01T00:00:00.000Z","vulnerabilities":[{"cveID":"CVE-2020-12351","vulnerabilityName":"x"}]}`)
	r.on(t)
	r.run(t, true)
	if _, known := r.d.UsedInAttacks(context.Background()); known {
		t.Fatal("a list dated 2099 was taken")
	}
	// And the list of packages, seen from ten days before it was made.
	r = newRig(t)
	r.clock = r.clock.Add(-10 * 24 * time.Hour)
	r.on(t)
	if v := r.run(t, true); v.State == StateOK {
		t.Fatalf("%+v", v)
	}
}

func (r *rig) episodes(source string) (n int) {
	for _, e := range r.d.Episodes.Open() {
		if e.Source == source {
			n++
		}
	}
	return n
}

// daily runs the housekeeping task on three days.
func (r *rig) daily(t *testing.T) {
	t.Helper()
	for range 3 {
		r.clock = r.clock.Add(24 * time.Hour)
		if _, err := r.d.Task(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

// A high problem with a published fix alerts without anybody having pressed "check for
// updates", and stays open while the problem is there. One that needs Ubuntu Pro does not.
func TestTheAlertNeedsNoUpdateCheck(t *testing.T) {
	// Nothing here is on CISA's list, which alerts by itself.
	quiet := func(t *testing.T, packages string) *rig {
		r := newRig(t)
		r.d.Updates = func() (*checks.HostUpdates, error) { return &checks.HostUpdates{}, nil }
		r.files["/cisa"] = []byte(`{"dateReleased":"2026-12-28T18:50:00.000Z","vulnerabilities":[{"cveID":"CVE-2000-0001","vulnerabilityName":"x"}]}`)
		r.d.Kernel = func() string { return "6.8.0-45-generic" }
		if err := os.WriteFile(r.d.Paths.Status, []byte(packages+"Package: linux-image-6.8.0-45-generic\nStatus: install ok installed\nVersion: 6.8.0-45.45\nSource: linux-signed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := quiet(t, "Package: libssl3t64\nStatus: install ok installed\nVersion: 3.0.13-0ubuntu3.4\nSource: openssl\n\n")
	r.on(t)
	v := r.run(t, true)
	if v.State != StateOK || v.Counts.High == 0 || r.episodes(SourceVuln) != 1 {
		t.Fatalf("%+v %+v, %d episodes", v, v.Counts, r.episodes(SourceVuln))
	}
	for range 3 {
		r.clock = r.clock.Add(24 * time.Hour)
		r.run(t, true)
	}
	if r.episodes(SourceVuln) != 1 {
		t.Fatal("it closed by itself")
	}

	r = quiet(t, "Package: dmitry\nStatus: install ok installed\nVersion: 1.3a-3ubuntu0\n\n")
	cmd := exec.Command("sh", "-c", `bzip2 -dc ../vuln/testdata/noble.xml.bz2 | sed 's/<severity>Medium</<severity>High</' | bzip2 -c`)
	list, err := cmd.Output()
	if err != nil {
		t.Skip("no bzip2 program: ", err)
	}
	r.files["/noble"] = list
	r.on(t)
	v = r.run(t, true)
	if v.State != StateOK || v.Counts.High != 1 || r.episodes(SourceVuln) != 0 {
		t.Fatalf("%+v %+v, %d episodes", v, v.Counts, r.episodes(SourceVuln))
	}
}

func TestSwitchingOffClosesTheAlert(t *testing.T) {
	r := newRig(t)
	r.on(t)
	r.run(t, true)
	if r.episodes(SourceVuln) == 0 {
		t.Fatal("no episode")
	}
	if _, err := r.d.set(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	r.daily(t)
	if n := r.episodes(SourceVuln); n != 0 {
		t.Fatal(n)
	}
}

func TestADeletedDatabaseClosesItsAlert(t *testing.T) {
	r := newRig(t)
	r.d.Episodes.Observe(context.Background(), SourceEOL, "database:99", "gone: support has ended", true)
	r.daily(t)
	if n := r.episodes(SourceEOL); n != 0 {
		t.Fatal(n)
	}
}

// The distribution maintains its own docker.io after Docker's date.
func TestTheDistributionsDockerHasNoDate(t *testing.T) {
	r := newRig(t)
	r.d.Docker = func(context.Context) (string, bool) { return "28.0.1", true }
	s := r.status(t)
	if s.Support[1].State != "ended" {
		t.Fatalf("%+v", s.Support[1])
	}
	if err := os.WriteFile(r.d.Paths.Status, []byte("Package: docker.io\nStatus: install ok installed\nVersion: 28.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.on(t)
	if s := r.status(t); s.Support[1].State != "unknown" {
		t.Fatalf("%+v", s.Support[1])
	}
}

func TestAKernelUpdateIsWaiting(t *testing.T) {
	f := vuln.Finding{Kernel: true, Installed: "6.1.119-1", Fixed: "6.1.128-1", Flavour: "amd64"}
	if !waiting(f, map[string]string{"linux-image-amd64": "6.1.128-1"}) {
		t.Fatal("the waiting kernel is not seen")
	}
}
