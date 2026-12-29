package main

import (
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/front"
)

func TestReadFront(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, c := range []struct {
		mode  front.Mode // "" writes no file
		guest bool
	}{{"", false}, {front.Front, false}, {front.Guest, true}} {
		cfg := serverConfig{Data: t.TempDir()}
		if c.mode != "" {
			if err := front.Write(cfg.Data, c.mode); err != nil {
				t.Fatal(err)
			}
		}
		cfg.readFront(log)
		if cfg.Guest != c.guest {
			t.Errorf("%q: guest=%v", c.mode, cfg.Guest)
		}
	}
}

// 80, 443 and 8443 are never given to an app, whatever this machine listens on now; the
// agent's own list stays with what it listens on.
func TestAppReservedPorts(t *testing.T) {
	c := serverConfig{Listen: ":80", HTTPSListen: ":443", AgentListen: ":7443"}
	if got := c.appReservedPorts(); !slices.Equal(got, []int{80, 443, 7443, 8443}) {
		t.Errorf("%v", got)
	}
	if got := c.reservedPorts(); slices.Contains(got, 8443) {
		t.Errorf("the agent's list holds 8443 on a server that does not listen there: %v", got)
	}
}
