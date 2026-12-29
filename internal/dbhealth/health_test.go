package dbhealth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

var ctx = context.Background()

type fake struct {
	health []agentops.DBHealthArgs
	slow   []agentops.DBSlowArgs
	read   agentops.DBHealthResult
	fail   error
	// libs is what the database loads; running makes it follow the list ServerDock stored.
	libs      string
	has       bool
	followsDB func() string
	// setupFails fails that many setups.
	setupFails int
	blocked    bool
	// during runs once, at the first setup.
	during func()
}

var fakeTimeout = agent.OpError{Code: agent.CodeTimeout, Msg: "The database did not answer within 10 seconds."}

func (f *fake) DBHealth(_ context.Context, a agentops.DBHealthArgs) (agentops.DBHealthResult, error) {
	f.health = append(f.health, a)
	return f.read, f.fail
}

func (f *fake) DBSlowQueries(_ context.Context, a agentops.DBSlowArgs) (agentops.DBSlowResult, error) {
	if err := a.Check(); err != nil {
		return agentops.DBSlowResult{}, err
	}
	f.slow = append(f.slow, a)
	if a.What == agentops.SlowSetup && f.during != nil {
		during := f.during
		f.during = nil
		during()
	}
	if a.What == agentops.SlowSetup && f.setupFails > 0 {
		f.setupFails--
		return agentops.DBSlowResult{}, &agent.OpError{Code: agent.CodeConflict, Msg: "It could not be read: the database did not answer."}
	}
	libs := f.libs
	if f.followsDB != nil {
		if s := f.followsDB(); s != "" {
			libs = s
		}
	}
	return agentops.DBSlowResult{Libraries: libs, Has: f.has, Blocked: f.blocked}, f.fail
}

type rig struct {
	t     *testing.T
	h     *Health
	st    *store.Store
	agent *fake
	reg   *actions.Registry
	// statuses is how each next redeploy ends ("failed:yes": the old container runs); redeploys
	// holds the list each carried. unqueueable fails the queueing from that redeploy on.
	statuses    []string
	redeploys   []string
	cancels     int
	unqueueable int
	queueError  error
}

type redeployIn struct {
	Service string `json:"service"`
	Deploy  int    `json:"deploy"`
}

func (redeployIn) Validate() error { return nil }

type cancelIn struct {
	Service string `json:"service"`
	Number  int    `json:"number"`
}

func (cancelIn) Validate() error { return nil }

type cancelOut struct {
	Status string `json:"status"`
}

type redeployOut struct {
	Deploy int `json:"deploy"`
}

// newRig has shop/pg (1, PostgreSQL, live at deploy 1) and shop/ch (2, ClickHouse).
func newRig(t *testing.T) *rig {
	t.Helper()
	box, err := secretbox.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, st: storetest.Open(t), agent: &fake{has: true}}
	r.sql(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	for id, name := range []string{"pg", "ch"} {
		r.sql(`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, 1, ?, 'i', 80, 'tcp', 1, 1, 'stop-first', 1, 1, 'x', 'x')`, id+1, name)
	}
	r.sql(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (1, 'postgres', 'app', 'app', 'x'), (2, 'clickhouse', 'app', 'app', 'x')`)
	r.deploy(1, "succeeded")
	r.live(1)
	sink, err := audit.New(r.st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	r.reg = actions.New(sink, slog.New(slog.DiscardHandler))
	actions.Register(r.reg, actions.Def[redeployIn, redeployOut]{
		Name: "services.redeploy", Summary: "x", Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in redeployIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in redeployIn) (redeployOut, error) {
			if r.unqueueable > 0 && len(r.redeploys)+1 >= r.unqueueable {
				if r.queueError != nil {
					return redeployOut{}, r.queueError
				}
				return redeployOut{}, actions.Conflict("deploys are held")
			}
			status := "succeeded"
			if len(r.statuses) > 0 {
				status, r.statuses = r.statuses[0], r.statuses[1:]
			}
			list := deploy.PreloadFor(ctx, 1, r.stored())
			r.redeploys = append(r.redeploys, list)
			n := len(r.redeploys) + 1
			status, safe, _ := strings.Cut(status, ":")
			r.deployOf(n, status, list)
			r.sql(`UPDATE deploys SET app_safe = NULLIF(?, '') WHERE service_id = 1 AND number = ?`, safe, n)
			if status == "succeeded" {
				r.live(n)
			}
			return redeployOut{Deploy: n}, nil
		},
	})
	actions.Register(r.reg, actions.Def[cancelIn, cancelOut]{
		Name: "deploys.cancel", Summary: "x", Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in cancelIn) string { return in.Service },
		Execute: func(_ context.Context, _ actions.Call, in cancelIn) (cancelOut, error) {
			r.cancels++
			r.sql(`UPDATE deploys SET status = 'cancelled' WHERE service_id = 1 AND number = ?`, in.Number)
			return cancelOut{Status: "cancelled"}, nil
		},
	})
	r.h = New(Config{DB: r.st, Box: box, Agent: r.agent, Registry: r.reg, Log: slog.New(slog.DiscardHandler),
		Target: func(_ context.Context, ref string) (int64, string, error) {
			return 1, fmt.Sprintf("%064d", 1), nil
		},
		DiskFree: func() (uint64, error) { return 1 << 20, nil }})
	r.h.poll, r.h.answerWait = time.Millisecond, 20*time.Millisecond
	return r
}

func (r *rig) sql(q string, args ...any) {
	r.t.Helper()
	if _, err := r.st.W.Exec(q, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) deploy(number int, status string) { r.deployOf(number, status, "") }

// deployOf adds a deploy whose start loads list, as ServerDock writes it.
func (r *rig) deployOf(number int, status, list string) {
	snap := deploy.Snapshot{V: deploy.SnapshotVersion, ImageRef: "postgres:17", Health: deploy.SnapHealth{Kind: "running", TimeoutS: 60, Passes: 1}, Strategy: "stop_first", DrainS: 10, StopGraceS: 10}
	if list != "" {
		snap.Command = []string{"postgres", "-c", "shared_preload_libraries=" + list, "-c", "pg_stat_statements.track_utility=off"}
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := deploy.ParseSnapshot(string(raw)); err != nil {
		r.t.Fatal(err)
	}
	r.sql(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (1, ?, 'redeploy', ?, ?, 'user', '1', 'x')`, number, string(raw), status)
}

func (r *rig) live(number int) {
	r.sql(`UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE service_id = 1 AND number = ?) WHERE id = 1`, number)
}

func (r *rig) stored() (s string) {
	if err := r.st.R.QueryRow(`SELECT slow_queries FROM databases WHERE service_id = 1`).Scan(&s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *rig) set(on bool) (SlowSetOut, error) {
	return r.h.slowSet(ctx, actions.Call{Actor: actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)).WithCode(time.Now().Add(time.Minute))}, "shop/pg", on)
}

// loaded is what the live version was started with.
func (r *rig) loaded() string {
	list, err := deploy.LivePreload(ctx, r.st.R, 1)
	if err != nil {
		r.t.Fatal(err)
	}
	return list
}

func wantErr(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Errorf("error %v, want %q", err, text)
	}
}

func TestSlowQueriesAreAppendedToWhatIsLoadedAndTakenOffAgain(t *testing.T) {
	r := newRig(t)
	r.agent.libs = ` timescaledb, "auto_explain" `
	r.agent.followsDB = r.loaded
	out, err := r.set(true)
	if err != nil || !out.On {
		t.Fatal(out, err)
	}
	const list = "timescaledb,auto_explain,pg_stat_statements"
	if r.stored() != list || len(r.redeploys) != 1 || r.redeploys[0] != list {
		t.Fatalf("stored %q, redeploys %q", r.stored(), r.redeploys)
	}
	if _, err := r.set(false); err != nil || r.stored() != "" || len(r.redeploys) != 2 {
		t.Fatalf("off: %v, stored %q", err, r.stored())
	}
	_, err = r.set(false)
	wantErr(t, err, "did not turn this on")
}

func TestADeployThatFailsTakesTheSettingBack(t *testing.T) {
	r := newRig(t)
	r.statuses = []string{"failed:yes"}
	_, err := r.set(true)
	wantErr(t, err, "started as before")
	// The deploy engine started the previous container itself: no second deploy.
	if r.stored() != "" || len(r.redeploys) != 1 {
		t.Fatalf("stored %q, redeploys %q", r.stored(), r.redeploys)
	}
}

func TestADatabaseThatDoesNotAnswerIsDeployedAsBefore(t *testing.T) {
	r := newRig(t)
	r.agent.setupFails = 1 << 30
	_, err := r.set(true)
	wantErr(t, err, "taken back")
	if r.stored() != "" || len(r.redeploys) != 2 || r.redeploys[1] != "" {
		t.Fatalf("stored %q, redeploys %q", r.stored(), r.redeploys)
	}
}

func TestADatabaseThatRunsWithoutAnOldLibraryIsDeployedAsBefore(t *testing.T) {
	r := newRig(t)
	r.agent.libs = "timescaledb"
	// The new start loads the module only.
	r.agent.followsDB = func() string {
		if r.loaded() != "" {
			return "pg_stat_statements"
		}
		return ""
	}
	_, err := r.set(true)
	wantErr(t, err, "taken back")
	if r.stored() != "" || len(r.redeploys) != 2 {
		t.Fatalf("stored %q, redeploys %q", r.stored(), r.redeploys)
	}
}

func TestNoRestartWhenTheModuleIsLoadedAndRefusals(t *testing.T) {
	r := newRig(t)
	r.agent.libs = "pg_stat_statements"
	if _, err := r.set(true); err != nil || len(r.redeploys) != 0 || r.stored() != "" {
		t.Fatal(err, r.redeploys)
	}
	r.agent.libs = "a b;rm"
	_, err := r.set(true)
	wantErr(t, err, "does not put on a command line")
	r.agent.libs = ""
	r.sql(`UPDATE services SET command_json = '["postgres","-c","shared_preload_libraries=x"]' WHERE id = 1`)
	_, err = r.set(true)
	wantErr(t, err, "the start command")
	r.sql(`UPDATE services SET command_json = NULL WHERE id = 1`)
	r.agent.has = false
	_, err = r.set(true)
	wantErr(t, err, "no pg_stat_statements")
	r.agent.has = true
	r.deploy(50, "queued")
	_, err = r.set(true)
	wantErr(t, err, "under way")
	if len(r.redeploys) != 0 || r.stored() != "" {
		t.Error("something was changed", r.redeploys, r.stored())
	}
}

func TestReadingGivesFindingsAndHonestStates(t *testing.T) {
	r := newRig(t)
	ch, err := r.h.read(ctx, "shop/ch", false)
	if err != nil || ch.Unavailable != noClickHouse || ch.Reading != nil || len(r.agent.health) != 0 {
		t.Fatalf("ClickHouse: %+v %v", ch, err)
	}
	size := int64(1 << 30)
	r.agent.read = agentops.DBHealthResult{SizeBytes: &size, SlowState: agentops.SlowOff}
	out, err := r.h.read(ctx, "shop/pg", true)
	if err != nil || !r.agent.health[0].Texts || !out.Slow.CanTurnOn || out.ReadAt == "" || len(out.Findings) != 1 || !strings.Contains(out.Findings[0].Text, "disk") {
		t.Fatalf("%+v %v", out, err)
	}
	// A module that the database loads by itself cannot be turned off here.
	r.agent.read = agentops.DBHealthResult{SlowState: agentops.SlowOn}
	if out, _ = r.h.read(ctx, "shop/pg", false); out.Slow.CanTurnOn || out.Slow.CanTurnOff || !out.Slow.CanZero {
		t.Errorf("%+v", out.Slow)
	}
	r.agent.fail = &agent.OpError{Code: agent.CodeTimeout, Msg: "The database is too busy to answer. That is a finding by itself."}
	_, err = r.h.read(ctx, "shop/pg", false)
	wantErr(t, err, "too busy")
	// Other errors are one fixed sentence: never the database's words.
	r.agent.fail = errors.New("sentinel-from-the-database")
	_, err = r.h.read(ctx, "shop/pg", false)
	wantErr(t, err, "could not be asked")
	if strings.Contains(err.Error(), "sentinel") {
		t.Error(err)
	}
}

func TestReadingsAreOneAtATimeAndTwoInAll(t *testing.T) {
	r := newRig(t)
	one, err := r.h.take(1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.h.take(1)
	wantErr(t, err, "busy")
	if _, err := r.h.take(2); err != nil {
		t.Fatal(err)
	}
	_, err = r.h.take(3)
	wantErr(t, err, "busy")
	one()
	if _, err := r.h.take(3); err != nil {
		t.Fatal(err)
	}
}

// Query texts are only in the action that is for them, which is audited before it runs; the
// audit rows hold no text.
func TestTextsActionIsAuditedFirstAndRecordsNoText(t *testing.T) {
	r := newRig(t)
	RegisterActions(r.reg, r.h)
	text := "SELECT sentinel_text"
	r.agent.read = agentops.DBHealthResult{Slow: []agentops.DBSlow{{ID: "1", Text: &text}}}
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)).WithCode(time.Now().Add(time.Minute))
	raw := json.RawMessage(`{"service":"shop/pg"}`)
	if _, err := r.reg.Invoke(ctx, admin, "databases.health", raw, actions.Options{}); err != nil || r.agent.health[0].Texts {
		t.Fatal(err)
	}
	if _, err := r.reg.Invoke(ctx, admin, "databases.health_texts", raw, actions.Options{}); err != nil || !r.agent.health[1].Texts {
		t.Fatal(err)
	}
	var n, leaked int
	if err := r.st.R.QueryRow(`SELECT count(*), count(*) FILTER (WHERE COALESCE(args_json, '') || COALESCE(error, '') || target LIKE '%sentinel%') FROM audit_log WHERE action = 'databases.health_texts'`).Scan(&n, &leaked); err != nil || n != 2 || leaked != 0 {
		t.Fatal(n, leaked, err)
	}
	for _, a := range []actions.Actor{actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), actions.MCPActor("t", actions.RoleAdmin)} {
		for _, name := range []string{"databases.health", "databases.health_texts", "databases.health_reset", "databases.slow_queries_set"} {
			if _, err := r.reg.Invoke(ctx, a, name, raw, actions.Options{}); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s ran for %v: %v", name, a.Kind(), err)
			}
		}
	}
	// Turning on asks for a fresh code.
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	if _, err := r.reg.Invoke(ctx, stale, "databases.slow_queries_set", json.RawMessage(`{"service":"shop/pg","on":true}`), actions.Options{}); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("without a fresh code: %v", err)
	}
}
