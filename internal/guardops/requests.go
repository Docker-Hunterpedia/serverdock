package guardops

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
)

// requests_read and requests_prune (plan 0040, track 40-B). The lines a read returns are
// bounded in number and bytes; no error here quotes one.

func (s *server) requestOps() map[string]agent.Handler {
	return map[string]agent.Handler{agent.OpRequestsRead: s.requestsRead, agent.OpRequestsPrune: s.requestsPrune}
}

func (s *server) requestsRead(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a reqlog.ReadArgs
	if err := agent.DecodeArgs(raw, &a); err != nil {
		return nil, invalid("bad arguments")
	}
	if err := a.Validate(); err != nil {
		return nil, invalid(err.Error())
	}
	page, err := proxy.RequestLogs(s.data).Read(ctx, a)
	if err != nil {
		if errors.Is(err, reqlog.ErrBusy) {
			return nil, &agent.OpError{Code: agent.CodeConflict, Msg: "another search of the request logs is running on this server: try again"}
		}
		s.log.Warn("a request log could not be read", "service", a.Service, "err", agent.CleanText(err.Error(), 120))
		return nil, &agent.OpError{Code: agent.CodeUnavailable, Msg: "the request log could not be read"}
	}
	return page, nil
}

func (s *server) requestsPrune(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a reqlog.PruneArgs
	if err := agent.DecodeArgs(raw, &a); err != nil {
		return nil, invalid("bad arguments")
	}
	if err := a.Validate(); err != nil {
		return nil, invalid(err.Error())
	}
	out, err := proxy.RequestLogs(s.data).Prune(a.Keep)
	if err != nil {
		s.log.Warn("request logs could not all be deleted", "err", agent.CleanText(err.Error(), 120))
		return nil, &agent.OpError{Code: agent.CodeUnavailable, Msg: "a part of the request logs could not be deleted"}
	}
	return out, nil
}
