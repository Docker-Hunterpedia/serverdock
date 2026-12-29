package main

import (
	"log/slog"
	"slices"
	"strconv"
	"sync/atomic"

	"github.com/Docker-Hunterpedia/serverdock/internal/front"
)

// listenAddrs are the addresses this process listens on now. HTTP is "" when port 80 (or
// --listen) is not opened.
type listenAddrs struct{ HTTP, HTTPS, Agent string }

// listeners is the CURRENT listen addresses. Everything that needs one (the health check,
// the served certificate, the panel's addresses, the expected and the reserved ports) asks
// at the moment of use: finishing a move changes them without a restart (plan 0056), by
// storing into live.
func (c serverConfig) listeners() listenAddrs {
	if c.live != nil {
		if a := c.live.Load(); a != nil {
			return *a
		}
	}
	a := listenAddrs{HTTP: c.Listen, HTTPS: c.HTTPSListen, Agent: c.AgentListen}
	if c.NoRedirect {
		a.HTTP = ""
	}
	return a
}

func (c serverConfig) httpsAddr() string { return c.listeners().HTTPS }

// applyFront applies DATA/front (plan 0056 D2) to the listeners. A guest serves the panel on
// :8443 and opens no port 80. --listen and --https-listen, when given, each win over the
// file. Either way a guest asks for no certificate.
func (c *serverConfig) applyFront(log *slog.Logger) {
	mode, err := front.Read(c.Data)
	if err != nil {
		log.Warn("DATA/front was not used", "err", err.Error())
	}
	if c.Guest = mode == front.Guest; c.Guest {
		if !c.httpsListenSet {
			c.HTTPSListen = ":" + strconv.Itoa(front.GuestPanelPort)
		}
		c.NoRedirect = !c.listenSet
		log.Info("guest: ports 80 and 443 belong to another panel; no certificate is asked for", "panel", c.HTTPSListen, "http_port_open", !c.NoRedirect)
		if c.httpsListenSet || c.listenSet {
			log.Warn("--listen or --https-listen is set (server.env): it wins over DATA/front")
		}
	}
	c.live = &atomic.Pointer[listenAddrs]{}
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
