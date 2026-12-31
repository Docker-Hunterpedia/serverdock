package deploy

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

type codes struct{ used []string }

func (c *codes) UseCode(_ context.Context, _, code string) error {
	c.used = append(c.used, code)
	return nil
}

func TestSharedVariables(t *testing.T) {
	e := newEnvRig(t)
	const canary = "canary-shared-value-1"
	admin := seedSession(t, e.svcRig, "sharedsession01")
	set := func(in m) (VariablesSetOut, error) {
		return callAs[VariablesSetOut](e.svcRig, admin, "projects.variables_set", in)
	}
	first, err := set(m{"project": "p", "scope": "project", "base_version": 0, "set": []m{{"name": "DB_PASSWORD", "value": canary}, {"name": "SHORT", "value": "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set(m{"project": "p", "scope": "project", "base_version": 0, "set": []m{{"name": "A", "value": "b"}}}); err == nil {
		t.Fatal("a stale base_version was accepted")
	}
	same, err := set(m{"project": "p", "scope": "project", "base_version": first.Version, "set": []m{{"name": "SHORT", "value": "x"}}})
	if err != nil || same.Version != first.Version {
		t.Fatalf("no change wrote a version: %v %v", same, err)
	}
	second, err := set(m{"project": "p", "scope": "project", "base_version": first.Version, "remove": []string{"SHORT"}})
	if err != nil || second.Version <= first.Version {
		t.Fatalf("remove: %v %v", second, err)
	}
	for _, bad := range []m{
		{"project": "p", "scope": "server", "base_version": 0, "set": []m{{"name": "A", "value": "b"}}},
		{"project": "p", "scope": "project", "base_version": second.Version, "set": []m{{"name": "SD_X", "value": "b"}}},
		{"project": "p", "scope": "project", "base_version": second.Version, "set": []m{{"name": "A", "value": "${{project.B}}"}}},
		{"project": "p", "scope": "project", "base_version": second.Version, "set": []m{{"name": "A", "value": strings.Repeat("v", 25<<10)}}},
		{"project": "nope", "scope": "project", "base_version": 0, "set": []m{{"name": "A", "value": "b"}}},
	} {
		if _, err := set(bad); err == nil {
			t.Errorf("accepted %v", bad["set"])
		} else if strings.Contains(err.Error(), "vvvvvvvvvv") {
			t.Errorf("an error holds a value")
		}
	}
	for who, a := range map[string]actions.Actor{"an admin token": adminTok, "a write token": writeTok, "a member": actions.UserActor("9", actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour))} {
		if _, err := callAs[VariablesSetOut](e.svcRig, a, "projects.variables_set", m{"project": "p", "scope": "project", "base_version": second.Version, "set": []m{{"name": "A", "value": "b"}}}); err == nil {
			t.Errorf("%s set a shared variable", who)
		}
	}
	list := must[VariablesOut](e.svcRig, "projects.variables", m{"project": "p"})
	b, _ := json.Marshal(list)
	if strings.Contains(string(b), canary) {
		t.Fatalf("the list holds a value: %s", b)
	}
	if len(list.Scopes) != 2 || list.Scopes[0].Version != second.Version || len(list.Scopes[0].Variables) != 1 || list.Scopes[0].Variables[0].Name != "DB_PASSWORD" || list.Scopes[1].Version != 0 {
		t.Fatalf("list %s", b)
	}
	// Nothing readable in the database or the audit log.
	var stored []byte
	if err := e.st.R.QueryRow(`SELECT ciphertext FROM shared_env_versions WHERE id = ?`, second.Version).Scan(&stored); err != nil || strings.Contains(string(stored), canary) {
		t.Fatalf("stored in the clear (%v)", err)
	}
	var leaked int
	if err := e.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE instr(args_json || error, ?) > 0`, canary).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("%d audit rows hold the value (%v)", leaked, err)
	}
	// A version is written once; only its owner may change.
	if _, err := e.st.W.Exec(`UPDATE shared_env_versions SET scope = 'environment' WHERE id = ?`, second.Version); err == nil {
		t.Fatal("a version was changed")
	}
	if got := usedNames(list); !slices.Equal(got, []string{}) {
		t.Fatalf("used by %v", got)
	}
}

func usedNames(o VariablesOut) []string {
	out := []string{}
	for _, v := range o.Scopes[0].Variables {
		out = append(out, v.UsedBy...)
	}
	return out
}
