package main

import (
	"os"
	"os/exec"
	"testing"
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
