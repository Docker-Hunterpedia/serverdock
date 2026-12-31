package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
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

	changes := func() []string {
		return slices.DeleteFunc(slices.Clone(ops.calls), func(c string) bool { return strings.HasPrefix(c, agentops.PhaseRead+" ") })
	}
	n.Repair(context.Background(), "")
	if len(changes()) != 0 {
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
	if len(changes()) != 0 {
		t.Fatalf("an outside container was moved at its start: %v", ops.calls)
	}

	// A person's "Apply now" still works.
	if failed := n.Apply(context.Background(), "", []int64{db}); len(failed) != 0 || !slices.Contains(ops.calls, "connect "+ctr) {
		t.Fatalf("%v %v", failed, ops.calls)
	}

	// A reconnect while still held: what is now as saved stays applied.
	const instance = "0123456789abcdef0123456789abcdef"
	ops.onBy = map[string][]agentops.NetworkOn{ctr: {{Name: policy.OwnNetworkName(instance, 1), Ours: true, Internal: true}, {Name: policy.AppNetworkName(instance), Ours: true}}}
	n.Repair(context.Background(), "")
	if pendingNow(t, st, db) {
		t.Error("applied, and said as not applied again")
	}
	ops.onBy[ctr] = append(ops.onBy[ctr], agentops.NetworkOn{Name: policy.ProjectNetworkName(instance, 1), Ours: true, Internal: true})
	n.Repair(context.Background(), "")
	if !pendingNow(t, st, db) {
		t.Error("it differs again and nothing says so")
	}

	// The page says why, and what to do.
	a := &netActions{NetworkDeps: NetworkDeps{Nets: n, Log: slog.New(slog.DiscardHandler)}}
	view, err := a.read(context.Background(), true, ProjectNetworksIn{Project: "p"})
	if err != nil || view.Held != outsideNetworks {
		t.Errorf("%q %v", view.Held, err)
	}
	ops.onBy = nil

	// Once nothing runs outside, the repair works as always.
	ops.calls, ops.services, ops.deploy = nil, []int64{db}, map[int64]int64{db: 2000}
	n.Repair(context.Background(), "")
	if len(ops.calls) == 0 || pendingNow(t, st, db) {
		t.Errorf("not repaired: %v", ops.calls)
	}
}

// "Apply now" applies what is pending on the whole server: it says so before it touches
// another project's services.
func TestApplyNowNamesTheOtherProjectsItApplies(t *testing.T) {
	st, web, _ := isoStore(t)
	mustExec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (2, 'other', 'x')`)
	far := addServiceTo(t, st, 2, "far")
	mustExec(t, st, `UPDATE services SET network_rev = 1 WHERE id IN (?, ?)`, web, far)
	ops := &isoOps{services: []int64{web, far}}
	log := slog.New(slog.DiscardHandler)
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	RegisterNetworkActions(reg, NetworkDeps{Nets: isoNets(st, ops), Log: log})
	admin := actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, time.Now())
	save := func(in string) error {
		_, err := reg.Invoke(context.Background(), admin, "networks.save", []byte(in), actions.Options{})
		return err
	}
	var ue *actions.UserError
	if err := save(`{"project":"p"}`); !errors.As(err, &ue) || ue.Code != codeConfirmReach ||
		len(ue.Names) != 1 || !strings.HasPrefix(ue.Names[0], "other/far:") {
		t.Fatalf("not asked: %v", err)
	}
	if len(ops.calls) != 0 {
		t.Fatalf("applied before the yes: %v", ops.calls)
	}
	confirm, _ := json.Marshal(ue.Names)
	if err := save(`{"project":"p","confirm":` + string(confirm) + `}`); err != nil || pendingNow(t, st, far) {
		t.Fatalf("confirmed: %v", err)
	}
}

// One forgotten app holds the automatic repair. What "Apply now" did stays applied, and the
// repair that follows it takes the alert away.
func TestTheHoldDoesNotComeBackAfterApplyNow(t *testing.T) {
	st, _, db := isoStore(t)
	mustExec(t, st, `INSERT INTO meta(key, value) VALUES (?, '{"deploy":1000}')`, statebackup.OutsideKey)
	mustExec(t, st, `UPDATE services SET no_internet = 1, network_rev = 1, network_applied_rev = 1 WHERE id = ?`, db)
	// db was deployed after the restore (2000); one forgotten app (9999) runs outside.
	ops := &isoOps{services: []int64{db, 9999}, deploy: map[int64]int64{db: 2000, 9999: 5}}
	n := isoNets(st, ops)
	var mu sync.Mutex
	alert := ""
	n.cfg.Alert = func(_, why string) { mu.Lock(); defer mu.Unlock(); alert = why }
	said := func() string { n.Wait(); mu.Lock(); defer mu.Unlock(); return alert }

	n.Repair(context.Background(), "")
	if !pendingNow(t, st, db) || !strings.Contains(said(), "outside ServerDock") {
		t.Fatalf("not said: %q", said())
	}
	log := slog.New(slog.DiscardHandler)
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	RegisterNetworkActions(reg, NetworkDeps{Nets: n, Log: log})
	if _, err := reg.Invoke(context.Background(), actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, time.Now()), "networks.save", []byte(`{"project":"p"}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if why := said(); why != "" || pendingNow(t, st, db) {
		t.Errorf("after Apply now: %q, pending %v", why, pendingNow(t, st, db))
	}
	n.Repair(context.Background(), "") // ServerDock restarts, or the agent reconnects
	if pendingNow(t, st, db) || said() != "" {
		t.Errorf("pending again although applied: %q", said())
	}
}

// A shared network is a change of the server's: it applies every project's pending networks
// too, and names them all first.
func TestASharedNetworkChangeNamesWhatItAlsoApplies(t *testing.T) {
	st, web, _ := isoStore(t)
	mustExec(t, st, `UPDATE services SET network_rev = 1 WHERE id = ?`, web)
	ops := &isoOps{services: []int64{web}}
	log := slog.New(slog.DiscardHandler)
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	RegisterNetworkActions(reg, NetworkDeps{Nets: isoNets(st, ops), Log: log})
	admin := actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, time.Now())
	_, err = reg.Invoke(context.Background(), admin, "networks.shared_create", []byte(`{"name":"reports"}`), actions.Options{})
	var ue *actions.UserError
	if !errors.As(err, &ue) || ue.Code != codeConfirmReach || len(ue.Names) != 1 || !strings.HasPrefix(ue.Names[0], "p/web:") {
		t.Fatalf("not asked: %v", err)
	}
	if len(ops.calls) != 0 {
		t.Fatalf("applied before the yes: %v", ops.calls)
	}
}

// A held repair reads the containers while "Apply now" (or a deploy) wants them: it compares
// and marks under the server's lock, so what was applied is not said as not applied after it.
func TestApplyNowDuringAHeldRepairStaysApplied(t *testing.T) {
	st, _, db := isoStore(t)
	const inst = "0123456789abcdef0123456789abcdef"
	mustExec(t, st, `INSERT INTO meta(key, value) VALUES (?, '{"deploy":1000}')`, statebackup.OutsideKey)
	mustExec(t, st, `UPDATE services SET no_internet = 1, network_rev = 1, network_applied_rev = 1 WHERE id = ?`, db)
	ops := &isoOps{services: []int64{db, 9999}, deploy: map[int64]int64{db: 2000, 9999: 5}}
	n := isoNets(st, ops)
	ops.on = []agentops.NetworkOn{{Name: policy.AppNetworkName(inst), Ours: true}}
	applied := make(chan struct{})
	ops.during = func() { // within the held repair's read
		ops.during = nil
		go func() { n.Apply(context.Background(), "", []int64{db}); close(applied) }()
		select {
		case <-applied: // it did not wait for the repair
		case <-time.After(200 * time.Millisecond):
		}
	}
	n.Repair(context.Background(), "")
	<-applied
	if pendingNow(t, st, db) {
		t.Error("applied, and said as not applied by the repair that read before it")
	}
}

// What the held repair finds as saved is no longer said as not applied. A change of its own
// revision stays pending: a read of networks does not show the names in them.
func TestAHeldRepairClearsItsOwnMarkOnly(t *testing.T) {
	st, _, db := isoStore(t)
	const inst = "0123456789abcdef0123456789abcdef"
	mustExec(t, st, `INSERT INTO meta(key, value) VALUES (?, '{"deploy":1000}')`, statebackup.OutsideKey)
	mustExec(t, st, `UPDATE services SET no_internet = 1, network_rev = 2, network_applied_rev = -1 WHERE id = ?`, db)
	ops := &isoOps{services: []int64{db, 9999}, deploy: map[int64]int64{db: 2000, 9999: 5}}
	ops.on = []agentops.NetworkOn{{Name: policy.OffNetworkName(inst), Ours: true, Internal: true}, {Name: policy.ProjectNetworkName(inst, 1), Ours: true, Internal: true},
		{Name: "theirs"}} // a network with a way out that ServerDock did not make: the page warns of it
	n := isoNets(st, ops)
	n.Repair(context.Background(), "")
	if pendingNow(t, st, db) {
		t.Error("as saved, and still said as not applied")
	}
	mustExec(t, st, `UPDATE services SET network_rev = network_rev + 1 WHERE id = ?`, db)
	n.Repair(context.Background(), "")
	if !pendingNow(t, st, db) {
		t.Error("a change that was saved is said as applied")
	}
}
