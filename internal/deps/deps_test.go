package deps

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/lockfile"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

type rig struct {
	t         *testing.T
	d         *Deps
	mu        sync.Mutex
	sent      []string // the bodies of the requests
	queued    []jobs.DepsPayload
	cancelled []int64
	down      bool
	page      bool   // the answer always has another page
	during    func() // run while a question is being answered
	lock      string
	clock     time.Time
}

func (r *rig) EnqueueDeps(_ context.Context, p jobs.DepsPayload) error {
	r.queued = append(r.queued, p)
	return nil
}
func (r *rig) Cancel(_ context.Context, id int64, _ string) error {
	r.cancelled = append(r.cancelled, id)
	return nil
}

func (r *rig) exec(q string, args ...any) {
	r.t.Helper()
	if err := r.d.DB.WriteTx(context.Background(), func(tx *sql.Tx) error { _, err := tx.Exec(q, args...); return err }); err != nil {
		r.t.Fatal(err)
	}
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, clock: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC),
		lock: `{"lockfileVersion":3,"packages":{"node_modules/lodash":{"version":"4.17.20"},"node_modules/private":{"version":"1.0.0","resolved":"https://user:hunter2@npm.acme.test/p.tgz"}}}`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		body, _ := io.ReadAll(q.Body)
		r.mu.Lock()
		r.sent = append(r.sent, q.URL.Path+" "+string(body))
		during, down, page := r.during, r.down, r.page
		r.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		switch q.URL.Path {
		case "/v1/querybatch":
			if during != nil {
				during()
			}
			var in struct {
				Queries []query `json:"queries"`
			}
			_ = json.Unmarshal(body, &in)
			var out []map[string]any
			for _, x := range in.Queries {
				res := map[string]any{}
				if x.Package.Name == "lodash" && x.Version == "4.17.20" {
					res["vulns"] = []Ref{{ID: "GHSA-aaaa", Modified: "2026-01-01T00:00:00Z"}}
				}
				if page {
					res["next_page_token"] = "more"
				}
				out = append(out, res)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": out})
		case "/v1/vulns/GHSA-aaaa":
			_, _ = io.WriteString(w, `{"id":"GHSA-aaaa","aliases":["CVE-2021-23337"],"summary":"Command\u0007 injection\nin lodash","database_specific":{"severity":"HIGH"},
				"affected":[{"package":{"ecosystem":"npm","name":"lodash"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"4.17.21"},{"fixed":"https://bad"}]}]}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	st := storetest.Open(t)
	r.d = &Deps{DB: st, Data: t.TempDir(), Queue: r, OSV: &OSV{Client: srv.Client(), Base: srv.URL}, Now: func() time.Time { return r.clock }, Read: func(_ context.Context, task lockfile.Task) (lockfile.Answer, error) {
		return lockfile.Run(task), nil
	}}
	r.d.Files = func(_ context.Context, _ int64, _, dir string) ([]lockfile.File, error) {
		p := filepath.Join(dir, "lock")
		if err := os.WriteFile(p, []byte(r.lock), 0o600); err != nil {
			return nil, err
		}
		return []lockfile.File{{Name: "package-lock.json", Path: p}}, nil
	}
	r.exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	r.exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'web', 'x', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
	r.exec(`INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) VALUES (1, 'git', 'https://git.test/acme/shop', 'main', 'x', 'x')`)
	r.deploy(1, strings.Repeat("a", 40))
	return r
}

func (r *rig) deploy(n int, commit string) {
	r.t.Helper()
	snap := `{"v":2}`
	if commit != "" {
		snap = `{"v":2,"commit":"` + commit + `"}`
	}
	r.exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (?, 1, ?, 'deploy', ?, 'succeeded', 'user', '1', 'x')`, n, n, snap)
	r.exec(`UPDATE services SET active_deploy_id = ? WHERE id = 1`, n)
}

func (r *rig) on() {
	r.t.Helper()
	if _, err := r.d.set(context.Background(), actions.Call{Actor: actions.Actor{}}, SetIn{Service: "shop/web", On: true}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) run(read bool) {
	r.t.Helper()
	raw, _ := json.Marshal(jobs.DepsPayload{Service: 1, Read: read})
	if err := r.d.Run(context.Background(), jobs.Job{Payload: raw}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) status() AppStatus {
	r.t.Helper()
	l, err := r.d.Status(context.Background(), "shop", "web")
	if err != nil {
		r.t.Fatal(err)
	}
	return l[0]
}

func TestOffSendsNothing(t *testing.T) {
	r := newRig(t)
	r.run(true)
	if _, err := r.d.Task(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.d.AfterDeploy(context.Background(), 1)
	if s := r.status(); s.State != StateOff || s.Counts != nil || len(r.sent) != 0 || len(r.queued) != 0 {
		t.Fatalf("%+v %v %v", s, r.sent, r.queued)
	}
}

func TestCheckFindsAndSendsOnlyNamesAndVersions(t *testing.T) {
	r := newRig(t)
	r.on()
	if s := r.status(); s.State != StateUnchecked {
		t.Fatalf("%+v", s)
	}
	r.run(true)
	s := r.status()
	if s.State != StateOK || s.Counts.Total != 1 || s.Counts.CriticalHigh != 1 || s.Counts.Used != nil || s.Packages != 1 || s.LeftOut != 1 {
		t.Fatalf("%+v %+v", s, s.Counts)
	}
	if want := `/v1/querybatch {"queries":[{"package":{"ecosystem":"npm","name":"lodash"},"version":"4.17.20"}]}`; r.sent[0] != want {
		t.Fatalf("sent %s", r.sent[0])
	}
	_, l, err := r.d.status(context.Background(), app{id: 1, repo: "https://git.test/acme/shop", commit: strings.Repeat("a", 40), deploy: 1})
	if err != nil || len(l) != 1 {
		t.Fatal(l, err)
	}
	f := l[0]
	if f.Summary != "Command injection in lodash" || f.Severity != "high" || strings.Join(f.Fixed, " ") != "4.17.21" || f.CVE != "CVE-2021-23337" || f.Used != nil {
		t.Fatalf("%+v", f)
	}
	// Daily: the same commit is asked again with the stored list, the text is not fetched again.
	r.sent = nil
	r.run(false)
	if len(r.sent) != 1 {
		t.Fatal(r.sent)
	}
}

func TestNeverNoProblemsWithoutACurrentAnswer(t *testing.T) {
	r := newRig(t)
	r.lock = `{"lockfileVersion":3,"packages":{"node_modules/clean":{"version":"1.0.0"}}}`
	r.on()
	r.down = true
	r.run(true)
	if s := r.status(); s.State != StateUnchecked || s.Counts != nil || s.Reason != "OSV.dev could not be reached." {
		t.Fatalf("down at first: %+v", s)
	}
	r.down, r.page = false, true
	r.run(false)
	if s := r.status(); s.State != StateIncomplete {
		t.Fatalf("pages without end: %+v", s)
	}
	r.page = false
	r.run(false)
	if s := r.status(); s.State != StateOK {
		t.Fatalf("%+v", s)
	}
	r.clock = r.clock.Add(4 * 24 * time.Hour)
	r.down = true
	r.run(false)
	if s := r.status(); s.State != StateUnknown || !strings.HasPrefix(s.Reason, "Last asked 4 days ago.") {
		t.Fatalf("old: %+v", s)
	}
	r.down = false
	r.run(false)
	r.deploy(2, strings.Repeat("b", 40))
	if s := r.status(); s.State != StateOutdated || s.Reason != "Deploy 2 is not checked yet." {
		t.Fatalf("newer deploy: %+v", s)
	}
	// The daily run makes up a missed deploy.
	r.queued = nil
	if _, err := r.d.Task(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.queued) != 1 || !r.queued[0].Read {
		t.Fatal(r.queued)
	}
	r.deploy(3, "")
	r.run(true)
	if s := r.status(); s.State != StateOutdated || !strings.Contains(s.Reason, "which commit runs") {
		t.Fatalf("no commit: %+v", s)
	}
}

func TestOffWhileAskingWritesNothing(t *testing.T) {
	r := newRig(t)
	r.on()
	r.exec(`INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at)
		VALUES (9, 'deps_check', 'deps:1', 'running', 'system', 'system', 'system', 'x', '{}', 1, 1, 'x', 300, 'x')`)
	r.during = func() {
		if _, err := r.d.set(context.Background(), actions.Call{}, SetIn{Service: "shop/web"}); err != nil {
			t.Error(err)
		}
	}
	r.run(true)
	var n int
	if err := r.d.DB.R.QueryRow(`SELECT (SELECT count(*) FROM dependency_checks) + (SELECT count(*) FROM dependency_findings)`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if len(r.cancelled) != 1 || len(r.sent) != 1 {
		t.Fatal(r.cancelled, r.sent)
	}
}

func TestANewRepositoryAndARestoreWait(t *testing.T) {
	r := newRig(t)
	r.on()
	r.run(true)
	r.exec(`UPDATE git_sources SET repo_url = 'https://git.test/other/repo'`)
	r.sent = nil
	r.run(true)
	if s := r.status(); s.State != StateWaiting || s.Counts != nil || len(r.sent) != 0 {
		t.Fatalf("%+v %v", s, r.sent)
	}
	r.on()
	if s := r.status(); s.State != StateUnchecked {
		t.Fatalf("switched on again: %+v", s)
	}
	r.run(true)
	r.exec(`UPDATE dependency_checks SET waiting = 'restored'`)
	r.sent = nil
	r.run(true)
	if s := r.status(); s.State != StateWaiting || len(r.sent) != 0 {
		t.Fatalf("%+v %v", s, r.sent)
	}
}

func TestMembersMayLookAndCheckButNotSwitch(t *testing.T) {
	for name, want := range map[string]bool{"dependencies.status": true, "dependencies.findings": true, "dependencies.check": true, "dependencies.set": false, "dependencies.run_check": false} {
		if actions.MemberMay(name) != want {
			t.Error(name, !want)
		}
	}
}
