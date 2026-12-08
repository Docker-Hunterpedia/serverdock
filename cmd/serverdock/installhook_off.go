//go:build !releasetestkeys

package main

// installTestHook is the place a test build cuts an install short (installhook_testkeys.go). A release build has
// nothing here.
func installTestHook(*installEnv) {}
