package security

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/vuln"
)

// readsAs makes the reader say what the test wants of the list.
func (r *rig) readsAs(cisa bool, findings ...vuln.Finding) {
	r.d.Read = func(context.Context, vuln.Task) (vuln.Answer, error) {
		return vuln.Answer{Findings: findings, Entries: 100, CISARead: cisa, ListDate: stamp(r.clock)}, nil
	}
}

// days runs the daily check on each of them.
func (r *rig) days(t *testing.T, n int) {
	t.Helper()
	for range n {
		r.clock = r.clock.Add(24 * time.Hour)
		if err := r.d.DB.WriteTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE security_sources SET last_modified = '' WHERE source = 'list'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		r.run(t, true)
	}
}

func (r *rig) open(key string) bool {
	for _, e := range r.d.Episodes.Open() {
		if e.Source == SourceVuln && e.Key == key {
			return true
		}
	}
	return false
}

func TestANewProblemUsedInAttacksAlertsAgain(t *testing.T) {
	r := newRig(t)
	r.on(t)
	high := vuln.Finding{ID: "CVE-2026-1", Source: "openssl", Priority: "high", Fixed: "2"}
	first := vuln.Finding{ID: "CVE-2026-2", Source: "linux", Priority: "medium", Used: true}
	r.readsAs(true, high, first)
	r.run(t, true)
	if !r.open("server") || !r.open("used") || len(r.alerts) != 2 {
		t.Fatalf("%+v", r.alerts)
	}
	// Fixed: that alert closes, the other stays.
	r.readsAs(true, high)
	r.days(t, 3)
	if r.open("used") || !r.open("server") {
		t.Fatalf("%+v", r.d.Episodes.Open())
	}
	r.alerts = nil
	r.readsAs(true, high, vuln.Finding{ID: "CVE-2026-3", Source: "openssh", Priority: "low", Used: true})
	r.days(t, 1)
	if len(r.alerts) != 1 || !r.alerts[0].Opened || r.alerts[0].Episode.Key != "used" || !strings.Contains(r.alerts[0].Episode.Title, "openssh") {
		t.Fatalf("%+v", r.alerts)
	}
}

// Without CISA's list nobody knows whether a problem is still used in attacks.
func TestAnUnknownNeverClosesTheAlert(t *testing.T) {
	r := newRig(t)
	r.on(t)
	used := vuln.Finding{ID: "CVE-2026-2", Source: "linux", Priority: "medium", Used: true}
	r.readsAs(true, used)
	r.run(t, true)
	if !r.open("used") {
		t.Fatalf("%+v", r.d.Episodes.Open())
	}
	used.Used = false
	r.readsAs(false, used)
	r.days(t, 4)
	if !r.open("used") {
		t.Fatal("closed without knowing")
	}
}
