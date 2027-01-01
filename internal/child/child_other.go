//go:build !linux

package child

import "os"

func protect() {}

func killed(*os.ProcessState) bool { return false }
