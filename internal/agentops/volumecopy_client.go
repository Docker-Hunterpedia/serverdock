package agentops

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// DataCaller is a Caller that can also run a data op. *hub.Session implements it.
type DataCaller interface {
	CallData(ctx context.Context, op string, args any, read func(data *bufio.Reader, result func() (json.RawMessage, error)) error) error
}

// dataReader is the frames of a data op as plain bytes. It reports io.EOF only once the
// agent's result line said that the data is complete.
type dataReader struct {
	fr     *FrameReader
	result func() (json.RawMessage, error)
	raw    json.RawMessage
	err    error // set once; io.EOF means complete
}

func (d *dataReader) Read(p []byte) (int, error) {
	if d.err != nil {
		return 0, d.err
	}
	n, err := d.fr.Read(p)
	switch {
	case err == nil:
		return n, nil
	case errors.Is(err, io.EOF):
		if d.raw, d.err = d.result(); d.err == nil {
			d.err = io.EOF
		}
	case errors.Is(err, ErrFrameAborted):
		if _, d.err = d.result(); d.err == nil {
			d.err = ErrBadReply
		}
	default:
		d.err = err
	}
	return n, d.err
}

// maxTrailing bounds what may follow the data the consumer read: the padding after a tar's
// end mark.
const maxTrailing = 1 << 20

// VolumeOut runs volume_out. consume reads the volume's tar (with VolumeTar); what it reads
// counts only if VolumeOut returns no error, and its own io.EOF already means that the agent
// reported success. An error from consume ends the copy, and the agent starts the app again.
func (c *Client) VolumeOut(ctx context.Context, a VolumeOutArgs, consume func(io.Reader) error) (VolumeStreamResult, error) {
	var res VolumeStreamResult
	if err := a.Check(); err != nil {
		return res, err
	}
	dc, ok := c.c.(DataCaller)
	if !ok {
		return res, errors.New("agentops: this caller cannot run volume ops")
	}
	err := dc.CallData(ctx, agent.OpVolumeOut, a, func(br *bufio.Reader, result func() (json.RawMessage, error)) error {
		first, err := br.Peek(1)
		if err != nil {
			return bad(agent.OpVolumeOut, "the stream ended before the data")
		}
		if first[0] == '{' { // refused before any data
			if _, err := result(); err != nil {
				return err
			}
			return bad(agent.OpVolumeOut, "a result without data")
		}
		rd := &dataReader{fr: NewFrameReader(br), result: result}
		if err := consume(rd); err != nil {
			var oe *agent.OpError
			if errors.As(rd.err, &oe) { // the agent's own reason says more
				return oe
			}
			return err
		}
		n, err := io.CopyN(io.Discard, rd, maxTrailing+1)
		if n > maxTrailing {
			return bad(agent.OpVolumeOut, "data after the end of the archive")
		}
		if !errors.Is(err, io.EOF) {
			return err
		}
		if err := agent.DecodeArgs(rd.raw, &res); err != nil || !res.Valid() {
			return bad(agent.OpVolumeOut, "result")
		}
		return nil
	})
	return res, err
}
