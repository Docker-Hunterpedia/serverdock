package hostjob

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"
)

// ErrNotReached means the socket could not be connected to: nothing was asked.
var ErrNotReached = errors.New("the server's helper could not be reached")

// Call sends one request to the socket at path and reads the answer to its result. Any
// error other than ErrNotReached leaves open what the helper did: the record says.
func Call(ctx context.Context, path string, req Request, onStep func(string)) (Result, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return Result{}, ErrNotReached
	}
	var d net.Dialer
	dctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	c, err := d.DialContext(dctx, "unix", path)
	if err != nil {
		return Result{}, ErrNotReached
	}
	conn := c.(*net.UnixConn)
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	if err := conn.SetWriteDeadline(time.Now().Add(ReadTimeout)); err != nil {
		return Result{}, err
	}
	if _, err := conn.Write(b); err != nil {
		// A helper that answered and ended before it read everything: its answer may be there.
		return ReadAnswer(conn, onStep)
	}
	_ = conn.CloseWrite()
	return ReadAnswer(conn, onStep)
}
