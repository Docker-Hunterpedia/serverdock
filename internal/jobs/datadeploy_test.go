package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// A data deploy and the work that would run on or change the data refuse each other; a backup
// waits for its turn, a delete wins.
func TestDataDeployAndOtherWorkRefuseEachOther(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	svc := e.service(t, "db")
	snap := json.RawMessage(`{"strategy":"stop_first","switch":{"reason":"restore"}}`)
	actor := testActor
	data := func() error {
		_, err := e.js.EnqueueDataDeploy(ctx, NewDataDeploy{ServiceID: svc, Snapshot: snap, Actor: actor})
		return err
	}
	work := func(kind string) error {
		_, err := e.js.Enqueue(ctx, NewJob{Kind: kind, LockKey: LockKey(svc), Actor: actor, Payload: json.RawMessage(`{}`), TimeoutS: 60})
		return err
	}
	for _, kind := range []string{KindRestart, KindBuild, KindRestore, KindVolumeRestore} {
		e.exec(t, `DELETE FROM jobs`)
		if err := work(kind); err != nil {
			t.Fatal(kind, err)
		}
		if err := data(); !errors.Is(err, ErrServiceBusy) {
			t.Fatal("a data deploy beside", kind, err)
		}
	}
	e.exec(t, `DELETE FROM jobs`)
	if err := data(); err != nil {
		t.Fatal(err)
	}
	if err := data(); !errors.Is(err, ErrServiceBusy) {
		t.Fatal("two data deploys:", err)
	}
	for _, kind := range []string{KindRestart, KindBuild, KindRestore, KindVolumeRestore} {
		if err := work(kind); !errors.Is(err, ErrDataSwitching) {
			t.Fatal(kind, "beside a data deploy:", err)
		}
	}
	if _, err := e.js.EnqueueDeploy(ctx, NewDeploy{ServiceID: svc, Kind: "deploy", Snapshot: json.RawMessage(`{}`),
		Settings: Settings{Strategy: StrategyStopFirst, HealthTimeoutS: 60, DrainS: 10, StopGraceS: 10}, Actor: actor}); !errors.Is(err, ErrDataSwitching) {
		t.Fatal("a deploy beside a data deploy:", err)
	}
	var queued int
	if err := e.st.R.QueryRow(`SELECT COUNT(*) FROM deploys WHERE status = 'queued'`).Scan(&queued); err != nil || queued != 1 {
		t.Fatal("the waiting data deploy was superseded:", queued, err)
	}
	if err := work(KindVolumeBackup); err != nil {
		t.Fatal("a backup waits:", err)
	}
}
