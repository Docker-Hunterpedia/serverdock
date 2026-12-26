//go:build !unix

package build

import "errors"

func diskFree(string) (free, total uint64, err error) {
	return 0, 0, errors.New("free space is not readable on this OS")
}
