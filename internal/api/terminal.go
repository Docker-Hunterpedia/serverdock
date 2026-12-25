package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/coder/websocket"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
)

// TerminalAttach serves GET /api/v1/terminals/{id}/attach (plan 0047), the WebSocket of a
// terminal that terminal.open made. The route's middleware has required a session and the
// panel's own Origin; the id works once, within 30 seconds, for the session that made it.
// stopping ends when ServerDock stops, and every open terminal with it.
func TerminalAttach(stopping context.Context, t *terminal.Terminals) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := PrincipalFrom(r.Context())
		pending, err := t.Claim(r.Context(), r.PathValue("id"), p.Session)
		if errors.Is(err, terminal.ErrGone) {
			WriteError(w, http.StatusNotFound, "not_found", "there is no such terminal to open; open a new one")
			return
		}
		if err != nil {
			WriteError(w, http.StatusInternalServerError, "internal", "the terminal could not be opened")
			return
		}
		// Accept checks again that the Origin is this host.
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			pending.Abandon(r.Context())
			return
		}
		defer func() { _ = c.CloseNow() }()
		c.SetReadLimit(1 + agentops.TTYMaxPayload)
		// The request's context is not the socket's: the terminal ends by its own rules, and
		// has to end the shell after the browser is gone.
		pending.Run(stopping, terminalSocket{c})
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
