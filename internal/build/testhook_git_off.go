//go:build !testhooks

package build

// testGitURL is "" in every shipped build: only testhook_git_on.go reads a URL.
func testGitURL() string { return "" }
