package moving

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/movein"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type looker struct {
	rep movein.Report
	rec movein.Records
	err error
}

func (l *looker) OldRecords(context.Context) (movein.Records, error) {
	// A copy, as an answer of the agent is.
	var out movein.Records
	b, _ := json.Marshal(l.rec)
	_ = json.Unmarshal(b, &out)
	return out, l.err
}

func (l *looker) OldLook(context.Context) (movein.Report, error) { return l.rep, l.err }

// logBuffer takes the log lines of a test, from any goroutine.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// seen is what a rig leaves behind beside its answers.
type seen struct {
	reg  *actions.Registry
	dir  string
	log  logBuffer
	told int // calls of OnRead
}

func rig(t *testing.T, l *looker, asked *[]string, watch ...*seen) (*store.Store, func(actions.Actor, string) (View, error)) {
	t.Helper()
	w := &seen{}
	if len(watch) > 0 {
		w = watch[0]
	}
	w.dir = t.TempDir()
	logger := slog.New(slog.NewTextHandler(&w.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	was := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(was) })
	st, err := store.Open(context.Background(), w.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	al, err := audit.New(st, logger)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, logger)
	w.reg = reg
	box, err := secretbox.New([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	Register(reg, Deps{DB: st, Box: box, Look: l, OnRead: func() { w.told++ }, Ask: func(_ context.Context, addr, host string) movein.Answer {
		*asked = append(*asked, addr+" "+host)
		return movein.Answer{Answered: true, Status: 200}
	}})
	return st, func(a actions.Actor, name string) (View, error) {
		in := `{}`
		if name == "movein.choose" {
			in = `{"project":"shop","apps":[{"id":"a","name":"a"}]}`
		}
		res, err := reg.Invoke(context.Background(), a, name, json.RawMessage(in), actions.Options{})
		if err != nil {
			return View{}, err
		}
		return res.Out.(View), nil
	}
}

func user(id string, role actions.Role) actions.Actor {
	until := time.Now().Add(time.Hour)
	return actions.UserActor(id, role, actions.ScopeAdmin, until).WithCode(until)
}

func admin() actions.Actor { return user("1", actions.RoleAdmin) }

func TestLookIsSavedAndJudged(t *testing.T) {
	l := &looker{rep: movein.Report{Kind: "dokploy", ProxyRead: true, ProxyPort: 443,
		Apps:  []movein.App{{ID: "a", Name: "web", Image: "nginx:1", FromRegistry: movein.Yes}},
		Hosts: []movein.Host{{Name: "web.example.com", App: "a", Source: movein.SourceFiles}}}}
	var asked []string
	st, call := rig(t, l, &asked)
	if v, err := call(admin(), "movein.get"); err != nil || v.Open {
		t.Fatalf("%+v %v", v, err)
	}
	v, err := call(admin(), "movein.look")
	if err != nil {
		t.Fatal(err)
	}
	if !v.Open || len(v.Apps) != 1 || v.Apps[0].Verdict != movein.Moves || len(v.Hosts) != 1 || v.Hosts[0].SignIn != movein.SignInNone ||
		len(v.Groups) != 1 || strings.Join(asked, ",") != "127.0.0.1:443 web.example.com" {
		t.Fatalf("%+v %v", v, asked)
	}
	// A second look replaces the report of the same open move; get asks nobody.
	l.rep.ProxyPort = 0
	second, err := call(admin(), "movein.look")
	if err != nil || second.ID != v.ID || second.Hosts[0].SignIn != movein.SignInUnknown || len(asked) != 1 {
		t.Fatalf("%+v %v %v", second, err, asked)
	}
	var moves, audited int
	if err := st.R.QueryRow(`SELECT (SELECT count(*) FROM movein), (SELECT count(*) FROM audit_log WHERE action = 'movein.look')`).Scan(&moves, &audited); err != nil || moves != 1 || audited == 0 {
		t.Fatalf("%d moves, %d entries, %v", moves, audited, err)
	}
	// A look that fails keeps what was saved.
	l.err = errors.New("no Docker")
	if _, err := call(admin(), "movein.look"); err == nil {
		t.Fatal("no error")
	}
	if got, err := call(admin(), "movein.get"); err != nil || !got.Open || len(got.Apps) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestOnlyASignedInAdministrator(t *testing.T) {
	var asked []string
	_, call := rig(t, &looker{rep: movein.Report{Kind: "docker"}}, &asked)
	for _, a := range []actions.Actor{
		user("2", actions.RoleMember),
		actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin),
		actions.MCPActor("m", actions.RoleAdmin),
	} {
		for _, name := range []string{"movein.look", "movein.get", "movein.read_records", "movein.choose", "movein.forget_records"} {
			if _, err := call(a, name); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}

// The records give each app its source and the database's host rules; their secrets are
// sealed and reach no answer, no log line and nothing of the database but the sealed column.
func TestRecordsAreReadSealedAndForgotten(t *testing.T) {
	l := &looker{rep: movein.Report{Kind: "dokploy", ProxyRead: true, ProxyPort: 443,
		Apps:  []movein.App{{ID: "a", Name: "web-1a2b", Image: "web-1a2b:latest", FromRegistry: movein.No}},
		Hosts: []movein.Host{{Name: "web.example.com", App: "a", Source: movein.SourceFiles}}},
		rec: movein.Records{Migration: 1, Cleanup: movein.Yes,
			Apps:      []movein.RecordApp{{AppName: "web-1a2b", Kind: "application", Name: "web", Source: "github", BuildType: "dockerfile"}},
			Domains:   []movein.RecordDomain{{AppName: "web-1a2b", Host: "web.example.com"}, {AppName: "web-1a2b", Host: "more.example.com", ForwardAuth: true}},
			Logins:    []movein.RecordLogin{{AppName: "web-1a2b", User: "visitor", Hash: "planted-hash"}},
			Schedules: []movein.RecordSchedule{{AppName: "web-1a2b", Name: "nightly", Cron: "0 3 * * *", Command: "planted-command"}},
		}}
	var asked []string
	w := &seen{}
	st, call := rig(t, l, &asked, w)
	var answers strings.Builder
	read := func() (View, error) {
		v, err := call(admin(), "movein.read_records")
		b, _ := json.Marshal(v)
		fmt.Fprintf(&answers, "%s %v\n", b, err)
		return v, err
	}
	if _, err := read(); !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("before a look: %v", err)
	}
	if _, err := call(admin(), "movein.look"); err != nil {
		t.Fatal(err)
	}
	noCode := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	if _, err := call(noCode, "movein.read_records"); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("without a fresh code: %v", err)
	}
	if w.told != 0 {
		t.Fatalf("told of %d reads that did not happen", w.told)
	}
	v, err := read()
	if err != nil {
		t.Fatal(err)
	}
	if w.told != 1 {
		t.Errorf("told of a read %d times", w.told)
	}
	if v.Records == nil || v.Records.Cleanup != movein.Yes || v.Records.ReadAt == "" || v.Records.Apps["a"].Name != "web" || len(v.Records.Schedules) != 1 ||
		len(v.Records.Logins) != 1 || v.Records.Logins[0].User != "visitor" || len(v.Hosts) != 2 || v.Apps[0].Verdict != movein.NeedsYou {
		t.Fatalf("%+v %+v", v, v.Records)
	}
	codes := ""
	for _, r := range v.Apps[0].Reasons {
		codes += r.Code + " "
	}
	if codes != "connect_git set_login forward_auth " && codes != "connect_git forward_auth set_login " {
		t.Errorf("reasons %q", codes)
	}
	var cleanup, report string
	var sealed []byte
	column := func() {
		t.Helper()
		if err := st.R.QueryRow(`SELECT cleanup, report_json, sealed FROM movein`).Scan(&cleanup, &report, &sealed); err != nil {
			t.Fatal(err)
		}
	}
	// Nothing planted is in an answer, a log line or a byte of the database and its journal.
	clean := func(when string) {
		t.Helper()
		where := map[string]string{"an answer": answers.String(), "the log": w.log.String()}
		for _, f := range []string{"serverdock.db", "serverdock.db-wal"} {
			b, err := os.ReadFile(filepath.Join(w.dir, f))
			if err != nil {
				t.Fatal(err)
			}
			where[f] = string(b)
		}
		for name, text := range where {
			if strings.Contains(text, "planted") {
				t.Errorf("%s: a secret in %s", when, name)
			}
		}
	}
	column()
	clean("after a read")
	if cleanup != "on" || len(sealed) == 0 || !strings.Contains(report, "more.example.com") {
		t.Errorf("%s %d %s", cleanup, len(sealed), report)
	}
	// A new look keeps them.
	if v, err = call(admin(), "movein.look"); err != nil || v.Records == nil {
		t.Fatalf("%+v %v", v, err)
	}
	// A read that fails says a fixed sentence, whatever the error holds.
	for _, failure := range []error{errors.New("planted-agent-error"), &agent.OpError{Code: agent.CodeConflict, Msg: "planted-agent-answer"}} {
		l.err = failure
		if _, err := read(); !errors.Is(err, actions.ErrUnavailable) || !strings.Contains(err.Error(), movein.RecordsFailed) {
			t.Errorf("a failed read: %v", err)
		}
	}
	l.err = &agent.OpError{Code: agent.CodeConflict, Msg: movein.RecordsUnknownVersion}
	if _, err := read(); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), movein.RecordsUnknownVersion) {
		t.Errorf("an unknown version: %v", err)
	}
	l.err = nil
	clean("after a second look and failed reads")
	if w.told != 1 {
		t.Errorf("told of a failed read: %d", w.told)
	}
	// Forgetting takes the records, their secrets and the answers, which name hosts that
	// only the records told of.
	gone := func(how string) {
		t.Helper()
		column()
		got, err := call(admin(), "movein.get")
		if err != nil || got.Records != nil || sealed != nil || cleanup != "unknown" || strings.Contains(report, "nightly") || strings.Contains(report, "more.example.com") {
			t.Errorf("%s: %+v %v %d %s %s", how, got.Records, err, len(sealed), cleanup, report)
		}
	}
	if _, err := call(admin(), "movein.forget_records"); err != nil {
		t.Fatal(err)
	}
	gone("forgotten")
	if _, err := read(); err != nil {
		t.Fatal(err)
	}
	if err := Sweep(context.Background(), Deps{DB: st, Now: func() time.Time { return time.Now().Add(29 * 24 * time.Hour) }}); err != nil {
		t.Fatal(err)
	}
	if got, _ := call(admin(), "movein.get"); got.Records == nil {
		t.Error("swept after 29 days")
	}
	later := Deps{DB: st, Now: func() time.Time { return time.Now().Add(31 * 24 * time.Hour) }}
	if err := Sweep(context.Background(), later); err != nil {
		t.Fatal(err)
	}
	gone("after 31 days")
	// A report that cannot be read does not keep the secrets alive.
	if _, err := call(admin(), "movein.look"); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec(`UPDATE movein SET report_json = 'not json'`); err != nil {
		t.Fatal(err)
	}
	if err := Sweep(context.Background(), later); err != nil {
		t.Fatal(err)
	}
	column()
	if sealed != nil || report != "{}" {
		t.Errorf("an unreadable report: %d %q", len(sealed), report)
	}
	clean("at the end")
}

// A choice is one group of apps with names, and values that are sealed and never come back.
func TestAChoiceIsKeptWithItsValuesSealed(t *testing.T) {
	l := &looker{rep: movein.Report{Kind: "docker", Apps: []movein.App{
		{ID: "w", Name: "web", Image: "nginx:1", FromRegistry: movein.Yes, Uses: []string{"db"}},
		{ID: "d", Name: "db", Image: "postgres:17", FromRegistry: movein.Yes},
		{ID: "o", Name: "other", Image: "nginx:1", FromRegistry: movein.Yes},
		{ID: "p", Name: "agent", Image: "nginx:1", FromRegistry: movein.Yes, Privileged: true},
	}}}
	var asked []string
	w := &seen{}
	st, _ := rig(t, l, &asked, w)
	reg := w.reg
	choose := func(in any) (View, error) {
		raw, _ := json.Marshal(in)
		res, err := reg.Invoke(context.Background(), admin(), "movein.choose", raw, actions.Options{})
		if err != nil {
			return View{}, err
		}
		return res.Out.(View), nil
	}
	app := func(id, name string) ChosenApp { return ChosenApp{ID: id, Name: name} }
	web := ChosenApp{ID: "w", Name: "web", Values: []ChosenValue{{Name: "KEY", Value: "planted-value"}},
		TestValues: []ChosenValue{{Name: "MAIL", Value: "planted-test-value"}}, Login: &ChosenLogin{User: "visitor", Password: "planted-password"}}
	group := ChooseIn{Project: "shop", Apps: []ChosenApp{web, app("d", "db")}}
	if _, err := choose(group); !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("before a look: %v", err)
	}
	if _, err := reg.Invoke(context.Background(), admin(), "movein.look", json.RawMessage(`{}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		in   ChooseIn
		kind error
	}{
		"half a group":        {ChooseIn{Project: "shop", Apps: []ChosenApp{web}}, actions.ErrConflict},
		"an app not seen":     {ChooseIn{Project: "shop", Apps: []ChosenApp{app("zz", "x")}}, actions.ErrConflict},
		"one that cannot":     {ChooseIn{Project: "shop", Apps: []ChosenApp{app("p", "agent")}}, actions.ErrConflict},
		"nothing moves":       {ChooseIn{Project: "shop", Apps: []ChosenApp{{ID: "o", Leave: true}}}, actions.ErrInvalidInput},
		"one name twice":      {ChooseIn{Project: "shop", Apps: []ChosenApp{app("w", "a"), app("d", "a")}}, actions.ErrInvalidInput},
		"a bad project":       {ChooseIn{Project: "Shop!", Apps: group.Apps}, actions.ErrInvalidInput},
		"the sealed form":     {ChooseIn{Project: "shop", Apps: []ChosenApp{{ID: "o", Name: "o", Values: []ChosenValue{{Name: "K", Value: "enc:v1:planted"}}}}}, actions.ErrInvalidInput},
		"a bad variable name": {ChooseIn{Project: "shop", Apps: []ChosenApp{{ID: "o", Name: "o", Values: []ChosenValue{{Name: "a b", Value: "planted"}}}}}, actions.ErrInvalidInput},
		"a short password":    {ChooseIn{Project: "shop", Apps: []ChosenApp{{ID: "o", Name: "o", Login: &ChosenLogin{User: "u", Password: "x"}}}}, actions.ErrInvalidInput},
	} {
		_, err := choose(c.in)
		if !errors.Is(err, c.kind) || strings.Contains(err.Error(), "planted") {
			t.Errorf("%s: %v", name, err)
		}
	}
	v, err := choose(group)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Chosen) != 1 || v.Chosen[0].State != "chosen" || v.Chosen[0].Project != "shop" || v.Chosen[0].Apps[0].LoginUser != "visitor" ||
		!slices.Equal(v.Chosen[0].Apps[0].Values, []string{"KEY"}) || !slices.Equal(v.Chosen[0].Apps[0].TestValues, []string{"MAIL"}) {
		t.Fatalf("%+v", v.Chosen)
	}
	sealed := func() (n int, b []byte) {
		t.Helper()
		if err := st.R.QueryRow(`SELECT count(*), max(sealed_choices) FROM movein_groups`).Scan(&n, &b); err != nil {
			t.Fatal(err)
		}
		return n, b
	}
	clean := func() {
		t.Helper()
		answer, _ := json.Marshal(v)
		where := map[string]string{"the answer": string(answer), "the log": w.log.String()}
		for _, f := range []string{"serverdock.db", "serverdock.db-wal"} {
			b, err := os.ReadFile(filepath.Join(w.dir, f))
			if err != nil {
				t.Fatal(err)
			}
			where[f] = string(b)
		}
		for name, text := range where {
			if strings.Contains(text, "planted") {
				t.Errorf("a value in %s", name)
			}
		}
	}
	n, b := sealed()
	if n != 1 || len(b) == 0 {
		t.Fatalf("%d groups, %d sealed bytes", n, len(b))
	}
	clean()
	// Another group cannot take a name in the same project.
	if _, err := choose(ChooseIn{Project: "shop", Environment: "staging", Apps: []ChosenApp{app("o", "web")}}); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("a taken name: %v", err)
	}
	// A second choice of the same apps replaces the first, values and all.
	group.Apps[0] = app("w", "site")
	if v, err = choose(group); err != nil || len(v.Chosen) != 1 || v.Chosen[0].Apps[0].Name != "site" || len(v.Chosen[0].Apps[0].Values) != 0 {
		t.Fatalf("%+v %v", v.Chosen, err)
	}
	if n, b = sealed(); n != 1 || b != nil {
		t.Errorf("%d groups, %d sealed bytes", n, len(b))
	}
	// A group that was started is not replaced.
	if _, err := st.W.Exec(`UPDATE movein_groups SET state = 'creating'`); err != nil {
		t.Fatal(err)
	}
	if _, err := choose(group); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("a started group: %v", err)
	}
	// The values go when the move is over.
	if _, err := st.W.Exec(`UPDATE movein_groups SET sealed_choices = x'01'; UPDATE movein SET state = 'cancelled'`); err != nil {
		t.Fatal(err)
	}
	if err := Sweep(context.Background(), Deps{DB: st}); err != nil {
		t.Fatal(err)
	}
	if _, b = sealed(); b != nil {
		t.Error("the values of a cancelled move are kept")
	}
}
