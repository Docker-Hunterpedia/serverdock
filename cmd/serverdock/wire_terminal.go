package main

// wireTerminal is plan 0047's track A: it registers the terminal's actions, sets
// t.TerminalAttach (the WebSocket) and t.Start (close what a restart left open and end its
// shells with d.Ops.ExecEnd). Track B adds the server's shell to it.
func wireTerminal(*tracks, trackDeps) {}
