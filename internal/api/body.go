package api

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"time"
)

// bodyTime is how long a client may take to send a request's body. The server itself has no
// read timeout, because its listeners also carry WebSocket sessions and log streams.
const bodyTime = 30 * time.Second

// credentialBody is the most that is read of a body sent with a credential: a little more than
// any such route takes, so that each still refuses a larger one in its own words.
const credentialBody = 64<<10 + 1024

// uploadPattern is the one route whose body is a file; it paces its own reads.
const uploadPattern = "/api/v1/uploads/{id}"

// timedBody lifts the time limit when the whole body is there: from then on the server watches
// the connection for a client that goes away, and a deadline passing there would end the
// request itself. After a failed read the limit stays, because the server reads what is left of
// a body before it sends the answer, and would wait for it without end.
type timedBody struct {
	io.ReadCloser
	rc *http.ResponseController
}

func (b *timedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		_ = b.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}

type failedRead struct{ err error }

func (f failedRead) Read([]byte) (int, error) { return 0, f.err }

// receive takes the body of a request that may change something. The credential was checked
// when the headers came, and the client decides how long the body takes; so for a request with
// a credential the body is read here, and the credential is checked again: a session or token
// that ended in between runs nothing. It writes the response and returns false when the
// request cannot go on.
func (s *Server) receive(w http.ResponseWriter, r *http.Request, rt Route, p *Principal) (*Principal, bool) {
	if !unsafeMethod(r.Method) || rt.Pattern == uploadPattern || r.Body == nil || r.Body == http.NoBody {
		return p, true
	}
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(s.bodyTime)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.log.Error("a request body cannot be given a time limit", "err", err.Error())
		WriteError(w, http.StatusInternalServerError, "internal", "the request could not be read")
		return nil, false
	}
	body := &timedBody{ReadCloser: r.Body, rc: rc}
	r.Body = body
	if p.Kind == Anonymous {
		return p, true // the route reads it, and checks what is in it, itself
	}
	raw, err := io.ReadAll(io.LimitReader(body, credentialBody))
	var ne net.Error
	switch {
	case errors.As(err, &ne) && ne.Timeout():
		w.Header().Set("Connection", "close")
		WriteError(w, http.StatusRequestTimeout, "timeout", "the request took too long to arrive")
		return nil, false
	case err == nil && len(raw) == credentialBody:
		err = &http.MaxBytesError{Limit: credentialBody}
	}
	rest := io.Reader(http.NoBody)
	if err != nil {
		rest = failedRead{err} // the route says it in its own words
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), rest), body}
	return s.resolve(w, r, rt)
}
