//go:build testhooks

package main

import (
	"net/netip"
	"os"
	"slices"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/forward/ports"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// SERVERDOCK_TESTHOOK_PORT_PEER is an address whose range the public ports do not refuse: a
// test on one machine has no client but a container, and the ports refuse every Docker
// network and every address of this server. The allowlist of each port still applies.
// A shipped build does not compile this file.
func init() {
	peer, err := netip.ParseAddr(os.Getenv("SERVERDOCK_TESTHOOK_PORT_PEER"))
	if err != nil {
		return
	}
	agentForwarder = func(s *ports.Server) agentops.Forwarder { return unrefused{s, peer} }
}

type unrefused struct {
	*ports.Server
	peer netip.Addr
}

func (u unrefused) Apply(list []agentops.PortForward, refuse, targets []netip.Prefix, retry bool) ([]agentops.PortStatus, error) {
	refuse = slices.DeleteFunc(slices.Clone(refuse), func(p netip.Prefix) bool { return p.Contains(u.peer) })
	return u.Server.Apply(list, refuse, targets, retry)
}
