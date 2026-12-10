package main

import (
	"context"
	"os"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func readLoginSplit(t *testing.T, data string) (string, int) {
	t.Helper()
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var v string
	if err := st.R.QueryRow(`SELECT value FROM meta WHERE key = ?`, audit.LoginSplitKey).Scan(&v); err != nil {
		t.Fatalf("the sign-in boundary is not stored: %v", err)
	}
	var n int
	st.R.QueryRow(`SELECT count(*) FROM audit_log`).Scan(&n)
	return v, n
}

// The password step's audit boundary (plan 0016 D21) is stored before any listener is
// open, written once, and never moved by a later start.
func TestLoginSplitIsStoredBeforeTheListenersAndOnlyOnce(t *testing.T) {
	data := newData(t)
	sock := shortSock(t)
	var ev eventLog
	stat := ""
	cfg := serverConfig{Data: data, ControlSocket: sock}
	cfg.hooks = startHooks{Event: func(name string) {
		ev.add(name)
		if name == "login-split" {
			if _, err := os.Stat(sock); err == nil {
				stat = "the control socket was already listening"
			}
		}
	}}
	_, stop := startServer(t, cfg)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if stat != "" {
		t.Fatal(stat)
	}
	names := ev.names()
	idx := func(n string) int {
		for i, s := range names {
			if s == n {
				return i
			}
		}
		return -1
	}
	if idx("login-split") < 0 || idx("migrated") > idx("login-split") || idx("resolved") < idx("login-split") {
		t.Fatalf("order: %v", names)
	}
	first, rows := readLoginSplit(t, data)
	if first == "" || first == "0" {
		t.Fatalf("split %q", first)
	}

	// More audit rows exist now; a second start must not move the boundary.
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	l, err := audit.New(st, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := l.Append(context.Background(), audit.Entry{ActorKind: "user", ActorID: "user:1", Action: "services.restart", Target: "p/s", Risk: "mutate",
			Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: "{}", RequestID: "r"}); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	cfg2 := serverConfig{Data: data, ControlSocket: sock}
	_, stop = startServer(t, cfg2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	second, rows2 := readLoginSplit(t, data)
	if rows2 <= rows {
		t.Fatalf("no rows were added (%d, %d)", rows, rows2)
	}
	if second != first {
		t.Fatalf("a later start moved the boundary from %s to %s", first, second)
	}
}
