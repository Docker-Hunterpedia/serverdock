package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"

	"github.com/Docker-Hunterpedia/serverdock/internal/api"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostpanel"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
)

// wireTerminal is plan 0047's track A: it registers the terminal's actions, sets
// t.TerminalAttach (the WebSocket) and t.Start (end the shells a restart left). The rows it
// left are closed here, before anything is served. Track B adds the server's shell to it. Nothing of it runs while no terminal is open.
func wireTerminal(t *tracks, d trackDeps) {
	terms := terminal.New(terminal.Config{
		DB: d.DB, Registry: d.Terminals, Agent: localDuplex{d.Hub}, Sessions: d.Auth, Ender: d.Ops, Log: d.Log,
		Host: hostShell(), Codes: d.Auth,
		Target: func(ctx context.Context, ref, instance string) (int64, string, error) {
			return d.LiveLogs().TerminalTarget(ctx, ref, instance)
		},
	})
	terminal.RegisterActions(d.Reg, terms)
	t.TerminalAttach = api.TerminalAttach(d.Stopping, terms)
	if err := terms.CloseOpen(context.Background()); err != nil {
		d.Log.Error("the terminals of before the start were not closed", "err", err)
	}
	t.Start = terms.Sweep
}

// hostShell is the shell on the server as the panel sees it (track B): the server's name
// as the panel knows it, root's permission file (read only, 0644 in a 0755 directory) and
// the socket systemd holds for the group of ServerDock's account. The panel cannot turn the
// shell on: it writes neither.
// A variable, for the tests: the real file must be root's.
var hostShell = func() *terminal.Host {
	name, _ := os.Hostname()
	files := &installEnv{RootUID: 0}
	return &terminal.Host{
		Name: hostupdate.SafeHostname(name),
		State: func() (string, bool, bool) {
			c, err := files.readHostShellConfig()
			return c.User, c.CanRoot, err == nil
		},
		Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", hostShellSocketPath)
		},
	}
}

// wireHostAccess gives the server's pages what they read of the terminal (plan 0049 D9):
// the same name that is typed to open a shell, and root's permission file.
func wireHostAccess(d *hostpanel.Deps) {
	h := hostShell()
	d.Hostname = h.Name
	d.Terminal = func() (string, bool) {
		account, _, on := h.State()
		return account, on
	}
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
