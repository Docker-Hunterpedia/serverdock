package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

// ServerDock does not update itself while a change waits for Keep; one that is past its time
// goes back first, so that a dead timer does not block the update until somebody opens a page
// (plan 0060 D3).
func TestSelfUpdateEndsAChangeThatIsPastItsTime(t *testing.T) {
	st := storetest.Open(t)
	root := t.TempDir()
	change := filepath.Join(root, checks.HostSSHChange)
	for p, b := range map[string]string{change: `{"boot_id":"x"}`, filepath.Join(root, "/proc/sys/kernel/random/boot_id"): "x\n"} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(b), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	m := &maintenance{st: st, jobs: jobs.NewStore(st, nil), data: t.TempDir(), now: time.Now, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		hostFS: checks.OSFS{Root: root}}
	if _, err := m.startUpdate(context.Background(), "9.9.9"); err == nil || !strings.Contains(err.Error(), "SSH sign-in is waiting for Keep") {
		t.Fatal(err)
	}
	m.endOverdue = func(context.Context) { _ = os.Remove(change) }
	if _, err := m.startUpdate(context.Background(), "9.9.9"); err == nil || strings.Contains(err.Error(), "waiting for Keep") {
		t.Fatal(err)
	}
}
