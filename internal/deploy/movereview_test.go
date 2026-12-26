package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func (m *moveRig) tunnel(t *testing.T, server any, account string) {
	t.Helper()
	mustExec(t, m.st, `INSERT INTO tunnels(server_name, cf_account_id, cf_tunnel_id, name, secret, state, created_at, updated_at)
		VALUES (?, ?, ?, 'n', x'00', 'on', 'x', 'x')`, server, account, "t-"+account+strings.Repeat("x", len(m.tunnelIDs(t))))
}

func (m *moveRig) tunnelIDs(t *testing.T) (ids []string) {
	t.Helper()
	rows, err := m.st.R.Query(`SELECT cf_tunnel_id FROM tunnels`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// opened is the confirmed move as its job takes it up.
func (m *moveRig) opened(t *testing.T) openMove {
	t.Helper()
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	out := res.(MoveOut)
	var to int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&to); err != nil {
		t.Fatal(err)
	}
	open, err := m.runner.moveOfDeploy(context.Background(), m.st.R, DataDeploy{Job: out.Job, Service: to, Snapshot: Snapshot{Move: out.Move}}, "preparing")
	if err != nil {
		t.Fatal(err)
	}
	return open
}

// The job of a move judges with the database alone: a name behind a tunnel must not look as if
// there were no tunnels, and another account is still refused by the plan.
func TestMoveTunnelNameThroughTheJob(t *testing.T) {
	m := newMoveRig(t)
	m.domain(t, "shop.example.com", m.old, "via = 'tunnel'")
	m.tunnel(t, nil, "one")
	m.tunnel(t, "web2", "two")
	if p := m.plan(t); p.Ready || !strings.Contains(strings.Join(p.Blocks, ";"), "another Cloudflare account") {
		t.Fatal(p.Blocks)
	}
	mustExec(t, m.st, `UPDATE tunnels SET cf_account_id = 'one' WHERE server_name = 'web2'`)
	if p := m.plan(t); !p.Ready || !strings.HasPrefix(p.Domains[0].Certificate, "none needed on web2") {
		t.Fatalf("%+v", p)
	}
	if err := m.runner.moveRuns(context.Background(), m.opened(t)); err != nil {
		t.Fatal(err)
	}
}

type answers []string // the verdicts of the addresses that DNS gives

func (a answers) Check(context.Context, domaincheck.Input) (domaincheck.Result, error) {
	var res domaincheck.Result
	for _, v := range a {
		res.Addrs = append(res.Addrs, domaincheck.AddrResult{Addr: "198.51.100.4", Verdict: v})
	}
	return res, nil
}

// A tunnel name is seen moved by Cloudflare's addresses, not by the server's own.
func TestMovedTunnelNameIsSeen(t *testing.T) {
	m := newMoveRig(t)
	m.zone(t)
	m.domain(t, "tun.example.com", m.old, "via = 'tunnel'")
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, DNS: &DNS{DB: m.st}, Check: answers{domaincheck.VerdictCloudflare}}}
	if !d.moveDNS().seen(context.Background(), "tun.example.com", "web2") {
		t.Fatal("the tunnel name is never seen")
	}
}

// A user's check of a moved name finishes it once the change of its record is old enough: the
// check reads the record first, which must not make the change look new.
func TestUsersCheckFinishesAMovedName(t *testing.T) {
	v := newViaRig(t)
	const host = viaName1
	v.direct(host)
	mustExec(t, v.st, `INSERT INTO app_moves(mode, from_ref, from_server, from_instance, from_cert_serial, to_service_id, to_ref, state, choices_json, actor_kind, actor_id, created_at, finished_at)
		SELECT 'move', 'p/old', 'web2', 'x', 'x', service_id, 'p/web', 'switched', ?, 'user', '1', 'x', ? FROM domains WHERE name = ?`,
		`{"domains":["`+host+`"],"left":[],"unpointed":["`+host+`"]}`, jobs.FormatTime(time.Now().Add(-time.Hour)), host)
	v.answers("", addr4)
	left := func() (got string) {
		t.Helper()
		if err := v.st.R.QueryRow(`SELECT json_extract(choices_json, '$.left') FROM app_moves`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	// The look at the end of the job: it points the record, which is too new to be seen.
	if _, err := v.inv.Invoke(context.Background(), "domains.finish_moves", []byte(`{}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if left() != "[]" {
		t.Fatal(left())
	}
	// An hour later.
	mustExec(t, v.st, `UPDATE dns_records SET created_at = '2020-01-01T00:00:00Z'`)
	mustExec(t, v.st, `UPDATE app_moves SET choices_json = json_set(choices_json, '$.pointed_at', ?)`, jobs.FormatTime(time.Now().Add(-time.Hour)))
	v.must(v.user(true), "domains.check", DomainCheckIn{Name: host})
	if left() != `["`+host+`"]` {
		t.Fatal("not finished by the check:", left())
	}
}

// A record is not pointed at a server that the app has left meanwhile.
func TestPointRefusesTheServerThatWasLeft(t *testing.T) {
	m := newMoveRig(t)
	m.domain(t, "shop.example.com", m.old, "")
	err := (&DNS{DB: m.st}).point(context.Background(), "shop.example.com", "web2")
	if err == nil || !strings.Contains(err.Error(), "is on another server by now") {
		t.Fatal(err)
	}
}

// A look that ends after the move turned round leaves the reason as it was.
func TestMoveALateLookLeavesTheReasonAlone(t *testing.T) {
	m := newMoveRig(t)
	m.domain(t, "shop.example.com", m.old, "")
	m.switched(t)
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?, choices_json = json_set(choices_json, '$.why', 'the newer reason',
		'$.unpointed', json('["shop.example.com"]'))`, jobs.FormatTime(time.Now()))
	for _, answer := range []error{actions.Conflict("an old refusal"), nil} {
		mustExec(t, m.st, `UPDATE app_moves SET state = 'switched'`)
		_ = pointMoved(context.Background(), m.st, moveDNS{
			serve: func(context.Context, string) error { return nil },
			point: func(context.Context, string, string) (bool, error) {
				mustExec(t, m.st, `UPDATE app_moves SET state = 'returning'`)
				return true, answer
			},
			managed: func(context.Context, string) bool { return true },
		})
		var why string
		if err := m.st.R.QueryRow(`SELECT COALESCE(json_extract(choices_json, '$.why'), '') FROM app_moves`).Scan(&why); err != nil || why != "the newer reason" {
			t.Fatal(answer, why, err)
		}
	}
}

// What keeps a name from being finished is said on the move, until it is; and the server that
// was left is told when the 48 hours are over.
func TestMoveSaysWhyANameWaits(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.domain(t, "shop.example.com", m.old, "")
	m.switched(t)
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now()))
	var served []string
	fail := actions.Conflict("Cloudflare refused the change")
	x := moveDNS{
		serve:   func(_ context.Context, s string) error { served = append(served, s); return nil },
		point:   func(context.Context, string, string) (bool, error) { return true, fail },
		managed: func(context.Context, string) bool { return true },
	}
	listed := func() AppMove {
		t.Helper()
		out, err := m.invoke(adminActor(), "moves.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		return out.(AppMovesOut).Moves[0]
	}
	mustExec(t, m.st, `UPDATE app_moves SET choices_json = json_set(choices_json, '$.unpointed', json('["shop.example.com"]'))`)
	if err := pointMoved(ctx, m.st, x); err == nil {
		t.Fatal("no error")
	}
	if got := listed().WaitingReason; got != "shop.example.com: Cloudflare refused the change" {
		t.Fatal(got)
	}
	fail = errors.New("token=abc was refused")
	_ = pointMoved(ctx, m.st, x)
	if got := listed().WaitingReason; strings.Contains(got, "abc") || !strings.Contains(got, "could not be reached") {
		t.Fatal(got)
	}
	fail = nil
	if err := pointMoved(ctx, m.st, x); err != nil || listed().WaitingReason != "" {
		t.Fatal(err, listed().WaitingReason)
	}
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now().Add(-49*time.Hour)))
	served = nil
	if err := pointMoved(ctx, m.st, x); err != nil || !slices.Equal(served, []string{""}) {
		t.Fatal(err, served)
	}
	if pending, err := movedPending(ctx, m.st.R, ""); err != nil || pending {
		t.Fatal(pending, err)
	}
}

// A record that still has to change is changed by domains.finish_moves, which is audited.
func TestAfterAMoveSyncRecordsChangeThroughTheAction(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.domain(t, "shop.example.com", m.old, "")
	m.switched(t)
	asked := 0
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, DNS: &DNS{DB: m.st, Moves: func(context.Context, string) error { asked++; return nil }}}}
	mustExec(t, m.st, `UPDATE app_moves SET choices_json = json_set(choices_json, '$.unpointed', json('["shop.example.com"]'))`)
	d.afterMoveSync(ctx)
	if asked != 1 {
		t.Fatal("not asked", asked)
	}
}

type serveSpy struct {
	RouteControl
	ops *fakeOps
}

func (s serveSpy) ApplyRoutesNoRetry(ctx context.Context, commit func() error) error {
	s.ops.rec(ctx, "serve_arriving", "")
	return s.RouteControl.(interface {
		ApplyRoutesNoRetry(context.Context, func() error) error
	}).ApplyRoutesNoRetry(ctx, commit)
}

// The server the app goes to, and on the way back the one it returns to, is given the names
// before anything stops.
func TestMoveAndGoBackServeTheNamesBeforeTheStop(t *testing.T) {
	m := newMoveRig(t)
	from := volumeName(instance, m.old, "data", "")
	m.runner.cfg.Ops = &moveOpsFake{fakeOps: m.ops, vols: map[string][]byte{from: volumeTar()}}
	m.runner.cfg.Routes = serveSpy{m.runner.cfg.Routes, m.ops}
	before := func(step string, since int) {
		t.Helper()
		calls := m.ops.names()[since:]
		serve := slices.Index(calls, "serve_arriving:")
		stop := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "stop:") })
		if serve < 0 || stop >= 0 && stop < serve {
			t.Fatal(step, calls)
		}
	}
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	m.sched.OpenGate()
	if state := m.wait(res.(MoveOut).Job); state != jobs.StateSucceeded {
		t.Fatal(state, m.ops.names())
	}
	before("move", 0)
	since := len(m.ops.names())
	out, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away","changed"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if state := m.wait(out.Job); state != jobs.StateSucceeded {
		t.Fatal(state, m.ops.names())
	}
	before("go back", since)
}

// A way back that does not happen leaves the names where they were.
func TestGoBackThatFailsKeepsTheNames(t *testing.T) {
	m := newMoveRig(t)
	m.domain(t, "shop.example.com", m.old, "")
	m.switched(t)
	mustExec(t, m.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now()))
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	const after = "web2:app shop.example.com, local:page shop.example.com+order"
	m.want(t, "switched", after)
	out, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, out.Job)
	mustExec(t, m.st, `UPDATE deploys SET status = 'failed', reason_code = 'interrupted' WHERE job_id = ?`, out.Job)
	if err := SettleMoves(context.Background(), m.st, m.sched, out.Job, time.Now()); err != nil {
		t.Fatal(err)
	}
	m.want(t, "after the failed way back", after)
}

// A name that was removed, or moved on within the 48 hours, is not said to wait any more: a
// person would point it at the wrong server.
func TestMoveWaitingNamesAreStillThere(t *testing.T) {
	c := newChain(t)
	mustExec(t, c.st, `UPDATE app_moves SET finished_at = ?`, jobs.FormatTime(time.Now()))
	waiting := func(move int64) []string {
		t.Helper()
		out, err := c.invoke(adminActor(), "moves.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range out.(AppMovesOut).Moves {
			if m.ID == move {
				return m.Waiting
			}
		}
		t.Fatal("no move", move)
		return nil
	}
	if first, second := waiting(c.first), waiting(c.second); len(first) != 0 || !slices.Equal(second, []string{"shop.example.com"}) {
		t.Fatal(first, second)
	}
	mustExec(t, c.st, `DELETE FROM domains`)
	if w := waiting(c.second); len(w) != 0 {
		t.Fatal(w)
	}
}
