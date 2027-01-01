package main

import (
	"context"
	"errors"
	"testing"
)

// The room that the disk finding compares is Docker's, where the databases' volumes are.
func TestTheDiskOfADatabaseIsDockers(t *testing.T) {
	statfs := func(path string) (int64, uint64, error) {
		if path == "/mnt/docker" {
			return 0, 7, nil
		}
		if path == "/gone" {
			return 0, 0, errors.New("no such file")
		}
		return 0, 99, nil
	}
	root := func(dir string, err error) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return dir, err }
	}
	if n, err := dockerDiskFree(root("/mnt/docker", nil), statfs)(); err != nil || n != 7 {
		t.Error(n, err)
	}
	for name, r := range map[string]func(context.Context) (string, error){
		"Docker does not answer": root("", errors.New("down")),
		"no root":                root("", nil),
		"not an absolute path":   root("docker", nil),
		"not seen from here":     root("/gone", nil),
	} {
		if n, err := dockerDiskFree(r, statfs)(); err == nil {
			t.Error(name, n)
		}
	}
}
