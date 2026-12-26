package previews

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

var (
	shaA = strings.Repeat("a", 40)
	shaB = strings.Repeat("b", 40)
	shaC = strings.Repeat("c", 40)
)

// ev is one pull request event of number 1. at is a second of one minute.
type ev struct {
	action, sha string
	at          int
	fork        bool
}

var deliveries int

func (g *rig) event(e ev) string {
	g.t.Helper()
	deliveries++
	return g.deliver(e, fmt.Sprintf("id:delivery-%d", deliveries))
}

// deliver sends the event as the webhook of the project and answers why nothing was
// written ("" when something was).
func (g *rig) deliver(e ev, delivery string) string {
	g.t.Helper()
	out, err := call[EventOut](g, actions.WebhookActor("hook:x", "shop"), "previews.event", m{
		"project": "shop", "provider": "gitea", "repo": "git.example.net/acme/shop", "number": 1, "action": e.action, "fork": e.fork, "head_ref": "feature", "head_sha": e.sha,
		"updated_at": fmt.Sprintf("2026-03-01T10:00:%02d.000Z", e.at), "deliveries": []string{delivery},
	})
	if err != nil {
		g.t.Fatalf("%+v: %v", e, err)
	}
	if out.Recorded != (out.Ignored == "") {
		g.t.Fatalf("%+v: %+v", e, out)
	}
	return out.Ignored
}

func (g *rig) row() string {
	g.t.Helper()
	return g.text(`SELECT ifnull((SELECT state || ' ' || ifnull(reason_code, '-') || ' ' || substr(head_sha, 1, 1) || ' ' || ifnull(substr(approved_sha, 1, 1), '-') FROM previews), 'none')`)
}

func eventRig(t *testing.T, with m) *rig {
	g := newRig(t)
	g.save(with)
	return g
}

func permutations(in []ev) [][]ev {
	if len(in) < 2 {
		return [][]ev{append([]ev(nil), in...)}
	}
	var out [][]ev
	for i := range in {
		rest := append(append([]ev(nil), in[:i]...), in[i+1:]...)
		for _, p := range permutations(rest) {
			out = append(out, append([]ev{in[i]}, p...))
		}
	}
	return out
}

// Late, equal and repeated events in every order end in the same place.
func TestPreviewEventOrder(t *testing.T) {
	for _, c := range []struct {
		name   string
		events []ev
		want   string // state reason head
	}{
		{"open, push", []ev{{"opened", shaA, 1, false}, {"updated", shaB, 2, false}}, "creating - b"},
		{"open, push, close", []ev{{"opened", shaA, 1, false}, {"updated", shaB, 2, false}, {"closed", shaB, 3, false}}, "closed|removing closed b"},
		{"close at the same time as a push", []ev{{"opened", shaA, 1, false}, {"updated", shaB, 3, false}, {"closed", shaB, 3, false}}, "closed|removing closed b"},
		{"close, reopen", []ev{{"opened", shaA, 1, false}, {"closed", shaA, 2, false}, {"reopened", shaA, 3, false}}, "creating|removing -|reopened a"},
		{"close, repeated close", []ev{{"opened", shaA, 1, false}, {"closed", shaA, 2, false}, {"closed", shaA, 2, false}}, "closed|removing closed a"},
	} {
		for _, order := range permutations(c.events) {
			g := eventRig(t, nil)
			for _, e := range order {
				g.event(e)
				// Every event a second time, under a new delivery id: nothing moves.
				before := g.row()
				g.event(e)
				if after := g.row(); after != before {
					t.Errorf("%s %v: a repeat of %v moved %s to %s", c.name, order, e, before, after)
				}
			}
			got := strings.Fields(g.row())
			want := strings.Fields(c.want)
			for i, w := range want {
				if i < len(got) && !contains(strings.Split(w, "|"), got[i]) {
					t.Errorf("%s %v: %s, want %s", c.name, order, g.row(), c.want)
					break
				}
			}
		}
	}
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func TestPreviewEventLife(t *testing.T) {
	g := eventRig(t, nil)
	step := func(e ev, ignored, row string) {
		t.Helper()
		if got := g.event(e); got != ignored || g.row() != row {
			t.Fatalf("%+v: %q %q, want %q %q", e, got, g.row(), ignored, row)
		}
	}
	// The row the project of a preview would give.
	g.exec(`INSERT INTO projects(id, name, created_at) VALUES (7, 'shop-pr-1', 'x')`)
	step(ev{"opened", shaA, 1, false}, "", "creating - a -")
	if g.text(`SELECT provider || ' ' || status_host || ' ' || status_repo || ' ' || head_ref || ' ' || event_at || ' ' || expires_at FROM previews`) !=
		"gitea git.example.net acme/shop feature 2026-03-01T10:00:01.000Z 2026-03-08T12:00:00.000Z" || len(g.settled) != 1 {
		t.Fatal("the new row")
	}
	g.exec(`UPDATE previews SET state = 'active', project_id = 7, retries = 2, reason = 'why'`)
	step(ev{"reopened", shaA, 2, false}, "", "active - a -") // the same commit moves nothing
	if g.text(`SELECT retries || reason || expires_at FROM previews`) != "2why2026-03-08T12:00:00.000Z" {
		t.Error("an event without a new commit changed the retries, the reason or the age")
	}
	g.now = g.now.Add(24 * time.Hour)
	step(ev{"updated", shaB, 3, false}, "", "creating - b -")
	if g.text(`SELECT retries || ifnull(reason, '-') || expires_at FROM previews`) != "0-2026-03-09T12:00:00.000Z" {
		t.Error("a new commit: retries, reason, age")
	}
	step(ev{"opened", shaA, 2, false}, ignoredOlder, "creating - b -")
	step(ev{"closed", shaB, 4, false}, "", "removing closed b -")
	step(ev{"updated", shaC, 5, false}, ignoredEnded, "removing closed b -")
	step(ev{"reopened", shaB, 6, false}, "", "removing reopened b -")
	step(ev{"updated", shaC, 7, false}, "", "removing reopened c -")
	step(ev{"closed", shaC, 8, false}, "", "removing closed c -")

	// At the same time as the close, a reopen loses.
	step(ev{"reopened", shaC, 8, false}, ignoredOlder, "removing closed c -")

	// Ended by age: a new commit or a reopen. By the button: a reopen only.
	g.exec(`UPDATE previews SET state = 'closed', closed_at = 'x', project_id = NULL, reason_code = 'age'`)
	step(ev{"updated", shaC, 9, false}, ignoredEnded, "closed age c -")
	step(ev{"opened", shaA, 10, false}, ignoredEnded, "closed age c -")
	step(ev{"updated", shaA, 11, false}, "", "creating - a -")
	if g.text(`SELECT ifnull(closed_at, '-') FROM previews`) != "-" {
		t.Error("closed_at stays")
	}
	g.exec(`UPDATE previews SET state = 'closed', closed_at = 'x', reason_code = 'removed'`)
	step(ev{"updated", shaB, 12, false}, ignoredEnded, "closed removed a -")
	step(ev{"reopened", shaB, 13, false}, "", "creating - b -")
	// Removed by a restore of ServerDock: a new commit or a reopen brings it back.
	g.exec(`UPDATE previews SET state = 'closed', closed_at = 'x', reason_code = 'restored'`)
	step(ev{"updated", shaB, 13, false}, ignoredEnded, "closed restored b -")
	step(ev{"updated", shaC, 14, false}, "", "creating - c -")
	g.exec(`UPDATE previews SET state = 'closed', closed_at = 'x', reason_code = 'restored'`)
	step(ev{"reopened", shaB, 15, false}, "", "creating - b -")

	// A close after it ended some other way: from now on only a reopen.
	g.exec(`UPDATE previews SET state = 'closed', closed_at = 'x', reason_code = 'age'`)
	step(ev{"closed", shaB, 16, false}, "", "closed closed b -")
	step(ev{"updated", shaC, 17, false}, ignoredEnded, "closed closed b -")

	// Waiting and limit hold nothing: a close is a plain write.
	g.exec(`DELETE FROM previews`)
	step(ev{"opened", shaA, 1, false}, "", "creating - a -")
	g.exec(`UPDATE previews SET state = 'limit'`)
	step(ev{"reopened", shaA, 2, false}, "", "limit - a -")
	step(ev{"updated", shaB, 3, false}, "", "creating - b -") // starts with the next push
	g.exec(`UPDATE previews SET state = 'limit'`)
	step(ev{"closed", shaB, 4, false}, "", "closed closed b -")
}

func TestPreviewEventForks(t *testing.T) {
	// Forks off: nothing at all is written.
	g := eventRig(t, nil)
	for _, action := range []string{"opened", "updated", "closed", "reopened"} {
		if got := g.event(ev{action, shaA, 1, true}); got != ignoredFork {
			t.Errorf("%s: %q", action, got)
		}
	}
	if g.text(`SELECT (SELECT count(*) FROM previews) || ' ' || (SELECT count(*) FROM webhook_deliveries) || ' ' || (SELECT count(*) FROM preview_settings WHERE hook_last_used_at IS NOT NULL)`) != "0 0 0" || len(g.settled) != 0 {
		t.Fatal("a fork with forks off left something behind")
	}

	g = newRig(t)
	g.server("fork", "D1")
	g.exec(`DELETE FROM databases`)
	g.exec(`DELETE FROM services WHERE id = 2`)
	g.save(m{"server": "fork", "forks": true})
	step := func(e ev, row string) {
		t.Helper()
		if got := g.event(e); got != "" || g.row() != row {
			t.Fatalf("%+v: %q %q, want %q", e, got, g.row(), row)
		}
	}
	step(ev{"opened", shaA, 1, true}, "waiting - a -")
	if g.text(`SELECT group_concat(DISTINCT source) FROM webhook_deliveries`) != "pulls:1:fork" {
		t.Error("a fork's delivery takes from the own branches' quota")
	}
	// An approval of a commit, then a new one: it waits again, the approved one stays.
	g.exec(`INSERT INTO projects(id, name, created_at) VALUES (7, 'shop-pr-1', 'x')`)
	g.exec(`UPDATE previews SET state = 'active', project_id = 7, approved_sha = head_sha, approved_at = 'x', retries = 1`)
	step(ev{"updated", shaB, 2, true}, "waiting - b a")
	if g.text(`SELECT retries FROM previews`) != "1" {
		t.Error("a fork's retries count from its approval")
	}
	step(ev{"updated", shaA, 3, true}, "creating - a a") // back to the approved commit
	step(ev{"closed", shaA, 4, true}, "removing closed a a")
	g.exec(`UPDATE previews SET state = 'closed', closed_at = 'x', project_id = NULL`)
	step(ev{"reopened", shaA, 5, true}, "waiting - a -") // the approval ended with the preview
	g.exec(`UPDATE previews SET state = 'closed', closed_at = 'x', reason_code = 'closed'`)
	step(ev{"reopened", shaC, 6, true}, "waiting - c -") // another one is not
	// The first event says whether it is a fork.
	step(ev{"updated", shaB, 7, false}, "waiting - b -")
	step(ev{"closed", shaB, 8, true}, "closed closed b -")

	// Forks switched off later: a fork's preview does not start again, and its close still counts.
	g.exec(`UPDATE previews SET state = 'closed', closed_at = 'x', reason_code = 'closed', fork = 1, approved_sha = head_sha, approved_at = 'x'`)
	g.save(m{"server": "fork"})
	if got := g.event(ev{"reopened", shaB, 9, true}); got != ignoredFork || g.row() != "closed closed b b" {
		t.Errorf("reopen with forks off: %q %q", got, g.row())
	}
	g.exec(`UPDATE previews SET state = 'active', reason_code = NULL, closed_at = NULL`)
	if got := g.event(ev{"updated", shaC, 10, true}); got != ignoredFork {
		t.Errorf("push with forks off: %q", got)
	}
	step(ev{"closed", shaB, 11, true}, "removing closed b b")
}

// A row of an own branch never takes a fork's event, so no unchecked branch name gets into
// it: the name becomes part of a git ref.
func TestPreviewEventOwnRowTakesNoForkEvent(t *testing.T) {
	g := eventRig(t, nil)
	if got := g.event(ev{"opened", shaA, 1, false}); got != "" {
		t.Fatal(got)
	}
	odd := func(action, sha string, at int) string {
		out, err := call[EventOut](g, actions.WebhookActor("hook:x", "shop"), "previews.event", m{"project": "shop", "provider": "gitea", "repo": "git.example.net/acme/shop",
			"number": 1, "action": action, "fork": true, "head_ref": "--odd ref#x", "head_sha": sha,
			"updated_at": fmt.Sprintf("2026-03-01T10:00:%02d.000Z", at), "deliveries": []string{fmt.Sprintf("id:odd-ref-%d", at)}})
		if err != nil {
			t.Fatal(err)
		}
		return out.Ignored
	}
	if got := odd("updated", shaB, 2); got != ignoredFork || g.row() != "creating - a -" {
		t.Errorf("push: %q %q", got, g.row())
	}
	if got := odd("closed", shaB, 3); got != "" || g.text(`SELECT head_ref FROM previews`) != "feature" {
		t.Errorf("close: %q %q", got, g.text(`SELECT head_ref FROM previews`))
	}
}

// The settings may have changed between the proof and the write, and a time far ahead
// would make every later close older.
func TestPreviewEventRefusesAnotherRepositoryAndTheFuture(t *testing.T) {
	g := eventRig(t, nil)
	in := m{"project": "shop", "provider": "gitea", "repo": "git.example.net/acme/elsewhere", "number": 1, "action": "opened", "head_ref": "feature", "head_sha": shaA,
		"updated_at": "2026-03-01T10:00:01.000Z", "deliveries": []string{"id:elsewhere1"}}
	hook := actions.WebhookActor("hook:x", "shop")
	if out, err := call[EventOut](g, hook, "previews.event", in); err != nil || out.Ignored != ignoredNotSetUp || g.row() != "none" {
		t.Errorf("another repository: %v %+v", err, out)
	}
	in["repo"], in["updated_at"] = "git.example.net/acme/shop", "9999-01-01T00:00:00.000Z"
	if _, err := call[EventOut](g, hook, "previews.event", in); err == nil || g.row() != "none" {
		t.Errorf("year 9999: %v %q", err, g.row())
	}
}

// A fork's deliveries fill only the forks' quota, and an event that changes nothing still
// takes its place in it.
func TestPreviewEventQuotas(t *testing.T) {
	g := eventRig(t, nil)
	if got := g.event(ev{"opened", shaA, 5, false}); got != "" {
		t.Fatal(got)
	}
	count := func() string { return g.text(`SELECT count(*) FROM webhook_deliveries WHERE source = 'pulls:1'`) }
	before := count()
	if got := g.event(ev{"updated", shaB, 1, false}); got != ignoredOlder || count() == before {
		t.Errorf("an older event: %q, %s then %s", got, before, count())
	}
	g.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) INSERT INTO webhook_deliveries(source, delivery, expires_at) SELECT 'pulls:1:fork', 'f' || i, '2026-03-04T12:00:00.000Z' FROM n`, webhook.PullQuota)
	if got := g.event(ev{"closed", shaA, 9, false}); got != "" {
		t.Errorf("an own branch's close with the forks' quota full: %q", got)
	}
}

func TestPreviewEventSwitchedOff(t *testing.T) {
	g := eventRig(t, nil)
	if got := g.event(ev{"opened", shaA, 1, false}); got != "" {
		t.Fatal(got)
	}
	off := func() {
		t.Helper()
		if _, err := call[SettingsSetOut](g, admin(), "previews.settings_set", m{"project": "shop", "enabled": false}); err != nil {
			t.Fatal(err)
		}
	}
	off()
	if got := g.event(ev{"updated", shaB, 2, false}); got != ignoredOff || g.row() != "creating - a -" {
		t.Errorf("a push when off: %q %q", got, g.row())
	}
	if got := g.event(ev{"closed", shaA, 3, false}); got != "" || g.row() != "removing closed a -" {
		t.Errorf("a close when off: %q %q", got, g.row())
	}
	if got := g.event(ev{"reopened", shaA, 4, false}); got != ignoredOff {
		t.Errorf("a reopen when off: %q", got)
	}
	g.exec(`DELETE FROM previews`)
	for _, action := range []string{"opened", "closed"} {
		if got := g.event(ev{action, shaA, 5, false}); got != ignoredOff || g.row() != "none" {
			t.Errorf("%s when off: %q %q", action, got, g.row())
		}
	}
}

func TestPreviewEventWaitingLimit(t *testing.T) {
	g := newRig(t)
	g.server("fork", "D1")
	g.exec(`DELETE FROM databases`)
	g.exec(`DELETE FROM services WHERE id = 2`)
	g.save(m{"server": "fork", "forks": true})
	for i := 2; i < 22; i++ {
		state := "waiting"
		if i%2 == 0 {
			state = "limit"
		}
		g.exec(`INSERT INTO previews(base_project, number, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
			VALUES ('shop', ?, ?, 1, 'x', ?, 'x', 'gitea', 'git.example.net', 'acme/shop', 'x', 'x', 'x')`, i, state, shaA)
	}
	if got := g.event(ev{"opened", shaA, 1, true}); got != ignoredFull || g.text(`SELECT count(*) FROM previews`) != "20" {
		t.Fatalf("the 21st: %q", got)
	}
	out, err := call[SettingsOut](g, admin(), "previews.settings_get", m{"project": "shop"})
	if err != nil || !out.WaitingFull || out.OpenPreviews != 20 {
		t.Fatalf("%v %+v", err, out)
	}
	if got := g.event(ev{"opened", shaA, 1, false}); got != "" { // an own branch does not wait
		t.Fatal(got)
	}
	// A closed one that would wait again is held to the same limit.
	g.exec(`UPDATE previews SET state = 'closed', closed_at = 'x', reason_code = 'closed', fork = 1 WHERE number = 1`)
	if got := g.event(ev{"reopened", shaB, 2, true}); got != ignoredFull {
		t.Fatalf("reopen when full: %q", got)
	}
}

func TestPreviewEventRepeatQuotaAndSetUp(t *testing.T) {
	g := eventRig(t, nil)
	if got := g.deliver(ev{"opened", shaA, 1, false}, "id:once-only"); got != "" {
		t.Fatal(got)
	}
	// The same delivery again, even with other content, is not counted.
	if got := g.deliver(ev{"closed", shaA, 2, false}, "id:once-only"); got != ignoredRepeat || g.row() != "creating - a -" {
		t.Errorf("repeat: %q %q", got, g.row())
	}
	if got := g.text(`SELECT source || ' ' || expires_at FROM webhook_deliveries`); got != "pulls:1 2026-03-04T12:00:00.000Z" {
		t.Error(got)
	}
	if g.text(`SELECT hook_last_used_at FROM preview_settings`) != "2026-03-01T12:00:00.000Z" {
		t.Error("last used")
	}
	// The quota of pull requests is its own, and full it writes nothing.
	g.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) INSERT INTO webhook_deliveries(source, delivery, expires_at) SELECT 'pulls:1', 'f' || i, '2026-03-04T12:00:00.000Z' FROM n`, webhook.PullQuota-1)
	raw := m{"project": "shop", "provider": "gitea", "repo": "git.example.net/acme/shop", "number": 1, "action": "closed", "head_ref": "feature", "head_sha": shaA,
		"updated_at": "2026-03-01T10:00:09.000Z", "deliveries": []string{"id:too-many1"}}
	hook := actions.WebhookActor("hook:x", "shop")
	if _, err := call[EventOut](g, hook, "previews.event", raw); err == nil || !strings.Contains(err.Error(), "too many") || g.row() != "creating - a -" {
		t.Errorf("full: %v %q", err, g.row())
	}
	// Expired ones make room.
	g.now = g.now.Add(webhook.PullTTL + time.Second)
	if out, err := call[EventOut](g, hook, "previews.event", raw); err != nil || !out.Recorded {
		t.Errorf("after the TTL: %v %+v", err, out)
	}
	// A project without settings, or with another provider's.
	raw["provider"] = "gitlab"
	if out, err := call[EventOut](g, hook, "previews.event", raw); err != nil || out.Ignored != ignoredNotSetUp {
		t.Errorf("another provider: %v %+v", err, out)
	}
	for name, change := range map[string]m{"an action not in the table": {"action": "labeled"}, "a short commit": {"head_sha": "abc"}, "a time in another form": {"updated_at": "2026-03-01T10:00:09Z"},
		"number 0": {"number": 0}, "no delivery": {"deliveries": []string{}}, "an odd own branch": {"head_ref": "-x"}} {
		in := m{}
		for k, v := range raw {
			in[k] = v
		}
		for k, v := range change {
			in[k] = v
		}
		if _, err := call[EventOut](g, hook, "previews.event", in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Crash point 1: the delivery and the row are one write. When the row cannot be written,
// the delivery is not remembered and can be sent again.
func TestPreviewEventIsOneTransaction(t *testing.T) {
	g := eventRig(t, nil)
	g.exec(`CREATE TRIGGER no_row BEFORE INSERT ON previews BEGIN SELECT RAISE(ABORT, 'cut'); END`)
	raw := m{"project": "shop", "provider": "gitea", "repo": "git.example.net/acme/shop", "number": 1, "action": "opened", "head_ref": "feature", "head_sha": shaA,
		"updated_at": "2026-03-01T10:00:00.000Z", "deliveries": []string{"id:cut-short"}}
	if _, err := call[EventOut](g, actions.WebhookActor("hook:x", "shop"), "previews.event", raw); err == nil {
		t.Fatal("no error")
	}
	if g.text(`SELECT count(*) FROM webhook_deliveries`) != "0" || len(g.settled) != 0 {
		t.Fatal("the delivery is remembered without its row")
	}
	g.exec(`DROP TRIGGER no_row`)
	if out, err := call[EventOut](g, actions.WebhookActor("hook:x", "shop"), "previews.event", raw); err != nil || !out.Recorded || len(g.settled) != 1 {
		t.Fatalf("%v %+v", err, out)
	}
}

// Who may: the registry's flags, per the table of the plan.
func TestSettingsActionsPolicy(t *testing.T) {
	g := newRig(t)
	g.save(nil)
	token := actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin)
	member := actions.UserSessionActor("2", "s", actions.RoleMember, actions.ScopeAdmin, time.Now().Add(time.Hour))
	stale := actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	event := m{"project": "shop", "provider": "gitea", "repo": "git.example.net/acme/shop", "number": 1, "action": "opened", "head_ref": "x", "head_sha": strings.Repeat("a", 40),
		"updated_at": "2026-03-01T00:00:00.000Z", "deliveries": []string{"id:11111111"}}
	for _, c := range []struct {
		name  string
		actor actions.Actor
		in    m
	}{
		{"previews.settings_set", token, form(nil)}, {"previews.settings_set", member, form(nil)}, {"previews.settings_set", stale, form(nil)},
		{"previews.hook_reset", token, m{"project": "shop"}}, {"previews.hook_reset", stale, m{"project": "shop"}},
		{"previews.settings_get", member, m{"project": "shop"}},
		{"previews.event", admin(), event}, {"previews.event", token, event},
		{"previews.event", actions.WebhookActor("hook:x", "other"), event},
	} {
		raw := jsonOf(c.in)
		if _, err := g.reg.Invoke(context.Background(), c.actor, c.name, json.RawMessage(raw), actions.Options{}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s for %v: %v", c.name, c.actor.Kind(), err)
		}
	}
}
