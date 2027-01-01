//go:build !linux

package main

import "errors"

func statfs(string) (int64, uint64, error) { return 0, 0, errors.New("server jobs run on Linux only") }
