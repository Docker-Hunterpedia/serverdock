package main

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type sentAlerts struct{ texts []string }

func (s *sentAlerts) Enabled(context.Context) ([]notify.Channel, error) {
	return []notify.Channel{{Name: "ops"}}, nil
}

func (s *sentAlerts) SendTo(_ context.Context, _ notify.Channel, m notify.Message) error {
	s.texts = append(s.texts, m.Text)
	return nil
}

// Two people events within the hour are two alerts, also for the same person.
func TestEveryJoinAndPromotionIsSent(t *testing.T) {
	st, err := store.Open(context.Background(), newData(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sent := &sentAlerts{}
	eng := &alerts.Engine{DB: st, Sender: sent}
	t.Cleanup(eng.Close)
	for _, tell := range []func(int64, string){joinedAlert(eng), promotedAlert(eng), func(int64, string) { panelRecordsAlert(eng) }} {
		sent.texts = nil
		tell(2, "mo")
		tell(2, "mo")
		eng.Wait()
		if len(sent.texts) != 2 {
			t.Errorf("sent %q", sent.texts)
		}
	}
}
