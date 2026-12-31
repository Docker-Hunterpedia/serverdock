package notify

import (
	"context"
	"testing"
)

// Plan 0067: the "deploy starts and how it ends" switch is off until asked for, is part
// of the complete set that notify.set takes, and changing it announces nothing.
func TestTheDeploysSwitchIsOffUntilAsked(t *testing.T) {
	g, a := deliveryRig(t)
	on := func() (stored, listed bool) {
		t.Helper()
		chans, err := g.ns.Enabled(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		out, err := g.call(t, "notify.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range chans {
			if c.Name == "tg" {
				stored = c.Deploys
			}
		}
		for _, c := range out.(ListOut).Channels {
			if c.Name == "tg" {
				listed = c.Deploys
			}
		}
		return stored, listed
	}
	if s, l := on(); s || l {
		t.Fatal("a new channel is on")
	}
	tg := map[string]any{"name": "tg", "kind": "telegram", "keep_secret": true, "chat_id": "-100123", "deploys": true}
	if _, err := g.call(t, "notify.set", tg); err != nil {
		t.Fatal(err)
	}
	if s, l := on(); !s || !l {
		t.Fatalf("after turning it on: stored %v, listed %v", s, l)
	}
	delete(tg, "deploys")
	if _, err := g.call(t, "notify.set", tg); err != nil {
		t.Fatal(err)
	}
	if s, l := on(); s || l {
		t.Fatal("left out means off")
	}
	if len(a.calls) != 0 {
		t.Fatalf("announced: %v", a.calls)
	}
}
