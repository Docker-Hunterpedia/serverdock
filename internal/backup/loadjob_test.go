package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// The frame of a load (plan 0057, D3, D4 and D6) with a database that answers as told. What
// the programs themselves do is tried against real databases in the integration tests.
type loadFake struct {
	*fakeOps
	mu    sync.Mutex
	steps []string
	// inspect answers each look in turn; the last one stays.
	inspect []agentops.LoadInfo
	result  agentops.LoadResult
	inErr   error
	got     string
	state   agentops.LoadInfo
}

func (f *loadFake) DatabaseLoad(_ context.Context, a agentops.LoadArgs) (agentops.LoadInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, a.Step)
	switch a.Step {
	case agentops.LoadInspect:
		out := f.inspect[0]
		if len(f.inspect) > 1 {
			f.inspect = f.inspect[1:]
		}
		return out, nil
	case agentops.LoadState:
		// Unless a test says more: the database, and the one beside.
		if !f.state.Has && !f.state.HasOld {
			return agentops.LoadInfo{Has: true, HasNew: true}, nil
		}
		return f.state, nil
	case agentops.LoadCheck:
		return agentops.LoadInfo{Count: 3}, nil
	}
	return agentops.LoadInfo{}, nil
}

func (f *loadFake) DatabaseLoadIn(_ context.Context, a agentops.LoadArgs, produce func(io.Writer) error) (agentops.LoadResult, error) {
	var b strings.Builder
	err := produce(&b)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, "load "+a.Kind)
	f.got = b.String()
	if err == nil {
		err = f.inErr
	}
	return f.result, err
}

func (f *loadFake) did() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.steps)
}

const loadedDump = "--\n-- PostgreSQL database dump\n--\n\n-- Dumped from database version 17.6\n\nCREATE TABLE public.t (id integer);\n\nCOPY public.t (id) FROM stdin;\n1\n\\.\n\n--\n-- PostgreSQL database dump complete\n--\n\n"

var (
	held  = agentops.Account{Name: "app", Rights: "superuser", Digest: "d1", Password: "p1"}
	evil  = agentops.Account{Name: "evil", Rights: "superuser", Digest: "d2", Password: "p2"}
	full  = agentops.LoadInfo{Accounts: []agentops.Account{held}}
	empty = agentops.LoadInfo{Empty: true, Accounts: []agentops.Account{held}}
)

type loadRig struct {
	*rig
	f     *loadFake
	store *loads.Store
}

// person is a signed-in administrator, with or without a code given just now.
func person(code bool) actions.Actor {
	later := time.Now().AddDate(50, 0, 0)
	a := actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeAdmin, later)
	if code {
		a = a.WithCode(later)
	}
	return a
}

func newLoadRig(t *testing.T, engine string) *loadRig {
	return newLoadRigIn(t, engine, t.TempDir())
}

func newLoadRigIn(t *testing.T, engine, dir string) *loadRig {
	g := newRigIn(t, dir)
	g.database(engine)
	// The job store looks that the person's session is there.
	for _, q := range []string{
		`INSERT OR IGNORE INTO users(id, username, scope, created_at) VALUES (1, 'alice', 'admin', 1)`,
		`INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent) VALUES (x'01', 's1', 1, 1, 1, 4102444800, 4102444800, 4102444800, 'ip', 'ua')`,
	} {
		if _, err := g.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	f := &loadFake{fakeOps: g.ops, inspect: []agentops.LoadInfo{empty}}
	g.deps.Ops = f
	s := newLoadStore(g, dir)
	return &loadRig{rig: g, f: f, store: s}
}

// newLoadStore is the uploads of a rig, with their files under dir.
func newLoadStore(g *rig, dir string) *loads.Store {
	s := loads.New(loads.Config{DB: g.st, Dir: filepath.Join(dir, "loads"), Free: func(string) (uint64, error) { return 1 << 40, nil }, Now: func() time.Time { return g.now },
		Analyze: func(ctx context.Context, l loads.Load, path string) (string, any, error) {
			return g.run.Analyze(ctx, l, path)
		}})
	s.Register(g.reg, nil)
	g.deps.Loads = s
	return s
}

// upload sends a file as the person of person() and returns its id.
func (g *loadRig) upload(body string) string {
	g.t.Helper()
	ctx := context.Background()
	out, err := g.call(person(false), "loads.begin", map[string]any{"service": "shop/db", "name": "dump.sql", "bytes": len(body)})
	if err != nil {
		g.t.Fatal(err)
	}
	id := out.(loads.BeginOut).Upload
	if _, err := g.store.Receive(ctx, loads.Owner{User: "1", Session: "s1"}, id, strings.NewReader(body)); err != nil {
		g.t.Fatal(err)
	}
	return id
}

// press asks for the load and, when a job was queued, runs it.
func (g *loadRig) press(a actions.Actor, id string, more map[string]any) (loads.Load, error) {
	g.t.Helper()
	in := map[string]any{"service": "shop/db", "upload": id}
	for k, v := range more {
		in[k] = v
	}
	out, err := g.call(a, "databases.load", in, "shop/db")
	if err != nil {
		return loads.Load{}, err
	}
	job := out.(QueuedOut).Job
	g.st.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, job)
	err = g.runJob(job)
	l, gerr := g.store.Get(context.Background(), id)
	if gerr != nil {
		g.t.Fatal(gerr)
	}
	if p, perr := g.store.Path(id); perr == nil {
		if _, serr := os.Stat(p); serr == nil {
			g.t.Error("the file of a finished load stayed")
		}
	}
	return l, err
}

func TestLoadIntoAnEmptyDatabase(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	l, err := g.press(person(false), g.upload(loadedDump), nil)
	if err != nil || l.State != loads.Done || l.Stage != stageLoaded || l.PreBackup != 0 || len(g.ops.runs) != 0 {
		t.Fatalf("%v %+v", err, l)
	}
	want := []string{"inspect", "inspect", "inspect", "inspect", "prepare", "load postgres_sql", "check", "exchange", "drop_old", "inspect"}
	if got := g.f.did(); !slices.Equal(got[1:], want[1:]) {
		t.Errorf("steps %v", got)
	}
	if g.f.got != loadedDump {
		t.Errorf("the program got %q", g.f.got)
	}
}

func TestLoadOverDataNeedsACodeAndABackup(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	g.f.inspect = []agentops.LoadInfo{full}
	id := g.upload(loadedDump)
	var denied *actions.DeniedError
	if _, err := g.press(person(false), id, nil); !errors.As(err, &denied) || denied.Code != "mfa_required" {
		t.Fatalf("without a code: %v", err)
	}
	if _, err := g.press(person(true), id, nil); err == nil || !strings.Contains(err.Error(), "backup place") {
		t.Fatalf("without a backup place: %v", err)
	}
	g.target()
	g.f.inspect = []agentops.LoadInfo{full, full, {Accounts: []agentops.Account{held, evil}, Databases: []string{"app", "other"}}}
	l, err := g.press(person(true), id, nil)
	if err != nil || l.State != loads.Done || l.PreBackup == 0 || len(g.ops.runs) != 1 {
		t.Fatalf("%v %+v", err, l)
	}
	var rep LoadReport
	if err := json.Unmarshal(l.Result, &rep); err != nil || !slices.Equal(rep.NewAccounts, []string{"evil (superuser)"}) || !slices.Equal(rep.NewDatabases, []string{"other"}) || rep.Tables != 3 {
		t.Errorf("%v %+v", err, rep)
	}
}

func TestAFailedBackupLoadsNothing(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	g.f.inspect = []agentops.LoadInfo{full}
	g.target()
	g.ops.runErr = &agent.OpError{Code: agent.CodeDiskFull, Msg: "no room"}
	l, err := g.press(person(true), g.upload(loadedDump), nil)
	if err == nil || l.State != loads.Failed || !strings.Contains(l.Error, "Nothing was changed") || slices.Contains(g.f.did(), "prepare") {
		t.Fatalf("%v %+v %v", err, l, g.f.did())
	}
}

func TestAFailedLoadSaysWhatIsThere(t *testing.T) {
	for _, c := range []struct {
		name          string
		first, after  agentops.LoadInfo
		want, without string
	}{
		{"data", full, full, "The load failed at line 5 at table t. Nothing was changed. The data in shop/db is as it was.", "evil"},
		{"empty", empty, empty, "Nothing was loaded. The database is empty, as before.", "left behind"},
		{"left behind", full, agentops.LoadInfo{Accounts: []agentops.Account{held, evil}}, "but these were left behind: account evil (superuser).", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newLoadRig(t, databases.Postgres)
			g.target()
			g.f.inspect = []agentops.LoadInfo{c.first}
			id := g.upload(loadedDump)
			// The press, the job's first look, its last look when it was empty, and afterwards.
			g.f.inspect = []agentops.LoadInfo{c.first, c.first, c.after}
			if c.first.Empty {
				g.f.inspect = []agentops.LoadInfo{c.first, c.first, c.first, c.after}
			}
			g.f.result = agentops.LoadResult{Code: 3, Line: 5, Table: "t"}
			l, err := g.press(person(true), id, nil)
			if err == nil || l.State != loads.Failed || !strings.Contains(l.Error, c.want) || c.without != "" && strings.Contains(l.Error, c.without) {
				t.Fatalf("%v %q", err, l.Error)
			}
			if !slices.Contains(g.f.did(), "discard") || slices.Contains(g.f.did(), "exchange") {
				t.Error(g.f.did())
			}
		})
	}
}

func TestADatabaseThatFilledAfterThePressIsLeftAlone(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	id := g.upload(loadedDump)
	g.f.inspect = []agentops.LoadInfo{empty, full}
	l, err := g.press(person(false), id, nil)
	if err == nil || !strings.Contains(l.Error, "not empty any more") || slices.Contains(g.f.did(), "prepare") {
		t.Fatalf("%v %+v %v", err, l, g.f.did())
	}
}

func TestOnlyASignedInAdministratorLoads(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	id := g.upload(loadedDump)
	for _, a := range []actions.Actor{
		actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin),
		actions.UserSessionActor("2", "s2", actions.RoleMember, actions.ScopeAdmin, time.Now().Add(time.Hour)),
	} {
		if _, err := g.call(a, "databases.load", map[string]any{"service": "shop/db", "upload": id}, "shop/db"); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", a.Kind(), err)
		}
	}
	// Another session of the same person does not have the upload.
	other := actions.UserSessionActor("1", "s9", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	if _, err := g.call(other, "databases.load", map[string]any{"service": "shop/db", "upload": id}, "shop/db"); err == nil || !strings.Contains(err.Error(), "no such upload") {
		t.Error(err)
	}
}

func TestADumpThatChangesTheAppsPasswordIsAFailedLoad(t *testing.T) {
	g := newLoadRig(t, databases.Postgres)
	id := g.upload(loadedDump)
	changed := held
	changed.Digest, changed.Password = "d9", "p9"
	g.f.inspect = []agentops.LoadInfo{empty, empty, empty, {Accounts: []agentops.Account{changed}}}
	l, err := g.press(person(false), id, nil)
	if err == nil || l.State != loads.Failed || !strings.Contains(l.Error, "set the saved one again") || !slices.Contains(g.f.did(), agentops.LoadSetPassword) {
		t.Fatalf("%v %q %v", err, l.Error, g.f.did())
	}
}

// cut leaves a load as a stop of ServerDock leaves it: its job failed at boot.
func (g *loadRig) cut(stage string, wasEmpty bool) string {
	g.t.Helper()
	id := g.upload(loadedDump)
	if _, err := g.st.W.Exec(`UPDATE loads SET state = 'running', stage = ?, was_empty = ? WHERE id = ?`, stage, wasEmpty, id); err != nil {
		g.t.Fatal(err)
	}
	return id
}

func TestSettlingACutLoad(t *testing.T) {
	for _, c := range []struct {
		name, engine, stage string
		wasEmpty            bool
		at                  agentops.LoadInfo
		state, want, step   string
	}{
		{"before anything", databases.Postgres, stageClosing, false, agentops.LoadInfo{}, loads.Failed, "Nothing was changed", ""},
		{"beside", databases.Postgres, stageLoading, false, agentops.LoadInfo{Has: true, HasNew: true}, loads.Failed, "as it was", "discard"},
		{"exchanged", databases.Postgres, stageExchanging, false, agentops.LoadInfo{Has: true, HasOld: true}, loads.Done, "data was loaded", "drop_old"},
		{"between the names", databases.Postgres, stageExchanging, false, agentops.LoadInfo{HasOld: true, HasNew: true}, loads.Failed, "as it was", "restore_name"},
		{"empty before", databases.MySQL, stageLoading, true, agentops.LoadInfo{}, loads.Failed, "empty, as before", "prepare"},
		{"data before", databases.MySQL, stageLoading, false, agentops.LoadInfo{}, loads.Incomplete, "The database is incomplete", "end"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newLoadRig(t, c.engine)
			dump := loadedDump
			if c.engine == databases.MySQL {
				dump = "-- MySQL dump 10.13  Distrib 8.4.6\n--\n-- Server version\t8.4.6\n\nCREATE TABLE `t` (id int);\n\n-- Dump completed on 2026-12-01\n"
			}
			id := g.upload(dump)
			if _, err := g.st.W.Exec(`UPDATE loads SET state = 'running', stage = ?, was_empty = ? WHERE id = ?`, c.stage, c.wasEmpty, id); err != nil {
				t.Fatal(err)
			}
			g.f.state = c.at
			settle, err := g.run.SettleLoads(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			// The database is held until it is settled.
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			if unlock, err := g.deps.Locks.Lock(ctx, 1); err == nil && c.stage != "" {
				unlock()
				t.Error("the database was free before it was settled")
			}
			settle(context.Background())
			l, err := g.store.Get(context.Background(), id)
			if err != nil || l.State != c.state || !strings.Contains(l.Error, c.want) {
				t.Fatalf("%v %s %q", err, l.State, l.Error)
			}
			if c.step != "" && !slices.Contains(g.f.did(), c.step) {
				t.Error(g.f.did())
			}
			var attention string
			g.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = 1`).Scan(&attention)
			if (attention != "") != (c.state == loads.Incomplete) {
				t.Errorf("needs_attention %q", attention)
			}
		})
	}
}

const mysqlDump = "-- MySQL dump 10.13  Distrib 8.4.6\n--\n-- Server version\t8.4.6\n\nCREATE TABLE `t` (id int);\n\n-- Dump completed on 2026-12-01\n"

// app is shop/web, live, beside the database.
func (g *loadRig) app() {
	g.t.Helper()
	if _, err := g.call(person(true), "services.create", map[string]any{"project": "shop", "name": "web", "image_ref": "nginx:1.29"}); err != nil {
		g.t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, committed_at)
			SELECT 8, 2, 1, 'deploy', snapshot_json, 'succeeded', 'user', '1', 'x', 'x' FROM deploys WHERE id = 7`,
		`UPDATE services SET active_deploy_id = 8 WHERE id = 2`,
	} {
		if _, err := g.st.W.Exec(q); err != nil {
			g.t.Fatal(err)
		}
	}
}

// powerJobs does what the second worker does with a Stop or a Start: it ends it.
func (g *loadRig) powerJobs() (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			case <-time.After(20 * time.Millisecond):
				_, _ = g.st.W.Exec(`UPDATE jobs SET state = 'succeeded' WHERE kind IN ('service_stop', 'service_start') AND state = 'queued'`)
			}
		}
	}()
	return func() { close(done); wg.Wait() }
}

func (g *loadRig) kinds() (out []string) {
	rows, err := g.st.R.Query(`SELECT kind FROM jobs WHERE kind IN ('service_stop', 'service_start') ORDER BY id`)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		out = append(out, k)
	}
	return out
}

// The apps that use a MySQL database are stopped for the load and started again, except
// beside a database that was left incomplete (D3).
func TestALoadStopsAndStartsTheApps(t *testing.T) {
	for _, c := range []struct {
		name  string
		code  int
		first agentops.LoadInfo
		want  []string
		state string
	}{
		{"loaded", 0, empty, []string{"service_stop", "service_start"}, loads.Done},
		{"failed, was empty", 1, empty, []string{"service_stop", "service_start"}, loads.Failed},
		{"incomplete", 1, full, []string{"service_stop"}, loads.Incomplete},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newLoadRig(t, databases.MySQL)
			g.app()
			g.target()
			g.f.inspect = []agentops.LoadInfo{c.first}
			g.f.result.Code = c.code
			id := g.upload(mysqlDump)
			if _, err := g.call(person(true), "databases.load", map[string]any{"service": "shop/db", "upload": id}, "shop/db"); err == nil || !strings.Contains(err.Error(), "which apps") {
				t.Fatalf("nothing said about the apps: %v", err)
			}
			defer g.powerJobs()()
			l, _ := g.press(person(true), id, map[string]any{"stop": []string{"shop/web"}})
			if l.State != c.state {
				t.Fatalf("%s %q", l.State, l.Error)
			}
			if got := g.kinds(); !slices.Equal(got, c.want) {
				t.Errorf("jobs %v, want %v", got, c.want)
			}
			if !strings.Contains(string(l.Stopped), `"shop/web"`) {
				t.Errorf("stopped %s", l.Stopped)
			}
		})
	}
}

// starts is how many Start jobs a service has had.
func (g *loadRig) starts(service int64) (n int) {
	g.t.Helper()
	if err := g.st.R.QueryRow(`SELECT count(*) FROM jobs WHERE kind = 'service_start' AND lock_key = 'service:' || ?`, service).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

// A stop of ServerDock after `loaded` was written: the load goes forward. The apps that do not
// run yet are started and nothing is emptied, whatever the database was before: an app that
// was started already may have written.
func TestSettlingAfterLoadedNeverEmpties(t *testing.T) {
	for _, started := range []int{0, 1} {
		t.Run(fmt.Sprintf("%d started", started), func(t *testing.T) {
			g := newLoadRig(t, databases.MySQL)
			g.app()
			// A second app, stopped by the same load.
			if _, err := g.call(person(true), "services.create", map[string]any{"project": "shop", "name": "worker", "image_ref": "nginx:1.29"}); err != nil {
				t.Fatal(err)
			}
			if _, err := g.st.W.Exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, committed_at)
				SELECT 9, 3, 1, 'deploy', snapshot_json, 'succeeded', 'user', '1', 'x', 'x' FROM deploys WHERE id = 7`); err != nil {
				t.Fatal(err)
			}
			if _, err := g.st.W.Exec(`UPDATE services SET active_deploy_id = 9 WHERE id = 3`); err != nil {
				t.Fatal(err)
			}
			// The load, up to the moment ServerDock dies.
			id := g.upload(mysqlDump)
			g.f.inspect = []agentops.LoadInfo{empty}
			done := g.powerJobs()
			defer done()
			q, err := g.call(person(true), "databases.load", map[string]any{"service": "shop/db", "upload": id, "stop": []string{"shop/web", "shop/worker"}}, "shop/db")
			if err != nil {
				t.Fatal(err)
			}
			job := q.(QueuedOut).Job
			x := &loadRun{r: g.run, l: loads.Load{ID: id}, job: job, actor: person(true)}
			stopped, err := x.stopApps(context.Background(), []int64{2, 3})
			if err != nil || len(stopped) != 2 {
				t.Fatal(err, stopped)
			}
			for _, s := range stopped[:started] {
				if failed := x.startApps(context.Background(), []StoppedApp{s}); len(failed) > 0 {
					t.Fatal(failed)
				}
			}
			if _, err := g.st.W.Exec(`UPDATE loads SET stage = 'loaded', was_empty = 1 WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
			if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'failed' WHERE id = ?`, job); err != nil {
				t.Fatal(err)
			}
			before := len(g.f.did())
			settle, err := g.run.SettleLoads(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			settle(context.Background())
			l, err := g.store.Get(context.Background(), id)
			if err != nil || l.State != loads.Done {
				t.Fatalf("%v %s %q", err, l.State, l.Error)
			}
			if did := g.f.did()[before:]; len(did) != 0 {
				t.Errorf("the database was touched: %v", did)
			}
			if g.starts(2) != 1 || g.starts(3) != 1 {
				t.Errorf("starts: web %d, worker %d", g.starts(2), g.starts(3))
			}
		})
	}
}

// While `loaded` cannot be written no app is started.
func TestNoAppStartsBeforeLoadedIsWritten(t *testing.T) {
	g := newLoadRig(t, databases.MySQL)
	g.app()
	g.f.inspect = []agentops.LoadInfo{empty}
	id := g.upload(mysqlDump)
	if _, err := g.st.W.Exec(`CREATE TRIGGER no_loaded BEFORE UPDATE OF stage ON loads WHEN NEW.stage = 'loaded' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	defer g.powerJobs()()
	ran := make(chan loads.Load, 1)
	go func() {
		l, _ := g.press(person(true), id, map[string]any{"stop": []string{"shop/web"}})
		ran <- l
	}()
	deadline := time.Now().Add(20 * time.Second)
	for !slices.Contains(g.f.did(), "check") {
		if time.Now().After(deadline) {
			t.Fatal(g.f.did())
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case l := <-ran:
		t.Fatalf("it ended: %s %q", l.State, l.Error)
	case <-time.After(1500 * time.Millisecond):
	}
	if n := g.starts(2); n != 0 {
		t.Fatalf("%d starts before loaded was written", n)
	}
	if _, err := g.st.W.Exec(`DROP TRIGGER no_loaded`); err != nil {
		t.Fatal(err)
	}
	select {
	case l := <-ran:
		if l.State != loads.Done || g.starts(2) != 1 {
			t.Fatal(l.State, l.Error, g.starts(2))
		}
	case <-time.After(20 * time.Second):
		t.Fatal("it did not go on")
	}
}

// What holds something and left nothing is failed; what cannot be told is said so.
func TestTheCountDecides(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		engine string
		holds  *bool
		count  agentops.LoadInfo
		failed bool
	}{
		{databases.Redis, &yes, agentops.LoadInfo{}, true},
		{databases.Redis, &yes, agentops.LoadInfo{Expired: 3}, false},
		{databases.Redis, &yes, agentops.LoadInfo{ExpiredUnknown: true}, true},
		{databases.Redis, &no, agentops.LoadInfo{}, false},
		{databases.Redis, nil, agentops.LoadInfo{}, false},
		{databases.Postgres, &yes, agentops.LoadInfo{}, true},
		{databases.Postgres, nil, agentops.LoadInfo{}, false},
		{databases.MySQL, &yes, agentops.LoadInfo{Count: 1}, false},
		{databases.MongoDB, &yes, agentops.LoadInfo{}, true},
	} {
		if got := nothingArrived(c.engine, LoadSource{Holds: c.holds}, c.count); (got != "") != c.failed {
			t.Errorf("%+v: %q", c, got)
		}
	}
}
