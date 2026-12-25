package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
)

// gone is said of a terminal that is not there to be attached to.
const gone = "there is no such terminal to open; open a new one"

// attachWait bounds the wait for a socket's first message.
const attachWait = 10 * time.Second

// TerminalAttach serves GET /api/v1/terminals/{id}/attach (plan 0047), the WebSocket of a
// terminal that terminal.open made. The route's middleware has required a session and the
// panel's own Origin. The first message carries the attach key that the action returned
// (terminal.AttachFrame and the key): the id alone, which terminal.list shows, attaches
// nothing. It works once, within 30 seconds, for the session that made it.
// stopping ends when ServerDock stops, and every open terminal with it.
func TerminalAttach(stopping context.Context, t *terminal.Terminals) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := PrincipalFrom(r.Context())
		if p.Session == nil || p.Session.Role != actions.RoleAdmin {
			WriteError(w, http.StatusNotFound, "not_found", gone)
			return
		}
		// Accept checks again that the Origin is this host.
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		socket := terminalSocket{c}
		c.SetReadLimit(terminal.AttachMessageMax)
		ctx, cancel := context.WithTimeout(r.Context(), attachWait)
		defer cancel()
		first, err := socket.Read(ctx)
		if err != nil || len(first) == 0 || first[0] != terminal.AttachFrame {
			return
		}
		pending, err := t.Claim(ctx, r.PathValue("id"), string(first[1:]), p.Session)
		if err != nil {
			end := terminal.End{Reason: terminal.NotOpened}
			if !errors.Is(err, terminal.ErrGone) {
				end = terminal.End{Reason: terminal.Failed, Message: "The terminal could not be opened."}
			}
			payload, _ := json.Marshal(end)
			_ = socket.Write(ctx, append([]byte{agentops.TTYEnd}, payload...))
			socket.Close()
			return
		}
		c.SetReadLimit(1 + agentops.TTYMaxPayload)
		// The request's context is not the socket's: the terminal ends by its own rules, and
		// has to end the shell after the browser is gone.
		pending.Run(stopping, socket)
	}
}

type terminalSocket struct{ c *websocket.Conn }

func (s terminalSocket) Read(ctx context.Context) ([]byte, error) {
	typ, b, err := s.c.Read(ctx)
	if err == nil && typ != websocket.MessageBinary {
		return nil, errors.New("api: a terminal's messages are binary")
	}
	return b, err
}

func (s terminalSocket) Write(ctx context.Context, msg []byte) error {
	return s.c.Write(ctx, websocket.MessageBinary, msg)
}

func (s terminalSocket) Close() {
	_ = s.c.Close(websocket.StatusNormalClosure, "the terminal ended")
}

func (s terminalSocket) Ping(ctx context.Context) error { return s.c.Ping(ctx) }
