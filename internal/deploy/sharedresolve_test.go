package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func TestMarkRefs(t *testing.T) {
	old := []envDocVar{{Name: "LITERAL", Value: "${{project.X}}"}, {Name: "MARKED", Value: "${{project.Y}}", Ref: true}}
	next := []envDocVar{{Name: "LITERAL", Value: "${{project.X}}"}, {Name: "MARKED", Value: "${{project.Y}}"}, {Name: "PLAIN", Value: "x"}}
	if markRefs(old, next) || next[0].Ref || !next[1].Ref || next[2].Ref {
		t.Fatalf("unchanged values keep their mark: %+v", next)
	}
	next[0].Value = "a-${{project.X}}"
	if !markRefs(old, next) || !next[0].Ref {
		t.Fatalf("a changed value with the syntax is marked: %+v", next)
	}
}

// A value is stored with its reference and filled in only from the versions named.
func TestSharedResolve(t *testing.T) {
	e := newEnvRig(t)
	admin := seedSession(t, e.svcRig, "resolvesession")
	set := func(scope string, base int64, vars ...m) int64 {
		t.Helper()
		out, err := callAs[VariablesSetOut](e.svcRig, admin, "projects.variables_set", m{"project": "p", "scope": scope, "base_version": base, "set": vars})
		if err != nil {
			t.Fatal(err)
		}
		return out.Version
	}
	first := set("project", 0, m{"name": "PW", "value": "old-password-1"})
	ref := []m{{"name": "URL", "value": "db://u:${{project.PW}}@h $${{project.PW}}", "secret": false}}
	env := m{"service": "p/web", "base_version": 0, "vars": ref}
	for who, a := range map[string]actions.Actor{"an admin token": adminTok, "a write token": writeTok} {
		if _, err := callAs[EnvSetOut](e.svcRig, a, "services.env_set", env); err == nil {
			t.Errorf("%s added a reference", who)
		}
	}
	if _, err := callAs[EnvSetOut](e.svcRig, admin, "services.env_set", env); err != nil {
		t.Fatal(err)
	}
	got := must[EnvGetOut](e.svcRig, "services.env_get", m{"service": "p/web"})
	if !got.Vars[0].Ref || *got.Vars[0].Value != ref[0]["value"] {
		t.Fatalf("env_get shows the reference: %+v", got.Vars[0])
	}
	used := must[VariablesOut](e.svcRig, "projects.variables", m{"project": "p"}).Scopes[0].Variables[0].UsedBy
	if len(used) != 1 || used[0] != "p/web" {
		t.Fatalf("used by %v", used)
	}
	second := set("project", first, m{"name": "PW", "value": "new-password-2"})
	var id int64
	if err := e.st.R.QueryRow(`SELECT env_version_id FROM services WHERE id = ?`, e.svc).Scan(&id); err != nil {
		t.Fatal(err)
	}
	_, doc, err := openEnvVersion(context.Background(), e.st.R, e.box, e.svc, id)
	if err != nil {
		t.Fatal(err)
	}
	for version, want := range map[int64]string{first: "db://u:old-password-1@h ${{project.PW}}", second: "db://u:new-password-2@h ${{project.PW}}"} {
		out, err := resolveShared(context.Background(), e.st.R, e.box, doc.Vars, false, sharedIDs{project: version})
		if err != nil || out[0].Value != want || !out[0].Secret {
			t.Fatalf("version %d: %v %v", version, out, err)
		}
	}
	for what, c := range map[string]struct {
		preview bool
		ids     sharedIDs
		want    string
	}{
		"a preview":      {true, sharedIDs{project: second}, "Previews cannot read shared variables"},
		"a missing name": {false, sharedIDs{}, "${{project.PW}}, which does not exist"},
		"a gone version": {false, sharedIDs{project: 999}, "no longer exist"},
		"a wrong scope":  {false, sharedIDs{environment: second}, "no longer exist"},
	} {
		_, err := resolveShared(context.Background(), e.st.R, e.box, doc.Vars, c.preview, c.ids)
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "password-") {
			t.Errorf("%s: %v", what, err)
		}
	}
	big := set("project", second, m{"name": "PW", "value": strings.Repeat("z", 20<<10)})
	many := []envDocVar{{Name: "A", Value: "${{project.PW}}${{project.PW}}", Ref: true}}
	if _, err := resolveShared(context.Background(), e.st.R, e.box, many, false, sharedIDs{project: big}); err == nil {
		t.Errorf("an expansion over %d bytes was accepted", policy.MaxEnvBytes)
	}
}

// What a reference gives, and the literal password beside it, are hidden in logs.
func TestSharedRedaction(t *testing.T) {
	e := newEnvRig(t)
	admin := seedSession(t, e.svcRig, "redactsession")
	if _, err := callAs[VariablesSetOut](e.svcRig, admin, "projects.variables_set", m{"project": "p", "scope": "project", "base_version": 0, "set": []m{{"name": "HOST", "value": "canary-host.internal"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := callAs[EnvSetOut](e.svcRig, admin, "services.env_set", m{"service": "p/web", "base_version": 0, "vars": []m{
		{"name": "URL", "value": "postgres://app:canary-literal-pw@${{project.HOST}}/db", "secret": false},
	}}); err != nil {
		t.Fatal(err)
	}
	s := &Secrets{DB: e.st, Box: e.box}
	bySvc, err := s.ForService(context.Background(), e.svc)
	if err != nil {
		t.Fatal(err)
	}
	byProject, err := s.ForProject(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	line := "host canary-host.internal pw canary-literal-pw url postgres://app:canary-literal-pw@canary-host.internal/db done"
	for who, r := range map[string]interface{ String(string) string }{"service": bySvc, "project": byProject} {
		if got := r.String(line); strings.Contains(got, "canary") {
			t.Errorf("%s: %s", who, got)
		}
		if got := r.String("a postgres:// address"); got != "a postgres:// address" {
			t.Errorf("%s hides a bare scheme: %s", who, got)
		}
	}
}

// A member cannot bring back an old shared value by rolling back, and what differs is told.
func TestSharedRollbackCompare(t *testing.T) {
	e := newEnvRig(t)
	admin := seedSession(t, e.svcRig, "rollbacksession")
	set := func(base int64, value, other string) int64 {
		t.Helper()
		out, err := callAs[VariablesSetOut](e.svcRig, admin, "projects.variables_set", m{"project": "p", "scope": "project", "base_version": base,
			"set": []m{{"name": "PW", "value": value}, {"name": "UNUSED", "value": other}}})
		if err != nil {
			t.Fatal(err)
		}
		return out.Version
	}
	one := set(0, "first-password", "a")
	two := set(one, "first-password", "b")
	three := set(two, "second-password", "b")
	vars := []envDocVar{{Name: "PW", Value: "${{project.PW}}", Ref: true}}
	differ := func(a, b int64) bool {
		return sharedRefsDiffer(context.Background(), e.st.R, e.box, vars, sharedIDs{project: a}, sharedIDs{project: b})
	}
	if differ(one, two) {
		t.Error("a change of a name that is not used differs")
	}
	if !differ(one, three) {
		t.Error("an old secret passes")
	}
	if !differ(one, 999) || !differ(0, three) {
		t.Error("a side that cannot be filled in must differ")
	}
}

// The copies of a service keep the mark, so a preview of it refuses to fill it in.
func TestSharedMarkCarried(t *testing.T) {
	ref := envDocVar{Name: "URL", Value: "${{project.PW}}", Ref: true}
	out, err := cloneVars(CloneIn{}, cloneSource{vars: []envDocVar{ref}}, nil, func(string, ...any) {})
	if err != nil || len(out) != 1 || !out[0].Ref {
		t.Fatalf("clone: %+v %v", out, err)
	}
	e := newEnvRig(t)
	kit := &PreviewKit{d: &svcDeps{ServiceDeps: ServiceDeps{DB: e.st, Box: e.box, Now: time.Now}}}
	err = e.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		if err := kit.SetEnv(context.Background(), tx, adminTok, e.svc, []PreviewVar{{Name: "URL", Value: ref.Value, Ref: true}}); err != nil {
			return err
		}
		got, err := kit.Env(context.Background(), tx, e.svc)
		if err == nil && (len(got) != 1 || !got[0].Ref) {
			err = errors.New("the preview copy lost the mark")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
