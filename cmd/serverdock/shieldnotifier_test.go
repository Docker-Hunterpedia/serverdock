package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type recSender struct {
	mu   sync.Mutex
	sent []notify.Message
}

func (r *recSender) Enabled(context.Context) ([]notify.Channel, error) {
	return []notify.Channel{{ID: 1, Name: "ops", Kind: notify.KindWebhook, Sealed: true}}, nil
}
func (r *recSender) SendTo(_ context.Context, _ notify.Channel, m notify.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, m)
	return nil
}

// ShieldDock's urgency (plan 0018 E5): a quiet episode is sent silently, a reverted trial
// is held for the digest, an escalation goes out loud under its own key, and anything
// else is loud.
func TestShieldNotifierUrgency(t *testing.T) {
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	snd := &recSender{}
	eng := &alerts.Engine{DB: st, Sender: snd}
	defer eng.Close()
	n := shieldNotifier(eng)
	ctx := context.Background()
	at := time.Unix(1_800_000_000, 0)
	ep := func(source string, quiet bool) shield.Episode {
		return shield.Episode{Source: source, Key: "k", Title: source, OpenedAt: at, Quiet: quiet}
	}
	n(ctx, shield.Transition{Episode: ep(shield.SourceSignInSurge, true), Opened: true})
	n(ctx, shield.Transition{Episode: ep(shield.SourceAllowlistReverted, false), Opened: true})
	n(ctx, shield.Transition{Episode: ep(shield.SourceHostCheck, false), Opened: true})
	n(ctx, shield.Transition{Episode: ep(shield.SourceProtectionWeakened, false), Escalated: true})
	eng.Wait()
	byKey := map[string]notify.Message{}
	for _, m := range snd.sent {
		byKey[m.Title] = m
	}
	if m := byKey["ShieldDock: "+shield.SourceSignInSurge]; !m.Quiet {
		t.Errorf("the surge must be sent quiet: %+v", snd.sent)
	}
	if _, ok := byKey["ShieldDock: "+shield.SourceAllowlistReverted]; ok {
		t.Error("a reverted trial is handled: it must not be sent on its own")
	}
	if m, ok := byKey["ShieldDock: "+shield.SourceHostCheck]; !ok || m.Quiet {
		t.Errorf("a host check is loud: %+v", snd.sent)
	}
	if m, ok := byKey["ShieldDock: "+shield.SourceProtectionWeakened]; !ok || m.Quiet {
		t.Errorf("an escalation is loud: %+v", snd.sent)
	}
	var state string
	if err := st.R.QueryRow(`SELECT send_state FROM alerts WHERE key LIKE 'shield:allowlist_reverted:%'`).Scan(&state); err != nil || state != "digest" {
		t.Errorf("reverted row: %q %v", state, err)
	}
	var esc int
	_ = st.R.QueryRow(`SELECT count(*) FROM alerts WHERE key LIKE '%:escalated'`).Scan(&esc)
	if esc != 1 {
		t.Errorf("escalation rows %d", esc)
	}
}
