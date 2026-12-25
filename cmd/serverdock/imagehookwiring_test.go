package main

import (
	"log/slog"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// The hook route asks the deploy hooks of CI jobs (plan 0045 E).
func TestImageHookIsWired(t *testing.T) {
	w := newBuildWiring(nil, nil, dockerapi.New("/nonexistent"), "instance", slog.New(slog.DiscardHandler))
	if w.hooks.generic.ImageHook == nil {
		t.Error("the webhook route does not know deploy hooks")
	}
}
