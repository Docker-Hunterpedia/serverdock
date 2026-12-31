package moving

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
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

func rig(t *testing.T, l *looker, asked *[]string) (*store.Store, func(actions.Actor, string) (View, error)) {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	al, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, slog.New(slog.DiscardHandler))
	box, err := secretbox.New([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	Register(reg, Deps{DB: st, Box: box, Look: l, Ask: func(_ context.Context, addr, host string) movein.Answer {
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
// sealed and reach no answer, no log row and no plain column.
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
	st, call := rig(t, l, &asked)
	if _, err := call(admin(), "movein.read_records"); !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("before a look: %v", err)
	}
	if _, err := call(admin(), "movein.look"); err != nil {
		t.Fatal(err)
	}
	noCode := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	if _, err := call(noCode, "movein.read_records"); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("without a fresh code: %v", err)
	}
	v, err := call(admin(), "movein.read_records")
	if err != nil {
		t.Fatal(err)
	}
	if v.Records == nil || v.Records.Cleanup != movein.Yes || v.Records.ReadAt == "" || v.Records.Apps["a"].Name != "web" || len(v.Records.Schedules) != 1 ||
		len(v.Hosts) != 2 || v.Apps[0].Verdict != movein.NeedsYou {
		t.Fatalf("%+v %+v", v, v.Records)
	}
	codes := ""
	for _, r := range v.Apps[0].Reasons {
		codes += r.Code + " "
	}
	if codes != "connect_git set_login forward_auth " && codes != "connect_git forward_auth set_login " {
		t.Errorf("reasons %q", codes)
	}
	var cleanup, plain string
	var sealed []byte
	column := func() {
		t.Helper()
		if err := st.R.QueryRow(`SELECT cleanup, report_json || coalesce((SELECT group_concat(coalesce(args_json, '') || coalesce(error, '')) FROM audit_log), ''), sealed FROM movein`).
			Scan(&cleanup, &plain, &sealed); err != nil {
			t.Fatal(err)
		}
	}
	column()
	answer, _ := json.Marshal(v)
	for where, text := range map[string]string{"an answer": string(answer), "a column": plain, "the sealed bytes": string(sealed)} {
		if strings.Contains(text, "planted") {
			t.Errorf("a secret in %s", where)
		}
	}
	if cleanup != "on" || len(sealed) == 0 {
		t.Errorf("%s %d", cleanup, len(sealed))
	}
	// A new look keeps them.
	if v, err = call(admin(), "movein.look"); err != nil || v.Records == nil {
		t.Fatalf("%+v %v", v, err)
	}
	gone := func(how string) {
		t.Helper()
		column()
		got, err := call(admin(), "movein.get")
		if err != nil || got.Records != nil || sealed != nil || cleanup != "unknown" || strings.Contains(plain, "nightly") {
			t.Errorf("%s: %+v %v %d %s", how, got.Records, err, len(sealed), cleanup)
		}
	}
	if _, err := call(admin(), "movein.forget_records"); err != nil {
		t.Fatal(err)
	}
	gone("forgotten")
	if _, err := call(admin(), "movein.read_records"); err != nil {
		t.Fatal(err)
	}
	if err := Sweep(context.Background(), Deps{DB: st, Now: func() time.Time { return time.Now().Add(29 * 24 * time.Hour) }}); err != nil {
		t.Fatal(err)
	}
	if got, _ := call(admin(), "movein.get"); got.Records == nil {
		t.Error("swept after 29 days")
	}
	if err := Sweep(context.Background(), Deps{DB: st, Now: func() time.Time { return time.Now().Add(31 * 24 * time.Hour) }}); err != nil {
		t.Fatal(err)
	}
	gone("after 31 days")
}
