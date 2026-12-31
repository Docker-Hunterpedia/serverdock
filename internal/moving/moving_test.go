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
	box, err := secretbox.New([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	Register(reg, Deps{DB: st, Box: box, Look: l, OnRead: func() { w.told++ }, Ask: func(_ context.Context, addr, host string) movein.Answer {
		*asked = append(*asked, addr+" "+host)
		return movein.Answer{Answered: true, Status: 200}
	}})
	return st, func(a actions.Actor, name string) (View, error) {
		res, err := reg.Invoke(context.Background(), a, name, json.RawMessage(`{}`), actions.Options{})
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
		for _, name := range []string{"movein.look", "movein.get", "movein.read_records", "movein.forget_records"} {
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
