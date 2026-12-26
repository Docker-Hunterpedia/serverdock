//go:build !releasetestkeys

package main

// installTestHook is the place a test build cuts an install short (installhook_testkeys.go). A release build has
// nothing here.
func installTestHook(*installEnv) {}

// ownCapabilities is what this binary says it can do. A test build may leave one out.
func ownCapabilities() []string { return append([]string(nil), capabilities...) }
