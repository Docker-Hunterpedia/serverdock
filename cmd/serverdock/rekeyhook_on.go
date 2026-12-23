//go:build testhooks

package main

import (
	"os"
	"path/filepath"
	"time"
)

// SERVERDOCK_TESTHOOK_REKEY_PAUSE names one point of the re-key ("before-commit", "committed", ...)
// at which `admin rekey-master` writes paused-<point> into SERVERDOCK_TESTHOOK_DIR and waits to be
// killed (plan 0046 E5). A shipped build does not compile this file.
func init() {
	point, dir := os.Getenv("SERVERDOCK_TESTHOOK_REKEY_PAUSE"), os.Getenv("SERVERDOCK_TESTHOOK_DIR")
	if point == "" || !filepath.IsAbs(dir) {
		return
	}
	rekeyHook = func(p string) error {
		if p != point {
			return nil
		}
		if err := os.WriteFile(filepath.Join(dir, "paused-"+point), []byte("1"), 0o600); err != nil {
			return err
		}
		for {
			time.Sleep(time.Hour) // the test kills the process
		}
	}
}
