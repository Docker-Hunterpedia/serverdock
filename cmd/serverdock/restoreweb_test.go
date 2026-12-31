package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// signInAgain is a new session of the same administrator: a restore ends every one.
func (a *adminSession) signInAgain() {
	a.t.Helper()
	a.cookies, a.csrf = map[string]string{}, ""
	code, out := a.post("/api/v1/auth/login", map[string]string{"username": "admin", "password": a.pass})
	a.mustOK("login", code, out)
	code, out = a.post("/api/v1/auth/2fa", map[string]string{"code": a.nextCode()})
	a.mustOK("2fa", code, out)
}

// The restore through the real server, as the page does it: try, restore, the server ends
// cleanly, the next start takes the state, and going back returns what was there.
func TestARestoreThroughTheServer(t *testing.T) {
	cfg := baseCfg(t)
	cfg.Proxy, cfg.Listen, cfg.HTTPSListen = true, testbinFree(t), testbinFree(t)
	cfg.supervised = true
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	var a *adminSession
	start := func() (serverAddrs, chan error, context.CancelFunc) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		ready := make(chan serverAddrs, 1)
		done := make(chan error, 1)
		go func() { done <- runServer(ctx, cfg, log, func(s serverAddrs) { ready <- s }) }()
		s := waitReady(t, ready, done)
		s.sched.OpenGate() // without Docker the reconciler never does
		return s, done, cancel
	}
	stop := func(done chan error, cancel context.CancelFunc) {
		t.Helper()
		cancel()
		if err := waitExit(t, done); err != nil {
			t.Fatal(err)
		}
	}
	const passphrase = "a long passphrase for this one test"
	addrs, done, cancel := start()
	a = newAdminSession(t, addrs.HTTPS, cfg.Data)
	a.reauth()
	a.must("state.set_passphrase", map[string]any{"passphrase": passphrase})
	project := func(name string) {
		t.Helper()
		a.must("services.create", map[string]any{"project": name, "name": "web", "image_ref": "nginx:1.27", "container_port": 80, "deploy": false})
	}
	apps := func() string {
		t.Helper()
		var names []string
		list, _ := a.must("services.list", map[string]any{})["services"].([]any)
		for _, s := range list {
			m, _ := s.(map[string]any)
			names = append(names, fmt.Sprint(m["service"]))
		}
		sort.Strings(names)
		return strings.Join(names, " ")
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(startWait); !ok(); time.Sleep(200 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("waited for", what)
			}
		}
	}
	status := func() map[string]any { return a.must("state.restore_status", map[string]any{}) }
	try := func(source, name, passphrase string) string {
		t.Helper()
		in := map[string]any{"source": source, "name": name}
		if passphrase != "" {
			in["passphrase"] = passphrase
		}
		id, _ := a.must("state.restore_try", in)["id"].(string)
		var run map[string]any
		until("the practice run", func() bool {
			run, _ = status()["try"].(map[string]any)
			return run != nil && run["id"] == id && run["state"] != "running"
		})
		if run["state"] != "ok" {
			t.Fatal(run["error"])
		}
		return id
	}
	confirm := func(action, try, passphrase string) {
		t.Helper()
		name, _ := status()["name"].(string)
		in := map[string]any{"try": try, "name": name, "code": a.nextCode()}
		if passphrase != "" {
			in["passphrase"] = passphrase
		}
		a.mustConfirm(action, name, in)
		if err := waitExit(t, done); err != nil {
			t.Fatalf("the server should stop cleanly to be started again: %v", err)
		}
	}
	restarted := func() {
		t.Helper()
		addrs, done, cancel = start()
		a.addr = addrs.HTTPS
		if code, _ := a.post("/api/v1/actions/state.restore_status", map[string]any{}); code != http.StatusUnauthorized {
			t.Errorf("the session from before: %d", code)
		}
		a.signInAgain()
		if j := journalOf(t, cfg.Data); j.Phase != statebackup.PhaseDone || j.Job == 0 {
			t.Fatalf("%+v", j)
		}
	}

	project("shop")
	a.fresh()
	a.must("housekeeping.run_now", map[string]any{})
	var backup string
	until("the backup", func() bool {
		list, _ := a.must("state.restore_sources", map[string]any{})["server"].([]any)
		if len(list) == 0 {
			return false
		}
		m, _ := list[0].(map[string]any)
		backup, _ = m["name"].(string)
		return true
	})
	project("blog")

	a.reauth()
	confirm("state.restore", try("server", backup, passphrase), passphrase)
	restarted()
	if got := apps(); got != "shop/web" {
		t.Fatalf("after the restore: %q", got)
	}
	back, _ := status()["back"].(map[string]any)
	kept, _ := back["name"].(string)
	a.reauth()
	confirm("state.restore_back", try("kept", kept, ""), "")
	restarted()
	if got := apps(); got != "blog/web shop/web" {
		t.Fatalf("after going back: %q", got)
	}
	stop(done, cancel)
}
