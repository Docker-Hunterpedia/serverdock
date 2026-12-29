package hostjob

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"syscall"
	"time"
)

// ErrNotReached means the socket could not be connected to: nothing was asked.
var ErrNotReached = errors.New("the server's helper could not be reached")

// ErrNoAnswer means the helper's end closed without a single byte of an answer: the
// connection was dropped. What was done is for the record to say.
var ErrNoAnswer = errors.New("the connection was closed without an answer")

// answerReader counts what came and keeps how the reading ended.
type answerReader struct {
	r   io.Reader
	n   int
	err error
}

func (a *answerReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	a.n += n
	if err != nil {
		a.err = err
	}
	return n, err
}

// readAnswer is ReadAnswer that tells a closed connection from a cut answer.
func readAnswer(ctx context.Context, conn io.Reader, onStep func(string)) (Result, error) {
	a := &answerReader{r: conn}
	res, err := ReadAnswer(a, onStep)
	if err != nil && ctx.Err() == nil && a.n == 0 && (errors.Is(a.err, io.EOF) || errors.Is(a.err, syscall.ECONNRESET)) {
		return res, ErrNoAnswer
	}
	return res, err
}

// Call sends one request to the socket at path and reads the answer to its result. Any
// error other than ErrNotReached leaves open what the helper did: the record says.
func Call(ctx context.Context, path string, req Request, onStep func(string)) (Result, error) {
	return CallLimit(ctx, path, req, onStep, maxAnswer)
}

// CallLimit is Call that reads at most limit bytes of the answer; a longer one is an error.
func CallLimit(ctx context.Context, path string, req Request, onStep func(string), limit int64) (Result, error) {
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
		return readAnswer(ctx, io.LimitReader(conn, limit), onStep)
	}
	_ = conn.CloseWrite()
	return readAnswer(ctx, io.LimitReader(conn, limit), onStep)
}
