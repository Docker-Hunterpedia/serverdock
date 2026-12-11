package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestAutoUpdateEnqueueStoresTheSystemActorAndNothingElse(t *testing.T) {
	e := newEnv(t)
	svc := e.service(t, "web")
	out, err := e.js.EnqueueAutoUpdateDeploy(context.Background(), NewAutoUpdateDeploy{ServiceID: svc, Snapshot: json.RawMessage(`{"v":1}`), Settings: settings()})
	if err != nil {
		t.Fatal(err)
	}
	var kind, ak, aid, blob, jk string
	if err := e.st.R.QueryRow(`SELECT d.kind, d.actor_kind, d.actor_id, j.actor_blob, j.kind FROM deploys d JOIN jobs j ON j.id = d.job_id WHERE d.id = ?`, out.DeployID).
		Scan(&kind, &ak, &aid, &blob, &jk); err != nil {
		t.Fatal(err)
	}
	if kind != "auto_update" || ak != "system" || aid != "system" || blob != SystemActorBlob || jk != KindDeploy || out.Number != 1 {
		t.Fatalf("%s %s %s %s %s", kind, ak, aid, blob, jk)
	}
}

// TestOrdinaryEnqueueRefusesTheSystemActor pins that the one system path is the only one.
func TestOrdinaryEnqueueRefusesTheSystemActor(t *testing.T) {
	e := newEnv(t)
	svc := e.service(t, "web")
	sys := Actor{Kind: "system", ID: "system", Blob: SystemActorBlob}
	d := deploy(svc)
	d.Actor = sys
	if _, err := e.js.EnqueueDeploy(context.Background(), d); !errors.Is(err, ErrSystemActor) {
		t.Fatalf("EnqueueDeploy: %v", err)
	}
	if _, err := e.js.EnqueueDelete(context.Background(), NewDelete{ServiceID: svc, Target: "p/web", Actor: sys}); !errors.Is(err, ErrSystemActor) {
		t.Fatalf("EnqueueDelete: %v", err)
	}
	if _, err := e.js.Enqueue(context.Background(), NewJob{Kind: KindRestart, LockKey: LockKey(svc), Actor: sys, Payload: json.RawMessage(`{}`), TimeoutS: 60}); !errors.Is(err, ErrSystemActor) {
		t.Fatalf("Enqueue: %v", err)
	}
}

func TestAutoUpdateEnqueueNeverSupersedesAndRefusesBusyAndDeleting(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	svc := e.service(t, "web")
	n := NewAutoUpdateDeploy{ServiceID: svc, Snapshot: json.RawMessage(`{"v":1}`), Settings: settings()}
	human, err := e.js.EnqueueDeploy(ctx, deploy(svc))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.js.EnqueueAutoUpdateDeploy(ctx, n); !errors.Is(err, ErrServiceBusy) {
		t.Fatalf("queued human deploy: %v", err)
	}
	e.exec(t, `UPDATE jobs SET state = 'running', boot_id = 'b' WHERE id = ?`, human.JobID)
	if _, err := e.js.EnqueueAutoUpdateDeploy(ctx, n); !errors.Is(err, ErrServiceBusy) {
		t.Fatalf("running human deploy: %v", err)
	}
	var st string
	e.st.R.QueryRow(`SELECT state FROM jobs WHERE id = ?`, human.JobID).Scan(&st)
	if st != "running" {
		t.Fatalf("the human job was touched: %s", st)
	}
	e.exec(t, `UPDATE jobs SET state = 'succeeded', finished_at = 'x' WHERE id = ?`, human.JobID)
	e.exec(t, `UPDATE deploys SET status = 'succeeded' WHERE id = ?`, human.DeployID)
	if _, err := e.js.EnqueueAutoUpdateDeploy(ctx, n); err != nil {
		t.Fatalf("idle service: %v", err)
	}
	// A pending delete refuses it.
	other := e.service(t, "api")
	if _, err := e.js.EnqueueDelete(ctx, NewDelete{ServiceID: other, Target: "p/api", Actor: testActor}); err != nil {
		t.Fatal(err)
	}
	n.ServiceID = other
	if _, err := e.js.EnqueueAutoUpdateDeploy(ctx, n); !errors.Is(err, ErrServiceDeleting) {
		t.Fatalf("pending delete: %v", err)
	}
}
