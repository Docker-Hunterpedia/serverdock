package agentops

import (
	"bufio"
	"context"
	"errors"
	"io"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// DatabaseLoad runs one step of a load (plan 0057).
func (c *Client) DatabaseLoad(ctx context.Context, a LoadArgs) (LoadInfo, error) {
	var r LoadInfo
	if err := c.call(ctx, agent.OpDatabaseLoad, a, &r, nil); err != nil {
		return LoadInfo{}, err
	}
	return r, nil
}

// DatabaseLoadIn feeds a dump to the program of its engine. produce's error means that the
// data is not complete, whatever the program did with what it got: it is returned, and what
// was loaded counts as incomplete.
func (c *Client) DatabaseLoadIn(ctx context.Context, a LoadArgs, produce func(w io.Writer) error) (LoadResult, error) {
	var res LoadResult
	ic, ok := c.c.(InputCaller)
	if !ok {
		return res, errors.New("agentops: this caller cannot load")
	}
	var perr error
	sw := &streamWriter{}
	raw, err := ic.CallInput(ctx, agent.OpDatabaseLoadIn, a, func(w io.Writer) error {
		sw.w = w
		fw := NewFrameWriter(sw)
		bw := bufio.NewWriterSize(fw, MaxFrame)
		if perr = produce(bw); perr == nil {
			perr = bw.Flush()
		}
		if perr != nil {
			_ = fw.Abort()
			return nil // the agent answers, and is done when it does
		}
		return fw.Close()
	})
	var oe *agent.OpError
	if perr != nil && !(sw.err != nil && errors.Is(perr, sw.err) && errors.As(err, &oe)) {
		return res, perr
	}
	if err != nil {
		return res, err
	}
	if err := agent.DecodeArgs(raw, &res); err != nil {
		return res, bad(agent.OpDatabaseLoadIn, "result")
	}
	return res, nil
}
