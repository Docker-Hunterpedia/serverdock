package previews

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// forkRig has previews of forks on, a server for them, and a fork's row at shaA.
func forkRig(t *testing.T) *rig {
	g := newRig(t)
	g.server("fork", "D1")
	g.exec(`DELETE FROM databases`)
	g.exec(`DELETE FROM services WHERE id = 2`)
	g.save(m{"server": "fork", "forks": true})
	if got := g.event(ev{"opened", shaA, 1, true}); got != "" {
		t.Fatal(got)
	}
	g.settled = nil
	return g
}

func (g *rig) approve(sha string) (PreviewOut, error) {
	return call[PreviewOut](g, admin(), "previews.approve", m{"project": "shop", "number": 1, "sha": sha})
}

func (g *rig) rebuild() (PreviewOut, error) {
	return call[PreviewOut](g, admin(), "previews.rebuild", m{"project": "shop", "number": 1})
}

func (g *rig) removeButton() (PreviewOut, error) {
	res, err := g.reg.Invoke(context.Background(), admin(), "previews.remove", []byte(`{"project":"shop","number":1}`), actions.Options{Confirm: "shop-pr-1"})
	out, _ := res.Out.(PreviewOut)
	return out, err
}

func wantErr(t *testing.T, err error, with string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), with) {
		t.Errorf("got %v, want %q", err, with)
	}
}

func TestApprove(t *testing.T) {
	g := forkRig(t)
	_, err := g.approve(shaB)
	wantErr(t, err, "newer commit")

	// Forks switched off after the row was made.
	g.exec(`UPDATE preview_settings SET forks = 0`)
	_, err = g.approve(shaA)
	wantErr(t, err, "forks are switched off")
	g.exec(`UPDATE preview_settings SET forks = 1, enabled = 0`)
	_, err = g.approve(shaA)
	wantErr(t, err, "switched off")
	g.exec(`UPDATE preview_settings SET enabled = 1`)

	// The domain has come to share cookies since the settings were saved.
	g.domain("*.pr.acme.dev", 1)
	_, err = g.approve(shaA)
	wantErr(t, err, "domain of their own")
	g.exec(`DELETE FROM domains WHERE name = '*.pr.acme.dev'`)

	// The server now holds something else.
	g.exec(`INSERT INTO projects(id, name, created_at, server_name) VALUES (9, 'other', 'x', 'fork')`)
	_, err = g.approve(shaA)
	wantErr(t, err, "holds")
	g.exec(`DELETE FROM projects WHERE id = 9`)

	if g.row() != "waiting - a -" || len(g.settled) != 0 {
		t.Fatalf("a refusal changed something: %q %v", g.row(), g.settled)
	}
	out, err := g.approve(shaA)
	if err != nil || out.State != "creating" || out.Approved != shaA || out.NeedsApproval || g.row() != "creating - a a" || len(g.settled) != 1 {
		t.Fatalf("%v %+v %q", err, out, g.row())
	}
	// Again changes nothing.
	g.exec(`UPDATE previews SET state = 'failed', reason = 'web: the build failed', retries = 2`)
	if out, err = g.approve(shaA); err != nil || out.State != "failed" || out.Reason == "" || g.text(`SELECT retries FROM previews`) != "2" {
		t.Errorf("%v %+v", err, out)
	}
	for name, c := range map[string]struct{ set, with string }{
		"closed":   {`state = 'closed', reason_code = 'closed', closed_at = 'x', fork = 1`, "reopen the pull request"},
		"removing": {`state = 'removing', reason_code = 'age', closed_at = NULL, fork = 1`, "reopen the pull request"},
		"reopened": {`state = 'removing', reason_code = 'reopened', closed_at = NULL, fork = 1`, "still being removed"},
		"own":      {`state = 'creating', reason_code = NULL, fork = 0`, "needs no approval"},
	} {
		g.exec(`UPDATE previews SET ` + c.set)
		if _, err := g.approve(shaA); err == nil || !strings.Contains(err.Error(), c.with) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A token, however high, and a member never approve.
	for name, actor := range map[string]actions.Actor{
		"an admin token": actions.TokenActor("7", actions.RoleAdmin, actions.ScopeAdmin),
		"a member":       actions.UserSessionActor("2", "s", actions.RoleMember, actions.ScopeWrite, g.now.Add(5*60e9)),
		"no fresh code":  actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, g.now.Add(-60e9)),
	} {
		if _, err := call[PreviewOut](g, actor, "previews.approve", m{"project": "shop", "number": 1, "sha": shaA}); err == nil {
			t.Errorf("%s approves", name)
		}
	}
}

func TestRebuild(t *testing.T) {
	g := newRig(t)
	g.save(nil)
	_, err := g.rebuild()
	wantErr(t, err, "no preview")
	g.event(ev{"opened", shaA, 1, false})
	forgotten := func() string {
		return g.text(`SELECT state || ' ' || ifnull(reason_code, '-') || ' ' || ifnull(applied_sha, '-') || ' ' || ifnull(applied_at, '-') || ' ' || retries FROM previews`)
	}
	set := func(s string) {
		g.exec(`UPDATE previews SET applied_sha = head_sha, applied_at = 'x', retries = 2, reason = NULL, ` + s)
	}
	for name, c := range map[string]struct{ set, want string }{
		"failed":               {`state = 'failed', reason_code = NULL, closed_at = NULL`, "creating - - - 0"},
		"limit":                {`state = 'limit', reason_code = NULL, closed_at = NULL`, "creating - - - 0"},
		"closed by age":        {`state = 'closed', reason_code = 'age', closed_at = 'x'`, "creating - - - 0"},
		"closed by the button": {`state = 'closed', reason_code = 'removed', closed_at = 'x'`, "creating - - - 0"},
		// The delete goes on; the preview starts again after it.
		"removing by age":    {`state = 'removing', reason_code = 'age', closed_at = NULL`, "removing reopened " + shaA + " x 2"},
		"removing: restored": {`state = 'removing', reason_code = 'restored', closed_at = NULL`, "removing reopened " + shaA + " x 2"},
	} {
		set(c.set)
		if _, err := g.rebuild(); err != nil || forgotten() != c.want {
			t.Errorf("%s: %v %q, want %q", name, err, forgotten(), c.want)
		}
	}
	for name, s := range map[string]string{
		"closed at the provider": `state = 'closed', reason_code = 'closed', closed_at = 'x'`,
		"removing: base gone":    `state = 'removing', reason_code = 'base_gone', closed_at = NULL`,
	} {
		set(s)
		if _, err := g.rebuild(); err == nil || !strings.Contains(err.Error(), "reopen it first") {
			t.Errorf("%s: %v", name, err)
		}
	}
	g.exec(`UPDATE preview_settings SET enabled = 0`)
	set(`state = 'failed', reason_code = NULL, closed_at = NULL`)
	_, err = g.rebuild()
	wantErr(t, err, "switched off")
}

func TestRebuildOfAFork(t *testing.T) {
	g := forkRig(t)
	_, err := g.rebuild()
	wantErr(t, err, "approve the commit first")
	g.exec(`UPDATE preview_settings SET forks = 0`)
	_, err = g.rebuild()
	wantErr(t, err, "forks are switched off")
	g.exec(`UPDATE preview_settings SET forks = 1`)
	// The approved commit is made again while a newer one still waits.
	g.exec(`UPDATE previews SET state = 'waiting', approved_sha = ?, approved_at = 'x', applied_sha = ?, applied_at = 'x', head_sha = ?`, shaA, shaA, shaB)
	if _, err := g.rebuild(); err != nil || g.row() != "waiting - b a" || g.text(`SELECT ifnull(applied_sha, '-') FROM previews`) != "-" {
		t.Errorf("%v %q", err, g.row())
	}
	// Brought back after it was removed: the old approval does not come with it.
	g.exec(`UPDATE previews SET state = 'closed', reason_code = 'age', closed_at = 'x'`)
	if _, err := g.rebuild(); err != nil || g.row() != "waiting - b -" {
		t.Errorf("%v %q", err, g.row())
	}
}

func TestRemoveButton(t *testing.T) {
	g := newRig(t)
	g.save(nil)
	g.event(ev{"opened", shaA, 1, false})
	// Destructive: the name is typed.
	if _, err := call[PreviewOut](g, admin(), "previews.remove", m{"project": "shop", "number": 1}); err == nil || g.row() != "creating - a -" {
		t.Fatalf("without the name: %v %q", err, g.row())
	}
	if _, err := g.removeButton(); err != nil || g.row() != "removing removed a -" {
		t.Fatalf("%v %q", err, g.row())
	}
	// A preview closed at the provider stays so, and pressing again only moves updated_at.
	g.exec(`UPDATE previews SET reason_code = 'closed', updated_at = 'x'`)
	if _, err := g.removeButton(); err != nil || g.row() != "removing closed a -" || g.text(`SELECT updated_at FROM previews`) == "x" {
		t.Errorf("%v %q", err, g.row())
	}
	// Nothing made yet: closed at once.
	g.exec(`UPDATE previews SET state = 'waiting', reason_code = NULL`)
	if out, err := g.removeButton(); err != nil || out.State != "closed" || out.ReasonCode != "removed" || out.ClosedAt == "" {
		t.Errorf("%v %+v", err, out)
	}
	if _, err := g.removeButton(); err != nil || g.row() != "closed removed a -" {
		t.Errorf("again: %v %q", err, g.row())
	}
}

func TestList(t *testing.T) {
	g := newRig(t)
	g.save(nil)
	g.event(ev{"opened", shaA, 1, false})
	g.exec(`INSERT INTO projects(id, name, created_at) VALUES (2, 'shop-pr-1', 'x')`)
	g.service(9, 2, "web", "nginx:1")
	g.domain("pr-1-web-shop.pr.acme.dev", 9)
	g.exec(`UPDATE previews SET project_id = 2, head_ref = ?`, "bad\x1b[31mname")
	list := func(in m) []PreviewOut {
		out, err := call[ListOut](g, actions.TokenActor("7", actions.RoleAdmin, actions.ScopeRead), "previews.list", in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Previews
	}
	got := list(nil)
	if len(got) != 1 || got[0].Project != "shop" || got[0].Number != 1 || got[0].Preview != "shop-pr-1" || got[0].Commit != shaA ||
		len(got[0].Addresses) != 1 || got[0].BehindLogin || got[0].NeedsApproval || strings.ContainsRune(got[0].Branch, '\x1b') {
		t.Fatalf("%+v", got)
	}
	g.exec(`INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (9, 'u', 'h', 1, 1)`)
	if got := list(m{"project": "shop"}); len(got) != 1 || !got[0].BehindLogin {
		t.Errorf("%+v", got)
	}
	if got := list(m{"project": "other"}); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

// An approval ends with its preview: after Remove, neither a reopen nor Rebuild starts the
// fork's code again without a person.
func TestApprovalEndsWithThePreview(t *testing.T) {
	for name, again := range map[string]func(*rig){
		"closed and reopened": func(g *rig) {
			g.event(ev{"closed", shaA, 2, true})
			g.event(ev{"reopened", shaA, 3, true})
		},
		"rebuild": func(g *rig) {
			if _, err := g.rebuild(); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := forkRig(t)
			if _, err := g.approve(shaA); err != nil {
				t.Fatal(err)
			}
			if _, err := g.removeButton(); err != nil {
				t.Fatal(err)
			}
			// Settle ends the removal; the approval ends with it.
			if err := (&Previews{DB: g.st}).Settle(context.Background(), 1); err != nil {
				t.Fatal(err)
			}
			if got := g.row(); got != "closed removed a -" {
				t.Fatal(got)
			}
			// A closed row that still holds an approval starts again without it, too.
			g.exec(`UPDATE previews SET approved_sha = head_sha, approved_by = 1, approved_at = 'x'`)
			again(g)
			if got := g.row(); got != "waiting - a -" {
				t.Fatal(got)
			}
		})
	}
}

func TestListCleansTheReason(t *testing.T) {
	g := eventRig(t, nil)
	g.event(ev{"opened", shaA, 1, false})
	g.exec(`UPDATE previews SET state = 'failed', reason = ?`, "web: \x1b[31mred \u202e")
	out, err := call[ListOut](g, admin(), "previews.list", m{})
	if err != nil || len(out.Previews) != 1 || strings.ContainsAny(out.Previews[0].Reason, "\x1b\u202e") {
		t.Fatalf("%v %+v", err, out)
	}
}
