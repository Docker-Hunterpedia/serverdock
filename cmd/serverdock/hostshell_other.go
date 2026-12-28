//go:build !linux

package main

import (
	"errors"
	"fmt"
	"io"
	"net"
)

func hostShellSessionMain(stderr io.Writer) int {
	fmt.Fprintln(stderr, "serverdock host-shell-session: Linux only")
	return 1
}

func peerUID(*net.UnixConn) (int, error) { return -1, errors.New("Linux only") }

func dropToUser(int, int) error { return errors.New("Linux only") }
