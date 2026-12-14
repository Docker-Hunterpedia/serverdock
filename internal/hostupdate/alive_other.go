//go:build !linux

package hostupdate

// RunnerAlive cannot tell on this system: a runner is assumed alive.
func RunnerAlive(string) func() bool { return func() bool { return true } }
