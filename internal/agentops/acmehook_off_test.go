//go:build !testhooks

package agentops

import "testing"

// Without -tags testhooks the hook is not compiled: the variable is never read, and the remote
// check still refuses a directory that is not Let's Encrypt's.
func TestACMEHookIgnoredWithoutTag(t *testing.T) {
	if extraACMEDirectory(nil) != "" {
		t.Fatal("the default build reads the hook")
	}
	t.Setenv("SERVERDOCK_TESTHOOK_ACME_DIRECTORY", "https://127.0.0.1:14000/dir")
	if extra := extraACMEDirectory(nil); extra != "" {
		t.Fatalf("extra = %q", extra)
	}
	err := checkRemoteApply(ApplyArgs{ACME: &ACMESpec{Directory: "https://127.0.0.1:14000/dir"}}, extraACMEDirectory(nil))
	if err == nil {
		t.Fatal("a remote agent accepted the Pebble directory in a default build")
	}
}
