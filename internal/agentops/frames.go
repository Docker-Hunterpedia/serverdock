package agentops

import (
	"encoding/binary"
	"errors"
	"io"
)

// The frames of volume_out and volume_in (plan 0042): a 4-byte big-endian length and that many
// bytes, repeated; a zero length ends the data. On volume_out the normal result line follows the
// zero frame; on volume_in the frames follow the request line. A stream that ends before the zero
// frame is cut off, never complete.

// MaxFrame is the largest payload of one frame, on both sides.
const MaxFrame = 64 << 10

// abortFrame instead of a length says that the sender cannot complete its data; on volume_out
// the result line with the reason follows.
const abortFrame = 0xfffffffe

// aliveFrame instead of a length carries nothing: the sender is reading what it will not send
// (a live copy going back to where it was cut off), and is not stalled.
const aliveFrame = 0xfffffffd

// ErrFrameAborted is returned when the sender gave up.
var ErrFrameAborted = errors.New("agentops: the sender gave up before its data was complete")

// ErrFrameTooLarge is returned for a length over MaxFrame, before any memory is taken for it.
var ErrFrameTooLarge = errors.New("agentops: a frame is over 64 KiB")

// FrameWriter writes a stream of frames. Close writes the zero frame.
type FrameWriter struct {
	w      io.Writer
	buf    []byte
	closed bool
}

// NewFrameWriter writes frames to w.
func NewFrameWriter(w io.Writer) *FrameWriter { return &FrameWriter{w: w} }

// Write sends p in frames of at most MaxFrame bytes, each with one write to w.
func (f *FrameWriter) Write(p []byte) (int, error) {
	if f.closed {
		return 0, errors.New("agentops: the frame stream is closed")
	}
	if f.buf == nil {
		f.buf = make([]byte, 4+MaxFrame)
	}
	n := 0
	for len(p) > 0 {
		k := copy(f.buf[4:], p)
		binary.BigEndian.PutUint32(f.buf, uint32(k))
		if _, err := f.w.Write(f.buf[:4+k]); err != nil {
			return n, err
		}
		n, p = n+k, p[k:]
	}
	return n, nil
}

// Close ends the data with the zero frame. It does not close w. A sender whose data is not
// complete must not call it.
func (f *FrameWriter) Close() error {
	if f.closed {
		return nil
	}
	f.closed = true
	_, err := f.w.Write([]byte{0, 0, 0, 0})
	return err
}

// Alive tells the reader that the sender is at work, without data.
func (f *FrameWriter) Alive() error {
	if f.closed {
		return nil
	}
	_, err := f.w.Write(binary.BigEndian.AppendUint32(nil, aliveFrame))
	return err
}

// Abort ends the data as incomplete.
func (f *FrameWriter) Abort() error {
	if f.closed {
		return nil
	}
	f.closed = true
	_, err := f.w.Write(binary.BigEndian.AppendUint32(nil, abortFrame))
	return err
}

// FrameReader reads a stream of frames as plain bytes. It reads from its source exactly up to
// and including the zero frame, so what follows is still there.
type FrameReader struct {
	r    io.Reader
	buf  []byte // the current frame's buffer
	rest []byte // not yet handed out
	err  error
	n    int64
	// OnAlive, when set, is called for every sign of life that carries no data.
	OnAlive func()
}

// NewFrameReader reads frames from r.
func NewFrameReader(r io.Reader) *FrameReader { return &FrameReader{r: r} }

// Received is the number of payload bytes read so far.
func (f *FrameReader) Received() int64 { return f.n }

// Read returns io.EOF only after the zero frame.
func (f *FrameReader) Read(p []byte) (int, error) {
	for len(f.rest) == 0 {
		if f.err != nil {
			return 0, f.err
		}
		f.err = f.next()
	}
	n := copy(p, f.rest)
	f.rest = f.rest[n:]
	return n, nil
}

func (f *FrameReader) next() error {
	var h [4]byte
	if _, err := io.ReadFull(f.r, h[:]); err != nil {
		return cutOff(err)
	}
	n := binary.BigEndian.Uint32(h[:])
	switch {
	case n == aliveFrame:
		if f.OnAlive != nil {
			f.OnAlive()
		}
		return nil
	case n == 0:
		return io.EOF
	case n == abortFrame:
		return ErrFrameAborted
	case n > MaxFrame:
		return ErrFrameTooLarge
	}
	if f.buf == nil {
		f.buf = make([]byte, MaxFrame)
	}
	if _, err := io.ReadFull(f.r, f.buf[:n]); err != nil {
		return cutOff(err)
	}
	f.rest, f.n = f.buf[:n], f.n+int64(n)
	return nil
}

func cutOff(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// Frame reads the next frame whole, for a stream whose frames each mean something (build_run).
// The bytes count until the next call. It returns io.EOF only after the zero frame.
func (f *FrameReader) Frame() ([]byte, error) {
	for len(f.rest) == 0 {
		if f.err != nil {
			return nil, f.err
		}
		f.err = f.next()
	}
	p := f.rest
	f.rest = nil
	return p, nil
}
