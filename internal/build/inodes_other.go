//go:build !unix

package build

func freeInodes(string) (uint64, bool) { return 0, false }
