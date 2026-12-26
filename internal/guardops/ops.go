// Package guardops are the guard's handlers on a server (plan 0040): this server's own and an
// enrolled edge agent link it, the worker agent never does. Track 40-A owns ops.go and put.go;
// the other files each add their ops.
package guardops

import (
	"context"
	"log/slog"
	"maps"
	"os"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

type server struct {
	data  string // policies, request logs and network data live below it
	proxy *proxy.Applier
	log   *slog.Logger
	euid  int // the files are the agent's own

	mu         sync.Mutex // one change of the policies and their files at a time
	unreadable map[int64]string
	hashes     map[int64]string        // of the policies that are saved as they are in force
	remove     func(path string) error // os.Remove; a test makes it fail
}

// New returns this server's guard, nil without a proxy: then no guard op is served and guard/1
// is not listed.
func New(data string, applier *proxy.Applier, log *slog.Logger) agentops.Guard {
	if applier == nil {
		return nil
	}
	return newServer(data, applier, log)
}

var _ agentops.Guard = (*server)(nil)

// Load implements agentops.Guard.
func (s *server) Load(context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	s.expireLogs()
}

func newServer(data string, applier *proxy.Applier, log *slog.Logger) *server {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &server{data: data, proxy: applier, log: log, euid: os.Geteuid(), unreadable: map[int64]string{}, hashes: map[int64]string{}, remove: os.Remove}
}

// Handlers implements agentops.Guard.
func (s *server) Handlers() map[string]agent.Handler {
	out := map[string]agent.Handler{}
	for _, m := range []map[string]agent.Handler{s.putOps(), s.guardOps(), s.requestOps(), s.netdataOps()} {
		maps.Copy(out, m)
	}
	return out
}

// Close implements agentops.Guard: the buffered lines of the request logs are written out.
func (s *server) Close() { proxy.CloseRequestLogs() }
