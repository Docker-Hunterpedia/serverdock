package guardops

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
)

// requests_read and requests_prune (plan 0040, track 40-B). The lines a read returns are
// bounded in number and bytes; no error here quotes one.

// requestOps also stands in front of guard_put, so that the log learns of a policy that is
// new or gone: its own map is merged after the one that holds guard_put.
func (s *server) requestOps() map[string]agent.Handler {
	proxy.RequestLogs(s.data) // where the recorder writes; touches nothing
	return map[string]agent.Handler{agent.OpGuardPut: s.putAndTellLog, agent.OpRequestsRead: s.requestsRead, agent.OpRequestsPrune: s.requestsPrune}
}

func (s *server) putAndTellLog(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
	res, err := s.put(ctx, raw, out)
	var a edgepolicy.PutArgs
	if err == nil && agent.DecodeArgs(raw, &a) == nil && a.Service > 0 {
		proxy.RequestLogs(s.data).Configure(a.Service, a.Policy != nil && a.Policy.Log != nil)
	}
	return res, err
}

// expireLogs enforces the age of the logs at a start, once the policies are loaded. It runs
// beside the start, which does not wait for it, and ends by itself. An app whose saved
// policy keeps no log is held to the longest time an app may keep one.
func (s *server) expireLogs() {
	logs := proxy.RequestLogs(s.data)
	go logs.Expire(func(service int64) int {
		if p, err := s.readFile(service); err == nil && p.Log != nil {
			return p.Log.Days
		}
		return reqlog.MaxDays
	})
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
