//go:build testhooks

package proxy

import "github.com/Docker-Hunterpedia/serverdock/internal/reqlog"

func init() {
	stallDisk = func(s *reqlog.Store, release <-chan struct{}) { s.StallWrites(release) }
}
