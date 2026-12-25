package compose

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

func TestCompareThreeWays(t *testing.T) {
	const none = "\x01" // L is unknown
	for _, c := range []struct {
		name, key, l, f, p, want string
	}{
		{"untouched in the panel", sMemory, "128", "256", "128", KindChange},
		{"removed from the file", sMemory, "128", "", "128", KindChange},
		{"changed in the panel only", sMemory, "128", "128", "512", KindKeep},
		{"set in the panel, the file never said", sMemory, "", "", "512", KindKeep},
		{"both changed", sMemory, "128", "256", "512", KindConflict},
		{"L unknown", sMemory, none, "256", "512", KindConflict},
		{"L unknown, the file says nothing", sMemory, none, "", "512", KindConflict},
		{"the file and the app agree", sMemory, "128", "256", "256", ""},
		{"a port is never taken away", sPort, "80", "", "80", KindKeep},
		{"an app that updated itself stays", sImage, "nginx:1.26", "nginx:1.26", "nginx:1.27", KindKeep},
		{"and stays when the file moves less far", sImage, "nginx:1.25", "nginx:1.26", "nginx:1.27", KindKeep},
		{"and when L is unknown", sImage, none, "nginx:1.26", "nginx:1.27", KindKeep},
		{"a downgrade written in the file is taken", sImage, "nginx:1.27", "nginx:1.26", "nginx:1.27", KindChange},
		{"a file ahead of an updated app asks", sImage, "nginx:1.25", "nginx:1.28", "nginx:1.27", KindConflict},
		{"another repository is no newer version", sImage, "nginx:1.26", "nginx:1.26", "httpd:2.4", KindKeep},
	} {
		var l *applied
		if c.l != none {
			l = &applied{Complete: true, Vals: state{c.key: c.l}}
		}
		got := ""
		if list := compare(state{c.key: c.f}, state{c.key: c.p}, l); len(list) == 1 {
			got = list[0].Kind
		} else if len(list) > 1 {
			t.Fatal(c.name, list)
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A setting of a service that the comparison does not see would be overwritten, or never
// applied, without a word.
func TestEveryServiceFieldIsCompared(t *testing.T) {
	// Name is which service it is; DependsOn is the order of the deploys, not a setting.
	// Ports are what the web port (ContainerPort, PublicPort) is picked from; the others are
	// only suggested.
	// NotPasted, Needed and Written say what an unpasted env_file leaves open; the variables
	// themselves are in Env.
	// AsWritten, Build and EnvFiles are of the view of what a file changes (diff.go): no apply
	// takes a setting from them.
	skip := map[string]bool{"AsWritten": true, "WrittenHash": true, "OpenNames": true, "Build": true, "EnvFiles": true, "NotPasted": true, "Needed": true, "Written": true, "Unset": true, "Name": true, "DependsOn": true, "Ports": true}
	base := Service{StopGraceS: -1}
	typ := reflect.TypeOf(base)
	for i := range typ.NumField() {
		f := typ.Field(i)
		if skip[f.Name] {
			continue
		}
		s := base
		fill(reflect.ValueOf(&s).Elem().Field(i))
		if reflect.DeepEqual(fileState(s), fileState(base)) {
			t.Errorf("the field %s has no row in the comparison (compare.go, fileState and appState)", f.Name)
		}
	}
}

// fill gives v a value that is not its zero one, nor a default.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Int:
		v.SetInt(77)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0))
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Struct:
		for i := range v.NumField() {
			fill(v.Field(i))
		}
	default:
		panic("fill: " + v.Kind().String())
	}
}

const twoServices = `
services:
  api:
    image: nginx:1.26
    environment: {MODE: a, TOKEN: "${TOKEN}"}
  web:
    image: nginx:1.26
    command: [nginx]
    depends_on: [api]
`

var token = map[string]any{"name": "TOKEN", "value": "sentinel-token-000111", "secret": true}

func stack(file string) map[string]any {
	return map[string]any{"project": "shop", "file": file, "variables": []any{token}}
}

func (g *rig) must(name string, in any) any {
	g.t.Helper()
	out, err := g.call(admin(), name, in)
	if err != nil {
		g.t.Fatalf("%s: %v", name, err)
	}
	return out
}

func (g *rig) check(in map[string]any) CheckOut {
	g.t.Helper()
	out := g.must("compose.check", in).(CheckOut)
	if !out.OK {
		g.t.Fatalf("%+v", out.Problems)
	}
	return out
}

// apply checks and then applies with the digest, answering every conflict with use.
func (g *rig) apply(in map[string]any, use string) (DeployOut, error) {
	g.t.Helper()
	chk := g.check(in)
	in = map[string]any{"project": in["project"], "file": in["file"], "variables": in["variables"], "env_files": in["env_files"], "digest": chk.Digest}
	var choices []Choice
	for _, s := range chk.Services {
		for _, c := range s.Changes {
			if c.Kind == KindConflict {
				u := use
				if !slices.Contains(c.Options, u) {
					u = c.Options[0]
				}
				choices = append(choices, Choice{Service: strings.TrimPrefix(s.Service, "shop/"), Setting: c.Setting, Use: u})
			}
		}
	}
	in["choices"] = choices
	out, err := g.call(admin(), "compose.deploy", in)
	do, _ := out.(DeployOut)
	return do, err
}

// changes is what a check lists, as "service setting kind".
func changes(c CheckOut) []string {
	out := []string{}
	for _, s := range c.Services {
		for _, ch := range s.Changes {
			out = append(out, strings.TrimPrefix(s.Service, "shop/")+" "+ch.Setting+" "+ch.Kind)
		}
	}
	return out
}

func (g *rig) get(ref string) deploy.ServiceOut {
	g.t.Helper()
	return g.must("services.get", map[string]any{"service": ref}).(deploy.ServiceOut)
}

func (g *rig) env(ref, name string) string {
	g.t.Helper()
	var id int64
	p, s, _ := strings.Cut(ref, "/")
	if err := g.st.R.QueryRow(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, p, s).Scan(&id); err != nil {
		g.t.Fatal(err)
	}
	env, _, err := deploy.Current(context.Background(), g.st, g.deps.Box, id)
	if err != nil {
		g.t.Fatal(err)
	}
	return env[name]
}

func (g *rig) sql(q string, args ...any) {
	g.t.Helper()
	if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error { _, err := tx.Exec(q, args...); return err }); err != nil {
		g.t.Fatal(err)
	}
}

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
		t.Fatalf("changes %q, want %q", got, want)
	}
}

// A change made in the panel stays; a conflict is asked once; keeping is remembered.
func TestSecondApplyKeepsAndRemembers(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", stack(twoServices))
	g.must("services.set_resources", map[string]any{"service": "shop/web", "memory_mb": 300, "no_new_privileges": false})
	g.must("services.set_command", map[string]any{"service": "shop/web", "command": []string{"panel"}})
	g.must("services.env_set", map[string]any{"service": "shop/api", "base_version": 1, "vars": []any{
		map[string]any{"name": "MODE", "value": "a"}, map[string]any{"name": "TOKEN", "secret": true, "keep": true},
		map[string]any{"name": "EXTRA", "value": "panel"}}})

	in := stack(strings.Replace(twoServices, "command: [nginx]", "command: [nginx, -g]", 1))
	equal(t, changes(g.check(in)), "api env.EXTRA keep", "web command conflict", "web memory_mb keep")
	if _, err := g.call(admin(), "compose.deploy", map[string]any{"project": "shop", "file": in["file"], "variables": in["variables"], "digest": g.check(in).Digest}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "web command") {
		t.Fatalf("an open conflict: %v", err)
	}
	if got := g.get("shop/web").Command; !slices.Equal(got, []string{"panel"}) {
		t.Fatal("changed by a refused apply", got)
	}
	if _, err := g.apply(in, UseKeep); err != nil {
		t.Fatal(err)
	}
	// The same file again asks nothing and overwrites nothing.
	equal(t, changes(g.check(in)), "api env.EXTRA keep", "web command keep", "web memory_mb keep")
	g.must("compose.deploy", in)
	web := g.get("shop/web")
	if !slices.Equal(web.Command, []string{"panel"}) || web.MemoryMB != 300 || g.env("shop/api", "EXTRA") != "panel" {
		t.Fatalf("%+v", web)
	}
}

func TestSecondApplyTakesTheFile(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", stack(twoServices))
	g.must("services.set_command", map[string]any{"service": "shop/web", "command": []string{"panel"}})
	in := stack(strings.Replace(strings.Replace(twoServices, "command: [nginx]", "command: [nginx, -g]", 1), "MODE: a", "MODE: b", 1))
	equal(t, changes(g.check(in)), "api env.MODE change", "web command conflict")
	// Without a check nothing of an existing stack is changed.
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrConflict) || g.env("shop/api", "MODE") != "a" {
		t.Fatalf("without a digest: %v", err)
	}
	out, err := g.apply(in, UseFile)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.Services[0].Changes, []string{"services.env_set"}) || !slices.Equal(out.Services[1].Changes, []string{"services.set_command"}) {
		t.Fatalf("only what differs is run: %+v", out.Services)
	}
	if !slices.Equal(g.get("shop/web").Command, []string{"nginx", "-g"}) || g.env("shop/api", "MODE") != "b" || g.env("shop/api", "TOKEN") != token["value"] {
		t.Fatal("not applied")
	}
	equal(t, changes(g.check(in)))
}

func TestApplyRefusedWhenTheAppChangedSinceTheCheck(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", stack(twoServices))
	in := stack(strings.Replace(twoServices, "MODE: a", "MODE: b", 1))
	in["digest"] = g.check(in).Digest
	// A secret changes: the check's answer does not show it, and the digest sees it.
	g.must("services.env_set", map[string]any{"service": "shop/api", "base_version": 1, "vars": []any{
		map[string]any{"name": "MODE", "value": "a"}, map[string]any{"name": "TOKEN", "value": "another-token-999", "secret": true}}})
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "check again") {
		t.Fatal(err)
	}
	if g.env("shop/api", "MODE") != "a" {
		t.Fatal("changed")
	}
}

func TestChoicesMustAnswerTheQuestions(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", stack(twoServices))
	in := stack(twoServices)
	in["digest"] = g.check(in).Digest
	for name, choices := range map[string][]Choice{
		"one nobody asked": {{Service: "web", Setting: "command", Use: UseFile}},
		"not a use":        {{Service: "web", Setting: "command", Use: "both"}},
		"twice":            {{Service: "web", Setting: "command", Use: UseFile}, {Service: "web", Setting: "command", Use: UseKeep}},
	} {
		in["choices"] = choices
		if _, err := g.call(admin(), "compose.deploy", in); err == nil {
			t.Error(name)
		}
	}
}

// The comparison shows no secret, and neither does the audit log nor the stored row.
func TestSecondApplyShowsNoSecret(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", stack(twoServices))
	g.must("services.env_set", map[string]any{"service": "shop/api", "base_version": 1, "vars": []any{
		map[string]any{"name": "MODE", "value": "a"}, map[string]any{"name": "TOKEN", "value": "sentinel-panel-222333", "secret": true}}})
	in := stack(twoServices)
	in["variables"] = []any{map[string]any{"name": "TOKEN", "value": "sentinel-new-444555", "secret": true}}
	chk := g.check(in)
	equal(t, changes(chk), "api env.TOKEN conflict")
	c := chk.Services[0].Changes[0]
	if !c.Secret || c.App != "" || c.File != "" {
		t.Fatalf("%+v", c)
	}
	// A value the file writes plainly, over a secret of the app, stays hidden too.
	plain := stack(strings.Replace(twoServices, `"${TOKEN}"`, "plain-over-secret", 1))
	if c := g.check(plain).Services[0].Changes[0]; !c.Secret || c.App != "" || c.File != "" {
		t.Fatalf("%+v", c)
	}
	b, _ := json.Marshal(chk)
	var audit, stored string
	g.st.R.QueryRow(`SELECT group_concat(args_json, '|') FROM audit_log`).Scan(&audit)
	g.st.R.QueryRow(`SELECT hex(applied) FROM compose_stacks`).Scan(&stored)
	for _, s := range []string{string(b), audit} {
		if strings.Contains(s, "sentinel-") {
			t.Fatal("a secret is shown:", s)
		}
	}
	if stored == "" || strings.Contains(stored, "73656E74696E656C") {
		t.Fatal("what the file said is not stored sealed")
	}
}

// Applied before there was a record, or with a lost key: every difference is asked, once.
func TestUnknownBaseAsksOnce(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", stack(twoServices))
	g.must("services.set_resources", map[string]any{"service": "shop/web", "memory_mb": 300, "no_new_privileges": false})
	g.sql(`UPDATE compose_stacks SET applied = NULL`)
	equal(t, changes(g.check(stack(twoServices))), "web memory_mb conflict")
	if _, err := g.apply(stack(twoServices), UseKeep); err != nil {
		t.Fatal(err)
	}
	equal(t, changes(g.check(stack(twoServices))), "web memory_mb keep")
}

// A failure part-way records what was saved, so that taking the file back takes it back.
func TestFailedApplyRemembersWhatItSaved(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", stack(twoServices))
	// api is saved; web's command is saved and then its memory limit is above the host's.
	bad := strings.Replace(twoServices, "MODE: a", "MODE: b", 1)
	bad = strings.Replace(bad, "command: [nginx]", "command: [other]\n    mem_limit: 64g", 1)
	_, err := g.apply(stack(bad), UseFile)
	if err == nil || !strings.Contains(err.Error(), "Already saved: shop/api") || !strings.Contains(err.Error(), "services.set_command") {
		t.Fatal(err)
	}
	equal(t, changes(g.check(stack(twoServices))), "api env.MODE change", "web command change")
	if _, err := g.apply(stack(twoServices), UseFile); err != nil {
		t.Fatal(err)
	}
	if g.env("shop/api", "MODE") != "a" || !slices.Equal(g.get("shop/web").Command, []string{"nginx"}) {
		t.Fatal("not taken back")
	}
}

func TestDeletedServiceIsAsked(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", stack(twoServices))
	g.sql(`DELETE FROM services WHERE name = 'web'`)
	equal(t, changes(g.check(stack(twoServices))), "web service conflict")
	in := stack(twoServices)
	in["digest"] = g.check(in).Digest
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrConflict) {
		t.Fatal("not asked", err)
	}
	out, err := g.apply(stack(twoServices), UseKeep)
	if err != nil || out.Services[1].Note == "" || out.Services[1].Created {
		t.Fatal(out, err)
	}
	equal(t, changes(g.check(stack(twoServices))), "web service keep")
	g.must("compose.deploy", stack(twoServices))
	var n int
	g.st.R.QueryRow(`SELECT count(*) FROM services`).Scan(&n)
	if n != 1 {
		t.Fatal("created again")
	}
	// A file that now says something else about it asks again.
	changed := stack(strings.Replace(twoServices, "command: [nginx]", "command: [other]", 1))
	equal(t, changes(g.check(changed)), "web service conflict")
	if _, err := g.apply(changed, UseFile); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g.get("shop/web").Command, []string{"other"}) {
		t.Fatal("not created again")
	}
}

// A file never replaces a service that is built, and never removes a volume's data.
func TestBuiltServiceAndRemovedVolume(t *testing.T) {
	g := newRig(t)
	const file = "services:\n  db:\n    image: redis:7\n    volumes: [data:/data]\nvolumes:\n  data:\n"
	g.must("compose.deploy", stack(file))
	bare := stack("services:\n  db:\n    image: redis:7\n")
	chk := g.check(bare)
	equal(t, changes(chk), "db volume:/data change")
	if !strings.Contains(chk.Services[0].Changes[0].Note, "kept") {
		t.Fatalf("%+v", chk.Services[0].Changes)
	}
	g.sql(`INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) SELECT id, 'git', 'https://example.com/a.git', 'main', 'x', 'x' FROM services`)
	equal(t, changes(g.check(bare)), "db source conflict")
	if o := g.check(bare).Services[0].Changes[0].Options; !slices.Equal(o, []string{UseKeep}) {
		t.Fatal(o)
	}
	in := stack(bare["file"].(string))
	in["digest"], in["choices"] = g.check(bare).Digest, []Choice{{Service: "db", Setting: "source", Use: UseFile}}
	if _, err := g.call(admin(), "compose.deploy", in); !errors.Is(err, actions.ErrInvalidInput) {
		t.Fatal("the file replaced a built service", err)
	}
	out, err := g.apply(bare, UseKeep)
	if err != nil || len(out.Services[0].Changes) != 0 {
		t.Fatal(out, err)
	}
	if len(g.get("shop/db").Volumes) != 1 {
		t.Fatal("the volume was detached")
	}
}

func TestUnclaimedTemplateTakesNoFile(t *testing.T) {
	g := newRig(t)
	if _, err := Apply(context.Background(), g.deps, actions.Call{Actor: admin()}, StackIn{Project: "shop", File: "services:\n  a:\n    image: nginx:1\n"},
		Origin{Source: SourceTemplate, Template: "a", Version: "1"}); err != nil {
		t.Fatal(err)
	}
	g.sql(`UPDATE compose_stacks SET account = 'unclaimed'`)
	if _, err := g.apply(stack("services:\n  a:\n    image: nginx:2\n"), UseFile); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "claimed") {
		t.Fatal(err)
	}
	g.sql(`UPDATE compose_stacks SET account = 'claimed'`)
	if _, err := g.apply(stack("services:\n  a:\n    image: nginx:2\n"), UseFile); err != nil {
		t.Fatal(err)
	}
	var source string
	var account sql.NullString
	g.st.R.QueryRow(`SELECT source, account FROM compose_stacks`).Scan(&source, &account)
	if source != SourceFile || account.Valid {
		t.Fatal(source, account)
	}
}

// What adoption records is what a later file is compared with.
func TestRecordIsTheBaseOfTheNextApply(t *testing.T) {
	g := newRig(t)
	g.must("compose.deploy", stack(twoServices))
	g.sql(`DELETE FROM compose_stacks`)
	st := mustLoad(t, strings.ReplaceAll(twoServices, "nginx:1.26", "nginx:1.25"), Var{Name: "TOKEN", Value: token["value"].(string), Secret: true})
	var pid int64
	g.st.R.QueryRow(`SELECT id FROM projects`).Scan(&pid)
	if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		return Record(context.Background(), tx, g.deps.Box, pid, st.Services, Origin{Source: SourceAdopted})
	}); err != nil {
		t.Fatal(err)
	}
	equal(t, changes(g.check(stack(strings.ReplaceAll(twoServices, "nginx:1.26", "nginx:1.25")))), "api image keep", "web image keep")
}

func TestWithoutAKeyNothingIsAppliedOrCompared(t *testing.T) {
	g := newRig(t)
	for name, d := range map[string]Deps{"no key": {Registry: g.reg, DB: g.st}, "no database": {Registry: g.reg, Box: g.deps.Box}} {
		in := StackIn{Project: "shop", File: "services:\n  a:\n    image: nginx:1\n"}
		if _, err := Check(context.Background(), d, actions.Call{Actor: admin()}, in); !errors.Is(err, actions.ErrUnavailable) {
			t.Error(name, "check", err)
		}
		if _, err := Apply(context.Background(), d, actions.Call{Actor: admin()}, in, Origin{Source: SourceFile}); !errors.Is(err, actions.ErrUnavailable) {
			t.Error(name, "apply", err)
		}
	}
}
