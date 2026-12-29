//go:build !linux

package hostjob

import (
	"errors"
	"net"
)

var errLinux = errors.New("Linux only")

// PeerUID, DropToUser and HoldAlive work on Linux only.
func PeerUID(net.Conn) (int, error) { return -1, errLinux }

// DropToUser works on Linux only.
func DropToUser(int, int) error { return errLinux }

// HoldAlive works on Linux only.
func HoldAlive(string, int, int) (func(), error) { return nil, errLinux }
