package deploy

// The notice of a port that a token opens (plan 0043, D; the security review of D2).

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
)

func (f *fakeAlerts) opened() (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.raised {
		if a.Kind == alerts.KindPortOpenedByToken {
			n++
		}
	}
	return n
}

func tokenSet(g *svcRig, ctx context.Context, port int, who m) error {
	in := m{"service": "p/web", "proto": "tcp", "public_port": port, "container_port": 9000}
	for k, v := range who {
		in[k] = v
	}
	_, err := callAsCtx[PortChangeOut](ctx, g, adminTok, "ports.set", in)
	return err
}

// Whatever ranges a token names, what it opens or widens is told; setting the same again
// and narrowing are not.
func TestWhatATokenOpensOrWidensIsTold(t *testing.T) {
	g, _, al, _ := liveRig(t)
	want := 0
	for _, c := range []struct {
		why  string
		port int
		who  m
		told int
	}{
		{"three quarters of everyone", 5001, m{"allow": []string{"0.0.0.0/1", "128.0.0.0/2"}}, 1},
		{"the same again", 5001, m{"allow": []string{"0.0.0.0/1", "128.0.0.0/2"}}, 0},
		{"narrower", 5001, m{"allow": []string{"10.0.0.0/8"}}, 0},
		{"inside what was allowed", 5001, m{"allow": []string{"10.1.0.0/16"}}, 0},
		{"another range", 5001, m{"allow": []string{"10.1.0.0/16", "192.0.2.0/24"}}, 1},
		{"everyone", 5001, m{"public": true}, 1},
		{"a new port", 5002, m{"allow": []string{"192.0.2.7"}}, 1},
	} {
		if err := tokenSet(g, t.Context(), c.port, c.who); err != nil {
			t.Fatal(c.why, err)
		}
		if want += c.told; al.opened() != want {
			t.Fatal(c.why, ":", al.opened(), "notices, want", want)
		}
	}
	// Everyone is said with public, never as ranges that add up to it.
	if err := tokenSet(g, t.Context(), 5003, m{"allow": []string{"0.0.0.0/1", "128.0.0.0/1"}}); !errors.Is(err, actions.ErrInvalidInput) || al.opened() != want {
		t.Fatal("two halves:", err, al.opened())
	}
	for _, a := range al.raised {
		if a.Kind == alerts.KindPortOpenedByToken && (!a.Every || !a.Event || a.ServiceRef != "p/web") {
			t.Fatalf("%+v", a)
		}
	}
}

// A token that hangs up while the list is being sent has still opened the port: the
// notice is raised and the action is not recorded as failed.
func TestATokenThatHangsUpIsStillTold(t *testing.T) {
	g, fw, al, _ := liveRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fw.each = func([]agentops.PortForward) { cancel() }
	err := tokenSet(g, ctx, 5001, m{"public": true})
	if al.opened() != 1 {
		t.Fatal("no notice:", err)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// Closing resolves the notice, and the token's opening it again is told again.
func TestReopeningIsToldAgain(t *testing.T) {
	g, _, al, _ := liveRig(t)
	for range 2 {
		if err := tokenSet(g, t.Context(), 5001, m{"public": true}); err != nil {
			t.Fatal(err)
		}
		if _, err := callAs[PortChangeOut](g, actions.Actor(adminActor()), "ports.close", m{"service": "p/web", "proto": "tcp", "public_port": 5001}); err != nil {
			t.Fatal(err)
		}
	}
	if al.opened() != 2 || !slices.Contains(al.resolved, "port_opened_by_token:tcp:5001") {
		t.Fatal(al.opened(), al.resolved)
	}
}

// A resend that could not take the route lock is made by the next send.
func TestAResendIsNotLost(t *testing.T) {
	g, fw, _, _ := liveRig(t)
	n := len(fw.targets(5000))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	g.r.lock <- struct{}{}
	g.r.ResendPorts(ctx)
	g.r.release()
	if err := g.r.ApplyRoutes(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(fw.targets(5000)) != n+1 {
		t.Fatal(fw.targets(5000))
	}
}

// A send that was called off raises no alert; one that ran out of time does.
func TestACalledOffSendRaisesNoAlert(t *testing.T) {
	g, fw, al, _ := liveRig(t)
	g.r.ports.first = time.Hour
	fw.sendFails = true
	mustExec(t, g.st, `DELETE FROM port_forwards`)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	g.r.lock <- struct{}{}
	_ = g.r.applyForwards(ctx, []agentops.PortForward{}, false)
	g.r.release()
	if len(al.raised) != 0 {
		t.Fatalf("%+v", al.raised)
	}
	dctx, done := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer done()
	g.r.lock <- struct{}{}
	_ = g.r.applyForwards(dctx, []agentops.PortForward{}, false)
	g.r.release()
	if len(al.raised) != 1 {
		t.Fatalf("%+v", al.raised)
	}
}

// A hanging send holds the route lock for its bound only, also outside an apply.
func TestAHangingSendOutsideAnApplyHasItsBound(t *testing.T) {
	g, fw, _, _ := liveRig(t)
	g.r.ports.bound, g.r.ports.first = 50*time.Millisecond, time.Hour
	fw.hang = true
	began := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	mustExec(t, g.st, `UPDATE port_forwards SET container_port = 9001`)
	if err := g.r.SyncPorts(ctx, false); err == nil || time.Since(began) > 5*time.Second {
		t.Fatal(err, time.Since(began))
	}
	fw.hang = false
}

// An apply pays for one send that fails, not for two.
func TestAnApplyTriesAFailingSendOnce(t *testing.T) {
	g, fw, _, _ := liveRig(t)
	g.r.ports.first = time.Hour
	fw.sendFails = true
	mustExec(t, g.st, `DELETE FROM port_forwards`)
	before := fw.calls
	if err := g.r.ApplyRoutes(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if fw.calls != before+1 {
		t.Fatal(fw.calls-before, "sends")
	}
}

// A close that waited too long for the route lock is sent when the lock is free, and
// Needs attention shows it until then.
func TestACloseThatCannotGetTheLockIsSentLater(t *testing.T) {
	g, fw, _, _ := liveRig(t)
	g.r.lock <- struct{}{}
	free := sync.OnceFunc(g.r.release)
	defer free() // a failure must not leave the cleanup waiting for the lock
	mustExec(t, g.st, `DELETE FROM port_forwards`)
	before := len(fw.targets(5000))
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		if err := g.r.SyncPorts(ctx, true); err == nil {
			t.Fatal("sent without the lock")
		}
		cancel()
	}
	if p := g.r.PortProblems(); len(p) != 1 || p[0].Port != 0 {
		t.Fatalf("%+v", p)
	}
	free()
	for end := time.Now().Add(10 * time.Second); len(g.r.PortProblems()) != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never sent")
		}
	}
	got := fw.targets(5000)
	if len(got) != before+1 || got[len(got)-1] != "-" {
		t.Fatal(got)
	}
}

// The "not confirmed" line goes also where the queued sync finds nothing left to send.
func TestAQueuedSyncClearsItsLineWithNothingToSend(t *testing.T) {
	g, _, _, _ := liveRig(t)
	g.r.lock <- struct{}{}
	free := sync.OnceFunc(g.r.release)
	defer free()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := g.r.SyncPorts(ctx, false); err == nil {
		t.Fatal("sent without the lock")
	}
	free()
	for end := time.Now().Add(10 * time.Second); len(g.r.PortProblems()) != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%+v", g.r.PortProblems())
		}
	}
}
