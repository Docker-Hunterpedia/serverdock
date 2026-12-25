package previews

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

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
