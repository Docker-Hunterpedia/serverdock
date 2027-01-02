package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

var missedSHA = strings.Repeat("c", 40)

// gitHost answers for every Git host: ls-refs with the branch main, and the repository
// question of Gitea.
type gitHost struct {
	mu          sync.Mutex
	asked       []string // host and path of every request
	refs        int      // status of ls-refs; 0 answers
	id          int      // the repository's id in the API; 0 answers 404
	down        string   // a host that gives no answer
	sha, branch string
	onRefs      func()        // runs while the branch is being answered
	slow        time.Duration // before every answer
	// commit is the object that "fetch" answers with; onFetch runs while it does.
	commit  []byte
	onFetch func()
}

func (h *gitHost) requests(sub string) (n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range h.asked {
		if strings.Contains(a, sub) {
			n++
		}
	}
	return n
}

func (h *gitHost) client(t *testing.T) *http.Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(h.slow)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.asked = append(h.asked, r.Host+r.URL.Path)
		body, _ := io.ReadAll(r.Body)
		switch {
		case bytes.Contains(body, []byte("command=fetch")):
			if h.onFetch != nil {
				h.onFetch()
			}
			w.Write(fetchAnswer(h.commit))
		case strings.HasSuffix(r.URL.Path, "/git-upload-pack"):
			if h.refs != 0 {
				w.Header().Set("Location", "https://elsewhere.example/x")
				w.WriteHeader(h.refs)
				return
			}
			if h.onRefs != nil {
				h.onRefs()
			}
			line := h.sha + " refs/heads/" + h.branch + "\n"
			fmt.Fprintf(w, "%04x%s0000", len(line)+4, line)
		case h.id != 0:
			fmt.Fprintf(w, `{"id":%d,"full_name":"Acme/App"}`, h.id)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := srv.Client()
	tr := c.Transport.(*http.Transport)
	tr.TLSClientConfig.InsecureSkipVerify = true //nolint:gosec // the test's own server, under other names
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		h.mu.Lock()
		down := h.down
		h.mu.Unlock()
		if down != "" && strings.HasPrefix(addr, down+":") {
			h.mu.Lock()
			h.asked = append(h.asked, "dial "+down)
			h.mu.Unlock()
			return nil, errors.New("no route")
		}
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	return c
}

type missedRig struct {
	*buildRig
	host *gitHost
}

func newMissedRig(t *testing.T) *missedRig {
	t.Helper()
	b := newBuildRig(t)
	h := &gitHost{sha: missedSHA, branch: "main", id: 42}
	b.e.GitHTTP, b.e.CheckPause = h.client(t), time.Nanosecond
	return &missedRig{b, h}
}

func (r *missedRig) sql(q string, a ...any) {
	r.t.Helper()
	if _, err := r.st.W.Exec(q, a...); err != nil {
		r.t.Fatal(err)
	}
}

// app is a live app of a Gitea repository with a webhook.
func (r *missedRig) app(name, repo string) {
	r.t.Helper()
	r.createGit(name, m{"git": m{"repo_url": repo, "branch": "main"}})
	r.sql(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at)
		SELECT id, 1, 'deploy', '{}', 'succeeded', 'user', '1', '2026-01-01T00:00:00.000000000Z' FROM services WHERE name = ?`, name)
	r.sql(`UPDATE services SET active_deploy_id = last_insert_rowid() WHERE name = ?`, name)
	r.sql(`INSERT INTO webhooks(public_id, service_id, provider, secret, created_at) SELECT printf('%024d', id), id, 'gitea', x'00', 'x' FROM services WHERE name = ?`, name)
}

func (r *missedRig) check() MissedPushesOut {
	r.t.Helper()
	out, err := r.e.checkMissedPushes(context.Background(), "test")
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *missedRig) found(name string) PushCheckOut {
	r.t.Helper()
	if c := r.get("p/" + name).PushCheck; c != nil {
		return *c
	}
	return PushCheckOut{}
}

const acme = "https://git.example.com/acme/app"

func TestMissedPushesAreNotedAndNothingIsBuilt(t *testing.T) {
	r := newMissedRig(t)
	r.app("web", acme)
	r.sql(`UPDATE git_sources SET repo_id = '42'`)
	builds, jobsBefore := r.num(`SELECT COUNT(*) FROM builds`), r.num(`SELECT COUNT(*) FROM jobs`)
	if out := r.check(); out != (MissedPushesOut{Asked: 1, Newer: 1}) {
		t.Fatalf("%+v", out)
	}
	got := r.found("web")
	if got.Commit != missedSHA || got.Identity != "" || got.Warning != "" || got.Host != "git.example.com" || got.Branch != "main" || got.CheckedAt == "" {
		t.Fatalf("%+v", got)
	}
	list := must[ServicesOut](r.svcRig, "services.list", m{})
	if len(list.Services) != 1 || list.Services[0].PushCheck == nil {
		t.Fatalf("list %+v", list.Services)
	}
	if r.num(`SELECT COUNT(*) FROM builds`) != builds || r.num(`SELECT COUNT(*) FROM jobs`) != jobsBefore {
		t.Fatal("the check started something")
	}
}

func TestMissedPushesAsksOnlyWhoAPushWouldBuild(t *testing.T) {
	for name, c := range map[string]struct {
		change string
		asked  int
	}{
		"watched":               {`SELECT 1`, 1},
		"stopped":               {`UPDATE services SET stopped_at = 'x'`, 1},
		"held by a restore":     {`UPDATE services SET restore_hold = 1`, 1},
		"automatic builds off":  {`UPDATE git_sources SET auto_deploy = 0`, 0},
		"no webhook":            {`DELETE FROM webhooks`, 0},
		"a generic webhook":     {`UPDATE webhooks SET provider = 'generic'`, 0},
		"never live":            {`UPDATE services SET active_deploy_id = NULL`, 0},
		"a github app, no hook": {`DELETE FROM webhooks; UPDATE git_sources SET kind = 'github', github_installation = 1, github_repo = 'acme/app'`, 1},
	} {
		r := newMissedRig(t)
		r.app("web", acme)
		r.sql(c.change)
		if out := r.check(); out.Asked != c.asked {
			t.Errorf("%s: %+v", name, out)
		}
		if c.asked == 0 && r.host.requests("") != 0 {
			t.Errorf("%s: the host was asked", name)
		}
	}
	// What changed after the check counts when it is read.
	r := newMissedRig(t)
	r.app("web", acme)
	r.check()
	r.sql(`UPDATE git_sources SET auto_deploy = 0`)
	if got := r.found("web"); got != (PushCheckOut{}) {
		t.Fatalf("%+v", got)
	}
}

func TestMissedPushesIdentityAndWarnings(t *testing.T) {
	r := newMissedRig(t)
	r.app("web", acme)

	r.check()
	if got := r.found("web"); got.Commit != missedSHA || got.Identity != checkUnknownID || r.host.requests("/api/v1/") != 0 {
		t.Fatalf("no id known: %+v", got)
	}
	r.sql(`UPDATE git_sources SET repo_id = '42'`)
	r.host.id = 0
	r.check()
	if got := r.found("web"); got.Commit != missedSHA || got.Identity != checkHiddenID {
		t.Fatalf("id not shown: %+v", got)
	}
	r.host.id = 7
	if out := r.check(); out.Newer != 0 || out.Failed != 1 {
		t.Fatalf("%+v", out)
	}
	other := r.found("web")
	if other.Warning != warnOther || other.Commit != "" || other.WarningAt == "" {
		t.Fatalf("another repository: %+v", other)
	}

	// A silent host, a build by hand and a restart do not clear it.
	r.host.down = "git.example.com"
	r.check()
	if got := r.found("web"); got.Warning != warnOther || got.Problem != checkNoAnswer || got.WarningAt != other.WarningAt {
		t.Fatalf("silent: %+v", got)
	}
	r.host.down = ""
	must[BuildStartOut](r.svcRig, "builds.start", m{"service": "p/web"})
	r.e.Started = time.Now().Add(time.Hour)
	if got := r.found("web"); got.Warning != warnOther || got.Commit != "" || got.Problem != "" || got.CheckedAt != "" {
		t.Fatalf("after a restart: %+v", got)
	}
	r.e.Started = time.Time{}
	// The right id clears it.
	r.host.id = 42
	r.check()
	if got := r.found("web"); got.Warning != "" {
		t.Fatalf("right id: %+v", got)
	}

	// A moved repository: no commit; a new address forgets the warning and the id.
	r.host.refs = http.StatusMovedPermanently
	r.check()
	if got := r.found("web"); got.Warning != warnMoved || got.Commit != "" {
		t.Fatalf("moved: %+v", got)
	}
	must[ServiceChangeOut](r.svcRig, "services.set_git_source", m{"service": "p/web", "git": m{"repo_url": "https://git.example.com/acme/new", "branch": "main"}})
	if n := r.num(`SELECT COUNT(*) FROM git_sources WHERE repo_id IS NULL AND repo_warning IS NULL AND check_at IS NULL AND check_commit IS NULL`); n != 1 {
		t.Fatal("what was known about the old address stayed")
	}
}

func TestMissedPushesLineGoesWhenItIsNoLongerNews(t *testing.T) {
	for name, change := range map[string]string{
		"restarted":   "",
		"built":       `INSERT INTO builds(service_id, number, status, trigger, ref, commit_sha, actor_kind, actor_id, created_at) SELECT id, 9, 'failed', 'webhook', 'main', '` + missedSHA + `', 'user', '1', '2000-01-01T00:00:00.000000000Z' FROM services`,
		"queued":      `INSERT INTO builds(service_id, number, status, trigger, ref, actor_kind, actor_id, created_at) SELECT id, 9, 'queued', 'user', 'main', 'user', '1', '2000-01-01T00:00:00.000000000Z' FROM services`,
		"built since": `INSERT INTO builds(service_id, number, status, trigger, ref, actor_kind, actor_id, created_at) SELECT id, 9, 'succeeded', 'user', 'main', 'user', '1', '2999-01-01T00:00:00.000000000Z' FROM services`,
		"refused":     `UPDATE services SET refused_push_at = 'x', refused_push_commit = '` + missedSHA + `', refused_push_reason = 'held'`,
	} {
		r := newMissedRig(t)
		r.app("web", acme)
		r.check()
		if r.found("web").Commit == "" {
			t.Fatalf("%s: no line to begin with", name)
		}
		if change == "" {
			r.e.Started = time.Now().Add(time.Hour)
		} else {
			r.sql(change)
		}
		if got := r.found("web"); got != (PushCheckOut{}) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// An answer that says nothing replaces the commit of the check before.
	r := newMissedRig(t)
	r.app("web", acme)
	r.check()
	r.host.down = "git.example.com"
	r.check()
	if got := r.found("web"); got.Commit != "" || got.Problem != checkNoAnswer {
		t.Fatalf("%+v", got)
	}
	r.host.down, r.host.branch = "", "gone"
	r.check()
	if got := r.found("web"); got.Problem != checkNoBranch {
		t.Fatalf("%+v", got)
	}
}

func TestOneDeadHostDoesNotStopTheOthers(t *testing.T) {
	r := newMissedRig(t)
	for i := range 6 {
		r.app(fmt.Sprintf("dead%d", i), fmt.Sprintf("https://dead.example.com/acme/app%d", i))
	}
	r.app("web", acme)
	r.app("twin", acme)
	r.host.down = "dead.example.com"
	if out := r.check(); out != (MissedPushesOut{Asked: 8, Newer: 2, Failed: 6}) {
		t.Fatalf("%+v", out)
	}
	if n := r.host.requests("dial dead"); n != 1 {
		t.Fatalf("the dead host was dialled %d times", n)
	}
	if n := r.host.requests("git-upload-pack"); n != 1 {
		t.Fatalf("two apps of one repository made %d requests", n)
	}
	if got := r.found("dead5"); got.Problem != checkNoAnswer {
		t.Fatalf("%+v", got)
	}
}

func TestMissedPushesRunIsSystemOnly(t *testing.T) {
	r := newMissedRig(t)
	RegisterMissedPushes(r.reg, r.e)
	admin := seedSession(t, r.svcRig, "sess-m")
	if _, err := callAs[MissedPushesOut](r.svcRig, admin, "missed_pushes.run", m{}); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("an administrator: %v", err)
	}
	if _, err := r.inv.Invoke(context.Background(), "missed_pushes.run", []byte(`{}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
}

// Plan 0066 D4: the Overview's notice counts this start's check only.
func TestMissedNoticeCountsThisStartOnly(t *testing.T) {
	r := newMissedRig(t)
	r.app("web", acme)
	r.app("other", "https://dead.example.com/acme/app")
	r.host.down = "dead.example.com"
	r.check()
	if n, f, err := r.e.MissedNotice(context.Background()); n != 1 || f != 1 || err != nil {
		t.Fatalf("%d newer, %d failed, %v", n, f, err)
	}
	r.e.Started = time.Now().Add(time.Hour)
	if n, f, _ := r.e.MissedNotice(context.Background()); n != 0 || f != 0 {
		t.Fatalf("after a restart: %d newer, %d failed", n, f)
	}
}

// Plan 0066 D4: the question before a deploy says what runs now.
func TestMissedPushesSayWhatRuns(t *testing.T) {
	old := strings.Repeat("a", 40)
	for name, c := range map[string]struct {
		change string
		want   PushCheckOut
	}{
		"an image":        {`SELECT 1`, PushCheckOut{}},
		"a commit":        {`UPDATE deploys SET snapshot_json = '{"image_ref":"serverdock.invalid/s1:b1","commit":"` + old + `"}'`, PushCheckOut{Running: old}},
		"an image set":    {`UPDATE deploys SET snapshot_json = '{"image_ref":"nginx:1"}'`, PushCheckOut{NotFromBranch: true}},
		"gone back":       {`UPDATE deploys SET kind = 'rollback', snapshot_json = '{"image_ref":"serverdock.invalid/s1:b1"}'`, PushCheckOut{RolledBack: true}},
		"an uploaded dir": {`UPDATE deploys SET snapshot_json = '{"image_ref":"serverdock.invalid/s1:b7"}'; INSERT INTO builds(service_id, number, status, trigger, source, ref, image_tag, actor_kind, actor_id, created_at) VALUES (1, 7, 'succeeded', 'user', 'upload', 'main', 'serverdock.invalid/s1:b7', 'user', '1', '2000-01-01T00:00:00.000000000Z')`, PushCheckOut{NotFromBranch: true}},
	} {
		r := newMissedRig(t)
		r.app("web", acme)
		// The snapshot of a deploy never changes outside a test.
		r.sql(`DROP TRIGGER IF EXISTS deploys_snapshot_immutable`)
		r.sql(c.change)
		r.check()
		got := r.found("web")
		if got.Commit == "" || got.Running != c.want.Running || got.RolledBack != c.want.RolledBack || got.NotFromBranch != c.want.NotFromBranch {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

type namedRepoApp struct {
	GitHubApp
	id   int64
	name string
}

func (namedRepoApp) Connected(context.Context) bool { return true }

func (a namedRepoApp) TokenRepo(context.Context, int64, string) (string, int64, string, error) {
	return "ghs_testtoken", a.id, a.name, nil
}

// Plan 0066 D3: of a GitHub app both the id and the name have to match.
func TestMissedPushesComparesTheGitHubRepository(t *testing.T) {
	for name, c := range map[string]struct {
		app               namedRepoApp
		identity, warning string
		offered           bool
	}{
		"the same":         {app: namedRepoApp{id: 42, name: "Acme/App"}, offered: true},
		"not said":         {app: namedRepoApp{}, identity: checkHiddenID, offered: true},
		"another id":       {app: namedRepoApp{id: 7, name: "acme/app"}, warning: warnOther},
		"renamed, same id": {app: namedRepoApp{id: 42, name: "acme/moved"}, warning: warnOther},
	} {
		r := newMissedRig(t)
		r.app("web", "https://github.com/acme/app")
		r.sql(`DELETE FROM webhooks; UPDATE git_sources SET kind = 'github', github_installation = 1, github_repo = 'acme/app', repo_id = '42'`)
		r.e.GitHub = c.app
		r.check()
		got := r.found("web")
		if (got.Commit != "") != c.offered || got.Identity != c.identity || got.Warning != c.warning {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// A push that arrives while its host is being asked is newer than the answer.
func TestAPushDuringTheLookLeavesNoLine(t *testing.T) {
	r := newMissedRig(t)
	r.app("web", acme)
	r.host.onRefs = func() {
		r.sql(`INSERT INTO builds(service_id, number, status, trigger, ref, commit_sha, actor_kind, actor_id, created_at) VALUES (1, 9, 'succeeded', 'webhook', 'main', ?, 'user', '1', ?)`,
			strings.Repeat("e", 40), jobs.FormatTime(time.Now()))
		time.Sleep(2 * time.Millisecond)
	}
	r.check()
	if got := r.found("web"); got.Commit != "" {
		t.Fatalf("%+v", got)
	}
}

// A promoted version names its commit and has no build here: it is not "newer".
func TestTheLiveCommitIsNeverNewer(t *testing.T) {
	r := newMissedRig(t)
	r.app("web", acme)
	r.sql(`DROP TRIGGER IF EXISTS deploys_snapshot_immutable`)
	r.sql(`UPDATE deploys SET snapshot_json = '{"image_ref":"serverdock.invalid/s2:b1","commit":"` + missedSHA + `"}'`)
	if out := r.check(); out.Newer != 0 {
		t.Fatalf("%+v", out)
	}
	if got := r.found("web"); got != (PushCheckOut{}) {
		t.Fatalf("%+v", got)
	}
}

// What the round's time cut off was not checked: the host is not blamed, and those apps
// are asked first after the next start.
func TestWhatTheTimeCutOffIsNotReachedAndComesFirst(t *testing.T) {
	r := newMissedRig(t)
	for _, name := range []string{"a", "b", "c"} {
		r.app(name, "https://git.example.com/acme/"+name)
	}
	r.host.slow, r.e.CheckFor = 300*time.Millisecond, 100*time.Millisecond
	r.check()
	for _, name := range []string{"a", "b", "c"} {
		if got := r.found(name); got.Problem != checkNotAsked {
			t.Errorf("%s: %+v", name, got)
		}
	}
	r.sql(`UPDATE git_sources SET check_result = 'current', check_at = '2000-01-01T00:00:00.000000000Z' WHERE service_id = 1`)
	apps, err := r.e.watchedApps(context.Background())
	if err != nil || len(apps) != 3 || apps[0].service != 2 || apps[2].service != 1 {
		t.Fatalf("%+v %v", apps, err)
	}
}

// An unreadable policy ends the look, and the page says that nothing was checked.
func TestMissedPushesWithoutTheNetworksSayNotChecked(t *testing.T) {
	r := newMissedRig(t)
	r.app("web", acme)
	r.e.GitHTTP, r.e.Policy = nil, nil
	if _, err := r.e.checkMissedPushes(context.Background(), "test"); err == nil {
		t.Fatal("no error")
	}
	if got := r.found("web"); got.Problem != checkNotAsked {
		t.Fatalf("%+v", got)
	}
}

// D3: the warning about a repository goes only with a new address, a verified push or the
// right id, not with automatic builds or the webhook.
func TestTheRepositoryWarningStaysWhenNobodyIsAsked(t *testing.T) {
	for name, change := range map[string]string{
		"automatic builds off": `UPDATE git_sources SET auto_deploy = 0`,
		"no webhook":           `DELETE FROM webhooks`,
		"a generic webhook":    `UPDATE webhooks SET provider = 'generic'`,
	} {
		r := newMissedRig(t)
		r.app("web", acme)
		r.sql(`UPDATE git_sources SET repo_id = '7'`)
		r.check()
		r.sql(change)
		if got := r.found("web"); got.Warning != warnOther || got.Commit != "" || got.Problem != "" || got.CheckedAt != "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// The moved app is the same app: it keeps the repository's id and the warning, both ways.
func TestMoveTakesTheRepositoryWarning(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	newID := m.switched(t)
	for _, id := range []int64{m.old, newID} {
		mustExec(t, m.st, `INSERT OR IGNORE INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, created_at, updated_at) VALUES (?, 'git', 'https://gitlab.example.com/a/b.git', 'main', 'Dockerfile', '.', 'x', 'x')`, id)
	}
	mustExec(t, m.st, `UPDATE git_sources SET repo_id = '42', repo_warning = 'other', repo_warning_at = 'x' WHERE service_id = ?`, m.old)
	for _, c := range []struct{ from, to int64 }{{m.old, newID}, {newID, m.old}} {
		mustExec(t, m.st, `UPDATE git_sources SET repo_id = NULL, repo_warning = NULL, repo_warning_at = NULL WHERE service_id = ?`, c.to)
		if err := m.st.WriteTx(ctx, func(tx *sql.Tx) error { return handOver(ctx, tx, c.from, c.to) }); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := m.st.R.QueryRow(`SELECT COALESCE(repo_id, '') || ' ' || COALESCE(repo_warning, '') || ' ' || COALESCE(repo_warning_at, '') FROM git_sources WHERE service_id = ?`, c.to).Scan(&got); err != nil || got != "42 other x" {
			t.Fatalf("%q %v", got, err)
		}
	}
}

// An answer's headers are bounded while they are read.
func TestTheGitClientBoundsHeaders(t *testing.T) {
	e := &BuildEngine{Policy: func(context.Context) (netpolicy.Policy, bool, error) { return netpolicy.Policy{}, true, nil }}
	hc, err := e.gitClient(context.Background())
	if err != nil || hc.Transport.(*http.Transport).MaxResponseHeaderBytes != maxGitHeaders {
		t.Fatalf("%v", err)
	}
}

// The old app of a move is kept for the way back: it is not marked, also with a warning.
func TestTheOldAppOfAMoveIsNotMarked(t *testing.T) {
	m := newMoveRig(t)
	m.switched(t)
	mustExec(t, m.st, `INSERT OR IGNORE INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, created_at, updated_at) VALUES (?, 'git', 'https://gitlab.example.com/a/b.git', 'main', 'Dockerfile', '.', 'x', 'x')`, m.old)
	mustExec(t, m.st, `UPDATE git_sources SET repo_warning = 'other', repo_warning_at = 'x' WHERE service_id = ?`, m.old)
	e := &BuildEngine{DB: m.st}
	found, err := e.pushChecks(context.Background())
	if err != nil || found[m.old] != nil {
		t.Fatalf("%+v %v", found[m.old], err)
	}
}
