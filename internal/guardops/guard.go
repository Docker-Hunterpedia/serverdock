package guardops

import (
	"context"
	"encoding/json"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

// guardOps serves guard_read and guard_unban (plan 0040, track 40-C).
func (s *server) guardOps() map[string]agent.Handler {
	return map[string]agent.Handler{agent.OpGuardRead: s.read, agent.OpGuardUnban: s.unban}
}

func (s *server) read(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a edgepolicy.ReadArgs
	if err := agent.DecodeArgs(raw, &a); err != nil {
		return nil, invalid("bad arguments")
	}
	after, err := edgepolicy.ParseCursor(a.Cursor)
	if err != nil {
		return nil, invalid(err.Error())
	}
	out := s.proxy.GuardReport(after, a.Cursor == "")
	s.mu.Lock()
	defer s.mu.Unlock()
	out.Policies = s.proxy.Policies()
	for i := range out.Policies {
		out.Policies[i].Hash = s.hashes[out.Policies[i].Service]
	}
	out.Unreadable = s.unreadableList()
	if a.Cursor == "" && s.data != "" {
		files := netdata.Shared(netdata.Dir(s.data))
		out.Data = &edgepolicy.NetData{Country: files.Hash(netdata.Country), Tor: files.Hash(netdata.Tor), Hosting: files.Hash(netdata.Hosting)}
	}
	return out, nil
}

func (s *server) unban(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a edgepolicy.UnbanArgs
	if err := agent.DecodeArgs(raw, &a); err != nil {
		return nil, invalid("bad arguments")
	}
	if err := a.Validate(); err != nil {
		return nil, invalid(err.Error())
	}
	s.proxy.GuardUnban(a)
	return struct{}{}, nil
}
