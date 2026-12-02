package main

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0006 step 10: --panel-keep-ip is a flag, a change of it is audited at start, and
// the registry has the system action that records it.

func TestPanelKeepIPFlagParsesAndIsInTheHelp(t *testing.T) {
	c, _, err := parseFlags()
	if err != nil || c.PanelKeepIP {
		t.Fatalf("%+v %v", c, err)
	}
	c, _, err = parseFlags("--panel-keep-ip")
	if err != nil || !c.PanelKeepIP {
		t.Fatalf("%+v %v", c, err)
	}
	if _, usage, _ := parseFlags("-h"); !strings.Contains(usage, "-panel-keep-ip") {
		t.Errorf("the usage does not list --panel-keep-ip:\n%s", usage)
	}
}

func TestKeepIPFlagAuditedAtStartWhenItChanges(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	routes := deploy.NewRoutes(st, nullClient{}, log)
	deploy.RegisterServiceActions(reg, deploy.ServiceDeps{DB: st, Routes: routes, DomainStore: domainstore.New(st, nil)})
	inv := reg.SystemInvoker()
	rows := func() int {
		var n int
		if err := st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'panel.record_keep_ip_flag' AND phase = 'intent'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	steps := []struct {
		on   bool
		want int
	}{{false, 0}, {false, 0}, {true, 1}, {true, 1}, {true, 1}, {false, 2}, {false, 2}, {true, 3}}
	for i, s := range steps {
		recordKeepIPFlag(ctx, st, inv, s.on, log)
		if got := rows(); got != s.want {
			t.Fatalf("start %d (flag %v): %d audit rows, want %d", i, s.on, got, s.want)
		}
	}
}
