//go:build !unix

package siteops

import "errors"

func statSpace(string) (uint64, uint64, bool, error) {
	return 0, 0, false, errors.New("free space is not readable on this OS")
}
