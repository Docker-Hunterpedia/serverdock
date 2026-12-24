package main

import (
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/forward/ports"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
)

// forwarderMemory is the forwarder's worst case of heap and stacks (plan 0043, "Memory"):
// the soft memory limit is raised by it while a public port is open, so that the garbage
// collector does not run without pause under it.
const forwarderMemory = 48 << 20

// publicPorts is the forwarder of this server's public ports (plan 0043, D). No port is
// open until the routes send their list, after the first container list.
func publicPorts(alert *alerts.Engine, o ports.Options) *ports.Server {
	o.OnOpen = func(open bool) {
		limit := int64(serverMemLimit)
		if open {
			limit += forwarderMemory
		}
		applyMemLimit(limit)
	}
	// One alert per port and hour: the forwarder keeps that pace.
	o.OnBurst = func(proto string, port int) {
		alert.Raise(alerts.Alert{Key: fmt.Sprintf("%s:%s:%d", alerts.KindPortRefusals, proto, port), Kind: alerts.KindPortRefusals, Event: true,
			Title:  fmt.Sprintf("Many refused connections on %s port %d", proto, port),
			Detail: fmt.Sprintf("Public %s port %d refused many connections in a minute: from addresses that are not allowed, or too many at once. Open the port's activity to see them.", proto, port)})
	}
	return ports.New(o)
}
