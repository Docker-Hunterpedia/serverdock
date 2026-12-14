package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostupdate"
)

// execFlock starts a child that holds an fcntl write lock on path until it is killed. A
// shell cannot take fcntl locks, so the test binary re-runs itself as the holder.
func execFlock(t *testing.T, path string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldLock$")
	cmd.Env = append(os.Environ(), "SERVERDOCK_HOLD_LOCK="+path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1)
	if _, err := out.Read(buf); err != nil { // the child writes one byte once it holds the lock
		t.Fatalf("the lock holder did not start: %v", err)
	}
	return cmd
}

func TestHelperHoldLock(t *testing.T) {
	path := os.Getenv("SERVERDOCK_HOLD_LOCK")
	if path == "" {
		t.Skip("only the child of execFlock runs this")
	}
	rel, err := lockDpkg(path)
	if err != nil {
		os.Exit(3)
	}
	_ = rel
	os.Stdout.Write([]byte("x"))
	select {}
}

// B4: while a runner works, the alive file (root:serverdock 0640) holds a lock the service can ask about; afterwards it does not.
func TestRunnerHoldsTheAliveLock(t *testing.T) {
	r := newHostRig(t)
	path := filepath.Join(r.root, checks.RunAlivePath)
	probe := hostupdate.RunnerAlive(path)
	var during, seen bool
	r.prog.during = func(argv []string) { during, seen = probe(), true }
	r.request("check")
	r.run("check")
	if !seen || !during {
		t.Errorf("the lock was not held during the run (seen %v, alive %v)", seen, during)
	}
	if probe() {
		t.Error("the lock outlived the run")
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o640 {
		t.Errorf("alive file: %v %v", st, err)
	}
}

// holdAlive refuses when the lock cannot be taken, and sets owner and mode on an existing file.
func TestHoldAliveRefusesAndResetsModeAndGroup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.alive")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chmod(path, 0o644)
	rel, err := holdAlive(path, os.Geteuid(), os.Getegid())
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o640 {
		t.Errorf("mode %v on an existing 0644 file", st.Mode().Perm())
	}
	if _, err := holdAlive(path, os.Geteuid(), os.Getegid()); err == nil {
		t.Error("a second runner got the lock")
	}
	rel()
	rel2, err := holdAlive(path, os.Geteuid(), os.Getegid())
	if err != nil {
		t.Fatal(err)
	}
	rel2()
	// A link in place of the file is refused.
	link := filepath.Join(t.TempDir(), "l")
	os.Symlink(path, link)
	if _, err := holdAlive(link, os.Geteuid(), os.Getegid()); err == nil {
		t.Error("a link was followed")
	}
}

// A run whose alive lock is held elsewhere is refused as busy before any program runs.
func TestRunRefusedWhenTheAliveLockIsTaken(t *testing.T) {
	r := newHostRig(t)
	rel, err := holdAlive(filepath.Join(r.root, checks.RunAlivePath), os.Geteuid(), os.Getegid())
	if err != nil {
		os.MkdirAll(filepath.Join(r.root, "/run"), 0o755)
		if rel, err = holdAlive(filepath.Join(r.root, checks.RunAlivePath), os.Geteuid(), os.Getegid()); err != nil {
			t.Fatal(err)
		}
	}
	defer rel()
	r.request("check")
	r.run("check")
	if _, reason := r.refusal(); reason != checks.ReasonBusy {
		t.Errorf("reason %q", reason)
	}
	if len(r.prog.calls) != 0 {
		t.Errorf("a program ran: %v", r.prog.joined())
	}
}
