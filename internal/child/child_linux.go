//go:build linux

package child

import (
	"os"
	"syscall"
)

// protect lowers the child's priority (the unit allows no other program to be started, so
// there is no nice to call) and makes it the first to be killed for memory.
func protect() {
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, 0, 19)
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0o600)
}

func killed(s *os.ProcessState) bool {
	w, ok := s.Sys().(syscall.WaitStatus)
	return ok && w.Signaled() && w.Signal() == syscall.SIGKILL
}
