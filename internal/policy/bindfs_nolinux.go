//go:build unix && !linux

package policy

// hasAccessACL: off Linux ServerDock's bind mounts are development-only and the
// POSIX ACL attribute is not read.
func hasAccessACL(string) (bool, error) { return false, nil }
