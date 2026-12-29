//go:build !linux

package hostjob

// Alive cannot be told here, so it counts as alive.
func Alive(string) bool { return true }
