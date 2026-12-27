package adopt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// world is shop() with containers that can be stopped, and every change recorded.
type world struct {
	*fakeOps
	mu    sync.Mutex
	raw   map[string]agentops.AdoptRaw
	calls []string
	// on runs when a change arrives, before it is made; its error is the call's.
	on func(ctx context.Context, call string) error
	// stopped numbers the stops, so that each gets a StartedAt of its own.
	restarts int
	// unreadable: the agent could not read the single files.
	unreadable bool
}

// Markers stand for secrets: none may be seen outside a sealed column.
const (
	mKey  = "MARKERapiKey01"
	mDB   = "MARKERdbPassword02"
	mTok  = "MARKERhiddenToken03"
	mFile = "MARKERfileSecret04"
	mDbg  = "MARKd5" // short: stored in plain text or left out
)

func newWorld() *world {
	w := &world{fakeOps: shop(), raw: map[string]agentops.AdoptRaw{}}
	w.files = map[string][]byte{"/etc/web.conf": []byte("password=" + mFile + "\n")}
	w.edit("a", func(c *agentops.AdoptContainer) {
		c.Command = []string{"serve", "--key=[value of API_KEY]", "--token", "[hidden]"}
		c.Hidden = []agentops.AdoptHidden{{Field: "command", Arg: 3, Part: 0, Name: "--token"}}
	})
	w.raw[id("a")] = agentops.AdoptRaw{Env: []agentops.AdoptValue{{Name: "API_KEY", Value: mKey}, {Name: "DEBUG", Value: mDbg}},
		Command: []string{"serve", "--key=" + mKey, "--token", mTok}}
	w.raw[id("b")] = agentops.AdoptRaw{Env: []agentops.AdoptValue{{Name: "POSTGRES_PASSWORD", Value: mDB}}}
	return w
}

func (w *world) AdoptRead(ctx context.Context, refs []agentops.AdoptRef) (agentops.AdoptReadResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.on != nil {
		if err := w.on(ctx, "read"); err != nil {
			return agentops.AdoptReadResult{}, err
		}
	}
	return w.fakeOps.AdoptRead(ctx, refs)
}

func (w *world) AdoptReadValues(ctx context.Context, refs []agentops.AdoptRef) (agentops.AdoptReadResult, error) {
	r, err := w.AdoptRead(ctx, refs)
	for i := range r.Containers {
		raw := w.raw[r.Containers[i].ID]
		raw.Files = w.fakeOps.rawFiles(r.Containers[i])
		for k := range raw.Files {
			raw.Files[k].Unreadable = w.unreadable
		}
		r.Containers[i].Raw = &raw
	}
	return r, err
}

func (w *world) change(ctx context.Context, call string) error {
	w.calls = append(w.calls, call)
	if w.on != nil {
		return w.on(ctx, call)
	}
	return ctx.Err()
}

func (w *world) VolumeCreateNew(ctx context.Context, name string, _ int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.change(ctx, "volume "+strings.TrimPrefix(name, "sd-aaaaaaaa-"))
}

func who(ref agentops.AdoptRef) string { return ref.ID[:1] }

func (w *world) AdoptPolicy(ctx context.Context, a agentops.AdoptPolicyArgs) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.change(ctx, "policy "+who(a.Ref)+" "+a.Name); err != nil {
		return err
	}
	w.edit(who(a.Ref), func(c *agentops.AdoptContainer) { c.Restart = a.Name })
	return nil
}

func (w *world) AdoptStop(ctx context.Context, a agentops.AdoptStopArgs) (agentops.AdoptState, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.change(ctx, "stop "+who(a.Ref)); err != nil {
		return agentops.AdoptState{}, err
	}
	w.restarts++
	at := fmt.Sprintf("2026-12-01T11:00:0%dZ", w.restarts)
	w.edit(who(a.Ref), func(c *agentops.AdoptContainer) { c.Running, c.StartedAt = false, at })
	return agentops.AdoptState{StartedAt: at}, nil
}

func (w *world) AdoptCopy(ctx context.Context, a agentops.AdoptCopyArgs) (agentops.AdoptCopyResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.change(ctx, "copy "+who(a.Ref)+" "+a.Target); err != nil {
		return agentops.AdoptCopyResult{}, err
	}
	return agentops.AdoptCopyResult{Entries: 3, Bytes: 4096}, nil
}

func (w *world) AdoptFile(ctx context.Context, a agentops.AdoptFileArgs) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.change(ctx, "file "+who(a.Ref)+" "+a.Target); err != nil {
		return nil, err
	}
	return w.files[a.Target], nil
}

type sameActor struct{}

func (sameActor) RefreshJobActor(_ context.Context, a actions.Actor, _ time.Time) (actions.Actor, error) {
	return actions.UserActor(a.ID(), actions.RoleAdmin, a.Scope(), a.TwoFactorUntil()), nil
}

// starter is a rig with adopt.start and its job over a world.
type starter struct {
	*rig
	w    *world
	jobs *jobs.Store
	run  *Runner
	d    Deps
	apps *fakeApps
	data string
	logs *lockedBuffer
}

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func newStarter(t *testing.T) *starter {
	t.Helper()
	w := newWorld()
	g := &starter{rig: newRig(t, w.fakeOps), w: w, data: t.TempDir(), logs: &lockedBuffer{}}
	log := slog.New(slog.NewTextHandler(g.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	al, err := audit.New(g.st, log)
	if err != nil {
		t.Fatal(err)
	}
	g.log, g.jobs = al, jobs.NewStore(g.st, nil)
	box, err := secretbox.New([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	g.d = Deps{DB: g.st, Ops: w, Policy: policy.Options{},
		Auth: func(context.Context, string) (string, bool, error) { return "", false, nil },
		Free: func(context.Context) (uint64, error) { return 1 << 40, nil },
		Box:  box, Jobs: g.jobs, Refresh: sameActor{}, Instance: strings.Repeat("a", 32), Data: g.data, Host: fakeHost{}, Audit: al}
	g.register()
	return g
}

func (g *starter) slogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(g.logs, nil))
}

func (g *starter) register() {
	g.reg = actions.New(g.log, slog.New(slog.NewTextHandler(g.logs, nil)))
	Register(g.reg, g.d)
	g.run = RegisterStart(g.reg, g.d)
	g.run.SetInvoker(g.reg.SystemInvoker())
	if g.apps == nil {
		g.apps = &fakeApps{g: g}
	}
	g.run.SetApps(g.apps)
	g.run.poll, g.run.settle, g.run.dockerWait = time.Millisecond, time.Millisecond, 50*time.Millisecond
}

func fresh() actions.Actor {
	return actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(10*time.Minute))
}

// input is an adopt.start with every question of the shop's plan answered.
func (g *starter) input() StartIn {
	g.t.Helper()
	plan := PlanIn{Containers: []string{id("a")}, Project: "shop"}
	p, err := g.invoke(admin(), plan)
	if err != nil {
		g.t.Fatal(err)
	}
	if !p.Ready {
		g.t.Fatalf("the plan is not ready: %+v", p)
	}
	part := 0
	in := StartIn{PlanIn: plan, Digest: p.Digest,
		Move:      []Move{{Container: id("a"), Field: "command", Arg: 3, Part: &part, Variable: "TOKEN"}},
		NoSecret:  []NoSecret{{id("a"), "command"}},
		Variables: []VarChoice{{id("a"), "DEBUG", choicePlain}}}
	for _, s := range p.Services {
		for _, d := range s.Confirm {
			in.Confirm = append(in.Confirm, Tick{s.ContainerID, d.Key, d.Target})
		}
	}
	return in
}

func (g *starter) start(a actions.Actor, in StartIn, confirm string) (StartOut, error) {
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), a, "adopt.start", raw, actions.Options{Confirm: confirm})
	if err != nil {
		return StartOut{}, err
	}
	return res.Out.(StartOut), nil
}

func (g *starter) queued() StartOut {
	g.t.Helper()
	out, err := g.start(fresh(), g.input(), "shop")
	if err != nil {
		g.t.Fatal(err)
	}
	return out
}

// job takes the queued job as the scheduler would.
func (g *starter) job() jobs.Job {
	g.t.Helper()
	j, ok, err := g.jobs.Pick(context.Background(), "boot")
	if err != nil || !ok || j.Kind != jobs.KindAdopt {
		g.t.Fatalf("pick: %v %v %q", ok, err, j.Kind)
	}
	return j
}

func (g *starter) text(sql string, args ...any) string {
	g.t.Helper()
	rows, err := g.st.R.Query(sql, args...)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			g.t.Fatal(err)
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			parts[i] = fmt.Sprint(v)
		}
		out = append(out, strings.Join(parts, "|"))
	}
	return strings.Join(out, "\n")
}

func (g *starter) count(table string) int {
	n, _ := strconv.Atoi(g.text("SELECT count(*) FROM " + table))
	return n
}

// everything is every row of every table as text, the sealed bytes included.
func (g *starter) everything() string {
	var all strings.Builder
	for _, table := range strings.Split(g.text(`SELECT name FROM sqlite_master WHERE type = 'table'`), "\n") {
		all.WriteString(table + "\n" + g.text(`SELECT * FROM "`+table+`"`) + "\n")
	}
	return all.String()
}

func (g *starter) state() string { return g.text(`SELECT state FROM adoptions ORDER BY id`) }

func TestAdoptStartIsDestructiveForASignedInAdminOnly(t *testing.T) {
	g := newStarter(t)
	in := g.input()
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	for name, c := range map[string]struct {
		actor   actions.Actor
		confirm string
	}{
		"a member":       {actions.UserActor("2", actions.RoleMember, actions.ScopeAdmin, time.Now().Add(time.Hour)), "shop"},
		"an admin token": {actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin), "shop"},
		"no fresh code":  {stale, "shop"},
		"no typed name":  {fresh(), ""},
		"the wrong name": {fresh(), "other"},
	} {
		if _, err := g.start(c.actor, in, c.confirm); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if g.count("adoptions")+g.count("projects")+g.count("jobs") != 0 {
		t.Fatal("a refused call wrote something")
	}
	_, err := g.start(actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin), in, "shop")
	if err == nil || !strings.Contains(err.Error(), "signed-in user session") {
		t.Errorf("not session only: %v", err)
	}
	for _, i := range g.reg.List() {
		if i.Name == "jobs.run_adopt" {
			raw, _ := json.Marshal(runIn{Job: 1, Project: "shop"})
			if _, err := g.reg.Invoke(context.Background(), fresh(), i.Name, raw, actions.Options{Confirm: "shop"}); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("a person ran the job's action: %v", err)
			}
		}
	}
	// The server registers neither until the return job exists.
	only := actions.New(g.log, slog.New(slog.NewTextHandler(io.Discard, nil)))
	Register(only, Deps{})
	for _, i := range only.List() {
		if i.Name == "adopt.start" || i.Name == "jobs.run_adopt" {
			t.Errorf("%s is registered for the server", i.Name)
		}
	}
}

func TestAdoptStartWritesTheRowsAndTheJobTogether(t *testing.T) {
	g := newStarter(t)
	out := g.queued()
	if got := g.text(`SELECT state, job_id, project_name, limit_min FROM adoptions`); got != fmt.Sprintf("queued|%d|shop|30", out.Job) {
		t.Fatalf("adoption: %s", got)
	}
	if got := g.text(`SELECT kind, lock_key, state, confirm, max_attempts FROM jobs`); got != "adopt|adopt|queued|shop|1" {
		t.Fatalf("job: %s", got)
	}
	// db starts first; the rows hold what was there before anything is touched.
	if got := g.text(`SELECT container_name, position, was_running, restart_name, started_at, policy_touched, stop_touched, image_digest FROM adoption_containers ORDER BY position`); got != "shop-db-1|0|1|always|2026-12-01T10:00:01Z|0|0|postgres@"+digestOf("1")[:0]+g.text(`SELECT image_ref FROM services WHERE name='db'`)[len("postgres@"):]+"\nshop-web-1|1|1|always|2026-12-01T10:00:01Z|0|0|nginx@"+digestOf("1") {
		t.Fatalf("containers:\n%s", got)
	}
	if got := g.text(`SELECT target, kind, state, new_name IS NULL FROM adoption_mounts ORDER BY target`); got != "/etc/web.conf|file|pending|1\n/srv|folder|pending|0\n/var/lib/postgresql|volume|pending|0" {
		t.Fatalf("mounts:\n%s", got)
	}
	if g.count("services") != 2 || g.count("service_volumes") != 2 || g.count("compose_stacks") != 1 {
		t.Fatal("services, volumes or the applied file are missing")
	}
	// Every service is held from its first moment.
	for _, s := range strings.Split(g.text(`SELECT id FROM services`), "\n") {
		n, _ := strconv.ParseInt(s, 10, 64)
		if err := jobs.Held(context.Background(), g.st.R, n, 0); !errors.Is(err, jobs.ErrHeld) {
			t.Errorf("service %s is not held: %v", s, err)
		}
	}
	if len(g.w.calls) != 0 {
		t.Fatalf("queueing touched Docker: %v", g.w.calls)
	}
}

func TestAdoptStartRefusesAStalePlan(t *testing.T) {
	g := newStarter(t)
	in := g.input()
	g.w.edit("b", func(c *agentops.AdoptContainer) { c.User = "1000" })
	if _, err := g.start(fresh(), in, "shop"); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("err = %v", err)
	}
	if g.count("adoptions")+g.count("projects") != 0 {
		t.Fatal("rows were written")
	}
}

func TestAdoptStartRefusesWhileSomethingElseRuns(t *testing.T) {
	past := jobs.FormatTime(time.Now().Add(-time.Minute))
	later := jobs.FormatTime(time.Now().Add(time.Hour))
	job := func(g *starter, kind, state, after string) {
		g.exec(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at)
			VALUES (?, 'x:1', ?, 'user', '1', 'b', ?, '{}', 1, 1, ?, 60, ?)`, kind, state, past, after, past)
	}
	for name, c := range map[string]struct {
		set     func(*starter)
		refused bool
	}{
		"a build runs":          {func(g *starter) { job(g, jobs.KindBuild, "running", past) }, true},
		"a backup is due":       {func(g *starter) { job(g, jobs.KindBackupScheduled, "queued", past) }, true},
		"an update is due":      {func(g *starter) { job(g, jobs.KindUpdate, "queued", past) }, true},
		"a host update runs":    {func(g *starter) { job(g, jobs.KindHostUpdate, "running", past) }, true},
		"housekeeping later":    {func(g *starter) { job(g, jobs.KindHousekeeping, "queued", later) }, false},
		"a backup later":        {func(g *starter) { job(g, jobs.KindBackupScheduled, "queued", later) }, false},
		"a finished build":      {func(g *starter) { job(g, jobs.KindBuild, "succeeded", past) }, false},
		"a deploy runs":         {func(g *starter) { job(g, jobs.KindDeploy, "running", past) }, false},
		"another adoption":      {func(g *starter) { other(g, "copying") }, true},
		"another one returning": {func(g *starter) { other(g, "returning") }, true},
		"one that is adopted":   {func(g *starter) { other(g, "adopted") }, false},
	} {
		g := newStarter(t)
		in := g.input()
		c.set(g)
		_, err := g.start(fresh(), in, "shop")
		if c.refused != (err != nil) {
			t.Errorf("%s: err = %v", name, err)
		}
		if c.refused && g.count("services") != 0 {
			t.Errorf("%s: a refused start left rows", name)
		}
	}
}

func other(g *starter, state string) {
	g.exec(`INSERT INTO adoptions(project_name, source_name, digest, choices_json, state, created_at) VALUES ('old', 'old', 'd', '{}', ?, 'now')`, state)
}

func TestALongJobThatBecomesDueWaitsForTheAdoption(t *testing.T) {
	g := newStarter(t)
	g.queued()
	g.job()
	past := jobs.FormatTime(time.Now().Add(-time.Second))
	g.exec(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at)
		VALUES (?, 'housekeeping', 'queued', 'system', 'system', 'system', ?, '{}', 1, 1, ?, 60, ?)`, jobs.KindHousekeeping, past, past, past)
	if j, ok, err := g.jobs.Pick(context.Background(), "boot"); err != nil || ok {
		t.Fatalf("picked %q beside the adoption (%v)", j.Kind, err)
	}
}

func TestAdoptRunCopiesAndStopsBeforeTheDeploys(t *testing.T) {
	g := newStarter(t)
	out := g.queued()
	j := g.job()
	// D3-4: what a container had is in its row when the change arrives, and the mark too.
	g.w.on = func(_ context.Context, call string) error {
		row := func(c string) string {
			return g.text(`SELECT policy_touched, stop_touched, was_running, restart_name, started_at FROM adoption_containers WHERE container_id = ?`, id(c))
		}
		switch f := strings.Fields(call); f[0] {
		case "policy":
			if got := row(f[1]); got != "1|0|1|always|2026-12-01T10:00:01Z" {
				t.Errorf("%s: row %s", call, got)
			}
		case "stop":
			if got := row(f[1]); got != "1|1|1|always|2026-12-01T10:00:01Z" {
				t.Errorf("%s: row %s", call, got)
			}
			// SHOULD 5: the way back by hand is there before the first stop.
			b, err := os.ReadFile(byHandPath(g.data, out.Adoption))
			if err != nil || !strings.Contains(string(b), "docker start shop-web-1") {
				t.Errorf("by hand: %q %v", b, err)
			}
		}
		return nil
	}
	err := g.run.Run(context.Background(), j)
	if !errors.Is(err, ErrNotBuilt) {
		t.Fatalf("err = %v", err)
	}
	web := g.text(`SELECT id FROM services WHERE name='web'`)
	db := g.text(`SELECT id FROM services WHERE name='db'`)
	var order []string
	for _, c := range g.w.calls {
		order = append(order, strings.Join(strings.Fields(c)[:2], " "))
	}
	want := []string{"volume s" + db, "volume s" + web, "policy a", "stop a", "policy b", "stop b", "copy b", "file a", "copy a"}
	for i, w := range want {
		if i >= len(order) || !strings.HasPrefix(order[i], w) {
			t.Fatalf("calls: %v", g.w.calls)
		}
	}
	if len(order) != len(want) {
		t.Fatalf("calls: %v", g.w.calls)
	}
	if got := g.state(); got != "starting" {
		t.Fatalf("state %s", got)
	}
	if got := g.text(`SELECT started_at FROM adoption_containers ORDER BY position`); got != "2026-12-01T11:00:02Z\n2026-12-01T11:00:01Z" {
		t.Fatalf("StartedAt after the stop: %s", got)
	}
	if got := g.text(`SELECT state, entries, bytes FROM adoption_mounts ORDER BY target`); got != "checked|1|"+strconv.Itoa(len("password="+mFile+"\n"))+"\nchecked|3|4096\nchecked|3|4096" {
		t.Fatalf("mounts:\n%s", got)
	}
	if g.text(`SELECT stopped_at FROM adoptions`) == "<nil>" || g.count("service_file_versions") != 1 {
		t.Fatal("stopped_at or the file is missing")
	}
}

func TestAdoptKeepsSecretsInSealedColumnsOnly(t *testing.T) {
	g := newStarter(t)
	out, err := g.start(fresh(), g.input(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.run.Run(context.Background(), g.job()); !errors.Is(err, ErrNotBuilt) {
		t.Fatal(err)
	}
	// Errors too: each way a start or a run can fail.
	var errs []string
	_, again := g.start(fresh(), g.input0(), "shop")
	errs = append(errs, fmt.Sprint(again))
	byHand, _ := os.ReadFile(byHandPath(g.data, out.Adoption))
	g.logs.mu.Lock()
	logs := g.logs.b.String()
	g.logs.mu.Unlock()
	for where, text := range map[string]string{"database": g.everything(), "log": logs, "by-hand file": string(byHand), "errors": strings.Join(errs, "\n"),
		"output": fmt.Sprintf("%+v", out)} {
		for _, m := range []string{mKey, mDB, mTok, mFile} {
			if strings.Contains(text, m) {
				t.Errorf("%s is in the %s", m, where)
			}
		}
	}
	if !strings.Contains(g.text(`SELECT args_json FROM audit_log`), "TOKEN") {
		t.Error("the audit log was not searched: it has no row of the start")
	}
	// The short one, which the person chose to store in plain text, is sealed with the rest.
	if got := g.text(`SELECT command_json FROM services WHERE name='web'`); got != `["serve","--key=$(API_KEY)","--token","$(TOKEN)"]` {
		t.Errorf("command %s", got)
	}
}

func (g *starter) input0() StartIn {
	return StartIn{PlanIn: PlanIn{Containers: []string{id("a")}, Project: "shop"}, Digest: strings.Repeat("0", 64)}
}

func TestAdoptRunStopsNothingWhenAContainerChanged(t *testing.T) {
	g := newStarter(t)
	g.queued()
	j := g.job()
	g.w.edit("b", func(c *agentops.AdoptContainer) { c.User = "1000" })
	if err := g.run.Run(context.Background(), j); err == nil || !strings.Contains(err.Error(), "nothing was stopped") {
		t.Fatalf("err = %v", err)
	}
	if len(g.w.calls) != 0 {
		t.Fatalf("Docker was changed: %v", g.w.calls)
	}
	if got := g.text(`SELECT state, reason FROM adoptions`); !strings.HasPrefix(got, "queued|the containers changed") {
		t.Fatalf("adoption %s", got)
	}
}

// The same at the reads, where the next thing is a change of state and no call to Docker.
func TestAdoptRunWritesNoStateOfAnAdoptionTakenOver(t *testing.T) {
	for n := 1; n <= 3; n++ { // before the first stop, after the stops, after the copies
		g := newStarter(t)
		g.queued()
		j := g.job()
		reads := 0
		g.w.on = func(_ context.Context, call string) error {
			if call == "read" {
				if reads++; reads == n {
					g.exec(`UPDATE adoptions SET state = 'returning', job_id = NULL`)
				}
			}
			return nil
		}
		if err := g.run.Run(context.Background(), j); !errors.Is(err, errNotOurs) {
			t.Errorf("read %d: err = %v", n, err)
		}
		if g.state() != "returning" {
			t.Errorf("read %d: state %s", n, g.state())
		}
	}
}

func TestAdoptStartRefusesAnAnswerNobodyAskedFor(t *testing.T) {
	g := newStarter(t)
	in := g.input()
	in.Confirm = append(in.Confirm, Tick{id("a"), "labels", ""})
	if _, err := g.start(fresh(), in, "shop"); err == nil || !strings.Contains(err.Error(), "does not ask") {
		t.Fatalf("err = %v", err)
	}
	if g.count("adoptions")+g.count("projects") != 0 {
		t.Fatal("rows were written")
	}
}

// Every state write names the job and the state it expects: taken over, nothing more is touched.
func TestAdoptRunStopsWhenItIsTakenOver(t *testing.T) {
	for _, at := range []string{"volume", "policy a", "stop a", "stop b", "copy b", "file a", "copy a"} {
		g := newStarter(t)
		g.queued()
		j := g.job()
		var taken int
		g.w.on = func(_ context.Context, call string) error {
			if taken == 0 && strings.HasPrefix(call, at) {
				g.exec(`UPDATE adoptions SET state = 'returning', job_id = NULL`)
				taken = len(g.w.calls)
			}
			return nil
		}
		if err := g.run.Run(context.Background(), j); !errors.Is(err, errNotOurs) {
			t.Errorf("%s: err = %v", at, err)
		}
		if len(g.w.calls) != taken {
			t.Errorf("%s: touched after it was taken over: %v", at, g.w.calls[taken:])
		}
		if g.state() != "returning" || g.text(`SELECT reason FROM adoptions`) != "<nil>" {
			t.Errorf("%s: wrote to an adoption that was not its own: %s", at, g.state())
		}
	}
}

func TestAdoptRunWaitsForASentStopAfterCancel(t *testing.T) {
	g := newStarter(t)
	g.queued()
	j := g.job()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.w.on = func(call context.Context, name string) error {
		if name == "stop a" {
			cancel()
		}
		if strings.HasPrefix(name, "stop") && call.Err() != nil {
			t.Error("cancel reached a stop that was sent")
		}
		return call.Err()
	}
	if err := g.run.Run(ctx, j); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if last := g.w.calls[len(g.w.calls)-1]; last != "stop a" {
		t.Fatalf("went on after the cancel: %v", g.w.calls)
	}
	if got := g.text(`SELECT started_at FROM adoption_containers WHERE container_name='shop-web-1'`); got != "2026-12-01T11:00:01Z" {
		t.Errorf("the stop's end was not written: %s", got)
	}
}

func TestAdoptRunEndsOnItsOutageLimit(t *testing.T) {
	g := newStarter(t)
	g.queued()
	j := g.job()
	g.run.minute = 30 * time.Millisecond // 30 "minutes" are 900 ms
	g.w.on = func(ctx context.Context, call string) error {
		if strings.HasPrefix(call, "stop") || strings.HasPrefix(call, "copy") {
			if dl, ok := ctx.Deadline(); strings.HasPrefix(call, "copy") && (!ok || time.Until(dl) > 30*g.run.minute) {
				t.Errorf("the copy has no outage limit: %v %v", dl, ok)
			}
		}
		if strings.HasPrefix(call, "copy") {
			<-ctx.Done() // the real limit ends it
			return ctx.Err()
		}
		return nil
	}
	if err := g.run.Run(context.Background(), j); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if got := g.text(`SELECT state, reason FROM adoptions`); got != "copying|the outage limit of 30 minutes was reached" {
		t.Fatalf("adoption %s", got)
	}
}

func TestAdoptRunGoesNoFurtherWhenSomethingCameBack(t *testing.T) {
	for name, c := range map[string]struct {
		at, state string
		set       func(*agentops.AdoptContainer)
	}{
		"restarted after the stops": {"stop b", "stopping", func(c *agentops.AdoptContainer) { c.Running = true }},
		"a new writer at the data": {"copy b", "copying", func(c *agentops.AdoptContainer) {
			c.Mounts = slices.Clone(c.Mounts)
			c.Mounts[0].SharedWith = []string{"intruder"}
		}},
		"a new compose container": {"copy a", "copying", func(c *agentops.AdoptContainer) {
			c.Newcomers = []agentops.AdoptOther{{ID: id("f"), Name: "shop-web-2"}}
		}},
	} {
		g := newStarter(t)
		g.queued()
		j := g.job()
		done := false
		g.w.on = func(_ context.Context, call string) error {
			if strings.HasPrefix(call, c.at) {
				done = true
			}
			if done && call == "read" {
				g.w.edit("a", c.set)
			}
			return nil
		}
		err := g.run.Run(context.Background(), j)
		if err == nil || errors.Is(err, ErrNotBuilt) || g.state() != c.state {
			t.Errorf("%s: err = %v, state %s", name, err, g.state())
		}
	}
}

func TestAdoptRunRefusesAFileThatIsNotText(t *testing.T) {
	g := newStarter(t)
	g.queued()
	g.w.files["/etc/web.conf"] = []byte{0xff, 0xfe, 'x'}
	if err := g.run.Run(context.Background(), g.job()); err == nil || !strings.Contains(err.Error(), "UTF-8 text") {
		t.Fatalf("err = %v", err)
	}
	if g.count("service_file_versions") != 0 {
		t.Fatal("kept")
	}
}

// However the job ends, the queue sends the adoption back.
func TestAnAdoptJobThatEndsGoesBack(t *testing.T) {
	g := newStarter(t)
	g.queued()
	j := g.job()
	err := g.run.Run(context.Background(), j)
	if err == nil {
		t.Fatal("it must not succeed")
	}
	if err := g.jobs.Finish(context.Background(), j.ID, jobs.StateFailed, err.Error()); err != nil {
		t.Fatal(err)
	}
	if g.state() != "returning" || g.text(`SELECT kind FROM jobs WHERE state='queued'`) != jobs.KindAdoptReturn {
		t.Fatalf("state %s", g.state())
	}
}

// Beside a bind mount a variable that can run code is a person's to set (deploy/envgate.go).
// An adoption meets that rule twice over: a folder is copied into a new volume, so no adopted
// service has a bind mount, and adopt.start needs what the rule asks for, a signed-in admin with
// a fresh code (TestAdoptStartIsDestructiveForASignedInAdminOnly).
func TestAdoptMakesNoBindMount(t *testing.T) {
	g := newStarter(t)
	g.queued()
	if n := g.count("adoption_mounts WHERE kind = 'folder'"); n == 0 {
		t.Fatal("the shop has no folder to try this with")
	}
	if n := g.count("service_volumes WHERE kind <> 'volume'"); n != 0 {
		t.Errorf("%d mounts that are not volumes", n)
	}
}

// D4-4: an adopted app, a database among them, is given no public port, forward or domain.
func TestAdoptOpensNothing(t *testing.T) {
	g := newStarter(t)
	g.queued()
	if n := g.count("adoption_containers"); n != 2 {
		t.Fatalf("%d containers", n)
	}
	for _, q := range []string{"services WHERE public_port IS NOT NULL", "port_forwards", "domains"} {
		if n := g.count(q); n != 0 {
			t.Errorf("%s: %d", q, n)
		}
	}
}
