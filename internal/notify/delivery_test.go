package notify

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0018 N-3 (E18): alert delivery is a protected setting. A change that weakens it
// is announced loudly to every enabled channel BEFORE it applies, and the actions need a
// fresh two-factor code.

type announcer struct {
	mu      sync.Mutex
	g       *rig
	calls   []string
	details []string
	// seen is who was enabled, in the database, at the moment of each announcement.
	seen [][]string
	ok   bool
}

func (a *announcer) announce(ctx context.Context, title, detail string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, title)
	a.details = append(a.details, detail)
	chans, _ := a.g.ns.Enabled(ctx)
	var names []string
	for _, c := range chans {
		names = append(names, c.Name)
	}
	a.seen = append(a.seen, names)
	return a.ok
}

func deliveryRig(t *testing.T) (*rig, *announcer) {
	t.Helper()
	s, _ := tlsSender(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	g := newRig(t, s)
	a := &announcer{g: g, ok: true}
	g.ns.Announce = a.announce
	hook := map[string]any{"name": "ops", "kind": "webhook", "url": "https://hooks.example.com" + sentinelPath, "signing_key": sentinelKey}
	if _, err := g.call(t, "notify.set", hook); err != nil {
		t.Fatal(err)
	}
	tg := map[string]any{"name": "tg", "kind": "telegram", "bot_token": sentinelToken, "chat_id": "-100123"}
	if _, err := g.call(t, "notify.set", tg); err != nil {
		t.Fatal(err)
	}
	a.calls, a.seen = nil, nil // adding channels announced nothing
	return g, a
}

func TestAddingAndEnablingNeverAnnounces(t *testing.T) {
	g, a := deliveryRig(t)
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "keep_secret": true, "chat_id": "-100123", "disabled": true}); err != nil {
		t.Fatal(err)
	}
	if len(a.calls) != 1 { // disabling announces; enabling again must not
		t.Fatalf("calls %v", a.calls)
	}
	a.calls = nil
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "keep_secret": true, "chat_id": "-100123"}); err != nil {
		t.Fatal(err)
	}
	if len(a.calls) != 0 {
		t.Fatalf("switching a channel on announced: %v", a.calls)
	}
}

func TestChannelRemoveWeakensAndAlertsAllFirst(t *testing.T) {
	g, a := deliveryRig(t)
	if _, err := g.call(t, "notify.delete", map[string]any{"name": "ops"}); err != nil {
		t.Fatal(err)
	}
	if len(a.calls) != 1 || !strings.Contains(a.calls[0], "'ops' is being removed") {
		t.Fatalf("calls %v", a.calls)
	}
	// At the moment of the announcement the removed channel was still enabled, so it
	// received the message along with every other one.
	if got := strings.Join(a.seen[0], ","); got != "ops,tg" {
		t.Fatalf("enabled at announcement time: %q", got)
	}
	if chans, _ := g.ns.Enabled(context.Background()); len(chans) != 1 || chans[0].Name != "tg" {
		t.Fatalf("after: %+v", chans)
	}
	// A disabled channel delivers nothing: removing it announces nothing.
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "keep_secret": true, "chat_id": "-100123", "disabled": true}); err != nil {
		t.Fatal(err)
	}
	a.calls = nil
	if _, err := g.call(t, "notify.delete", map[string]any{"name": "tg"}); err != nil || len(a.calls) != 0 {
		t.Fatalf("%v %v", err, a.calls)
	}
}

func TestRetargetAlertsOldTarget(t *testing.T) {
	g, a := deliveryRig(t)
	set := func(url string) error {
		_, err := g.call(t, "notify.set", map[string]any{"name": "ops", "kind": "webhook", "url": url, "signing_key": sentinelKey})
		return err
	}
	if err := set("https://hooks.example.com/other"); err != nil {
		t.Fatal(err)
	}
	if len(a.calls) != 1 || !strings.Contains(a.calls[0], "another destination") {
		t.Fatalf("a new URL: %v", a.calls)
	}
	// The announcement read the channel before it changed: the old target.
	if got := strings.Join(a.seen[0], ","); got != "ops,tg" {
		t.Fatalf("seen %q", got)
	}
	// The same URL again (and a new signing key) is the same target: no alert.
	a.calls = nil
	if err := set("https://hooks.example.com/other"); err != nil || len(a.calls) != 0 {
		t.Fatalf("same target: %v %v", err, a.calls)
	}
	// Telegram: a new chat is a new target; keep_secret with the same chat is not.
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "keep_secret": true, "chat_id": "@other_room"}); err != nil || len(a.calls) != 1 {
		t.Fatalf("new chat: %v %v", err, a.calls)
	}
}

func TestDisableChannelWeakens(t *testing.T) {
	g, a := deliveryRig(t)
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "keep_secret": true, "chat_id": "-100123", "disabled": true}); err != nil {
		t.Fatal(err)
	}
	if len(a.calls) != 1 || !strings.Contains(a.calls[0], "'tg' is being disabled") {
		t.Fatalf("%v", a.calls)
	}
}

// The same values saved again, and recipients in another order, are the same target.
func TestLabelOrSecretOnlyIsSame(t *testing.T) {
	g, a := deliveryRig(t)
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "bot_token": sentinelToken, "chat_id": "-100123"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(t, "notify.set", map[string]any{"name": "ops", "kind": "webhook", "url": "https://hooks.example.com" + sentinelPath, "signing_key": sentinelKey}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "keep_secret": true, "chat_id": "-100123"}); err != nil {
		t.Fatal(err)
	}
	mail := map[string]any{"name": "mail", "kind": "email", "smtp_host": "smtp.example.com", "smtp_port": 587, "username": "u", "password": sentinelPass, "from": "a@example.com", "to": []string{"b@example.com", "c@example.com"}}
	if _, err := g.call(t, "notify.set", mail); err != nil {
		t.Fatal(err)
	}
	mail["to"] = []string{"c@example.com", "b@example.com"}
	if _, err := g.call(t, "notify.set", mail); err != nil {
		t.Fatal(err)
	}
	if len(a.calls) != 0 {
		t.Fatalf("an unchanged save announced: %v", a.calls)
	}
	mail["to"] = []string{"b@example.com"}
	if _, err := g.call(t, "notify.set", mail); err != nil || len(a.calls) != 1 {
		t.Fatalf("a recipient removed: %v %v", err, a.calls)
	}
}

// A new secret or other sign-in detail on an enabled channel can break it, so it is a
// weakening, announced first; the announcement goes out while the OLD secret is stored.
func TestSecretOrSMTPChangeIsRetargeting(t *testing.T) {
	g, a := deliveryRig(t)
	mail := func() map[string]any {
		return map[string]any{"name": "mail", "kind": "email", "smtp_host": "smtp.example.com", "smtp_port": 587, "username": "u", "password": sentinelPass, "from": "a@example.com", "to": []string{"b@example.com"}}
	}
	for _, in := range []map[string]any{mail(),
		{"name": "tg", "kind": "telegram", "bot_token": sentinelToken, "chat_id": "-100123"},
		{"name": "ops", "kind": "webhook", "url": "https://hooks.example.com" + sentinelPath, "signing_key": sentinelKey}} {
		if _, err := g.call(t, "notify.set", in); err != nil {
			t.Fatal(err)
		}
	}
	a.calls = nil
	changes := map[string]func(m map[string]any){
		"bot token":   nil,
		"signing key": nil,
		"port":        func(m map[string]any) { m["smtp_port"] = 465 },
		"username":    func(m map[string]any) { m["username"] = "v" },
		"from":        func(m map[string]any) { m["from"] = "z@example.com" },
		"password":    func(m map[string]any) { m["password"] = sentinelPass + "x" },
	}
	for name, f := range changes {
		a.calls = nil
		var err error
		switch name {
		case "bot token":
			_, err = g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "bot_token": "987654321:AAH-another-token-abcdefghijklmnopqrstuv", "chat_id": "-100123"})
		case "signing key":
			_, err = g.call(t, "notify.set", map[string]any{"name": "ops", "kind": "webhook", "url": "https://hooks.example.com" + sentinelPath, "signing_key": sentinelKey + "-rotated"})
		default:
			m := mail()
			f(m)
			_, err = g.call(t, "notify.set", m)
			_, _ = g.call(t, "notify.set", mail()) // back, for the next case (also announces)
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(a.calls) == 0 || !strings.Contains(a.calls[0], "another destination") {
			t.Errorf("%s change was not announced: %v", name, a.calls)
		}
	}
	// The announcement is sent while the old secret is still stored.
	a.calls = nil
	old, _ := g.ns.readChannel(context.Background(), g.st.R, "tg")
	asked := 0
	g.ns.Announce = func(ctx context.Context, title, detail string) bool {
		asked++
		cur, _ := g.ns.readChannel(ctx, g.st.R, "tg")
		if cur.secret.BotToken != old.secret.BotToken || old.secret.BotToken == "" {
			t.Error("the secret changed before the announcement")
		}
		return true
	}
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "bot_token": sentinelToken + "9", "chat_id": "-100123"}); err != nil {
		t.Fatal(err)
	}
	if asked != 1 {
		t.Errorf("announced %d times, want 1", asked)
	}
	g.ns.Announce = a.announce
	// A disabled channel that is edited: nothing was delivering, nothing to announce.
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "keep_secret": true, "chat_id": "-100123", "disabled": true}); err != nil {
		t.Fatal(err)
	}
	g.ns.Announce = func(context.Context, string, string) bool { t.Error("announced for a disabled channel"); return true }
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "bot_token": sentinelToken, "chat_id": "-100123", "disabled": true}); err != nil {
		t.Fatal(err)
	}
}

func TestNotifyWritesAreSensitive(t *testing.T) {
	g, _ := deliveryRig(t)
	for _, name := range []string{"notify.set", "notify.delete"} {
		info, ok := g.reg.Lookup(name)
		if !ok || !info.Sensitive {
			t.Errorf("%s: sensitive=%v", name, info.Sensitive)
		}
	}
	// Without a fresh code, a signed-in session is refused and nothing changes.
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Hour))
	_, err := g.reg.Invoke(context.Background(), stale, "notify.delete", []byte(`{"name":"ops"}`), actions.Options{})
	var de *actions.DeniedError
	if !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Fatalf("stale session: %v", err)
	}
	if chans, _ := g.ns.Enabled(context.Background()); len(chans) != 2 {
		t.Fatalf("a refused delete changed the channels: %d", len(chans))
	}
}

// Tokens and MCP clients can no longer change channels (a breaking change, in the CHANGELOG).
func TestTokensAndMCPRefusedForChannelAndTaskWrites(t *testing.T) {
	g, _ := deliveryRig(t)
	for name, actor := range map[string]actions.Actor{"token": actions.TokenActor("t1", actions.RoleAdmin, actions.ScopeAdmin), "mcp": actions.MCPActor("m1", actions.RoleAdmin)} {
		for _, call := range []struct{ action, body string }{
			{"notify.set", `{"name":"ops","kind":"webhook","keep_secret":true}`},
			{"notify.delete", `{"name":"ops"}`},
		} {
			_, err := g.reg.Invoke(context.Background(), actor, call.action, []byte(call.body), actions.Options{})
			if !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s %s: %v", name, call.action, err)
			}
		}
	}
	if chans, _ := g.ns.Enabled(context.Background()); len(chans) != 2 {
		t.Fatalf("channels changed: %d", len(chans))
	}
}

func TestFailedPreAlertDoesNotBlockRemoval(t *testing.T) {
	g, a := deliveryRig(t)
	a.ok = false // every channel refused the announcement
	if _, err := g.call(t, "notify.delete", map[string]any{"name": "ops"}); err != nil {
		t.Fatalf("a broken channel must stay removable: %v", err)
	}
	if chans, _ := g.ns.Enabled(context.Background()); len(chans) != 1 {
		t.Fatalf("not removed: %d", len(chans))
	}
}

func TestChangedMeanwhileRefused(t *testing.T) {
	g, a := deliveryRig(t)
	// Between the check and the write, another admin retargets the channel.
	g.ns.beforeWrite = func() {
		if _, err := g.st.W.Exec(`UPDATE notify_channels SET updated_at = updated_at + 5 WHERE name = 'ops'`); err != nil {
			t.Error(err)
		}
	}
	_, err := g.call(t, "notify.delete", map[string]any{"name": "ops"})
	if err == nil || !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "changed meanwhile") {
		t.Fatalf("delete: %v", err)
	}
	if chans, _ := g.ns.Enabled(context.Background()); len(chans) != 2 {
		t.Fatalf("the delete was applied: %d", len(chans))
	}
	if len(a.calls) != 1 {
		t.Fatalf("calls %v", a.calls)
	}
	_, err = g.call(t, "notify.set", map[string]any{"name": "ops", "kind": "webhook", "url": "https://hooks.example.com/x", "signing_key": sentinelKey})
	if err == nil || !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("set: %v", err)
	}
	// A change that turns a harmless write into a weakening is never applied unannounced:
	// the channel is disabled behind the check's back, then "set" tries to retarget it.
	g.ns.beforeWrite = nil
	if _, err := g.st.W.Exec(`UPDATE notify_channels SET enabled = 0 WHERE name = 'tg'`); err != nil {
		t.Fatal(err)
	}
	g.ns.beforeWrite = func() {
		_, _ = g.st.W.Exec(`UPDATE notify_channels SET enabled = 1, updated_at = updated_at + 9 WHERE name = 'tg'`)
	}
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "keep_secret": true, "chat_id": "@somewhere_else"}); err == nil {
		t.Fatal("an unannounced weakening was applied")
	}
}

func TestChannelWritesStillKeepSecretsOut(t *testing.T) {
	g, a := deliveryRig(t)
	_, _ = g.call(t, "notify.delete", map[string]any{"name": "ops"})
	for _, c := range append(a.calls, a.details...) {
		for _, sec := range []string{sentinelKey, sentinelToken, "SECRET-PATH-SENTINEL", "hooks.example.com"} {
			if strings.Contains(c, sec) {
				t.Fatalf("the announcement names %q", sec)
			}
		}
	}
}

// Making channel and task writes Sensitive refuses tokens, MCP and webhooks that used to
// call them: the CHANGELOG must say so.
func TestChangelogAnnouncesTheBreakingChange(t *testing.T) {
	b, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Breaking: notification channels and housekeeping task switches can now be changed only from a signed-in session with a fresh two-factor code",
		"`notify.set`, `notify.delete` and `housekeeping.set_task`", "`mfa_required`"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("CHANGELOG.md lacks %q", want)
		}
	}
}
