package explorer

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
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

type fake struct {
	accounts []agentops.ExplorerAccountArgs
	reads    []agentops.ExplorerReadArgs
	read     func(agentops.ExplorerReadArgs) (agentops.ExplorerReadResult, error)
	fail     error
	kept     bool
	holds    string
	during   func() // runs while the account is made or removed
}

func (f *fake) ExplorerAccount(ctx context.Context, a agentops.ExplorerAccountArgs) (agentops.ExplorerAccountResult, error) {
	if f.during != nil {
		f.during()
	}
	if ctx.Err() != nil {
		return agentops.ExplorerAccountResult{}, ctx.Err()
	}
	if err := a.Check(); err != nil {
		return agentops.ExplorerAccountResult{}, err
	}
	f.accounts = append(f.accounts, a)
	return agentops.ExplorerAccountResult{Kept: f.kept, Holds: f.holds}, f.fail
}

func (f *fake) ExplorerRead(_ context.Context, a agentops.ExplorerReadArgs) (agentops.ExplorerReadResult, error) {
	f.reads = append(f.reads, a)
	if f.read != nil {
		return f.read(a)
	}
	return agentops.ExplorerReadResult{}, nil
}

type rig struct {
	t     *testing.T
	e     *Explorer
	st    *store.Store
	agent *fake
	locks int
}

// newRig has shop/pg (1, PostgreSQL) and shop/cache (2, Redis), and shop/web (3), an app.
func newRig(t *testing.T) *rig {
	t.Helper()
	box, err := secretbox.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, st: storetest.Open(t), agent: &fake{}}
	r.sql(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	for id, name := range []string{"pg", "cache", "web"} {
		r.sql(`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, 1, ?, 'i', 80, 'tcp', 1, 1, 'blue-green', 1, 1, 'x', 'x')`, id+1, name)
	}
	r.sql(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (1, 'postgres', 'app', 'app', 'x'), (2, 'redis', '', '', 'x')`)
	doc, _ := json.Marshal(map[string]any{"v": 1, "vars": []any{map[string]any{"name": "REDIS_PASSWORD", "value": "sentinel-admin-pw", "secret": true}}})
	sealed, err := box.Seal("service_env_versions/2/v1", doc)
	if err != nil {
		t.Fatal(err)
	}
	r.sql(`INSERT INTO service_env_versions(id, service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (9, 2, 1, ?, '["REDIS_PASSWORD"]', 'user', '1', 'x')`, sealed)
	r.sql(`UPDATE services SET env_version_id = 9 WHERE id = 2`)
	r.e = New(Config{DB: r.st, Box: box, Agent: r.agent, Log: slog.New(slog.DiscardHandler),
		Target: func(_ context.Context, ref string) (int64, string, error) {
			id := map[string]int64{"shop/pg": 1, "shop/cache": 2, "shop/web": 3}[ref]
			return id, fmt.Sprintf("%064d", id), nil
		},
		Lock: func(context.Context, int64) (func(), error) {
			r.locks++
			return func() { r.locks-- }, nil
		}})
	return r
}

func (r *rig) sql(q string, args ...any) {
	r.t.Helper()
	if _, err := r.st.W.Exec(q, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) rows() (n int) {
	if err := r.st.R.QueryRow(`SELECT count(*) FROM database_readers`).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

var ctx = context.Background()

func (r *rig) on(ref string) {
	r.t.Helper()
	if err := r.e.enable(ctx, actions.Actor{}, ref); err != nil {
		r.t.Fatal(err)
	}
}

func TestEnableSealsAPasswordAndDisableRemovesTheAccount(t *testing.T) {
	r := newRig(t)
	r.on("shop/pg")
	a := r.agent.accounts[0]
	if !a.Enable || a.Container != fmt.Sprintf("%064d", 1) || a.Admin != "app" || a.Database != "app" || len(a.Password.Get()) != 64 || r.locks != 0 || r.rows() != 1 {
		t.Fatalf("%+v", a)
	}
	var sealed []byte
	if err := r.st.R.QueryRow(`SELECT password_enc FROM database_readers`).Scan(&sealed); err != nil || bytes.Contains(sealed, []byte(a.Password.Get())) {
		t.Fatalf("the password is stored as it is: %v", err)
	}
	// Turned on again: a new password.
	r.on("shop/pg")
	if r.agent.accounts[1].Password.Get() == a.Password.Get() || r.rows() != 1 {
		t.Error("the old password was kept")
	}
	// A database that does not answer keeps account and record.
	r.agent.fail = &agent.OpError{Code: agent.CodeDocker, Msg: "no"}
	if _, _, err := r.e.disable(ctx, "shop/pg"); err == nil || r.rows() != 1 {
		t.Fatalf("%v, %d rows", err, r.rows())
	}
	r.agent.fail = nil
	if _, _, err := r.e.disable(ctx, "shop/pg"); err != nil || r.rows() != 0 {
		t.Fatalf("%v, %d rows", err, r.rows())
	}
	// Without a record (after a restored backup) the account is still removed.
	r.agent.accounts = nil
	if _, _, err := r.e.disable(ctx, "shop/pg"); err != nil || len(r.agent.accounts) != 1 || r.agent.accounts[0].Enable {
		t.Fatalf("%v %+v", err, r.agent.accounts)
	}
}

func TestEnableThatFailsRecordsNothing(t *testing.T) {
	r := newRig(t)
	r.agent.fail = &agent.OpError{Code: agent.CodeConflict, Msg: "the database has a superuser named serverdock_reader"}
	err := r.e.enable(ctx, actions.Actor{}, "shop/pg")
	if !errors.Is(err, actions.ErrConflict) || r.rows() != 0 {
		t.Fatalf("%v, %d rows", err, r.rows())
	}
	for ref, want := range map[string]error{"shop/web": actions.ErrNotFound, "shop/none": actions.ErrNotFound, "shop": actions.ErrInvalidInput} {
		if err := r.e.enable(ctx, actions.Actor{}, ref); !errors.Is(err, want) {
			t.Errorf("%s: %v", ref, err)
		}
	}
	r.sql(`INSERT INTO servers(name, state, created_at, updated_at) VALUES ('far', 'pending', 'x', 'x')`)
	r.sql(`INSERT INTO projects(id, name, created_at, server_name) VALUES (2, 'away', 'x', 'far')`)
	r.sql(`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (4, 2, 'pg', 'i', 80, 'tcp', 1, 1, 'blue-green', 1, 1, 'x', 'x')`)
	r.sql(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (4, 'postgres', 'app', 'app', 'x')`)
	if err := r.e.enable(ctx, actions.Actor{}, "away/pg"); err == nil || !strings.Contains(err.Error(), "this server only") {
		t.Errorf("another server: %v", err)
	}
}

func TestReadWhenOffBusyAndAfterARestartOfRedis(t *testing.T) {
	r := newRig(t)
	_, d, off, err := r.e.read(ctx, "shop/pg", agentops.ExplorerReadArgs{What: agentops.ExplorerTables})
	if err != nil || !off || d.engine != "postgres" || len(r.agent.reads) != 0 {
		t.Fatalf("%v %v", off, err)
	}
	r.on("shop/pg")
	r.on("shop/cache")
	// One at a time for a database, two in all.
	release, err := r.e.take(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := r.e.read(ctx, "shop/pg", agentops.ExplorerReadArgs{What: agentops.ExplorerTables}); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("a second read of one database: %v", err)
	}
	other, err := r.e.take(7)
	if err != nil {
		t.Fatal(err)
	}
	keys := agentops.ExplorerReadArgs{What: agentops.ExplorerKeys, Cursor: "0"}
	if _, _, _, err := r.e.read(ctx, "shop/cache", keys); err == nil {
		t.Error("a third read")
	}
	release()
	other()
	// Redis forgets the account at a restart: the same password is set again, once.
	r.agent.accounts = nil
	r.agent.read = func(agentops.ExplorerReadArgs) (agentops.ExplorerReadResult, error) {
		return agentops.ExplorerReadResult{NoAccount: true}, nil
	}
	res, _, _, err := r.e.read(ctx, "shop/cache", keys)
	if err != nil || !res.NoAccount || len(r.agent.accounts) != 1 || len(r.agent.reads) != 2 {
		t.Fatalf("%v: %d accounts, %d reads", err, len(r.agent.accounts), len(r.agent.reads))
	}
	if a := r.agent.accounts[0]; a.Password.Get() != r.agent.reads[0].Password.Get() || a.AdminPassword.Get() != "sentinel-admin-pw" {
		t.Error("not the same account")
	}
	// Not for another engine.
	r.agent.accounts = nil
	if _, _, _, err := r.e.read(ctx, "shop/pg", agentops.ExplorerReadArgs{What: agentops.ExplorerTables}); err != nil || len(r.agent.accounts) != 0 {
		t.Errorf("%v %d", err, len(r.agent.accounts))
	}
	// An error of the agent that is not one of ServerDock's sentences is not passed on.
	r.agent.read = func(agentops.ExplorerReadArgs) (agentops.ExplorerReadResult, error) {
		return agentops.ExplorerReadResult{}, errors.New("row: sentinel-row-value")
	}
	if _, _, _, err := r.e.read(ctx, "shop/pg", agentops.ExplorerReadArgs{What: agentops.ExplorerRows, Schema: "public", Table: "t"}); err == nil || strings.Contains(err.Error(), "sentinel") {
		t.Errorf("%v", err)
	}
	if _, _, _, err := r.e.read(ctx, "shop/pg", keys); err == nil {
		t.Error("keys of a PostgreSQL database")
	}
}

// Who may: an admin with a signed-in session, and nobody through a token or MCP.
func TestExplorerActionsAreForASignedInAdminOnly(t *testing.T) {
	r := newRig(t)
	sink, err := audit.New(r.st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(sink, slog.New(slog.DiscardHandler))
	RegisterActions(reg, r.e)
	n := 0
	for _, a := range reg.List() {
		if !strings.HasPrefix(a.Name, "explorer.") {
			continue
		}
		n++
		if !a.SessionOnly || a.Scope != actions.ScopeAdmin {
			t.Errorf("%+v", a)
		}
		if _, err := reg.Invoke(ctx, actions.Actor{}, a.Name, []byte(`{"service":"shop/pg"}`), actions.Options{}); err == nil {
			t.Errorf("%s ran without anybody", a.Name)
		}
	}
	if n != 6 {
		t.Errorf("%d actions", n)
	}
}

// An account that could only be shut is said on the explorer's state, from what is stored,
// until it is made anew or removed.
func TestAnAccountThatWasOnlyShutIsSaid(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	state := func(want bool) {
		t.Helper()
		if _, d, _, err := r.e.read(ctx, "shop/pg", agentops.ExplorerReadArgs{What: agentops.ExplorerTables}); err != nil || d.kept != want {
			t.Errorf("kept %v, want %v: %v", d.kept, want, err)
		}
	}
	state(false)
	// As an upgrade or a restore leaves it (backup.BeforeStart).
	r.sql(`UPDATE databases SET reader_kept = 1 WHERE service_id = 1`)
	state(true)
	if err := r.e.enable(ctx, actions.Actor{}, "shop/pg"); err != nil {
		t.Fatal(err)
	}
	state(false)
	r.agent.kept = true
	if kept, _, err := r.e.disable(ctx, "shop/pg"); err != nil || !kept {
		t.Fatal(kept, err)
	}
	state(true)
	r.agent.kept = false
	if kept, _, err := r.e.disable(ctx, "shop/pg"); err != nil || kept {
		t.Fatal(kept, err)
	}
	state(false)
}

// A browser that goes away while the account is made changes nothing. The record is written
// before the account: only a refusal of the database takes a new one away again.
func TestTurningOnIsRecordedFirst(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	r.agent.during = func() {
		if r.rows() != 1 {
			t.Error("the account is made before its record")
		}
		cancel()
	}
	if err := r.e.enable(ctx, actions.Actor{}, "shop/pg"); err != nil {
		t.Fatal(err)
	}
	if r.rows() != 1 {
		t.Fatal("not recorded")
	}
	r.agent.during, r.agent.fail = nil, &agent.OpError{Code: agent.CodeTimeout, Msg: "stopped"}
	if err := r.e.enable(context.Background(), actions.Actor{}, "shop/pg"); err == nil || r.rows() != 1 {
		t.Errorf("an account that may be there lost its record: %v, %d rows", err, r.rows())
	}
	r.agent.fail = &agent.OpError{Code: agent.CodeConflict, Msg: "no"}
	// There was a record before: a refusal does not take it (TestEnableThatFailsRecordsNothing
	// is the case without one).
	if err := r.e.enable(context.Background(), actions.Actor{}, "shop/pg"); err == nil || r.rows() != 1 {
		t.Errorf("after a refusal: %v, %d rows", err, r.rows())
	}
}

func TestMySQLsOwnDatabaseIsNotOpened(t *testing.T) {
	r := newRig(t)
	r.sql(`UPDATE databases SET engine = 'mysql', db_name = 'mysql' WHERE service_id = 1`)
	ctx := context.Background()
	if err := r.e.enable(ctx, actions.Actor{}, "shop/pg"); err == nil {
		t.Error("turned on")
	}
	if _, _, _, err := r.e.read(ctx, "shop/pg", agentops.ExplorerReadArgs{What: agentops.ExplorerTables}); err == nil {
		t.Error("read")
	}
	if len(r.agent.accounts)+len(r.agent.reads) != 0 {
		t.Error("the database was asked")
	}
}

// Every action as a signed-in admin calls it, with what of the database's answer reaches
// the page.
func TestEveryActionAsASignedInAdmin(t *testing.T) {
	r := newRig(t)
	sink, err := audit.New(r.st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(sink, slog.New(slog.DiscardHandler))
	RegisterActions(reg, r.e)
	r.sql(`INSERT INTO users(id, username, created_at) VALUES (1, 'admin', 1)`)
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Minute))
	call := func(name, in string) (any, error) {
		res, err := reg.Invoke(ctx, admin, name, []byte(in), actions.Options{})
		return res.Out, err
	}
	must := func(name, in string) any {
		t.Helper()
		out, err := call(name, in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return out
	}
	const rows = `{"service":"shop/pg","schema":"public","table":"t"}`
	if _, err := call("explorer.rows", rows); err == nil || !strings.Contains(err.Error(), "turn it on first") {
		t.Errorf("rows while it is off: %v", err)
	}
	if _, err := call("explorer.keys", `{"service":"shop/cache"}`); err == nil || !strings.Contains(err.Error(), "turn it on first") {
		t.Errorf("keys while it is off: %v", err)
	}
	if out := must("explorer.tables", `{"service":"shop/pg"}`).(TablesOut); out.Enabled || out.Engine != "postgres" || out.Tables == nil {
		t.Errorf("off: %+v", out)
	}
	for _, ref := range []string{"shop/pg", "shop/cache"} {
		if out := must("explorer.enable", `{"service":"`+ref+`"}`).(EnabledOut); !out.Enabled {
			t.Errorf("%+v", out)
		}
	}
	r.agent.read = func(a agentops.ExplorerReadArgs) (agentops.ExplorerReadResult, error) {
		switch a.What {
		case agentops.ExplorerTables:
			return agentops.ExplorerReadResult{Tables: []agentops.ExplorerTable{{Schema: "public", Name: "t"}}, TablesCut: true}, nil
		case agentops.ExplorerRows:
			return agentops.ExplorerReadResult{NoPrimaryKey: true, RowSecurity: true, More: true, CutShort: true, ColumnsLeft: 3, Estimate: 9}, nil
		case agentops.ExplorerKeys:
			return agentops.ExplorerReadResult{Cursor: "0", CutShort: true}, nil
		}
		return agentops.ExplorerReadResult{Value: &agentops.ExplorerValue{Type: "string"}}, nil
	}
	if out := must("explorer.tables", `{"service":"shop/pg"}`).(TablesOut); !out.Enabled || len(out.Tables) != 1 || !out.Cut {
		t.Errorf("on: %+v", out)
	}
	// Twice: a read releases the database.
	for range 2 {
		out := must("explorer.rows", rows).(RowsOut)
		if !out.NoPrimaryKey || !out.RowSecurity || !out.More || !out.CutShort || out.ColumnsLeft != 3 || out.Estimate != 9 {
			t.Errorf("rows: %+v", out)
		}
	}
	// 10,000 rows can be looked through.
	must("explorer.rows", `{"service":"shop/pg","schema":"public","table":"t","offset":9950}`)
	if _, err := call("explorer.rows", `{"service":"shop/pg","schema":"public","table":"t","offset":9951}`); !errors.Is(err, actions.ErrInvalidInput) {
		t.Errorf("beyond 10,000 rows: %v", err)
	}
	if out := must("explorer.keys", `{"service":"shop/cache"}`).(KeysOut); out.Cursor != "" || !out.CutShort || out.Note != "database 0 only" {
		t.Errorf("keys: %+v", out)
	}
	if out := must("explorer.key", `{"service":"shop/cache","key":"aw=="}`).(KeyOut); out.Value == nil {
		t.Errorf("key: %+v", out)
	}
	// The container asked about is the asked service's own.
	target := r.e.c.Target
	r.e.c.Target = func(context.Context, string) (int64, string, error) { return 2, strings.Repeat("2", 64), nil }
	before := len(r.agent.reads)
	if _, err := call("explorer.rows", rows); err == nil || !strings.Contains(err.Error(), "service changed") || len(r.agent.reads) != before {
		t.Errorf("another service's container: %v", err)
	}
	r.e.c.Target = target
	// Turned off while Redis had forgotten the account: nothing is made again.
	r.agent.accounts = nil
	r.agent.read = func(agentops.ExplorerReadArgs) (agentops.ExplorerReadResult, error) {
		r.sql(`DELETE FROM database_readers WHERE service_id = 2`)
		return agentops.ExplorerReadResult{NoAccount: true}, nil
	}
	if _, err := call("explorer.keys", `{"service":"shop/cache"}`); err == nil || !strings.Contains(err.Error(), "changed meanwhile") || len(r.agent.accounts) != 0 {
		t.Errorf("made again after it was turned off: %v", err)
	}
	if out := must("explorer.disable", `{"service":"shop/pg"}`).(EnabledOut); out.Enabled || out.Note != "" || r.rows() != 0 {
		t.Errorf("%+v", out)
	}
}

// A refusal while the explorer was on keeps the record of the account that may still be
// there, with its password; an old account that was only shut is remembered until turning
// on has worked.
func TestARefusalKeepsWhatWasThere(t *testing.T) {
	r := newRig(t)
	r.on("shop/pg")
	first := r.agent.accounts[0].Password.Get()
	r.sql(`UPDATE databases SET reader_kept = 1 WHERE service_id = 1`)
	r.agent.fail = &agent.OpError{Code: agent.CodeConflict, Msg: "no"}
	if err := r.e.enable(ctx, actions.Actor{}, "shop/pg"); err == nil {
		t.Fatal("not refused")
	}
	if password, on, err := r.e.password(ctx, 1); err != nil || !on || password != first {
		t.Errorf("the record of before: on %v, the same %v, %v", on, password == first, err)
	}
	if _, d, _, err := r.e.read(ctx, "shop/pg", agentops.ExplorerReadArgs{What: agentops.ExplorerTables}); err != nil || !d.kept {
		t.Errorf("the old account is forgotten: %v", err)
	}
}

// A variable that is missing is said before anything is written: the record of an account
// that is there stays as it was.
func TestAMissingVariableChangesNothing(t *testing.T) {
	r := newRig(t)
	r.on("shop/cache")
	r.sql(`UPDATE database_readers SET created_at = 7`)
	r.sql(`UPDATE services SET env_version_id = NULL WHERE id = 2`)
	r.agent.accounts = nil
	if err := r.e.enable(ctx, actions.Actor{}, "shop/cache"); err == nil || len(r.agent.accounts) != 0 {
		t.Fatalf("%v, %d calls", err, len(r.agent.accounts))
	}
	var created int64
	if err := r.st.R.QueryRow(`SELECT created_at FROM database_readers WHERE service_id = 2`).Scan(&created); err != nil || created != 7 {
		t.Errorf("the record changed: %d %v", created, err)
	}
}

// What the person who turns it off is told about an account that stays.
func TestTurningOffSaysWhyTheAccountStays(t *testing.T) {
	r := newRig(t)
	sink, err := audit.New(r.st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(sink, slog.New(slog.DiscardHandler))
	RegisterActions(reg, r.e)
	r.sql(`INSERT INTO users(id, username, created_at) VALUES (1, 'admin', 1)`)
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Minute))
	r.agent.kept = true
	for holds, want := range map[string]string{
		"tables or views in app: 2": "it owns something (tables or views in app: 2), which stays its own",
		"":                          "it has rights in a database that takes no connections",
	} {
		r.agent.holds = holds
		res, err := reg.Invoke(ctx, admin, "explorer.disable", []byte(`{"service":"shop/pg"}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if note := res.Out.(EnabledOut).Note; !strings.Contains(note, "was not removed") || !strings.Contains(note, want) {
			t.Errorf("%q: %q", holds, note)
		}
	}
}
