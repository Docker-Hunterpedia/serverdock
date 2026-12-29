package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// While a firewall change waits for Keep, upgrade and uninstall change nothing (plan 0050 D5).
func TestUpgradeAndUninstallWaitForTheFirewall(t *testing.T) {
	h := newHost(t)
	h.uninstallSetup()
	p := h.p(checks.HostFirewallChange)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"boot_id":"x"}`), 0o640); err != nil {
		t.Fatal(err)
	}
	before := h.snapshot()
	code, out := h.uninstall(uninstallOpts{Yes: true})
	if code == 0 || !strings.Contains(out, textFirewallWaits) {
		t.Fatalf("uninstall: %d\n%s", code, out)
	}
	h.out.Reset()
	if code := runUpgrade(context.Background(), h.env, upgradeOpts{}); code == 0 || !strings.Contains(h.out.String(), textFirewallWaits) {
		t.Fatalf("upgrade: %d\n%s", code, h.out.String())
	}
	if h.snapshot() != before {
		t.Error("something was changed")
	}
}
