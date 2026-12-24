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

	"github.com/coder/websocket"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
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
		br := bufio.NewReaderSize(rc, 64<<10)
		for {
			b, err := br.ReadSlice('\n')
			if len(b) > 0 {
				line := strings.TrimRight(string(b), "\r\n")
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
			if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
				return
			}
		}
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
			if len(line) > liveLineMax {
				line = line[:liveLineMax]
			}
			buf.WriteString(clean(line))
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
