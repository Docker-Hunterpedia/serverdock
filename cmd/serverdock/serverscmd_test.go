package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

func TestServersConsoleCommands(t *testing.T) {
	data := t.TempDir()
	if err := os.Chmod(data, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := serversMain(append(args, "--data", data), &out, &errb)
		return code, out.String(), errb.String()
	}
	if code, _, e := run("add", "web-1"); code != 1 || !strings.Contains(e, "--agent-listen") {
		t.Fatalf("add without a CA: %d %s", code, e)
	}
	if err := os.MkdirAll(filepath.Join(data, "pki"), 0o700); err != nil {
		t.Fatal(err)
	}
	fp := "sha256:" + strings.Repeat("cd", 32)
	if err := os.WriteFile(filepath.Join(data, "pki", "ca.fingerprint"), []byte(fp+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, e := run("add", "web-1", "--expires", "30m", "--server", "wss://hub.example:7443/agent/connect")
	if code != 0 || !strings.Contains(out, fp) || !strings.Contains(out, "--enroll-token-file") {
		t.Fatalf("add: %d %s %s", code, out, e)
	}
	if code, _, e := run("add", "WEB-1"); code != 0 {
		t.Fatalf("a pending server gets a new token: %d %s", code, e)
	}
	if code, out, _ := run("list"); code != 0 || !strings.Contains(out, "web-1") || !strings.Contains(out, "pending") {
		t.Fatalf("list: %d %s", code, out)
	}
	if code, out, e := run("revoke", "web-1"); code != 0 || !strings.Contains(out, "Revoked web-1") {
		t.Fatalf("revoke: %d %s %s", code, out, e)
	}
	if code, out, _ := run("list"); code != 0 || !strings.Contains(out, "revoked") {
		t.Fatalf("list after revoke: %s", out)
	}
	// While an update is on trial a rollback would bring the server back: said.
	if code, out, _ := run("revoke", "web-1"); code != 0 || strings.Contains(out, "on trial") {
		t.Fatalf("no update: %d %s", code, out)
	}
	if err := update.Write(data, &update.State{Format: 1, From: "0.1.0", To: "0.2.0", Phase: update.PhaseTrial, Snapshot: "update-snapshot-x.db", StartedAt: time.Now(), JobID: 1}); err != nil {
		t.Fatal(err)
	}
	if code, out, e := run("revoke", "web-1"); code != 0 || !strings.Contains(out, "this revoke is undone") {
		t.Fatalf("on trial: %d %s %s", code, out, e)
	}
	if code, _, _ := run("add", "local"); code != 2 {
		t.Fatal("the reserved name was accepted")
	}
	if code, _, _ := run("frobnicate"); code != 2 {
		t.Fatal("unknown subcommand")
	}
	// A running server holds the lock: add and revoke say where to go instead.
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if code, _, e := run("revoke", "web-1"); code != 1 || !strings.Contains(e, "use the Servers page in the panel") {
		t.Fatalf("revoke while running: %d %s", code, e)
	}
	if code, out, _ := run("list"); code != 0 || !strings.Contains(out, "web-1") {
		t.Fatalf("list while running: %d %s", code, out)
	}
}
