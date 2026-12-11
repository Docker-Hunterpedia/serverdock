package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
)

// TestDailyRestartNeededIgnoresTaskSwitches: the restart-needed observation is a step of
// every daily run, before the wrapped hook, so no task switch (the digest included) can
// silence it, and only that check is observed.
func TestDailyRestartNeededIgnoresTaskSwitches(t *testing.T) {
	root := t.TempDir()
	for p, c := range map[string]string{
		"/etc/os-release":           "ID=ubuntu\nID_LIKE=debian\n",
		"/run/reboot-required":      "*** System restart required ***\n",
		"/etc/ssh/sshd_config":      "PasswordAuthentication yes\n", // bad too, but not observed by this step
		"/run/reboot-required.pkgs": "libc6\n",
	} {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var opened []shield.Transition
	eps := shield.NewEpisodes(context.Background(), shield.EpisodesDeps{Notify: func(_ context.Context, tr shield.Transition) {
		if tr.Opened {
			opened = append(opened, tr)
		}
	}})
	sd := shield.Deps{Episodes: eps, Checks: shield.NewHostChecks(shield.HostChecksDeps{FS: checks.OSFS{Root: root}})}
	nextCalls := 0
	hook := dailyWithRestartCheck(func(context.Context) { nextCalls++ }, sd)
	hook(context.Background())
	hook(context.Background())
	if nextCalls != 2 {
		t.Fatalf("the wrapped hook ran %d times", nextCalls)
	}
	if len(opened) != 1 || opened[0].Episode.Key != shield.CheckRestart || !opened[0].Episode.Quiet {
		t.Fatalf("%+v", opened)
	}
	// No shield parts: the daily run still goes on.
	dailyWithRestartCheck(func(context.Context) { nextCalls++ }, shield.Deps{})(context.Background())
	if nextCalls != 3 {
		t.Fatal("the wrapped hook did not run without shield parts")
	}
}
