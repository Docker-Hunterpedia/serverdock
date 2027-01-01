//go:build !linux

package agentupgrade

import "errors"

// FreeBytes is not known off Linux; the caller then skips the check.
func FreeBytes(string) (uint64, error) { return 0, errors.New("not supported") }

// SameDisk reports whether two paths are on one file system.
func SameDisk(string, string) (bool, error) { return false, errors.New("not supported") }
