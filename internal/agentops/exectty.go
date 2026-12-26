package agentops

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// The terminal of plan 0047. exec_tty is a duplex op: after the request line both ends send
// frames of one type byte, two length bytes and at most TTYMaxPayload bytes. Each end sends
// exactly one TTYEnd, last, and reads no further than the other's.

// Frame types. The browser's WebSocket messages start with the same byte, without the length.
const (
	TTYData    byte = 1 // what was typed, or what the shell printed
	TTYAnswer  byte = 2 // the terminal's own answer to a query of a program; never typing
	TTYResize  byte = 3 // TTYSize
	TTYAck     byte = 4 // browser to panel only: bytes of output it has taken
	TTYEnd     byte = 5
	TTYStarted byte = 6 // agent to panel only: the id of the shell's exec
	TTYNotice  byte = 7 // panel to browser only: a warning before the terminal ends
)

// Limits of a frame and of a terminal's size.
const (
	TTYMaxPayload = 16 << 10
	TTYMinSide    = 2
	TTYMaxCols    = 500
	TTYMaxRows    = 200
)

// ErrTTYFrame marks bytes that are not a frame.
var ErrTTYFrame = errors.New("agentops: not a terminal frame")

// WriteTTYFrame writes one frame with one call of Write.
func WriteTTYFrame(w io.Writer, typ byte, payload []byte) error {
	if typ < TTYData || typ > TTYNotice || len(payload) > TTYMaxPayload {
		return ErrTTYFrame
	}
	b := make([]byte, 3+len(payload))
	b[0] = typ
	binary.BigEndian.PutUint16(b[1:], uint16(len(payload)))
	copy(b[3:], payload)
	_, err := w.Write(b)
	return err
}

// ReadTTYFrame reads one frame into buf, which must hold TTYMaxPayload bytes; the payload
// is a part of it. It allocates nothing.
func ReadTTYFrame(r io.Reader, buf []byte) (typ byte, payload []byte, err error) {
	if _, err := io.ReadFull(r, buf[:3]); err != nil {
		return 0, nil, err
	}
	typ, n := buf[0], int(binary.BigEndian.Uint16(buf[1:3]))
	if typ < TTYData || typ > TTYNotice || n > TTYMaxPayload || n > len(buf) {
		return 0, nil, fmt.Errorf("%w: type %d of %d bytes", ErrTTYFrame, typ, n)
	}
	if _, err := io.ReadFull(r, buf[:n]); err != nil {
		return 0, nil, io.ErrUnexpectedEOF
	}
	return typ, buf[:n], nil
}

// TTYSize is a terminal's size.
type TTYSize struct{ Cols, Rows int }

// Check validates the size.
func (s TTYSize) Check() error {
	if s.Cols < TTYMinSide || s.Cols > TTYMaxCols || s.Rows < TTYMinSide || s.Rows > TTYMaxRows {
		return errors.New("agentops: a terminal is 2 to 500 columns by 2 to 200 rows")
	}
	return nil
}

// Payload is the size as a TTYResize frame carries it.
func (s TTYSize) Payload() []byte {
	b := binary.BigEndian.AppendUint16(nil, uint16(s.Cols))
	return binary.BigEndian.AppendUint16(b, uint16(s.Rows))
}

// ParseTTYSize reads a TTYResize payload.
func ParseTTYSize(p []byte) (TTYSize, error) {
	if len(p) != 4 {
		return TTYSize{}, ErrTTYFrame
	}
	s := TTYSize{Cols: int(binary.BigEndian.Uint16(p)), Rows: int(binary.BigEndian.Uint16(p[2:]))}
	return s, s.Check()
}

// ExecTTYArgs opens one terminal in an app's container: exec_tty.
type ExecTTYArgs struct {
	Container string `json:"container"`
	Service   int64  `json:"service"`
	// ID is the terminal's public id, the value of the marker.
	ID string `json:"id"`
}

// Check validates the arguments.
func (a ExecTTYArgs) Check() error {
	return ExecEndArgs{Container: a.Container, Service: a.Service, ID: a.ID}.Check()
}

// ExecTTYResult is how a terminal ended on the agent's side.
type ExecTTYResult struct {
	// Ended: it is confirmed that the shell and what it started are gone.
	Ended bool `json:"ended"`
	// ContainerStopped: the container itself stopped or is gone.
	ContainerStopped bool `json:"container_stopped"`
	// Interrupted: the agent ended it (it stops, or the op's time is up), not the shell.
	Interrupted bool `json:"interrupted,omitempty"`
}

// MsgNoShell is the message of the failed result of exec_tty in an image without a shell.
const MsgNoShell = "this image has no shell"

// MsgShellLeft is the message of the failed result of exec_tty when the shell could not be
// attached to and it could not be confirmed that it does not run.
const MsgShellLeft = "the shell could not be attached to and may be running"
