package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Live logs (plan 0011, M8): GET /api/v1/services/{project}/{name}/logs/live is a
// WebSocket route (Upgrade: a signed-in session and an exact Origin, docs/security.md
// A7). Before the upgrade the handler runs the logs.live action as the session's actor,
// so the read passes the same policy and leaves the same audit rows as any other.
// Nothing runs when no one is watching: the stream, its reader goroutine and its flush
// timer exist only while the socket is open.

// LiveLogOpener opens a service's live output (*deploy.LiveLogs).
type LiveLogOpener interface {
	Open(ctx context.Context, ref, instance string, tail int) (io.ReadCloser, func(string) string, error)
}

// Live stream limits.
const (
	// MaxLiveStreams is how many live streams the server holds open at once.
	MaxLiveStreams = 4
	// LiveStreamMax is the longest one stream lasts (the page offers to reconnect).
	LiveStreamMax  = time.Hour
	liveFlushAfter = 250 * time.Millisecond
	liveFlushBytes = 32 << 10
	liveWriteLimit = 10 * time.Second
	liveLineMax    = 4 << 10
	liveReadMax    = 64 << 10
	// Shown for a line longer than liveReadMax that is short once cleaned: its end was
	// read without the rest, so nothing of it can be trusted to be whole.
	liveLongLine = "[a very long line is not shown]"
	// Shown for text that had no line end when the stream ended: a broken connection can
	// end it anywhere, and that cannot always be told from a clean end.
	liveNoEnd = "[the last line had no end and is not shown here: set To under Read or search output to read it]"
	// How much of a longer line must fill what is shown, for its first part to be whole.
	liveWholeMax = 48 << 10
	// agentStreamFailed follows what came, also the unfinished start of a line.
	agentStreamFailed = agent.LogFailedLine
)

// liveSessionCheck is how often an open stream checks that its session is still
// valid (signed out, revoked or expired: the stream closes) (L3). A variable for tests.
var liveSessionCheck = 30 * time.Second

func (s *Server) liveRoutes() []Route {
	if s.cfg.LiveLogs == nil || s.cfg.Actions == nil {
		return nil
	}
	return []Route{{Method: "GET", Pattern: "/api/v1/services/{project}/{name}/logs/live", Auth: Session, Upgrade: true, Handler: http.HandlerFunc(s.liveLogs)}}
}

func (s *Server) liveLogs(w http.ResponseWriter, r *http.Request) {
	reqID := newRequestID()
	p := PrincipalFrom(r.Context())
	actor, ok := actorFor(r, p)
	if !ok {
		WriteError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return
	}
	ref := r.PathValue("project") + "/" + r.PathValue("name")
	tail := 0
	if v := r.URL.Query().Get("tail"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			WriteError(w, http.StatusBadRequest, "invalid_input", "tail must be 1 to 1000")
			return
		}
		tail = n
	}
	instance := r.URL.Query().Get("instance") // checked by logs.live
	raw, _ := json.Marshal(deploy.LiveIn{Service: ref, Instance: instance})
	res, err := s.cfg.Actions.Invoke(r.Context(), actor, "logs.live", raw, actions.Options{RequestID: reqID})
	if err != nil && !(errors.Is(err, audit.ErrAuditOutcome) && res.Out != nil) {
		s.actionError(w, reqID, err)
		return
	}
	var gate struct {
		Ready bool   `json:"ready"`
		Note  string `json:"note"`
	}
	if b, err := json.Marshal(res.Out); err == nil {
		_ = json.Unmarshal(b, &gate)
	}
	if !gate.Ready {
		WriteError(w, http.StatusConflict, "no_container", gate.Note)
		return
	}
	select {
	case s.liveSlots <- struct{}{}:
		defer func() { <-s.liveSlots }()
	default:
		w.Header().Set("Retry-After", "5")
		WriteError(w, http.StatusServiceUnavailable, "busy", "too many live log streams are open; close one and try again")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), LiveStreamMax)
	defer cancel()
	rc, clean, err := s.cfg.LiveLogs.Open(ctx, ref, instance, tail)
	if err != nil {
		s.actionError(w, reqID, err)
		return
	}
	defer rc.Close()
	// The middleware checked the session and that Origin is exactly https://<Host>;
	// Accept checks the same again (same host) and never answers cross-origin.
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 10)
	ctx = c.CloseRead(ctx) // the browser sends nothing; a close from it ends ctx
	lines := make(chan string, 256)
	go func() {
		defer close(lines)
		readLiveLines(ctx, rc, clean, lines)
	}()
	var buf strings.Builder
	var timer *time.Timer
	var tc <-chan time.Time
	flush := func() bool {
		if timer != nil {
			timer.Stop()
			timer, tc = nil, nil
		}
		if buf.Len() == 0 {
			return true
		}
		wctx, wcancel := context.WithTimeout(ctx, liveWriteLimit)
		defer wcancel()
		err := c.Write(wctx, websocket.MessageText, []byte(buf.String()))
		buf.Reset()
		return err == nil
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	check := time.NewTicker(liveSessionCheck)
	defer check.Stop()
	for {
		select {
		case <-check.C:
			if s.cfg.Sessions != nil && p.SessionSecret != "" {
				if _, err := s.cfg.Sessions.LookupSession(ctx, p.SessionSecret); err != nil {
					if ctx.Err() != nil {
						return
					}
					var se *auth.SessionError
					if errors.As(err, &se) || errors.Is(err, auth.ErrNoSession) {
						flush()
						c.Close(websocket.StatusPolicyViolation, "the session ended; sign in again")
						return
					}
				}
			}
		case line, ok := <-lines:
			if !ok {
				flush()
				c.Close(websocket.StatusNormalClosure, "the log stream ended (the container stopped or was replaced)")
				return
			}
			buf.WriteString(line)
			buf.WriteByte('\n')
			if buf.Len() >= liveFlushBytes {
				if !flush() {
					return
				}
			} else if timer == nil {
				timer = time.NewTimer(liveFlushAfter)
				tc = timer.C
			}
		case <-tc:
			if !flush() {
				return
			}
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				flush()
				c.Close(websocket.StatusNormalClosure, "the stream reached its one-hour limit; reconnect to go on")
			}
			return
		}
	}
}

// readLiveLines sends src's lines, cleaned. A line is cleaned as it was read and only then
// cut (clean does both). Only a line that ended is shown, and of a line longer than the
// buffer only the first part.
func readLiveLines(ctx context.Context, src io.Reader, clean func(string) string, lines chan<- string) {
	send := func(line string) bool {
		select {
		case lines <- line:
			return true
		case <-ctx.Done():
			return false
		}
	}
	br := bufio.NewReaderSize(src, liveReadMax)
	long := false
	for {
		b, err := br.ReadSlice('\n')
		more := errors.Is(err, bufio.ErrBufferFull)
		if len(b) > 0 && !long {
			text := strings.TrimRight(string(b), "\r\n")
			before, failed := agent.CutLogFailure(text)
			var line string
			switch {
			case more:
				// A first part that is not cut ends where the read ended.
				line = liveLongLine
				if len(clean(text[:liveWholeMax])) > liveLineMax-utf8.UTFMax {
					line = clean(text)
				}
			case err != nil:
				line = liveNoEnd
			case failed && before != "":
				if !send(liveNoEnd) {
					return
				}
				line = agentStreamFailed
			default:
				line = clean(text)
			}
			if !send(line) {
				return
			}
		}
		long = more
		if err != nil && !more {
			return
		}
	}
}
