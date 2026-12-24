package jobs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestVolumeJobKindsAreLongAndListedInPick(t *testing.T) {
	for _, k := range []string{KindVolumeBackup, KindVolumeBackupScheduled, KindVolumeRestore, KindDataDeploy} {
		if !slices.Contains(LongKinds, k) || !strings.Contains(longKindsSQL(), "'"+k+"'") {
			t.Errorf("%s is not a long kind in both lists", k)
		}
		if IsSystemKind(k) {
			t.Errorf("%s is not a system kind", k)
		}
	}
}

func TestVolumeJobsHoldTheServiceAndOneLongSlot(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.service(t, "a"), e.service(t, "b")
	enqueue := func(kind string, svc int64) (int64, error) {
		return e.js.Enqueue(ctx, NewJob{Kind: kind, LockKey: LockKey(svc), Actor: testActor, Payload: []byte(`{}`), TimeoutS: 60})
	}
	first, err := enqueue(KindVolumeBackup, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enqueue(KindVolumeRestore, b); err != nil {
		t.Fatal(err)
	}
	if _, err := e.js.Enqueue(ctx, NewJob{Kind: KindVolumeBackup, LockKey: RestoreTestLockKey, Actor: testActor, Payload: []byte(`{}`), TimeoutS: 60}); err == nil {
		t.Error("a volume backup without a service lock key was queued")
	}
	// data_deploy is queued with its deploy row (step 0b), never by itself.
	if _, err := enqueue(KindDataDeploy, a); err == nil {
		t.Error("data_deploy was queued as a plain job")
	}
	j, ok, err := e.js.Pick(ctx, "boot")
	if err != nil || !ok || j.ID != first {
		t.Fatal(j, ok, err)
	}
	if j, ok, _ := e.js.Pick(ctx, "boot"); ok {
		t.Fatalf("a second long job ran beside the first: %+v", j)
	}
}

func TestScheduledVolumeBackupsAreOnePerServiceAndVolume(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	svc := e.service(t, "a")
	at := time.Now().Add(time.Hour).Truncate(time.Millisecond).UTC()
	if _, _, err := e.js.EnqueueScheduledBackup(ctx, svc, at); err != nil {
		t.Fatal(err)
	}
	one, ins, err := e.js.EnqueueScheduledVolumeBackup(ctx, svc, "data", at)
	if err != nil || !ins {
		t.Fatal(ins, err)
	}
	if _, ins, err = e.js.EnqueueScheduledVolumeBackup(ctx, svc, "uploads", at); err != nil || !ins {
		t.Fatal(ins, err)
	}
	later := at.Add(time.Hour)
	again, ins, err := e.js.EnqueueScheduledVolumeBackup(ctx, svc, "data", later)
	if err != nil || ins || again != one {
		t.Fatal(again, ins, err)
	}
	due := func(volume string) (time.Time, bool) {
		d, ok, err := e.js.QueuedScheduledVolumeBackup(ctx, svc, volume)
		if err != nil {
			t.Fatal(err)
		}
		return d, ok
	}
	if d, ok := due("data"); !ok || !d.Equal(later) {
		t.Fatal(d, ok)
	}
	if err := e.js.DropScheduledVolumeBackup(ctx, svc, "data"); err != nil {
		t.Fatal(err)
	}
	if _, ok := due("data"); ok {
		t.Error("data is still queued")
	}
	if d, ok := due("uploads"); !ok || !d.Equal(at) {
		t.Error("uploads lost its run", d, ok)
	}
	if _, ok, _ := e.js.QueuedScheduledBackup(ctx, svc); !ok {
		t.Error("the dump schedule lost its run")
	}
	if _, _, err := e.js.EnqueueScheduledVolumeBackup(ctx, svc, "", at); err == nil {
		t.Error("no volume name was accepted")
	}
}

// Every long kind shares the one slot Pick gives them (netdata_refresh was missing).
func TestEveryLongKindIsInPick(t *testing.T) {
	for _, k := range LongKinds {
		if !strings.Contains(longKindsSQL(), "'"+k+"'") {
			t.Errorf("%s is not in longKindsSQL", k)
		}
	}
}
