package agentops

import (
	"context"
	"errors"
	"regexp"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// ExecEndArgs ends what one terminal left in an app's container (plan 0047): the processes
// that carry its marker. It is asked for terminals the panel did not end itself.
type ExecEndArgs struct {
	Container string `json:"container"`
	Service   int64  `json:"service"`
	// ID is the terminal's public id, the value of the marker.
	ID string `json:"id"`
	// ExecID is Docker's id of the shell's exec; empty when it was never recorded.
	ExecID string `json:"exec_id"`
	// AgeSeconds is how long ago the terminal was opened: a process that cannot be looked
	// into and started since then may be the terminal's. 0: not known.
	AgeSeconds int64 `json:"age_seconds"`
}

// ExecEndResult says whether the shell is confirmed gone. False: it may still run.
type ExecEndResult struct {
	Ended bool `json:"ended"`
}

var (
	markerIDRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_-]{24}$`) })
	hex64Re    = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{64}$`) })
)

// ValidMarkerID reports whether id has the shape of a public id that marks an exec.
func ValidMarkerID(id string) bool { return markerIDRe().MatchString(id) }

// Check validates the arguments.
func (a ExecEndArgs) Check() error {
	switch {
	case !hex64Re().MatchString(a.Container):
		return errors.New("agentops: a full container id is required")
	case a.Service <= 0:
		return errors.New("agentops: a service is required")
	case a.AgeSeconds < 0 || a.AgeSeconds > 1<<31:
		return errors.New("agentops: bad age")
	case !ValidMarkerID(a.ID):
		return errors.New("agentops: bad marker id")
	case a.ExecID != "" && !hex64Re().MatchString(a.ExecID):
		return errors.New("agentops: a full exec id is required")
	}
	return nil
}

// ExecEnd runs exec_end.
func (c *Client) ExecEnd(ctx context.Context, a ExecEndArgs) (ExecEndResult, error) {
	var r ExecEndResult
	if err := a.Check(); err != nil {
		return r, err
	}
	err := c.call(ctx, agent.OpExecEnd, a, &r, nil)
	return r, err
}
