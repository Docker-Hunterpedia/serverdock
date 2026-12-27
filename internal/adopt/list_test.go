package adopt

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The list says where an adoption is and what can be done, to a read token too, and holds no
// value, command or variable.
func TestAdoptList(t *testing.T) {
	read := actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin)
	call := func(g *starter, a actions.Actor, in string) (ListOut, string) {
		t.Helper()
		res, err := g.reg.Invoke(context.Background(), a, "adopt.list", []byte(in), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(res.Out)
		return res.Out.(ListOut), string(b)
	}
	g := newStarter(t)
	g.queued()
	out, raw := call(g, read, `{}`)
	a := out.Adoptions[0]
	if a.State != "queued" || a.Stage != "Waiting to start" || !a.Working || !slices.Equal(a.Actions, []string{"go_back"}) ||
		len(a.Services) != 2 || a.Services[0].Service != "shop/db" || a.Services[0].Container != "shop-db-1" || a.Services[0].Deployed {
		t.Errorf("%+v", a)
	}
	for _, secret := range []string{mKey, mDB, mTok, mFile, mDbg, "API_KEY", "serve", "TOKEN"} {
		if strings.Contains(raw, secret) {
			t.Errorf("the list holds %q", secret)
		}
	}
	for state, want := range map[string]struct {
		stage   string
		actions []string
	}{
		"copying":   {"Copying the data: 0 of 3 done", []string{"go_back"}},
		"starting":  {"Starting the new app: 0 of 2 services run", []string{"go_back"}},
		"adopted":   {"The new app runs; the old containers are stopped and kept", []string{"go_back", "close"}},
		"attention": {"Waits for you: the old app may be stopped", []string{"go_back", "close"}},
		"returning": {"Bringing the old app back", []string{}},
		"returned":  {"The old app is back", []string{}},
	} {
		g.exec(`UPDATE adoptions SET state = ?`, state)
		out, _ := call(g, read, `{"project":"shop"}`)
		if a := out.Adoptions[0]; a.Stage != want.stage || !slices.Equal(a.Actions, want.actions) {
			t.Errorf("%s: %q %q", state, a.Stage, a.Actions)
		}
		// Only in attention is somebody to go to the server: then the file with the commands is named.
		if got := out.Adoptions[0].ByHandFile; (state == "attention") != (filepath.IsAbs(got) && strings.HasSuffix(got, "/adoptions/1.txt")) {
			t.Errorf("%s: by hand file %q", state, got)
		}
	}
	g.exec(`UPDATE adoption_containers SET gone = 1 WHERE container_name = 'shop-db-1'`)
	g.exec(`UPDATE adoptions SET state = 'returned'`)
	if out, _ := call(g, read, `{}`); out.Adoptions[0].Stage != "The old app is not fully back, these containers are gone: shop-db-1" {
		t.Errorf("returned without one: %q", out.Adoptions[0].Stage)
	}
	if out, _ := call(g, read, `{"project":"other"}`); len(out.Adoptions) != 0 {
		t.Errorf("another project: %+v", out)
	}
	member := actions.UserActor("2", actions.RoleMember, actions.ScopeAdmin, fresh().TwoFactorUntil())
	if _, err := g.reg.Invoke(context.Background(), member, "adopt.list", []byte(`{}`), actions.Options{}); err == nil {
		t.Error("a member saw the adoptions")
	}
	// Names what runs beside ServerDock: not for a read token or an AI client.
	for _, a := range []actions.Actor{actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead), actions.MCPActor("1", actions.RoleAdmin)} {
		if _, err := g.reg.Invoke(context.Background(), a, "adopt.list", []byte(`{}`), actions.Options{}); err == nil {
			t.Errorf("%s saw the adoptions", a.Kind())
		}
	}
}
