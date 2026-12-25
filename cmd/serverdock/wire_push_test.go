package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/push"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

// The wiring gives the alerts their phones: a device's row is written by an alert. Its
// sealed value is unreadable here, so nothing leaves this machine.
func TestWirePushGivesTheAlertsTheirPhones(t *testing.T) {
	st := storetest.Open(t)
	box, err := secretbox.New(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := push.EnsureKey(context.Background(), st, box, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO users(id, username, scope, created_at) VALUES (1, 'ada', 'admin', 0)`,
		`INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, created_at)
			VALUES ('aaaaaaaaaaaaaaaaaaaaaaaa', 1, 's', zeroblob(32), x'00', 'google', 'https://panel.example.com', 'phone', 0)`,
	} {
		if _, err := st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	e := &alerts.Engine{DB: st, Sender: noSender{}}
	t.Cleanup(e.Close)
	wirePush(&tracks{}, trackDeps{DB: st, Box: box, Alerts: e, PanelHosts: []string{"panel.example.com"}, Outbound: func(context.Context) netpolicy.Policy { return netpolicy.Policy{} }})
	e.Raise(alerts.Alert{Key: "disk_low:1", Kind: alerts.KindDiskLow, Title: "Disk low"})
	e.Wait()
	var state, lastError string
	if err := st.R.QueryRow(`SELECT a.send_state, s.last_error FROM alerts a, push_subscriptions s`).Scan(&state, &lastError); err != nil || state != alerts.SendFailed || lastError != "refused" {
		t.Fatal(state, lastError, err)
	}
}
