package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/Docker-Hunterpedia/serverdock/internal/api"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
)

// wireTerminal is plan 0047's track A: it registers the terminal's actions, sets
// t.TerminalAttach (the WebSocket) and t.Start (close what a restart left open and end its
// shells). Track B adds the server's shell to it. Nothing of it runs while no terminal is open.
func wireTerminal(t *tracks, d trackDeps) {
	terms := terminal.New(terminal.Config{
		DB: d.DB, Registry: d.Terminals, Agent: localDuplex{d.Hub}, Sessions: d.Auth, Ender: d.Ops, Log: d.Log,
		Target: func(ctx context.Context, ref, instance string) (int64, string, error) {
			return d.LiveLogs().TerminalTarget(ctx, ref, instance)
		},
	})
	terminal.RegisterActions(d.Reg, terms)
	t.TerminalAttach = api.TerminalAttach(terms)
	// What is there now is from before this start: only that is swept.
	last, err := terms.LastID(context.Background())
	if err != nil {
		d.Log.Error("the terminals of before the start cannot be read", "err", err)
		return
	}
	t.Start = func(ctx context.Context) { terms.Sweep(ctx, last) }
}

// localDuplex is the duplex call of this server's own agent.
type localDuplex struct{ h *hub.Hub }

func (l localDuplex) CallDuplex(ctx context.Context, op string, args any, run func(io.Writer, *bufio.Reader, func() (json.RawMessage, error)) error) error {
	s, ok := l.h.Get(hub.LocalID)
	if !ok {
		return errors.New("the agent of this server is not connected")
	}
	return s.CallDuplex(ctx, op, args, run)
}
