package agentops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The root helper of a connected server, through the agent (plan 0062 D5). The agent passes
// on one typed request of a fixed list and keeps nothing: root on the server decides.

const (
	// maxHostData bounds the data of a read; maxHostAnswer what is read of the helper.
	maxHostData   = 1400 << 10
	maxHostAnswer = 2 << 20

	// HostUnreached: the helper's socket could not be connected to, so nothing was asked.
	HostUnreached = "unreached"
)

// HostPaths is where the helper and its record are. Zero fields are the real ones.
type HostPaths struct {
	JobSocket, ReadSocket, Dir, BootID string
	// UID and GID own the record: root and the agent's primary group.
	UID, GID uint32
	Alive    func() bool
}

func (p HostPaths) filled() HostPaths {
	or := func(s *string, d string) {
		if *s == "" {
			*s = d
		}
	}
	or(&p.JobSocket, checks.HostJobSocket)
	or(&p.ReadSocket, checks.HostReadSocket)
	or(&p.Dir, checks.HostJobsDir)
	or(&p.BootID, "/proc/sys/kernel/random/boot_id")
	if p.Alive == nil {
		p.Alive = func() bool { return hostjob.Alive(checks.HostJobAlivePath) }
		p.GID = uint32(os.Getegid())
	}
	return p
}

// HostJobArgs, HostReadArgs and HostRecordArgs are the arguments of the three ops.
type HostJobArgs struct {
	ID     string            `json:"id"`
	Job    string            `json:"job"`
	Values map[string]string `json:"values,omitempty"`
}

// HostReadArgs asks for one read.
type HostReadArgs struct {
	Read   string            `json:"read"`
	Values map[string]string `json:"values,omitempty"`
}

// HostRecordArgs asks what is known of one request id.
type HostRecordArgs struct {
	ID string `json:"id"`
}

// HostJobResult: Accepted means root wrote its record and goes on; else State and Reason say
// what came instead.
type HostJobResult struct {
	Accepted bool   `json:"accepted,omitempty"`
	State    string `json:"state,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// HostReadResult is the helper's answer to a read.
type HostReadResult struct {
	State  string          `json:"state"`
	Reason string          `json:"reason,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

var errHostName = errors.New("not a request that a connected server has")

// hostRequest is a request that may be passed on: a name of the list, of the right kind,
// with values the helper's own parser takes.
func hostRequest(id, name string, values map[string]string, check func(hostjob.Request) (hostjob.Job, map[string]string, error)) (hostjob.Request, error) {
	req := hostjob.Request{ID: id, Job: name, Values: hostjob.Values(values)}
	if _, _, err := check(req); err != nil || !hostjob.ValidID(id) || !hostjob.IsConnected(name) {
		return req, opErr(agent.CodeInvalid, "%v", errHostName)
	}
	return req, nil
}

func (h *handlers) hostJob(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a HostJobArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	req, err := hostRequest(a.ID, a.Job, a.Values, hostjob.CheckHostJob)
	if err != nil {
		return nil, err
	}
	// Left at the first step: root sends it after its record is written, and the job does
	// not end with the connection.
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	accepted := false
	res, err := hostjob.CallLimit(cctx, h.Host.filled().JobSocket, req, func(string) { accepted = true; cancel() }, maxHostAnswer)
	switch {
	case accepted:
		return HostJobResult{Accepted: true}, nil
	case errors.Is(err, hostjob.ErrNotReached):
		return HostJobResult{State: HostUnreached}, nil
	case err != nil:
		return HostJobResult{State: hostjob.StateUnknown}, nil
	}
	return HostJobResult{State: res.State, Reason: res.Reason}, nil
}

func (h *handlers) hostRead(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a HostReadArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	req, err := hostRequest(hex.EncodeToString(b), a.Read, a.Values, hostjob.CheckRead)
	if err != nil {
		return nil, err
	}
	res, err := hostjob.CallLimit(ctx, h.Host.filled().ReadSocket, req, nil, maxHostAnswer)
	switch {
	case errors.Is(err, hostjob.ErrNotReached):
		return HostReadResult{State: HostUnreached}, nil
	case err != nil:
		return HostReadResult{State: hostjob.StateUnknown}, nil
	case len(res.Data) > maxHostData:
		return HostReadResult{State: hostjob.StateFailed, Reason: hostjob.ReasonTooLarge}, nil
	}
	return HostReadResult{State: res.State, Reason: res.Reason, Data: res.Data}, nil
}

func (h *handlers) hostRecord(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a HostRecordArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if !hostjob.ValidID(a.ID) {
		return nil, opErr(agent.CodeInvalid, "%v", errHostName)
	}
	p := h.Host.filled()
	out := hostjob.RecordAnswer{}
	if b, err := os.ReadFile(p.BootID); err == nil && len(b) < 64 {
		out.BootID = strings.TrimSpace(string(b))
	}
	read := func() {
		out.Entry, out.Newest = nil, false
		rec, err := hostjob.ReadRecord(checks.OSFS{}, p.Dir, p.UID, p.GID)
		if err != nil {
			return
		}
		if e, newest, ok := rec.Find(a.ID); ok {
			e.Hash, e.Found = "", nil
			out.Entry, out.Newest = &e, newest
		}
	}
	read()
	if out.Entry == nil {
		return out, nil
	}
	if out.Entry.State == hostjob.StateRunning {
		if out.Alive = p.Alive(); !out.Alive {
			read() // the helper may just have ended
		}
	}
	// The result is written before the end state: there is one only for some jobs.
	if res, err := hostjob.ReadResult(checks.OSFS{}, p.Dir, a.ID, p.UID, p.GID); err == nil {
		out.Data, out.Output = res.Data, res.Output
	}
	return out, nil
}
