//go:build testhooks

package deploy

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// With -tags testhooks (what internal/testbin builds the server with) a named
// pause point writes its marker file and blocks; every other name returns.
func TestPausePointBlocksOnlyWhereNamed(t *testing.T) {
	if !hooksCompiled {
		t.Fatal("hooksCompiled is false in a testhooks build")
	}
	pauseRelease = make(chan struct{})
	t.Cleanup(func() { close(pauseRelease) }) // frees the paused goroutine; the variable stays set
	dir := t.TempDir()
	t.Setenv("SERVERDOCK_TESTHOOK_PAUSE", "health:before,pull:after")
	t.Setenv("SERVERDOCK_TESTHOOK_DIR", dir)
	other := make(chan struct{})
	go func() { pausePoint("start:before"); close(other) }()
	select {
	case <-other:
	case <-time.After(2 * time.Second):
		t.Fatal("an unnamed point blocked")
	}
	paused := make(chan struct{})
	go func() { pausePoint("health:before"); close(paused) }() // blocks for good (the test process ends)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "paused-health-before")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no marker file")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-paused:
		t.Fatal("the named point returned")
	case <-time.After(50 * time.Millisecond):
	}
}

func armedEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SERVERDOCK_TESTHOOK_ARMED", "1")
	t.Setenv("SERVERDOCK_TESTHOOK_DIR", dir)
	return dir
}

func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.WriteFile(p, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitFile(t *testing.T, p string) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(p); err == nil {
			return
		}
	}
	t.Fatalf("%s did not appear", p)
}

func TestArmedPauseIsOneShotAndReleases(t *testing.T) {
	dir := armedEnv(t)
	// Not armed: returns at once.
	done := make(chan struct{})
	go func() { pausePoint("health:before"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("an unarmed point blocked")
	}
	touch(t, filepath.Join(dir, "arm-health-before"))
	first := make(chan struct{})
	go func() { pausePoint("health:before"); close(first) }()
	paused := filepath.Join(dir, "paused-health-before")
	waitFile(t, paused)
	if _, err := os.Stat(filepath.Join(dir, "arm-health-before")); err == nil {
		t.Error("the arm file was not consumed")
	}
	second := make(chan struct{})
	go func() { pausePoint("health:before"); close(second) }() // the arm file is gone: no second pause
	select {
	case <-second:
	case <-time.After(2 * time.Second):
		t.Fatal("a second pass paused")
	}
	select {
	case <-first:
		t.Fatal("the paused point returned before the release")
	default:
	}
	touch(t, filepath.Join(dir, "release-health-before"))
	select {
	case <-first:
	case <-time.After(3 * time.Second):
		t.Fatal("the release did not free the point")
	}
	for _, f := range []string{"paused-health-before", "release-health-before"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s was not removed after the release", f)
		}
	}
}

func TestArmedPauseOnlyOneGoroutineClaims(t *testing.T) {
	dir := armedEnv(t)
	touch(t, filepath.Join(dir, "arm-pull-before"))
	var wg sync.WaitGroup
	returned := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); pausePoint("pull:before"); returned <- i }(i)
	}
	waitFile(t, filepath.Join(dir, "paused-pull-before"))
	select {
	case <-returned: // the goroutine that did not claim
	case <-time.After(2 * time.Second):
		t.Fatal("neither goroutine returned")
	}
	select {
	case <-returned:
		t.Fatal("both returned before the release")
	case <-time.After(150 * time.Millisecond):
	}
	touch(t, filepath.Join(dir, "release-pull-before"))
	wg.Wait()
}

func TestArmedPauseRefusesRelativeDir(t *testing.T) {
	t.Setenv("SERVERDOCK_TESTHOOK_ARMED", "1")
	t.Setenv("SERVERDOCK_TESTHOOK_DIR", "rel")
	done := make(chan struct{})
	go func() { pausePoint("pull:before"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a relative directory paused")
	}
}

func TestArmedWinsOverPause(t *testing.T) {
	dir := armedEnv(t)
	t.Setenv("SERVERDOCK_TESTHOOK_PAUSE", "pull:before") // would block forever on a nil release channel
	done := make(chan struct{})
	go func() { pausePoint("pull:before"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("PAUSE was used although ARMED is set")
	}
	if _, err := os.Stat(filepath.Join(dir, "paused-pull-before")); err == nil {
		t.Error("a paused file was written")
	}
}

func TestUnarmedPauseUnchanged(t *testing.T) {
	// The pause blocks on pauseRelease (nil, or closed by an earlier test): this test only looks at what it
	// wrote and left alone, and never touches the variable, so it cannot race with that test's goroutine.
	dir := t.TempDir()
	t.Setenv("SERVERDOCK_TESTHOOK_ARMED", "0")
	t.Setenv("SERVERDOCK_TESTHOOK_PAUSE", "pull:before")
	t.Setenv("SERVERDOCK_TESTHOOK_DIR", dir)
	touch(t, filepath.Join(dir, "arm-pull-before"))
	go pausePoint("pull:before")
	waitFile(t, filepath.Join(dir, "paused-pull-before"))
	if _, err := os.Stat(filepath.Join(dir, "arm-pull-before")); err != nil {
		t.Error("an unarmed point consumed the arm file")
	}
}
