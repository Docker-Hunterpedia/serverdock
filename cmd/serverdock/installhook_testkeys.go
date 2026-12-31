//go:build releasetestkeys

package main

import (
	"bytes"
	"slices"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// killAfterFile names one installer step. When it exists, is owned by root and cannot be written by anyone else
// (release.ReadRootOwnedFile judges the open descriptor, never a path that could be swapped), the install and
// upgrade entry points of THIS build (installTestHook is called from those two only, not from uninstall or the
// checks) kill their whole process group with SIGKILL right after that step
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

// restoreTrialDiesFile, when it exists as killAfterFile must, ends every start of a restored
// state that is on trial, just before it would be called passed: the end-to-end job cannot hit
// that moment from outside.
var restoreTrialDiesFile = "/etc/serverdock-e2e/restore-trial-dies"

func testDieOnRestoreTrial() {
	if _, ok := readKillAfter(restoreTrialDiesFile); ok {
		_ = syscall.Kill(syscall.Getpid(), syscall.SIGKILL)
	}
}

// readKillAfter returns the step named in the file, or false when the file is missing, a symbolic link, not a
// regular file, not owned by root, writable by group or others, or larger than 64 bytes.
func readKillAfter(path string) (string, bool) {
	b, err := release.ReadRootOwnedFile(path, 64)
	if err != nil {
		return "", false
	}
	step := string(bytes.TrimSpace(b))
	return step, step != ""
}

// repairBaseFile names another releases URL for the repair of the panel, for the end-to-end
// job's local release server. It is read as killAfterFile is: root's alone, in this build only.
var repairBaseFile = "/etc/serverdock-e2e/repair-base-url"

func repairBaseURL() string {
	u, _ := readKillAfter(repairBaseFile)
	return u
}

// testNoSelfUpdate is stamped "1" (-X main.testNoSelfUpdate=1) into the releases of the install end-to-end job:
// `serverdock upgrade` refuses to upgrade a program that can update itself (plan 0010), and those scenarios are
// about the upgrade command. The self-update path has its own preflight on real release files.
var testNoSelfUpdate string

func ownCapabilities() []string {
	return slices.DeleteFunc(append([]string(nil), capabilities...), func(c string) bool {
		return testNoSelfUpdate == "1" && c == "self-update"
	})
}
