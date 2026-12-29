package main

import (
	"log/slog"
	"slices"

	"github.com/Docker-Hunterpedia/serverdock/internal/front"
)

// readFront reads DATA/front (plan 0056 D2). A guest runs beside another panel that holds
// ports 80 and 443: it asks for no certificate (D3).
func (c *serverConfig) readFront(log *slog.Logger) {
	mode, err := front.Read(c.Data)
	if err != nil {
		log.Warn("DATA/front was not used", "err", err.Error())
	}
	if c.Guest = mode == front.Guest; c.Guest {
		log.Info("guest: ports 80 and 443 belong to another panel; no certificate is asked for")
	}
}

// appReservedPorts are the ports no app may newly be given: ServerDock's listen ports, and
// 80, 443 and 8443 whatever this machine listens on now, because a guest and a finished
// server swap between them. The agent's own check of the proxy's list stays with
// reservedPorts, so an app that already has 8443 keeps being served after an update.
func (c serverConfig) appReservedPorts() []int {
	out := append(c.reservedPorts(), 80, 443, front.GuestPanelPort)
	slices.Sort(out)
	return slices.Compact(out)
}
