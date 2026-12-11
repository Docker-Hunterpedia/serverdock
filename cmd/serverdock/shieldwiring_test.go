package main

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func dataWithAllowlist(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	acc := shield.NewAccess(context.Background(), shield.AccessDeps{Store: st})
	e, err := shield.ValidateEntries([]shield.AccessInEntry{{CIDR: "203.0.113.7"}}, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	me := netip.MustParseAddr("203.0.113.7")
	if _, err := acc.Propose(context.Background(), e, me); err != nil {
		t.Fatal(err)
	}
	if _, err := acc.Confirm(context.Background(), me); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAccessResetDirectWhenUnlocked(t *testing.T) {
	dir := dataWithAllowlist(t)
	var out, errb bytes.Buffer
	if code := accessReset([]string{"reset", "--data", dir}, os.Geteuid(), &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "cleared") {
		t.Fatalf("output: %s", out.String())
	}
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	_ = st.R.QueryRow(`SELECT count(*) FROM meta WHERE key = ?`, shield.MetaPanelAccess).Scan(&n)
	if n != 0 {
		t.Fatal("the list is still stored")
	}
	var action string
	if err := st.R.QueryRow(`SELECT action FROM audit_log WHERE action = 'access.reset' AND actor_kind = 'system'`).Scan(&action); err != nil {
		t.Fatalf("no audit row: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "run", shield.ResetFileName)); !os.IsNotExist(err) {
		t.Fatal("a reset file was left although the reset was done directly")
	}
}

func TestAccessResetFileWhenServerRuns(t *testing.T) {
	dir := dataWithAllowlist(t)
	// A "server" holds the data-directory lock.
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var out, errb bytes.Buffer
	if code := accessReset([]string{"reset", "--data", dir}, os.Geteuid(), &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "running") {
		t.Fatalf("output: %s", out.String())
	}
	p := filepath.Join(dir, "run", shield.ResetFileName)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("reset file: %v %v", fi, err)
	}
	// The running server acts on it at the next refused request.
	acc := shield.NewAccess(context.Background(), shield.AccessDeps{Store: st, RunDir: filepath.Join(dir, "run")})
	if acc.State().Active == nil || len(acc.State().Active) != 1 {
		t.Fatalf("state before: %+v", acc.State())
	}
	r := reqFrom("198.51.100.9")
	if !acc.Allowed(r) {
		t.Fatal("the running server did not act on the reset file")
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatal("the reset file is still there")
	}
	// The server never needed stopping: the same store is still open and writable.
	if err := st.WriteTx(context.Background(), func(tx *sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestAccessResetAsRootPrintsSudoCommand(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a data directory owned by a user other than root")
	}
	dir := dataWithAllowlist(t)
	var out, errb bytes.Buffer
	if code := accessReset([]string{"reset", "--data", dir}, 0, &out, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errb.String(), "sudo -u ") || !strings.Contains(errb.String(), "serverdock access reset --data "+dir) {
		t.Fatalf("stderr: %s", errb.String())
	}
	if code := accessReset([]string{"bogus"}, 0, &out, &errb); code != 2 {
		t.Fatalf("usage exit %d", code)
	}
}

func TestDoctorWritesHostStatusOnlyAsRoot(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "serverdock-host")
	rep := &checks.Report{}
	var errb bytes.Buffer
	if writeHostStatus(rep, 1000, dir, time.Now(), &errb) {
		t.Fatal("a non-root doctor wrote the host status")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("a non-root doctor created the directory")
	}
	// As "root" (the test user owns what it creates, which WriteHostStatus checks).
	if !writeHostStatus(rep, 0, dir, time.Now(), &errb) {
		t.Fatalf("not written: %s", errb.String())
	}
	b, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := checks.DecodeHostStatus(b)
	if err != nil || h.Checks.SSHPassword != checks.TriUnknown || h.Checks.Firewall != checks.FirewallUnknown {
		t.Fatalf("%+v %v", h, err)
	}
}

func reqFrom(peer string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "https://panel.example.com/", nil)
	r.RemoteAddr = netip.AddrPortFrom(netip.MustParseAddr(peer), 40000).String()
	return r
}
