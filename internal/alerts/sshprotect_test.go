package alerts

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func openAlerts(t *testing.T, st *store.Store, kind string) int {
	t.Helper()
	var n int
	if err := st.R.QueryRow(`SELECT count(*) FROM alerts WHERE kind = ? AND resolved_at IS NULL`, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A guessed password is told per address: one open alert does not hide the next address.
func TestSSHGuessedPerAddress(t *testing.T) {
	e, f, c, st := rig(t)
	e.SSHGuessed("198.51.100.7", "deploy")
	e.Wait()
	c.add(2 * DedupeWindow)
	e.SSHGuessed("198.51.100.7", "deploy") // the same one, seen again
	e.SSHGuessed("203.0.113.9", "root")
	e.Wait()
	if n := openAlerts(t, st, KindSSHGuessed); n != 2 || f.count() != 2 || f.sent[0].Quiet {
		t.Fatalf("%d open, %d sent", n, f.count())
	}
	e.SSHGuessedOver()
	e.Wait()
	if n := openAlerts(t, st, KindSSHGuessed); n != 0 {
		t.Errorf("%d still open", n)
	}
}

// Many failed sign-ins, a count that could not be judged, and a way back that failed.
func TestSSHEpisodes(t *testing.T) {
	e, f, c, st := rig(t)
	for name, p := range map[string]struct {
		kind  string
		quiet bool
		raise func()
		over  func()
	}{
		"failed":   {KindSSHFailed, true, func() { e.SSHFailures(501) }, e.SSHFailuresOver},
		"unjudged": {KindSSHUnjudged, true, e.SSHUnjudged, e.SSHJudged},
		"way back": {KindSSHBack, false, func() { e.SSHWayFailed("not_answering") }, e.SSHWayFine},
	} {
		sent := f.count()
		p.raise()
		e.Wait()
		c.add(2 * DedupeWindow)
		p.raise()
		e.Wait()
		if openAlerts(t, st, p.kind) != 1 || f.count() != sent+1 || f.sent[sent].Quiet != p.quiet {
			t.Errorf("%s: %d open, %d sent", name, openAlerts(t, st, p.kind), f.count()-sent)
		}
		p.over()
		e.Wait()
		if openAlerts(t, st, p.kind) != 0 {
			t.Errorf("%s stayed open", name)
		}
	}
	var none *Engine
	none.SSHGuessed("a", "b")
	none.SSHGuessedOver()
	none.SSHFailures(1)
	none.SSHFailuresOver()
	none.SSHUnjudged()
	none.SSHJudged()
	none.SSHWayFailed("restore_failed")
	none.SSHWayFine()
}

// Who signed in from where with a guessed password is for signed-in administrators only. (A member
// may not call alerts.recent at all.)
func TestSSHGuessedIsNeutralForTokens(t *testing.T) {
	e, _, _, st := rig(t)
	e.SSHGuessed("198.51.100.7", "deploy")
	e.Wait()
	al, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, slog.New(slog.DiscardHandler))
	Register(reg, st)
	for _, c := range []struct {
		who  actions.Actor
		full bool
	}{
		{actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}), true},
		{actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead), false},
		{actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), false},
		{actions.MCPActor("1", actions.RoleAdmin), false},
	} {
		res, err := reg.Invoke(context.Background(), c.who, "alerts.recent", []byte(`{}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		got := res.Out.(RecentOut).Alerts[0]
		if all := got.Title + got.Detail; strings.Contains(all, "198.51") != c.full || strings.Contains(all, "deploy") != c.full {
			t.Errorf("%s %v: %q", c.who.Kind(), c.full, all)
		}
	}
}
