//go:build !linux

package main

import (
	"fmt"
	"io"
)

func hostShellSessionMain(stderr io.Writer) int {
	fmt.Fprintln(stderr, "serverdock host-shell-session: Linux only")
	return 1
}
