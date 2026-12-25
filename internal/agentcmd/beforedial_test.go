package agentcmd

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// The saved routes are applied before the look for a cut-off volume copy, which waits for Docker.
func TestRoutesBeforeCopyRecovery(t *testing.T) {
	store := agentops.NewProxyStateStore(t.TempDir())
	if saved, reason := store.Save(agentops.ApplyArgs{}); !saved {
		t.Fatal(reason)
	}
	var seen []string
	record := func(name string) agent.Handler {
		return func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			seen = append(seen, name)
			return nil, nil
		}
	}
	beforeDial(context.Background(), map[string]agent.Handler{
		agent.OpProxyApply:    record("routes"),
		agent.OpContainerList: record("copies"),
	}, &Edge{Store: store}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if !slices.Equal(seen, []string{"routes", "copies"}) {
		t.Errorf("before the dial: %v", seen)
	}
}
