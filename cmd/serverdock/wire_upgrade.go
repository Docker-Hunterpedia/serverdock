package main

import "github.com/Docker-Hunterpedia/serverdock/internal/backup"

// wireUpgrade is track D's (plan 0042): it sets Hooks.CheckQueue, Hooks.CheckRun,
// Hooks.Convert, Hooks.CommitUpgrade and Hooks.HelpersGone, and registers the upgrade action.
func wireUpgrade(t *tracks, d trackDeps) {
	deps := &backup.Deps{DB: d.DB, Box: d.Box, Ops: d.Ops, S3Dial: d.S3Dial, Dirs: d.Dirs, Log: d.Log}
	backup.UpgradeHooks(deps, t.Hooks)
	t.Hooks.VolumeVersion = deps.VolumeVersion
}
