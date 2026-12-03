//go:build linux

package policy

import (
	"errors"
	"syscall"
)

// hasAccessACL reports whether p has a POSIX access ACL (the
// system.posix_acl_access attribute). A filesystem without extended attributes
// has none. Any other error means the directory cannot be checked.
func hasAccessACL(p string) (bool, error) {
	_, err := syscall.Getxattr(p, "system.posix_acl_access", nil)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, syscall.ENODATA), errors.Is(err, syscall.ENOTSUP):
		return false, nil
	}
	return false, err
}
