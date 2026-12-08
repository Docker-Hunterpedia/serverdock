package main

import (
	"os"
	"os/signal"
	"syscall"
)

// holdSIGPIPE catches SIGPIPE until the returned function is called. Without it, a write to
// a closed pipe on stdout or stderr (a `| tee` that died) ends the process at once, which
// is the one thing that must not happen between the stop and the restart of an install.
// With it the write only fails, and say and the report writers ignore that failure.
// The signal is caught, not ignored, so a program started from here gets the default again.
func holdSIGPIPE() func() {
	ch := make(chan os.Signal, 1) // never read: a full channel drops the signal, which is the point
	signal.Notify(ch, syscall.SIGPIPE)
	return func() { signal.Stop(ch) }
}
