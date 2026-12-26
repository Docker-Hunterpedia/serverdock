package previews

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

// second adds a preview like the first one, with that number, and settles it.
func (s *settleRig) second(number int) {
	s.t.Helper()
	s.exec(`INSERT INTO previews(id, base_project, number, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		SELECT ?1, base_project, ?1, 'creating', 0, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, ?2, ?2 FROM previews WHERE id = 1`,
		number, s.p.now().UTC().Format(timeLayout))
	if err := s.p.Settle(context.Background(), int64(number)); err != nil {
		s.t.Fatal(err)
	}
}

func (s *settleRig) states() string {
	s.t.Helper()
	return s.text(`SELECT group_concat(number || ' ' || state || ifnull(': ' || reason, ''), '; ') FROM (SELECT * FROM previews ORDER BY number)`)
}

// A free place is used, by the one that has waited longest, and the others say who has it.
func TestFreePlaceIsUsed(t *testing.T) {
	s := newSettleRig(t, m{"max_open": 1})
	s.open()
	s.second(2)
	s.second(3)
	s.boot()
	if got := s.states(); got != "1 creating; 2 limit: 1 of 1 previews are open: #1; 3 limit: 1 of 1 previews are open: #1" {
		t.Fatal(got)
	}
	s.close(2)
	s.end("service_delete", ok)
	s.settle()
	s.end("service_delete", ok)
	s.settle()
	if got := s.states(); got != "1 closed; 2 creating; 3 limit: 1 of 1 previews are open: #2" {
		t.Fatal(got)
	}
	// A higher limit is used at once: the save looks at the waiting one.
	s.settled = nil
	s.save(m{"max_open": 2})
	if len(s.settled) != 1 || s.settled[0] != 3 {
		t.Fatal(s.settled)
	}
	if err := s.p.Settle(context.Background(), 3); err != nil {
		t.Fatal(err)
	}
	if got := s.states(); got != "1 closed; 2 creating; 3 creating" {
		t.Fatal(got)
	}
}

// remote is a preview on the enrolled server edge: a project of one program, as such a
// server takes it.
func remote(t *testing.T) *settleRig {
	t.Helper()
	s := newSettleRig(t, nil)
	s.exec(`DELETE FROM services WHERE name = 'db'`)
	s.exec(`DELETE FROM git_sources`)
	s.exec(`UPDATE services SET image_ref = 'nginx:1.27' WHERE id = 1`)
	s.live(1, `{"v":2,"image_ref":"nginx:1.27","health":{"kind":"tcp","timeout_s":60,"passes":3},"strategy":"blue_green","drain_s":10,"stop_grace_s":10,"container_port":3000}`)
	s.server("edge", "D1")
	s.exec(`UPDATE preview_settings SET server_name = 'edge', shared_site_ok = 0`)
	s.open()
	return s
}

// Plan 0045: after a restart the agent of a preview's server is not connected yet; what
// failed for that is queued again once the server is synced.
func TestServerBack(t *testing.T) {
	for _, code := range []string{deploy.CodeServerOffline, deploy.CodeServerDisconnected, deploy.CodeServerSyncing} {
		s := remote(t)
		s.end("deploy", failed)
		s.exec(`UPDATE deploys SET reason_code = ? WHERE status = 'failed'`, code)
		s.settle()
		if got := s.state(); got != "failed: web: the deploy failed" {
			t.Fatal(code, got, s.pending())
		}
		s.p.ServerBack("other")
		s.p.sending.Wait()
		if s.pending() != "" {
			t.Fatal("another server's: ", s.pending())
		}
		s.p.ServerBack("edge")
		s.p.sending.Wait()
		if got := s.pending() + "|" + s.state(); got != "deploy shop-pr-1/web|creating" {
			t.Error(code, got)
		}
	}
}

// And a removal that failed is tried again.
func TestServerBackRemoves(t *testing.T) {
	s := remote(t)
	s.close(2)
	s.end("service_delete", failed)
	s.settle()
	if s.pending() != "" {
		t.Fatal(s.pending())
	}
	s.p.ServerBack("edge")
	s.p.sending.Wait()
	if got := s.pending(); got != "service_delete shop-pr-1/web" {
		t.Error(got, s.state())
	}
}

// The preview of a revoked server is removed without a job, and its place is free.
func TestRemovalOnARevokedServer(t *testing.T) {
	s := remote(t)
	s.end("deploy", ok)
	s.settle()
	s.exec(`UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL`)
	s.close(2)
	if got := s.state() + "|" + s.count("projects") + " " + s.count("services") + " " + s.pending(); got != "closed|1 1 " {
		t.Fatal(got, strings.Join(s.alerts, "; "))
	}
}

// The sender of an event, or the browser, goes away between the change and what follows it.
func TestSettleOutlivesItsCaller(t *testing.T) {
	g := newRig(t)
	g.save(nil)
	g.event(ev{"opened", shaA, 1, false})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var after []error
	d := Deps{DB: g.st, Box: g.box, Now: func() time.Time { return g.now }, Settle: func(c context.Context, _ int64) error {
		cancel()
		after = append(after, c.Err())
		return nil
	}}
	// The answer is read with the caller's context, so it may fail: the row is settled.
	_, _ = d.change(ctx, NumberIn{Project: "shop", Number: 1}, func(*sql.Tx, row) error { return nil })
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	if _, err := d.event(ctx, webhook.PullInput{Project: "shop", Provider: "gitea", Repo: "git.example.net/acme/shop", Number: 2, Action: "opened", HeadRef: "topic",
		HeadSHA: shaB, UpdatedAt: "2026-03-01T10:00:09.000Z", Deliveries: []string{"id:late"}}); err != nil {
		t.Fatal(err)
	}
	if len(after) != 2 || after[0] != nil || after[1] != nil {
		t.Error(after)
	}
}
