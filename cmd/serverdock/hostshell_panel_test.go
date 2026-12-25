package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
)

// nextCode is a code of the admin's authenticator that was not used yet.
func (a *adminSession) nextCode() string {
	next := max(a.lastCtr+1, auth.TOTPCounter(time.Now()))
	for auth.TOTPCounter(time.Now()) < next-1 {
		time.Sleep(250 * time.Millisecond)
	}
	a.lastCtr = next
	return auth.TOTPCode(a.seed, next)
}

// terminal.open_host through the real server (plan 0047): the server's name and a code of
// its own for each shell, whatever window the session has; the code is audited by nobody;
// the fifth wrong code ends the session.
func TestOpenHostShellThroughTheServer(t *testing.T) {
	real := hostShell
	t.Cleanup(func() { hostShell = real })
	hostShell = func() *terminal.Host {
		return &terminal.Host{Name: "box.example.com",
			State: func() (string, bool, bool) { return "deploy", false, true },
			Dial: func(context.Context) (io.ReadWriteCloser, error) {
				panel, process := net.Pipe()
				_ = process.Close()
				return panel, nil
			}}
	}
	cfg := baseCfg(t)
	cfg.Proxy, cfg.Listen, cfg.HTTPSListen = true, testbinFree(t), testbinFree(t)
	addrs, stop := startServer(t, cfg)
	defer func() { _ = stop() }()
	a := newAdminSession(t, addrs.HTTPS, cfg.Data)

	open := func(code string) (int, map[string]any) {
		t.Helper()
		a.confirm = "box.example.com"
		defer func() { a.confirm = "" }()
		return a.post("/api/v1/actions/terminal.open_host", map[string]any{"code": code})
	}
	errorCode := func(out map[string]any) string {
		e, _ := out["error"].(map[string]any)
		s, _ := e["code"].(string)
		return s
	}

	a.reauth() // a fresh window, which counts for nothing here
	if code, out := a.post("/api/v1/actions/terminal.open_host", map[string]any{"code": "000000"}); code != http.StatusForbidden || errorCode(out) != "confirm" {
		t.Fatalf("without the server's name: %d %v", code, out)
	}
	if code, out := open(""); code != http.StatusBadRequest {
		t.Fatalf("with no code: %d %v", code, out)
	}
	if code, out := open("000000"); code != http.StatusForbidden || errorCode(out) != "invalid_code" || out["failures_left"] == nil {
		t.Fatalf("a wrong code: %d %v", code, out)
	}
	good := a.nextCode()
	code, out := open(good)
	data, _ := out["data"].(map[string]any)
	id, _ := data["id"].(string)
	if code != http.StatusOK || id == "" {
		t.Fatalf("open: %d %v", code, out)
	}
	if code, out := open("000000"); code != http.StatusConflict {
		t.Fatalf("a second shell: %d %v", code, out)
	}
	a.must("terminal.end", map[string]any{"id": id})
	if code, out := open(good); code != http.StatusForbidden || errorCode(out) != "code_reused" {
		t.Fatalf("the same code again: %d %v", code, out)
	}

	var rows, leaked int
	if err := addrs.db.R.QueryRow(`SELECT count(*), ifnull(sum(instr(args_json, ?)), 0) FROM audit_log WHERE action = 'terminal.open_host'`, good).Scan(&rows, &leaked); err != nil {
		t.Fatal(err)
	}
	if rows == 0 || leaked != 0 {
		t.Fatalf("audit: %d rows, the code in %d", rows, leaked)
	}

	var last int
	var answer map[string]any
	for range 5 {
		if last, answer = open("000000"); last == http.StatusUnauthorized {
			break
		}
	}
	if last != http.StatusUnauthorized || errorCode(answer) != "revoked" {
		t.Fatalf("five wrong codes: %d %v", last, answer)
	}
	if code, _ := a.action("terminal.list", map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("the session is still good: %d", code)
	}
}
