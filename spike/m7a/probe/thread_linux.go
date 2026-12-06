//go:build m7aspike && linux

package main

import "runtime"

func lockThread() { runtime.LockOSThread() }
