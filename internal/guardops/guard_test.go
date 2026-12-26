package guardops

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

func TestGuardReadAndUnban(t *testing.T) {
	a := start(t, t.TempDir())
	a.doPut(t, 3, &edgepolicy.Policy{Version: 1, VisitorPerMin: 10, VisitorBurst: 10})
	got := a.doRead(t)
	// The first page says what the server has of the network data; none here.
	if got.Data == nil || got.Data.Country != "" || len(got.Policies) != 1 || len(got.Bans) != 0 || got.Next != "" {
		t.Fatalf("%+v", got)
	}
	out, err := a.read(context.Background(), json.RawMessage(`{"cursor":"`+edgepolicy.BanKey{Service: 3, Address: "93.0.0.1/32"}.Cursor()+`"}`), nil)
	if err != nil || out.(edgepolicy.ReadResult).Data != nil {
		t.Fatalf("a later page: %+v %v", out, err)
	}
	unban := func(raw string) error {
		_, err := a.unban(context.Background(), json.RawMessage(raw), nil)
		return err
	}
	// Removing what is not there is not an error; bad arguments are.
	if err := unban(`{"service":3,"address":"93.0.0.1/32"}`); err != nil {
		t.Error(err)
	}
	for _, raw := range []string{`{"service":0,"address":"93.0.0.1/32"}`, `{"service":3,"address":"x"}`, `{"service":3,"address":"93.0.0.1/8"}`, `{`, `{"servce":3}`} {
		if unban(raw) == nil {
			t.Errorf("%s was taken", raw)
		}
	}
	if _, err := a.read(context.Background(), json.RawMessage(`{"cursor":"!"}`), nil); err == nil {
		t.Error("a bad cursor was taken")
	}
}

// A disk that hangs under guard_read keeps no policy out.
func TestAHungDiskBlocksNoPut(t *testing.T) {
	a := start(t, t.TempDir())
	reading, release := make(chan struct{}), make(chan struct{})
	old := netHashes
	netHashes = func(string) *edgepolicy.NetData { close(reading); <-release; return nil }
	defer func() { netHashes = old }()
	read := make(chan struct{})
	go func() { defer close(read); _, _ = a.read(context.Background(), nil, nil) }()
	<-reading
	put := make(chan struct{})
	go func() {
		defer close(put)
		a.doPut(t, 3, &edgepolicy.Policy{Version: 1, AttackUntil: time.Now().Add(time.Hour).Unix()})
	}()
	select {
	case <-put:
	case <-time.After(10 * time.Second):
		t.Error("guard_put waits for guard_read's disk")
	}
	close(release)
	<-read
	<-put
}
