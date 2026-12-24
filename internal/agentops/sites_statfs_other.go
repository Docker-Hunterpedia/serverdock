//go:build !unix

package agentops

import "errors"

func statInodes(string) (uint64, bool, error) {
	return 0, false, errors.New("free file entries are not readable on this OS")
}
