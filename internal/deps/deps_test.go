package deps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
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
	renamed   bool   // the answer names its problems by another word
	during    func() // run while a question is being answered
	lock      string
	file      string   // the name of the lock file
	folders   []string // the folders that were read
	noText    bool     // the text of a problem cannot be read
	gitDown   bool
	alerts    []shield.Transition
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
		file: "package-lock.json", lock: `{"lockfileVersion":3,"packages":{"node_modules/lodash":{"version":"4.17.20","resolved":"https://registry.npmjs.org/lodash/-/l.tgz"},"node_modules/private":{"version":"1.0.0","resolved":"https://user:hunter2@npm.acme.test/p.tgz"}}}`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		body, _ := io.ReadAll(q.Body)
		r.mu.Lock()
		r.sent = append(r.sent, q.URL.Path+" "+string(body))
		during, down, page, renamed := r.during, r.down, r.page, r.renamed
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
					key := "vulns"
					if renamed {
						key = "vulnerabilities"
					}
					res[key] = []Ref{{ID: "GHSA-aaaa", Modified: "2026-01-01T00:00:00Z"}}
				}
				if page {
					res["next_page_token"] = "more"
				}
				out = append(out, res)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": out})
		case "/v1/vulns/GHSA-aaaa":
			if r.noText {
				w.WriteHeader(http.StatusNotFound)
				return
			}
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
	r.d.Episodes = shield.NewEpisodes(context.Background(), shield.EpisodesDeps{Now: r.d.Now, Notify: func(_ context.Context, tr shield.Transition) { r.alerts = append(r.alerts, tr) }})
	r.d.Files = func(_ context.Context, _ int64, _, folder, dir string) ([]lockfile.File, error) {
		if r.gitDown {
			return nil, errors.New("no")
		}
		r.folders = append(r.folders, folder)
		p := filepath.Join(dir, "lock")
		if err := os.WriteFile(p, []byte(r.lock), 0o600); err != nil {
			return nil, err
		}
		return []lockfile.File{{Name: r.file, Path: p}}, nil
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

// An answer that changed its form is not "no problems".
func TestAnAnswerWithAnotherWordForProblemsIsNotAnAnswer(t *testing.T) {
	r := newRig(t)
	r.on()
	r.renamed = true
	r.run(true)
	if s := r.status(); s.State == StateOK {
		t.Fatalf("%+v", s)
	}
}

// An answer stamped by a clock that was far ahead is not current.
func TestAnAnswerFromAheadOfTheClockIsOld(t *testing.T) {
	r := newRig(t)
	r.on()
	r.run(true)
	r.clock = r.clock.Add(-60 * 24 * time.Hour)
	if s := r.status(); s.State == StateOK {
		t.Fatalf("%+v", s)
	}
}

func TestNeverNoProblemsWithoutACurrentAnswer(t *testing.T) {
	r := newRig(t)
	r.lock = `{"lockfileVersion":3,"packages":{"node_modules/clean":{"version":"1.0.0","resolved":"https://registry.npmjs.org/clean/-/c.tgz"}}}`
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

func TestNothingCheckedIsNeverNoProblems(t *testing.T) {
	for file, body := range map[string]string{
		"package-lock.json": `{"lockfileVersion":3,"packages":{"node_modules/a":{"version":"1.0.0","resolved":"https://npm.acme.test/a.tgz"},"node_modules/b":{"version":"1.0.0","resolved":"https://npm.acme.test/b.tgz"}}}`,
		"requirements.txt":  "flask>=2\nrequests\n",
	} {
		r := newRig(t)
		r.on()
		r.run(true)
		if len(r.d.Episodes.Open()) != 1 {
			t.Fatal("no episode to begin with")
		}
		r.file, r.lock = file, body
		r.run(true)
		// Closing takes two looks an hour apart: look on three days.
		for range 3 {
			r.clock = r.clock.Add(24 * time.Hour)
			if _, err := r.d.Task(context.Background()); err != nil {
				t.Fatal(err)
			}
			r.run(true)
		}
		if s := r.status(); s.State != StateIncomplete || s.Reason != "None of the 2 packages could be checked." || s.LeftOut != 2 {
			t.Errorf("%s: %+v", file, s)
		}
		if len(r.d.Episodes.Open()) != 1 {
			t.Errorf("%s: the alert was closed", file)
		}
	}
	r := newRig(t)
	r.lock = `{"lockfileVersion":3,"packages":{}}`
	r.on()
	r.run(true)
	if s := r.status(); s.State != StateIncomplete {
		t.Errorf("an empty file: %+v", s)
	}
}

func TestPartialStaysUntilAWholeRun(t *testing.T) {
	r := newRig(t)
	r.lock = `{"lockfileVersion":3,"packages":{"node_modules/clean":{"version":"1.0.0","resolved":"https://registry.npmjs.org/clean/-/c.tgz"}}}`
	r.on()
	r.run(true)
	r.page = true
	r.run(false)
	r.page, r.down = false, true
	r.run(false)
	if s := r.status(); s.State != StateIncomplete {
		t.Fatalf("OSV down after half an answer: %+v", s)
	}
	r.down, r.gitDown = false, true
	r.run(true)
	if s := r.status(); s.State != StateIncomplete {
		t.Fatalf("Git down after half an answer: %+v", s)
	}
	r.gitDown = false
	r.run(true)
	if s := r.status(); s.State != StateOK {
		t.Fatalf("a whole run: %+v", s)
	}
	// What was read but not yet asked about says nothing of the results shown.
	r.lock = `{"lockfileVersion":3,"packages":{"node_modules/clean":{"version":"1.0.0","resolved":"https://registry.npmjs.org/clean/-/c.tgz"},"node_modules/p":{"version":"1.0.0"}}}`
	r.down = true
	r.run(true)
	if s := r.status(); s.LeftOut != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestAnotherFolderIsLikeAnotherCommit(t *testing.T) {
	r := newRig(t)
	r.exec(`UPDATE git_sources SET context_dir = 'a'`)
	r.on()
	r.run(true)
	r.exec(`UPDATE git_sources SET context_dir = 'b'`)
	r.deploy(2, strings.Repeat("a", 40))
	if s := r.status(); s.State != StateOutdated {
		t.Fatalf("the list of another folder: %+v", s)
	}
	r.exec(`INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at)
		VALUES (7, 'deploy', 'service:1', 'succeeded', 'user', '1', 'x', 'x', '{}', 1, 1, 'x', 300, 'x')`)
	r.exec(`UPDATE deploys SET job_id = 7 WHERE id = 2`)
	r.queued = nil
	r.d.AfterDeploy(context.Background(), 7)
	if _, err := r.d.Task(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.queued) != 2 || !r.queued[0].Read || !r.queued[1].Read {
		t.Fatal(r.queued)
	}
	r.run(false)
	if s := r.status(); s.State != StateOK || r.folders[len(r.folders)-1] != "b" {
		t.Fatalf("%+v %v", s, r.folders)
	}
}

func TestOneTextThatCannotBeReadHidesNothing(t *testing.T) {
	r := newRig(t)
	r.noText = true
	r.on()
	r.run(true)
	if s := r.status(); s.State != StateOK || s.Counts.Total != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestOwnerHasNoPort(t *testing.T) {
	if got := owner("https://git.acme.test:8443/team/app"); got != "git.acme.test/team" {
		t.Error(got)
	}
}

// Near the job's limit no text is asked for; the findings are stored all the same.
func TestTextsStopBeforeTheJobsLimit(t *testing.T) {
	r := newRig(t)
	r.on()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	raw, _ := json.Marshal(jobs.DepsPayload{Service: 1, Read: true})
	if err := r.d.Run(ctx, jobs.Job{Payload: raw}); err != nil {
		t.Fatal(err)
	}
	if s := r.status(); s.State != StateOK || s.Counts.Total != 1 {
		t.Fatalf("%+v", s)
	}
	for _, req := range r.sent {
		if strings.HasPrefix(req, "/v1/vulns/") {
			t.Fatal("a text was asked for", req)
		}
	}
}

// The daily task closes the alert of an app whose check was switched off.
func TestSwitchingOffClosesTheAlert(t *testing.T) {
	r := newRig(t)
	r.on()
	r.run(true)
	if len(r.d.Episodes.Open()) != 1 {
		t.Fatal("no episode")
	}
	r.exec(`DELETE FROM dependency_checks`)
	for range 3 {
		r.clock = r.clock.Add(24 * time.Hour)
		if _, err := r.d.Task(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(r.d.Episodes.Open()); n != 0 {
		t.Fatal(n)
	}
}

// A folder that is saved and not deployed is not what runs: its lock file says nothing of
// the app, and closes no alert.
func TestAFolderThatIsNotDeployedDoesNotCount(t *testing.T) {
	r := newRig(t)
	r.exec(`UPDATE git_sources SET context_dir = 'a'`)
	r.exec(`UPDATE deploys SET image_id = 'sha256:1' WHERE id = 1`)
	r.exec(`INSERT INTO builds(service_id, number, status, trigger, ref, image_id, source_dir, actor_kind, actor_id, created_at)
		VALUES (1, 1, 'succeeded', 'user', 'main', 'sha256:1', 'a', 'user', '1', 'x')`)
	r.on()
	r.run(true)
	r.exec(`UPDATE git_sources SET context_dir = 'b'`)
	r.lock = `{"lockfileVersion":3,"packages":{"node_modules/clean":{"version":"1.0.0","resolved":"https://registry.npmjs.org/clean/-/c.tgz"}}}`
	for range 3 {
		r.clock = r.clock.Add(24 * time.Hour)
		if _, err := r.d.Task(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.run(true)
		if got := r.folders[len(r.folders)-1]; got != "a" {
			t.Fatalf("read the folder %q", got)
		}
		r.lock = `{"lockfileVersion":3,"packages":{"node_modules/lodash":{"version":"4.17.20","resolved":"https://registry.npmjs.org/lodash/-/l.tgz"}}}`
	}
	if len(r.d.Episodes.Open()) != 1 {
		t.Fatal("the alert of the running folder was closed")
	}
}

func TestNamesThatStayHereAreNeverSent(t *testing.T) {
	r := newRig(t)
	r.lock = `{"lockfileVersion":3,"packages":{"node_modules/@Acme/secret":{"version":"1.0.0","resolved":"https://registry.npmjs.org/x.tgz"},
		"node_modules/lodash":{"version":"4.17.20","resolved":"https://registry.npmjs.org/lodash/-/l.tgz"}}}`
	set := func(never []string) {
		t.Helper()
		if _, err := r.d.set(context.Background(), actions.Call{Actor: actions.Actor{}}, SetIn{Service: "shop/web", On: true, NeverSend: never}); err != nil {
			t.Fatal(err)
		}
	}
	set([]string{"@acme/"})
	r.run(true)
	sent := strings.Join(r.sent, "\n")
	if strings.Contains(strings.ToLower(sent), "acme/secret") || !strings.Contains(sent, "lodash") {
		t.Fatal(sent)
	}
	if s := r.status(); s.Packages != 1 || s.LeftOut != 1 || len(s.never) != 1 {
		t.Fatalf("%+v", s)
	}
	// "On" again without the list keeps it; a restore keeps it too.
	r.exec(`UPDATE dependency_checks SET waiting = 'restored'`)
	set(nil)
	r.sent = nil
	r.run(true)
	if strings.Contains(strings.Join(r.sent, ""), "secret") || len(r.status().never) != 1 {
		t.Fatal(r.sent)
	}
	// Another list reads the file again before the next question.
	set([]string{"LODASH"})
	r.sent = nil
	r.run(false)
	if sent := strings.Join(r.sent, ""); strings.Contains(sent, "lodash") || !strings.Contains(sent, "secret") {
		t.Fatal(sent)
	}
	if got := withhold([]lockfile.Package{{Ecosystem: lockfile.PyPI, Name: "acme-tool", Version: "1"}, {Ecosystem: lockfile.PyPI, Name: "acme-x", Version: "1"}}, []string{"Acme__t", "acme-._x"}); len(got) != 0 {
		t.Fatal(got)
	}
	for _, bad := range [][]string{{""}, {"a b"}, {strings.Repeat("a", 101)}, make([]string, 21)} {
		if err := (SetIn{Service: "shop/web", On: true, NeverSend: bad}).Validate(); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// The beginnings name private packages: only a signed-in administrator reads them back.
func TestOnlyASignedInAdministratorIsToldWhatIsNeverSent(t *testing.T) {
	s := AppStatus{never: []string{"@acme/"}}
	soon := time.Now().Add(time.Hour)
	for name, c := range map[string]struct {
		actor actions.Actor
		n     int
	}{
		"administrator": {actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, soon), 1},
		"member":        {actions.UserActor("2", actions.RoleMember, actions.ScopeWrite, soon), 0},
		"admin token":   {actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin), 0},
		"AI":            {actions.MCPActor("4", actions.RoleAdmin), 0},
		"nobody":        {actions.Actor{}, 0},
	} {
		if got := shown(actions.Call{Actor: c.actor}, s).NeverSend; len(got) != c.n {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Setting an image on an app removes its Git source at once, and the version built from Git
// runs on until the next deploy: so does its alert.
func TestTheAlertStaysWhileTheGitBuildStillRuns(t *testing.T) {
	r := newRig(t)
	r.on()
	r.run(true)
	r.exec(`DELETE FROM git_sources`)
	days := func() int {
		for range 3 {
			r.clock = r.clock.Add(24 * time.Hour)
			if _, err := r.d.Task(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		return len(r.d.Episodes.Open())
	}
	if n := days(); n != 1 {
		t.Fatalf("before the new deploy: %d alerts", n)
	}
	if s := r.status(); s.State != StateUnavailable || !strings.Contains(s.Reason, "still runs") {
		t.Fatalf("%+v", s)
	}
	r.deploy(2, "")
	if n := days(); n != 0 {
		t.Fatalf("after the new deploy: %d alerts", n)
	}
}

func TestLeftOverReadFoldersAreRemovedAndAnUnreadFileIsIncomplete(t *testing.T) {
	r := newRig(t)
	old := filepath.Join(r.d.Data, "deps", "read-crashed")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	files := r.d.Files
	r.d.Files = func(ctx context.Context, service int64, commit, folder, dir string) ([]lockfile.File, error) {
		l, err := files(ctx, service, commit, folder, dir)
		return append(l, lockfile.File{Name: "go.mod", Why: "too large"}), err
	}
	r.on()
	r.run(true)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("the old folder is still there")
	}
	if s := r.status(); s.State != StateIncomplete || !strings.Contains(s.Reason, "go.mod: too large") {
		t.Fatalf("%+v", s)
	}
}

// A lock file, or an answer, made to do harm ends in a part of an answer, not in a panel
// that holds and writes without end.
func TestTheProblemsOfOneCheckHaveALimit(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		asked++
		var in struct {
			Queries []query `json:"queries"`
		}
		_ = json.NewDecoder(q.Body).Decode(&in)
		var out []map[string]any
		for i := range in.Queries {
			var l []Ref
			for j := range 500 {
				l = append(l, Ref{ID: fmt.Sprintf("GHSA-%d-%d", i, j)})
			}
			out = append(out, map[string]any{"vulns": l, "next_page_token": "more"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": out})
	}))
	defer srv.Close()
	var keys []Key
	for i := range 40 {
		keys = append(keys, Key{Ecosystem: lockfile.NPM, Name: fmt.Sprintf("p%d", i), Version: "1.0.0"})
	}
	refs, complete, err := (&OSV{Client: srv.Client(), Base: srv.URL}).Query(context.Background(), keys, func(context.Context) error { return nil })
	n := 0
	for _, l := range refs {
		n += len(l)
	}
	if err != nil || complete || n != 5000 || asked != 1 {
		t.Fatal(n, complete, asked, err)
	}
}
