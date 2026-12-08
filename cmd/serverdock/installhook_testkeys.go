//go:build releasetestkeys

package main

import (
	"bytes"
	"os"
	"syscall"
)

// killAfterFile names one installer step. When it exists, is owned by root and cannot be written by anyone else,
// the install and upgrade of THIS build kill their whole process group with SIGKILL right after that step
// (internal/installsteps has the names). The install end-to-end job (plan 0009 step 11a, "killed after each
// step") needs a cut that lands exactly at a step and cannot be missed; a watcher outside the process cannot
// promise that. A build without the releasetestkeys tag has neither the hook nor the path
// (TestReleaseBuildEmbedsOnlyProductionKeyIDs).
var killAfterFile = "/etc/serverdock-e2e/kill-after"

func installTestHook(e *installEnv) {
	step, ok := readKillAfter(killAfterFile)
	if !ok {
		return
	}
	prev := e.Hook
	e.Hook = func(s string) error {
		if prev != nil {
			if err := prev(s); err != nil {
				return err
			}
		}
		if s == step {
			// Signal 0 targets the caller's process group: the installer, the script or the wrapper that runs
			// it, and sudo. What is left on the host is exactly what an interrupted install leaves.
			_ = syscall.Kill(0, syscall.SIGKILL)
		}
		return nil
	}
}

// readKillAfter returns the step named in the file, or false when the file is missing, not a regular file, not
// owned by root, or writable by group or others.
func readKillAfter(path string) (string, bool) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o022 != 0 {
		return "", false
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != 0 {
		return "", false
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) > 64 {
		return "", false
	}
	step := string(bytes.TrimSpace(b))
	return step, step != ""
}
