//go:build testhooks

package deploy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The testhooks build reads the stable time from the environment, only within 1 s to 10 min.
func TestRenewStableHookBounds(t *testing.T) {
	for _, c := range []struct {
		value string
		want  time.Duration
	}{
		{"", RenewStable}, {"15s", 15 * time.Second}, {"1s", time.Second}, {"10m", 10 * time.Minute},
		{"999ms", RenewStable}, {"10m1s", RenewStable}, {"0", RenewStable}, {"-5s", RenewStable}, {"soon", RenewStable},
	} {
		t.Setenv("SERVERDOCK_TESTHOOK_RENEW_STABLE", c.value)
		if got := renewStable(); got != c.want {
			t.Errorf("%q: renewStable() = %s, want %s", c.value, got, c.want)
		}
	}
}

// renewPause pauses only an armed process, at the named point.
func TestRenewPauseNeedsTheArmedHook(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SERVERDOCK_TESTHOOK_DIR", dir)
	arm := filepath.Join(dir, "arm-renew-installed")
	if err := os.WriteFile(arm, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SERVERDOCK_TESTHOOK_ARMED", "")
	renewPause("renew:installed")
	if _, err := os.Stat(arm); err != nil {
		t.Fatalf("claimed without ARMED: %v", err)
	}
	t.Setenv("SERVERDOCK_TESTHOOK_ARMED", "1")
	done := make(chan struct{})
	go func() { renewPause("renew:installed"); close(done) }()
	paused := filepath.Join(dir, "paused-renew-installed")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(paused); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no marker file")
		}
	}
	select {
	case <-done:
		t.Fatal("returned before the release")
	default:
	}
	if err := os.WriteFile(filepath.Join(dir, "release-renew-installed"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("not released")
	}
}
