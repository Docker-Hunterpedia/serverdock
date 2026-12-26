//go:build testhooks

package build

import "os"

// SERVERDOCK_TESTHOOK_GIT_URL makes every build fetch this URL instead of the saved
// repository's, and skips the address check of the host, so that a test can serve git from
// its own machine (plan 0043 C). A shipped build does not compile this file.
func testGitURL() string { return os.Getenv("SERVERDOCK_TESTHOOK_GIT_URL") }
