//go:build !testhooks

package deploy

import (
	"os"
	"path/filepath"
	"testing"
)

// A shipped build has no renewal hooks (plan 0046 E1): the variables change nothing.
func TestRenewHooksAreAbsentFromAShippedBuild(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SERVERDOCK_TESTHOOK_RENEW_STABLE", "1s")
	t.Setenv("SERVERDOCK_TESTHOOK_ARMED", "1")
	t.Setenv("SERVERDOCK_TESTHOOK_DIR", dir)
	if got := renewStable(); got != RenewStable {
		t.Errorf("renewStable() = %s, want %s", got, RenewStable)
	}
	arm := filepath.Join(dir, "arm-renew-installed")
	if err := os.WriteFile(arm, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	renewPause("renew:installed") // returns at once
	if _, err := os.Stat(arm); err != nil {
		t.Errorf("the armed file was claimed by a shipped build: %v", err)
	}
}
