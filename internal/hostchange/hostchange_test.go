package hostchange

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLockWriteAndTimer(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	unlock, err := Lock(ctx, filepath.Join(dir, "a.lock"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(ctx, filepath.Join(dir, "a.lock"), 0); err == nil {
		t.Fatal("taken twice")
	}
	unlock()
	p := filepath.Join(dir, "state")
	// A link in the way is replaced, never followed.
	other := filepath.Join(dir, "other")
	if err := os.Symlink(other, p); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(p, []byte("x"), os.Geteuid(), os.Getegid(), 0o640); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(p)
	if _, oerr := os.Lstat(other); err != nil || st.Mode() != 0o640 || oerr == nil {
		t.Fatal(st, err, oerr)
	}
	var calls []string
	run := func(_ context.Context, argv ...string) ([]byte, error) {
		calls = append(calls, strings.Join(argv, " "))
		return nil, nil
	}
	if _, err := ArmTimer(ctx, run, "u", 60, "systemctl", "start", "x"); err != nil {
		t.Fatal(err)
	}
	StopTimer(ctx, run, "u")
	want := []string{"systemctl stop u.timer u.service", "systemctl reset-failed u.timer u.service",
		"systemd-run --collect --quiet --unit=u --on-active=60s --timer-property=AccuracySec=100ms systemctl start x", "systemctl stop u.timer"}
	if !slices.Equal(calls, want) {
		t.Fatal(calls)
	}
}
