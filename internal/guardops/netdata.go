package guardops

import (
	"context"
	"encoding/json"
	"errors"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

// netdataOps serves netdata_put: the hub sends the Tor list or the country file in pieces
// (plan 0040, section E). Whoever looks addresses up uses netdata.Shared of the same
// directory, so a finished transfer is in force at once.
func (s *server) netdataOps() map[string]agent.Handler {
	if s.data == "" {
		return nil // nowhere to keep it
	}
	files := netdata.Shared(netdata.Dir(s.data))
	return map[string]agent.Handler{
		agent.OpNetdataPut: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a netdata.PutArgs
			if err := agent.DecodeArgs(raw, &a); err != nil {
				return nil, &agent.OpError{Code: agent.CodeInvalid, Msg: "the arguments are not valid"}
			}
			res, err := files.Put(a)
			switch {
			case err == nil:
				return res, nil
			case errors.Is(err, netdata.ErrBadPut):
				return nil, &agent.OpError{Code: agent.CodeInvalid, Msg: err.Error()}
			case errors.Is(err, syscall.ENOSPC):
				return nil, &agent.OpError{Code: agent.CodeDiskFull, Msg: "no space left on device"}
			}
			if s.log != nil {
				s.log.Warn("network data could not be stored", "err", err.Error())
			}
			return nil, &agent.OpError{Code: agent.CodeUnavailable, Msg: "the data could not be stored on this server"}
		},
	}
}
