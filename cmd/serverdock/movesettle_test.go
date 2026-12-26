package main

import (
	"context"
	"sync"
	"testing"
)

// The sync of a server starts the settle of moved names and does not wait for it.
func TestStartMoveSettleDoesNotWait(t *testing.T) {
	var bg sync.WaitGroup
	called, release := make(chan struct{}), make(chan struct{})
	startMoveSettle(context.Background(), &bg, func(context.Context) {
		close(called)
		<-release
	})
	<-called // it runs, and startMoveSettle has returned while it still blocks
	close(release)
	bg.Wait()
	startMoveSettle(context.Background(), &bg, nil)
}
