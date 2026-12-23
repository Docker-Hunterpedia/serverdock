//go:build !linux

package netdata

// freeSpace cannot be asked here; a full disk then shows when a piece is written.
func freeSpace(string) (uint64, bool) { return 0, false }
