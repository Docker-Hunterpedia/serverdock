//go:build !releasetestkeys

package release

// testKeyOverride does nothing in a release build: the only keys are the committed ones.
func testKeyOverride() (*KeySet, bool) { return nil, false }
