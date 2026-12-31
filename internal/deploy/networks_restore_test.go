package deploy

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// After a restore, an app that the backup does not know may still run on a network: the repair
// that runs by itself takes nothing away, and says the saved settings are not applied.
func TestAfterARestoreNoNetworkChangesByItselfWhileAnAppRunsOutside(t *testing.T) {
	st, web, db := isoStore(t)
	mustExec(t, st, `INSERT INTO meta(key, value) VALUES (?, '{"deploy":1000}')`, statebackup.OutsideKey)
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (1, 'back', 1, 'x')`)
	mustExec(t, st, `INSERT INTO network_members(network_id, service_id) VALUES (1, ?)`, db)
	mustExec(t, st, `UPDATE services SET network_rev = 1, network_applied_rev = 1 WHERE id = ?`, db)
	const unknown = 9999
	ops := &isoOps{services: []int64{db, unknown}, deploy: map[int64]int64{db: 3, unknown: 5},
		members: []agentops.NetworkMember{{Network: "x", Service: strconv.FormatInt(db, 10)}}}
	mustExec(t, st, `UPDATE services SET active_deploy_id = NULL WHERE id IN (?, ?)`, web, db)
	n := isoNets(st, ops)

	n.Repair(context.Background(), "")
	if len(ops.calls) != 0 {
		t.Fatalf("networks were changed: %v", ops.calls)
	}
	if !pendingNow(t, st, db) {
		t.Error("the page would still promise what was not applied")
	}

	// Its own container is outside as well: a start leaves it where it is.
	ctr := "c" + strconv.FormatInt(db, 10)
	if err := n.applyContainer(context.Background(), ops, nil, "0123456789abcdef0123456789abcdef", "", db, ctr, "", false); err != nil {
		t.Fatal(err)
	}
	if len(ops.calls) != 0 {
		t.Fatalf("an outside container was moved at its start: %v", ops.calls)
	}

	// A person's "Apply now" still works.
	if failed := n.Apply(context.Background(), "", []int64{db}); len(failed) != 0 || !slices.Contains(ops.calls, "connect "+ctr) {
		t.Fatalf("%v %v", failed, ops.calls)
	}

	// Once nothing runs outside, the repair works as always.
	ops.calls, ops.services, ops.deploy = nil, []int64{db}, map[int64]int64{db: 2000}
	n.Repair(context.Background(), "")
	if len(ops.calls) == 0 || pendingNow(t, st, db) {
		t.Errorf("not repaired: %v", ops.calls)
	}
}
