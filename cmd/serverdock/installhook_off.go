//go:build !releasetestkeys

package main

// installTestHook is the place a test build cuts an install short (installhook_testkeys.go). A release build has
// nothing here.
func installTestHook(*installEnv) {}

// testDieOnRestoreTrial is for the end-to-end job's build alone.
func testDieOnRestoreTrial() {}

// repairBaseURL is where a repair downloads from: "" is the release page, and a release
// build knows no other.
func repairBaseURL() string { return "" }

// ownCapabilities is what this binary says it can do. A test build may leave one out.
func ownCapabilities() []string { return append([]string(nil), capabilities...) }
