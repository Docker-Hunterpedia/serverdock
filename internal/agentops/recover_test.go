package agentops_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// An agent that starts looks for a cut-off copy by itself: nothing has asked it for anything.
func TestRecoverCopiesAtStart(t *testing.T) {
	f := &volDocker{left: []any{map[string]any{"Id": vcHelper, "State": "created",
		"Labels": map[string]string{agentops.LabelInstance: vcInstance, policy.LabelVolumeCopy: vcApp}}}}
	var handlers map[string]agent.Handler
	volumeRig(t, f, func(d *agentops.Deps) {
		h, err := agentops.Handlers(*d)
		if err != nil {
			t.Fatal(err)
		}
		handlers = h
	})
	if got := f.seen(); len(got) != 0 {
		t.Fatal(got)
	}
	agentops.RecoverCopies(context.Background(), handlers[agent.OpContainerList], slog.New(slog.DiscardHandler))
	if got := f.seen(); !slices.Equal(got, []string{"start", "remove"}) {
		t.Fatal(got)
	}
}
