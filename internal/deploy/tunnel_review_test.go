package deploy

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

func (x *dnsRig) create(server string) TunnelCreateOut {
	x.t.Helper()
	return x.must(x.user(true), "tunnel.create", TunnelCreateIn{Server: server, Accept: true, AccountToken: accountToken}).(TunnelCreateOut)
}

func (x *dnsRig) wasResolved(key string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, k := range x.resolved {
		if k == key {
			return true
		}
	}
	return false
}

func TestTunnelOfARevokedServer(t *testing.T) {
	x, box := newTunnelRig(t)
	mustExec(t, x.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	tun := x.create("web1").Tunnel
	if got := x.dns.RevokedTunnel(context.Background(), "web1"); got != "" {
		t.Fatalf("an enrolled server: %s", got)
	}
	mustExec(t, x.st, `UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL, cert_not_after = NULL WHERE name = 'web1'`)
	box.set(func() { box.forFail = serr("web1", ErrServerRevoked) })

	said := x.dns.RevokedTunnel(context.Background(), "web1")
	for _, want := range []string{tun.Name, "still reaches the machine", "Cloudflare", "private network routes"} {
		if !strings.Contains(said, want) {
			t.Errorf("the revoke does not say %q: %s", want, said)
		}
	}
	rm := x.must(x.user(true), "tunnel.remove", TunnelRemoveIn{Server: "web1"}).(TunnelRemoveOut)
	if len(rm.Left) != 1 || !strings.Contains(rm.Problem, "still reaches") || x.count(`SELECT count(*) FROM tunnels`) != 1 {
		t.Fatalf("without the token it was forgotten: %+v", rm)
	}
	if _, err := (&Housekeeping{DNS: x.dns}).TunnelsTask(context.Background()); err != nil {
		t.Fatal(err)
	}
	x.mu.Lock()
	last := x.raised[len(x.raised)-1]
	x.mu.Unlock()
	if last.Key != alerts.TunnelRevokedKey("web1") || strings.Contains(last.Detail, "do not answer") {
		t.Errorf("the daily alert: %+v", last)
	}
	// With the token it is ended at Cloudflare, though it has connections.
	rm = x.must(x.user(true), "tunnel.remove", TunnelRemoveIn{Server: "web1", AccountToken: accountToken}).(TunnelRemoveOut)
	if len(x.cf.Tunnels()) != 0 || x.count(`SELECT count(*) FROM tunnels`) != 0 || !strings.Contains(rm.Problem, "may still run") || !x.wasResolved(alerts.TunnelRevokedKey("web1")) {
		t.Errorf("%+v %v", rm, x.cf.Tunnels())
	}
}

func TestTunnelRemovalWaitsForTheContainer(t *testing.T) {
	x, box := newTunnelRig(t)
	x.create("")
	box.set(func() { box.applyFail = errors.New("docker is not answering") })
	rm := x.must(x.user(true), "tunnel.remove", TunnelRemoveIn{}).(TunnelRemoveOut)
	if x.count(`SELECT count(*) FROM tunnels WHERE state = 'removing'`) != 1 || !strings.Contains(rm.Problem, "may still reach") {
		t.Fatalf("%+v", rm)
	}
	// With the token it is ended there, and the row still waits for the container.
	rm = x.must(x.user(true), "tunnel.remove", TunnelRemoveIn{AccountToken: accountToken}).(TunnelRemoveOut)
	if len(x.cf.Tunnels()) != 0 || x.count(`SELECT count(*) FROM tunnels`) != 1 || !strings.Contains(rm.Problem, "reaches nothing") {
		t.Fatalf("%+v %v", rm, x.cf.Tunnels())
	}
	h := &Housekeeping{DNS: x.dns}
	if _, err := h.TunnelsTask(context.Background()); err != nil || x.count(`SELECT count(*) FROM tunnels`) != 1 {
		t.Fatalf("dropped while it runs: %v", err)
	}
	box.set(func() { box.applyFail = nil })
	if _, err := h.TunnelsTask(context.Background()); err != nil || x.count(`SELECT count(*) FROM tunnels`) != 0 {
		t.Fatalf("not finished by the daily run: %v", err)
	}
}

func TestTunnelsTaskAsksWhetherConnectedFirst(t *testing.T) {
	x, box := newTunnelRig(t)
	x.create("")
	h := &Housekeeping{DNS: x.dns}
	box.set(func() { box.applyFail = errors.New("the image could not be pulled") })
	if s, err := h.TunnelsTask(context.Background()); err != nil || !strings.Contains(s, "0 not connected") || x.alerted(alerts.KindTunnelDown) != 0 {
		t.Errorf("connected: %q %v", s, err)
	}
	box.set(func() { box.forFail = serr("web1", ErrServerOffline) })
	if s, err := h.TunnelsTask(context.Background()); err != nil || !strings.Contains(s, "0 not connected") || x.alerted(alerts.KindTunnelDown) != 0 {
		t.Errorf("offline: %q %v", s, err)
	}
}

func TestTunnelLockFollowsTheCaller(t *testing.T) {
	x, _ := newTunnelRig(t)
	unlock, err := x.dns.lockTunnel(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 2)
	go func() { done <- x.dns.EnsureTunnel(ctx, "") }()
	go func() {
		_, err := x.reg.Invoke(ctx, x.user(true), "tunnel.create", []byte(`{"account_token":"`+accountToken+`","accept":true}`), actions.Options{})
		done <- err
	}()
	for range 2 {
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "still being changed") {
				t.Errorf("%v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the lock ignores the caller")
		}
	}
}

func TestTunnelCreateNeedsAcceptAndNamesLeftovers(t *testing.T) {
	x, _ := newTunnelRig(t)
	_, err := x.invoke(x.user(true), "tunnel.create", TunnelCreateIn{AccountToken: accountToken})
	if !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(err.Error(), "read and answer") || len(x.cf.Tunnels()) != 0 {
		t.Fatalf("without accept: %v", err)
	}
	x.cf.Fail(cftest.Failure{Method: "POST", Path: "cfd_tunnel", Status: 502, After: true, Once: true})
	_, err = x.invoke(x.user(true), "tunnel.create", TunnelCreateIn{Accept: true, AccountToken: accountToken})
	var lost string
	for _, name := range x.cf.Tunnels() {
		lost = name
	}
	if err == nil || lost == "" || !strings.Contains(err.Error(), lost) || x.count(`SELECT count(*) FROM tunnels`) != 0 {
		t.Fatalf("a lost answer: %v (%q)", err, lost)
	}
	// Somebody else's tunnel is not named.
	c, err := x.dns.TokenClient(accountToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateTunnel(context.Background(), cfAccount, "somebody-elses", base64.StdEncoding.EncodeToString(make([]byte, 32))); err != nil {
		t.Fatal(err)
	}
	out := x.create("")
	if len(out.Leftover) != 1 || out.Leftover[0] != lost {
		t.Errorf("leftover: %v, want %s", out.Leftover, lost)
	}
}

func TestTunnelRetryAndHoldEnd(t *testing.T) {
	x, box := newTunnelRig(t)
	if _, err := x.invoke(x.user(true), "tunnel.retry", TunnelStatusIn{}); err == nil {
		t.Error("nothing to retry")
	}
	box.set(func() { box.applyFail = errors.New("the image could not be pulled") })
	if out := x.create(""); !strings.Contains(out.Problem, "pulled") {
		t.Fatalf("%+v", out)
	}
	box.set(func() { box.applyFail = nil })
	out := x.must(x.user(true), "tunnel.retry", TunnelStatusIn{}).(TunnelRetryOut)
	if n, w := box.last(); n != 1 || w == nil || out.Problem != "" || out.Tunnel.Status != "connected" {
		t.Fatalf("%d %+v", n, out)
	}
	// Ending the hold after a restore starts it, without waiting for the daily run.
	mustExec(t, x.st, `INSERT INTO meta(key, value) VALUES (?, '2026-12-01T00:00:00Z')`, domainstore.HoldKey)
	x.must(x.user(true), "dns.confirm_machine", ConfirmMachineIn{})
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if n, _ := box.last(); n == 2 {
			break
		}
		if time.Since(start) > 5*time.Second {
			t.Fatal("no tunnel was started when the hold ended")
		}
	}
}

// A name that is enrolled again leaves a 'lost' tunnel that the old machine may still run.
func TestTunnelOfAReenrolledName(t *testing.T) {
	x, _ := newTunnelRig(t)
	mustExec(t, x.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	lose := func() string {
		name := x.create("web1").Tunnel.Name
		mustExec(t, x.st, `UPDATE tunnels SET secret = NULL, state = 'lost' WHERE server_name = 'web1'`)
		return name
	}
	name := lose()
	rm := x.must(x.user(true), "tunnel.remove", TunnelRemoveIn{Server: "web1"}).(TunnelRemoveOut)
	if !strings.Contains(rm.Problem, name) || !strings.Contains(rm.Problem, "may still run it") || !strings.Contains(rm.Problem, "Zero Trust") || !x.wasResolved(alerts.TunnelRevokedKey("web1")) {
		t.Errorf("without the token: %+v", rm)
	}
	lose()
	x.mu.Lock()
	x.resolved = nil
	x.mu.Unlock()
	rm = x.must(x.user(true), "tunnel.remove", TunnelRemoveIn{Server: "web1", AccountToken: accountToken}).(TunnelRemoveOut)
	if rm.Problem != "" || !x.wasResolved(alerts.TunnelRevokedKey("web1")) {
		t.Errorf("with the token: %+v", rm)
	}
}

// Deleted at Cloudflare while the enrolled server is away: nothing is left to say later.
func TestTunnelDeletedWhileTheServerIsOffline(t *testing.T) {
	x, box := newTunnelRig(t)
	mustExec(t, x.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	x.create("web1")
	box.set(func() { box.forFail = serr("web1", ErrServerOffline) })
	rm := x.must(x.user(true), "tunnel.remove", TunnelRemoveIn{Server: "web1", AccountToken: accountToken}).(TunnelRemoveOut)
	if x.count(`SELECT count(*) FROM tunnels`) != 0 || len(x.cf.Tunnels()) != 0 || !strings.Contains(rm.Problem, "reaches nothing") {
		t.Fatalf("%+v %v", rm, x.cf.Tunnels())
	}
	mustExec(t, x.st, `UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL, cert_not_after = NULL WHERE name = 'web1'`)
	if said := x.dns.RevokedTunnel(context.Background(), "web1"); said != "" {
		t.Errorf("a dead tunnel is said to reach the machine: %s", said)
	}
}
