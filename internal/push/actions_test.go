package push

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
)

type actionRig struct {
	*notifierRig
	reg *actions.Registry
}

func newActionRig(t *testing.T) *actionRig {
	t.Helper()
	g := &actionRig{notifierRig: newNotifierRig(t, func(path string, w http.ResponseWriter) {
		w.WriteHeader(map[bool]int{true: 410, false: 201}[strings.HasSuffix(path, "gone")])
	})}
	quiet := slog.New(slog.DiscardHandler)
	sink, err := audit.New(g.n.DB, quiet)
	if err != nil {
		t.Fatal(err)
	}
	g.reg = actions.New(sink, quiet)
	RegisterActions(g.reg, g.n)
	return g
}

// who is a signed-in person on the panel's address; fresh: with a fresh code.
func who(user int, session, host string, fresh bool) actions.Actor {
	role, scope := actions.RoleAdmin, actions.ScopeAdmin
	if user != 1 {
		role, scope = actions.RoleMember, actions.ScopeWrite
	}
	var until time.Time
	if fresh {
		until = time.Now().Add(time.Hour)
	}
	return actions.UserSessionActor(fmt.Sprint(user), session, role, scope, until).WithRequestHost(host)
}

const panel = "panel.example.com"

// call makes sure the caller's session exists, as it does when the API lets a request in.
func (g *actionRig) call(a actions.Actor, name string, in any) (any, error) {
	if a.SessionID() != "" {
		if _, err := g.n.DB.W.Exec(`DELETE FROM sessions WHERE public_id = ?`, a.SessionID()); err != nil {
			return nil, err
		}
		if _, err := g.n.DB.W.Exec(`INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
			VALUES (randomblob(32), ?, ?, 0, 0, 0, 0, 0, '', '')`, a.SessionID(), a.ID()); err != nil {
			return nil, err
		}
	}
	return g.invoke(a, name, in)
}

func (g *actionRig) invoke(a actions.Actor, name string, in any) (any, error) {
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), a, name, raw, actions.Options{})
	return res.Out, err
}

func subscribeIn(path, label string) map[string]any {
	return map[string]any{"label": label, "subscription": map[string]string{"endpoint": "https://fcm.googleapis.com/SECRET-PATH/" + path, "p256dh": rfcUAPublic, "auth": rfcAuth}}
}

func (g *actionRig) subscribeAs(t *testing.T, user int, path string) string {
	t.Helper()
	out, err := g.call(who(user, "s1", panel, true), "push.subscribe", subscribeIn(path, path))
	if err != nil {
		t.Fatal(err)
	}
	return out.(DeviceOut).ID
}

func (g *actionRig) value(t *testing.T, q string, args ...any) string {
	t.Helper()
	var v sql.NullString
	if err := g.n.DB.R.QueryRow(q, args...).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v.String
}

func TestSubscribeNeedsACodeAndRecordsNoSecret(t *testing.T) {
	g := newActionRig(t)
	if _, err := g.call(who(1, "s1", panel, false), "push.subscribe", subscribeIn("a", "phone")); !errors.Is(err, actions.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := g.call(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), "push.devices", map[string]any{}); !errors.Is(err, actions.ErrDenied) {
		t.Fatal("a token may list devices", err)
	}
	id := g.subscribeAs(t, 1, "a")
	// A second try with the same secrets in an input that is refused.
	_, err := g.call(who(1, "s1", "", true), "push.subscribe", subscribeIn("b", "phone"))
	if err == nil || strings.Contains(err.Error(), "SECRET-PATH") {
		t.Fatal(err)
	}
	var rows string
	rows = g.value(t, `SELECT group_concat(ifnull(args_json, '') || ifnull(target, '') || ifnull(error, ''), ' ') FROM audit_log`)
	for _, secret := range []string{"SECRET-PATH", rfcUAPublic, rfcAuth} {
		if strings.Contains(rows, secret) {
			t.Fatal("the audit log holds a part of the subscription:", rows)
		}
	}
	got := g.value(t, `SELECT user_id || ' ' || session_ref || ' ' || provider || ' ' || origin || ' ' || label || ' ' || show_names FROM push_subscriptions WHERE public_id = ?`, id)
	if got != "1 s1 google https://panel.example.com a 0" {
		t.Fatal(got)
	}
	if sealed := g.value(t, `SELECT sub_enc FROM push_subscriptions`); strings.Contains(sealed, "SECRET-PATH") {
		t.Fatal("not sealed")
	}
}

func TestLimitsOfDevices(t *testing.T) {
	g := newActionRig(t)
	for i := range perPerson {
		g.subscribeAs(t, 1, fmt.Sprint("d", i))
	}
	if _, err := g.call(who(1, "s1", panel, true), "push.subscribe", subscribeIn("more", "x")); err == nil || !strings.Contains(err.Error(), "remove one first") {
		t.Fatal(err)
	}
	// The same browser again is not one more.
	g.subscribeAs(t, 1, "d0")
	for u := 3; u <= 6; u++ {
		g.exec(t, `INSERT INTO users(id, username, scope, created_at) VALUES (?, ?, 'write', 0)`, u, fmt.Sprint("u", u))
		for i := range perPerson {
			g.subscribeAs(t, u, fmt.Sprint(u, "-", i))
		}
	}
	if _, err := g.call(who(2, "s1", panel, true), "push.subscribe", subscribeIn("51st", "x")); err == nil || !strings.Contains(err.Error(), "the most it can") {
		t.Fatal(err)
	}
}

func TestConfirm(t *testing.T) {
	g := newActionRig(t)
	id := g.subscribeAs(t, 1, "a")
	endpoint := map[string]string{"endpoint": "https://fcm.googleapis.com/SECRET-PATH/a"}
	confirm := func(a actions.Actor) ConfirmOut {
		t.Helper()
		out, err := g.call(a, "push.confirm", endpoint)
		if err != nil {
			t.Fatal(err)
		}
		return out.(ConfirmOut)
	}
	if o := confirm(who(1, "s2", panel, false)); o != (ConfirmOut{StateOn, id}) || g.value(t, `SELECT session_ref FROM push_subscriptions`) != "s2" {
		t.Fatal(o)
	}
	if o := confirm(who(1, "s2", "new.example.com", false)); o.State != StateMoved {
		t.Fatal(o)
	}
	// Somebody else in the same browser, long after the session of the first one is gone
	// (no row of it exists): the subscription is deleted.
	if o := confirm(who(2, "s9", panel, false)); o != (ConfirmOut{State: StateOff}) || g.value(t, `SELECT count(*) FROM push_subscriptions`) != "0" {
		t.Fatal(o)
	}
	if o := confirm(who(2, "s9", panel, false)); o.State != StateOff {
		t.Fatal(o)
	}
}

func TestOwnDevicesOnly(t *testing.T) {
	g := newActionRig(t)
	id, other := g.subscribeAs(t, 1, "a"), who(2, "s", panel, true)
	mine := who(1, "s1", panel, false)
	for name, in := range map[string]any{"push.update": map[string]any{"id": id, "label": "x"}, "push.remove": DeviceRef{id}, "push.test": DeviceRef{id}} {
		if _, err := g.call(other, name, in); err == nil || !strings.Contains(err.Error(), "no such device") {
			t.Error(name, err)
		}
	}
	list := func(a actions.Actor) DevicesOut {
		t.Helper()
		out, err := g.call(a, "push.devices", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		return out.(DevicesOut)
	}
	if o := list(other); len(o.Devices) != 0 || o.PublicKey == "" {
		t.Fatalf("%+v", o)
	}
	if _, err := g.call(mine, "push.update", map[string]any{"id": id, "show_names": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(mine, "push.update", map[string]any{"id": id, "label": "  Phone "}); err != nil {
		t.Fatal(err)
	}
	out, err := g.call(mine, "push.test", DeviceRef{id})
	if err != nil || out.(TestOut).Outcome != "accepted" || strings.Join(g.got, "") != "SECRET-PATH/a: This is a test from ServerDock." {
		t.Fatal(out, err, g.got)
	}
	o := list(who(1, "s1", "new.example.com", false))
	d := o.Devices[0]
	if len(o.Devices) != 1 || d.Label != "Phone" || !d.ShowNames || !d.Moved || d.LastOKAt == nil || d.LastError != "" {
		t.Fatalf("%+v", d)
	}
	if _, err := g.call(mine, "push.remove", DeviceRef{id}); err != nil || len(list(mine).Devices) != 0 {
		t.Fatal(err)
	}
	// A test of a device whose service says it is over removes it.
	gone := g.subscribeAs(t, 1, "gone")
	if out, err := g.call(mine, "push.test", DeviceRef{gone}); err != nil || out.(TestOut).Outcome != "gone" || len(list(mine).Devices) != 0 {
		t.Fatal(out, err)
	}
}

// A request whose session ended after it was let in stores nothing.
func TestAnEndedSessionStoresNothing(t *testing.T) {
	g := newActionRig(t)
	g.subscribeAs(t, 1, "a")
	g.exec(t, `DELETE FROM sessions`)
	for name, in := range map[string]any{"push.subscribe": subscribeIn("b", "b"), "push.confirm": map[string]string{"endpoint": "https://fcm.googleapis.com/SECRET-PATH/a"}} {
		if _, err := g.invoke(who(1, "ended", panel, true), name, in); err == nil || !strings.Contains(err.Error(), "session has ended") {
			t.Error(name, err)
		}
	}
	if n := g.value(t, `SELECT count(*) || ' ' || max(session_ref) FROM push_subscriptions`); n != "1 s1" {
		t.Fatal(n)
	}
}

func TestConfirmIsRecordedOnlyWhenItChangesSomething(t *testing.T) {
	g := newActionRig(t)
	id := g.subscribeAs(t, 1, "a")
	endpoint := map[string]string{"endpoint": "https://fcm.googleapis.com/SECRET-PATH/a"}
	rows := func() string {
		return g.value(t, `SELECT count(*) FROM audit_log WHERE action = 'push.confirm' AND phase = 'intent'`)
	}
	for range 3 {
		out, err := g.call(who(1, "s1", panel, false), "push.confirm", endpoint)
		if err != nil || out.(ConfirmOut) != (ConfirmOut{StateOn, id}) {
			t.Fatal(out, err)
		}
	}
	if rows() != "0" {
		t.Fatal("a confirm that changed nothing was recorded", rows())
	}
	if _, err := g.call(who(1, "s2", panel, false), "push.confirm", endpoint); err != nil || rows() != "1" {
		t.Fatal(rows(), err)
	}
}

func TestTestsAreLimited(t *testing.T) {
	g := newActionRig(t)
	id := g.subscribeAs(t, 1, "a")
	for range testsPerMinute {
		if _, err := g.call(who(1, "s1", panel, false), "push.test", DeviceRef{id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.call(who(1, "s1", panel, false), "push.test", DeviceRef{id}); !errors.Is(err, actions.ErrRateLimited) {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.at = g.at.Add(time.Minute)
	g.mu.Unlock()
	if _, err := g.call(who(1, "s1", panel, false), "push.test", DeviceRef{id}); err != nil {
		t.Fatal(err)
	}
}

func TestAKeyProblemIsOneOfTheFixedSentences(t *testing.T) {
	g := newActionRig(t)
	g.exec(t, `DROP TABLE push_keys`)
	out, err := g.call(who(1, "s1", panel, false), "push.devices", map[string]any{})
	if err != nil || out.(DevicesOut).KeyProblem != "the push key could not be read" {
		t.Fatal(out, err)
	}
}
