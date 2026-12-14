//go:build !linux

package main

import (
	"errors"
	"time"
)

type reqResult int

const (
	reqMissing reqResult = iota
	reqFile
	reqBad
)

func consumeRequest(string, string, uint32) (reqResult, time.Time, error) {
	return reqBad, time.Time{}, errors.New("host updates run on Linux only")
}

func secureDir(string, string, int, int) error { return errors.New("host updates run on Linux only") }

func holdAlive(string, int, int) (func(), error) {
	return nil, errors.New("host updates run on Linux only")
}
