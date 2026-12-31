package databases

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

const movedPassword = "an-invented-old-password"

func (g *rig) moved(m Moved) error {
	return Deps{DB: g.st, Registry: g.reg, Host: func() Host { return server(8000, "6.18.0", newCPU) }}.
		MakeMoved(context.Background(), actions.Call{Actor: admin()}, m)
}

// Every engine and major version a move may keep is made with the old name, user and
// password; nothing is deployed, and the password is a secret that reaches no log row.
func TestAMovedDatabaseKeepsItsVersionNameAndUser(t *testing.T) {
	g := newRig(t)
	for _, engine := range []string{Postgres, MySQL, MongoDB, Redis} {
		for _, v := range Versions(engine) {
			name := engine + strings.ReplaceAll(v.Version, ".", "")
			m := Moved{Project: "shop", Name: name, Engine: engine, Version: v.Version, DBName: "shopdata", User: "shopuser"}
			if engine == Redis {
				m.DBName, m.User = "", ""
			}
			if err := g.moved(m.WithPassword(movedPassword)); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			so, err := g.call(admin(), "services.get", map[string]any{"service": "shop/" + name})
			if err != nil {
				t.Fatal(err)
			}
			s := so.(deploy.ServiceOut)
			if s.ImageRef != v.Image || !s.Database || len(s.Volumes) != 1 || s.Volumes[0].Target != v.DataDir || s.PublicPort != nil || s.Strategy != "stop_first" {
				t.Errorf("%s: %+v", name, s)
			}
			var user, db, version string
			var deploys int
			if err := g.st.R.QueryRow(`SELECT d.db_user, d.db_name, d.engine_version, (SELECT count(*) FROM deploys WHERE service_id = s.id)
				FROM databases d JOIN services s ON s.id = d.service_id WHERE s.name = ?`, name).Scan(&user, &db, &version, &deploys); err != nil {
				t.Fatal(err)
			}
			if user != m.User || db != m.DBName || version != v.Version || deploys != 0 {
				t.Errorf("%s: %q %q %q, %d deploys", name, user, db, version, deploys)
			}
			env, err := g.call(admin(), "services.env_reveal", map[string]any{"service": "shop/" + name, "name": templates[engine].PassVar})
			if err != nil || !strings.Contains(fmt.Sprintf("%+v", env), movedPassword) {
				t.Errorf("%s: the old password is not kept: %v", name, err)
			}
		}
	}
	var args string
	if err := g.st.R.QueryRow(`SELECT group_concat(coalesce(args_json, '') || coalesce(error, ''), '|') FROM audit_log`).Scan(&args); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(args, movedPassword) {
		t.Error("the password is in the activity log")
	}
	if s := fmt.Sprintf("%v %+v %#v", Moved{}.WithPassword(movedPassword), Moved{}.WithPassword(movedPassword), Moved{}.WithPassword(movedPassword)); strings.Contains(s, movedPassword) {
		t.Error("the password is printed")
	}
}

func TestAMovedDatabaseThatCannotBeManagedIsRefused(t *testing.T) {
	g := newRig(t)
	good := Moved{Project: "shop", Name: "db", Engine: Postgres, Version: "17", DBName: "shop", User: "shop"}.WithPassword(movedPassword)
	if err := good.Check(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Moved){
		"another version":      func(m *Moved) { m.Version = "16" },
		"no version":           func(m *Moved) { m.Version = "" },
		"mariadb":              func(m *Moved) { m.Engine = "mariadb" },
		"clickhouse":           func(m *Moved) { m.Engine, m.Version, m.DBName = ClickHouse, "26.8", "app" },
		"a capital":            func(m *Moved) { m.User = "Shop" },
		"a dash":               func(m *Moved) { m.DBName = "shop-db" },
		"a space":              func(m *Moved) { m.DBName = "a b" },
		"a leading digit":      func(m *Moved) { m.User = "1shop" },
		"a long name":          func(m *Moved) { m.DBName = strings.Repeat("a", 32) },
		"no user":              func(m *Moved) { m.User = "" },
		"root of mysql":        func(m *Moved) { m.Engine, m.Version, m.User = MySQL, "8.4", "root" },
		"mysql's own database": func(m *Moved) { m.Engine, m.Version, m.DBName = MySQL, "8.4", "sys" },
		"mongo's own database": func(m *Moved) { m.Engine, m.Version, m.DBName = MongoDB, "8.0", "admin" },
		"a user for redis":     func(m *Moved) { m.Engine, m.Version = Redis, "7.4" },
		"a short password":     func(m *Moved) { m.password = "short" },
		"two lines":            func(m *Moved) { m.password = "abcdefgh\nij" },
		"a reference":          func(m *Moved) { m.password = "${{project.OTHER}}" },
		"a bad service name":   func(m *Moved) { m.Name = "Db!" },
	} {
		m := good
		change(&m)
		err := g.moved(m)
		if !errors.Is(err, actions.ErrConflict) && !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), movedPassword) {
			t.Errorf("%s: the error says the password", name)
		}
	}
	var n int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM services`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d services were made (%v)", n, err)
	}
}
