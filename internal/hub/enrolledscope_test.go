package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// infoHandler is a server_info handler that counts its calls.
func infoHandler(ran *atomic.Int32) agent.Handler {
	return func(context.Context, json.RawMessage, *agent.Out) (any, error) {
		ran.Add(1)
		var r agent.ServerInfoResult
		r.Instance, r.Caps, r.NowMS = strings.Repeat("c", 32), []string{agent.CapDeploy}, time.Now().UnixMilli()
		return r, nil
	}
}

// TestEnrolledOpRefusedOnSessionWithoutCertificate: the hub refuses an EnrolledOK op on a
// session with no certificate (no stream is opened, nothing reaches the agent) and runs it on an
// enrolled one. Such a session exists only in-process now that the shared token is gone.
func TestEnrolledOpRefusedOnSessionWithoutCertificate(t *testing.T) {
	e := newEnrollEnv(t)
	var tokenRan, enrolledRan atomic.Int32

	pctx, pcancel := context.WithCancel(context.Background())
	defer pcancel()
	h := New(pctx, quiet)
	pa, pb := net.Pipe()
	go func() { _ = h.Attach(pctx, "tok1", pa, 0) }()
	go func() {
		_ = agent.Serve(pctx, pb, agent.Config{Logs: newFakeLogs(), Mode: agent.ModeRemote,
			Ops: map[string]agent.Handler{agent.OpServerInfo: infoHandler(&tokenRan)}}, 0, quiet)
	}()
	tok := waitSession(t, h, "tok1", 0)
	<-tok.HelloDone()
	if st, err := tok.open(agent.OpServerInfo); !errors.Is(err, ErrLocalOnly) || st != nil {
		t.Fatalf("session open: stream=%v err=%v", st, err)
	}
	if _, err := tok.Call(context.Background(), agent.OpServerInfo, nil, nil); !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("session Call: %v", err)
	}
	if n := tok.ys.NumStreams(); n != 0 {
		t.Errorf("a stream was opened on the session (%d)", n)
	}
	if tokenRan.Load() != 0 {
		t.Error("the handler ran for a session with no certificate")
	}

	data := t.TempDir()
	if _, err := e.enroll(t, e.add(t, "web1", false), data, false); err != nil {
		t.Fatal(err)
	}
	cert, _, err := agent.LoadIdentity(data, os.Geteuid(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	startAgent(t, e.url, "ignored", newFakeLogs(), func(c *agent.ClientConfig) {
		c.CAFingerprint, c.Cert = e.fp, cert
		c.Ops = map[string]agent.Handler{agent.OpServerInfo: infoHandler(&enrolledRan)}
	})
	s := waitSession(t, e.hub, "web1", 0)
	raw, err := s.Call(context.Background(), agent.OpServerInfo, nil, nil)
	if err != nil {
		t.Fatalf("enrolled Call: %v", err)
	}
	if r, err := agent.DecodeServerInfo(raw); err != nil || !r.HasCap(agent.CapDeploy) {
		t.Fatalf("result %v %v", r, err)
	}
	if enrolledRan.Load() != 1 {
		t.Errorf("handler ran %d times", enrolledRan.Load())
	}
	// A revoked certificate stops the next EnrolledOK op as it stops every op.
	if _, err := e.reg.Revoke(context.Background(), "web1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Call(context.Background(), agent.OpServerInfo, nil, nil); !errors.Is(err, ErrRevoked) {
		t.Fatalf("after revoke: %v", err)
	}
}

// TestEnrolledSessionStillRefusesLocalOnlyOps: an enrolled session gets EnrolledOK ops and
// nothing else beyond RemoteOK.
func TestEnrolledSessionStillRefusesLocalOnlyOps(t *testing.T) {
	e := newEnrollEnv(t)
	data := t.TempDir()
	if _, err := e.enroll(t, e.add(t, "web2", false), data, false); err != nil {
		t.Fatal(err)
	}
	e.certAgent(t, data)
	s := waitSession(t, e.hub, "web2", 0)
	<-s.HelloDone()
	for _, sp := range agent.Specs() {
		_, err := s.open(sp.Name)
		switch {
		case sp.RemoteOK || sp.EnrolledOK:
			if errors.Is(err, ErrLocalOnly) {
				t.Errorf("%s refused on an enrolled session", sp.Name)
			}
		default:
			if !errors.Is(err, ErrLocalOnly) {
				t.Errorf("%s: want ErrLocalOnly, got %v", sp.Name, err)
			}
		}
	}
}

// TestInstanceIDKeptAcrossForceEnroll: `agent enroll --force` replaces the identity but
// never DATA/instance.
func TestInstanceIDKeptAcrossForceEnroll(t *testing.T) {
	e := newEnrollEnv(t)
	data := t.TempDir()
	if _, err := e.enroll(t, e.add(t, "web3", false), data, false); err != nil {
		t.Fatal(err)
	}
	id, err := agent.LoadOrCreateInstance(data, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.enroll(t, e.add(t, "web3", true), data, true); err != nil {
		t.Fatal(err)
	}
	if again, err := agent.LoadOrCreateInstance(data, os.Geteuid()); err != nil || again != id {
		t.Fatalf("after --force: %q (was %q) %v", again, id, err)
	}
}
