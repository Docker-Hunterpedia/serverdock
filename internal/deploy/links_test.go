package deploy

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func TestValueHosts(t *testing.T) {
	for _, c := range []struct {
		name, value string
		want        []string
	}{
		{"DATABASE_URL", "postgres://u:pw@db:5432/app", []string{"db"}},
		{"X", "http://API", []string{"api"}},
		{"X", "http://api.example.com/x", []string{"api.example.com"}},
		{"X", "http://my-db:80", []string{"my-db"}},
		{"X", "jdbc:postgresql://db/app", []string{"db"}},
		{"X", "mongodb://u:p@a:1,b:2/db?authSource=admin", []string{"a", "b"}},
		{"X", "nats://a:4222,nats://b:4222", []string{"a", "b"}},
		{"X", "redis://:p#ss@cache:6379/0", []string{"cache"}},
		{"X", "postgres://u:pa/s?s@db/app", []string{"db"}},
		{"X", "postgres://u:p@s,s@db/app", []string{"db"}},
		{"X", "http://api/notify?to=x@web", []string{"api"}},
		{"X", "http://api/?next=http://web", []string{"api"}},
		{"X", "postgres://u:%zz@db/app", []string{"db"}},
		{"X", "http://[::1]:80", nil},
		{"X", "see http://web", nil},
		{"X", "://web", nil},
		{"X", "db:5432", []string{"db"}},
		{"X", " db:5432 , cache:6379,other ", []string{"db", "cache"}},
		{"X", "db:latest", nil},
		{"MODE", "web", nil},
		{"HOSTED_BY", "web", nil},
		{"REDIS_HOST", "Cache", []string{"cache"}},
		{"db_hostname", "db", []string{"db"}},
		{"API_ADDR", "api", []string{"api"}},
		{"API_ADDRESS", "api", []string{"api"}},
		{"SERVER", "api", []string{"api"}},
		{"NATS_SERVERS", "nats", []string{"nats"}},
		{"DB_HOST", "a,b", nil},
		{"DB_HOST", "my db", nil},
		{"DB_HOST", "", nil},
	} {
		if got := valueHosts(c.name, c.value); !slices.Equal(got, c.want) {
			t.Errorf("valueHosts(%q, %q) = %q, want %q", c.name, c.value, got, c.want)
		}
	}
}

func TestProjectLinks(t *testing.T) {
	e := newEnvRig(t)
	for _, n := range []string{"db", "cache", "api"} {
		e.create("p", n, nil)
	}
	e.create("q", "web", nil)
	e.create("q", "other", nil)
	save := func(ref string, vars ...v) {
		t.Helper()
		if _, err := callAs[EnvSetOut](e.svcRig, adminActor(), "services.env_set", m{"service": ref, "base_version": 0, "vars": vars}); err != nil {
			t.Fatalf("env_set: %v", err)
		}
	}
	links := func(project string) (ProjectLinksOut, string) {
		t.Helper()
		out := must[ProjectLinksOut](e.svcRig, "projects.links", m{"project": project})
		b, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return out, string(b)
	}
	if _, js := links("p"); js != `{"project":"p","links":[],"unread":[],"positions":[],"title":"","description":""}` {
		t.Fatalf("no variables: %s", js)
	}
	save("p/web",
		v{Name: "REDIS_HOST", Value: "cache"},
		v{Name: "DATABASE_URL", Value: "postgres://u:" + secretSentinel + "@db:5432/app", Secret: true},
		v{Name: "A_DB_HOST", Value: "db"},
		v{Name: "SELF_URL", Value: "http://web:80"},
		v{Name: "MODE", Value: "api"},
		v{Name: "OTHER_HOST", Value: "other"}) // a service of another project
	save("p/api", v{Name: "WEB_URL", Value: "http://web"})
	save("q/web", v{Name: "DB_HOST", Value: "db"}) // db is a service of p only

	out, js := links("p")
	want := `{"project":"p","links":[{"from":"api","to":"web","names":["WEB_URL"]},` +
		`{"from":"web","to":"cache","names":["REDIS_HOST"]},` +
		`{"from":"web","to":"db","names":["A_DB_HOST","DATABASE_URL"]}],"unread":[],"positions":[],"title":"","description":""}`
	if js != want {
		t.Fatalf("links = %s", js)
	}
	for _, bad := range []string{secretSentinel, "postgres", "5432"} {
		if strings.Contains(js, bad) {
			t.Errorf("the output holds part of a value: %s", js)
		}
	}
	if len(out.Unread) != 0 {
		t.Fatalf("unread = %v", out.Unread)
	}
	if _, js := links("q"); js != `{"project":"q","links":[],"unread":[],"positions":[],"title":"","description":""}` {
		t.Fatalf("q: %s", js)
	}

	// Who may: what env_get asks.
	for _, a := range []actions.Actor{rigWrite, actions.UserActor("2", actions.RoleMember, actions.ScopeWrite, time.Time{})} {
		if _, err := callAs[ProjectLinksOut](e.svcRig, a, "projects.links", m{"project": "p"}); err != nil {
			t.Errorf("%v: %v", a.Kind(), err)
		}
	}
	if _, err := callAs[ProjectLinksOut](e.svcRig, rigRead, "projects.links", m{"project": "p"}); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("read token: %v", err)
	}
	var ue *actions.UserError
	if _, err := callAs[ProjectLinksOut](e.svcRig, adminActor(), "projects.links", m{"project": "nosuch"}); !errors.As(err, &ue) || ue.Error() != "no project nosuch" {
		t.Errorf("unknown project: %v", err)
	}

	// A version that does not open, and a lost one.
	for _, q := range []string{
		`INSERT INTO service_env_versions (service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at)
			SELECT s.id, 2, x'00', '[]', 'user', '1', '' FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'p' AND s.name = 'web'`,
		`UPDATE services SET env_version_id = (SELECT MAX(id) FROM service_env_versions) WHERE name = 'web' AND project_id = (SELECT id FROM projects WHERE name = 'p')`,
		`UPDATE services SET env_lost = 1 WHERE name = 'db'`,
	} {
		if err := e.st.WriteTx(t.Context(), func(tx *sql.Tx) error { _, err := tx.Exec(q); return err }); err != nil {
			t.Fatal(err)
		}
	}
	if _, js := links("p"); js != `{"project":"p","links":[{"from":"api","to":"web","names":["WEB_URL"]}],"unread":["db","web"],"positions":[],"title":"","description":""}` {
		t.Fatalf("unread: %s", js)
	}
}
