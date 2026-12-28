//go:build !linux

package main

import (
	"context"
	"errors"
	"io"
)

const hostKeysChildArg = "host-keys-child"

func execKeysChild(context.Context, keysTask) (keysAnswer, error) {
	return keysAnswer{}, errors.New("server jobs run on Linux only")
}

func hostKeysChildMain(io.Reader, io.Writer) int { return 1 }
