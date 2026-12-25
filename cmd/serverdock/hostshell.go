package main

import (
	"fmt"
	"io"
)

// hostShellMain serves "host-shell" and "host-shell-session" (plan 0047, track B).
func hostShellMain(args []string, _, stderr io.Writer) int {
	fmt.Fprintf(stderr, "serverdock %s: the server shell is not built in this version\n", args[0])
	return 1
}
