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
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type looker struct {
	rep movein.Report
	err error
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
	Register(reg, Deps{DB: st, Look: l, Ask: func(_ context.Context, addr, host string) movein.Answer {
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
		for _, name := range []string{"movein.look", "movein.get"} {
			if _, err := call(a, name); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}
