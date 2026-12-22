//go:build testhooks

package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// hooksCompiled is true only in a build made with -tags testhooks (internal/testbin
// builds the server that way so a test can SIGKILL it at a stage boundary; plan
// 0004 step 10). It is never in a shipped binary.
const hooksCompiled = true

// pausePoint is called at every stage boundary of a deploy. When the process
// environment names the point in SERVERDOCK_TESTHOOK_PAUSE (a comma separated list
// of "<stage>:<before|after>" names) and gives a directory in
// SERVERDOCK_TESTHOOK_DIR, it writes the file <dir>/paused-<name> (so the test
// knows the process is there) and then blocks forever: the test kills the process.
// pauseRelease lets an in-process test free a paused goroutine; it is nil (blocks
// forever) in a server binary.
var pauseRelease chan struct{}

func pausePoint(name string) {
	if os.Getenv("SERVERDOCK_TESTHOOK_ARMED") == "1" {
		// ARMED wins over PAUSE (plan 0036 D2).
		armedPause(name)
		return
	}
	list := os.Getenv("SERVERDOCK_TESTHOOK_PAUSE")
	dir := os.Getenv("SERVERDOCK_TESTHOOK_DIR")
	if list == "" || dir == "" {
		return
	}
	for _, n := range strings.Split(list, ",") {
		if n == name {
			_ = os.WriteFile(filepath.Join(dir, "paused-"+strings.ReplaceAll(name, ":", "-")), []byte("1"), 0o600)
			<-pauseRelease // nil in the binary: blocks until the test SIGKILLs the process
		}
	}
}

// armedPause is the one-shot pause of plan 0036 D2, used when SERVERDOCK_TESTHOOK_ARMED=1. The
// directory SERVERDOCK_TESTHOOK_DIR must be absolute, else it does nothing. A point pauses only if
// removing <dir>/arm-<name> succeeds, so one goroutine claims it and it pauses once. It then writes
// paused-<name>, polls every 50 ms for release-<name>, removes release-<name> and paused-<name>, and
// returns, so a test can kill the agent while the hub waits and then let the hub go on.
var armMu sync.Mutex

func armedPause(name string) {
	dir := os.Getenv("SERVERDOCK_TESTHOOK_DIR")
	if !filepath.IsAbs(dir) {
		return
	}
	file := strings.ReplaceAll(name, ":", "-")
	// The mutex makes the claim atomic between goroutines of this process even where concurrent
	// unlinks of one file can both succeed (observed on macOS); on Linux os.Remove alone is atomic.
	armMu.Lock()
	err := os.Remove(filepath.Join(dir, "arm-"+file))
	armMu.Unlock()
	if err != nil {
		return
	}
	paused := filepath.Join(dir, "paused-"+file)
	release := filepath.Join(dir, "release-"+file)
	_ = os.WriteFile(paused, []byte("1"), 0o600)
	for {
		if _, err := os.Stat(release); err == nil {
			_ = os.Remove(release)
			_ = os.Remove(paused)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// enqueueSeam, if a test sets it, runs between the moment a request has read the
// service's configuration and the moment its enqueue transaction starts, so a test can
// change the service in that window and see the transaction's own re-checks refuse.
var enqueueSeam func(point string)

func seam(point string) {
	if enqueueSeam != nil {
		enqueueSeam(point)
	}
}
