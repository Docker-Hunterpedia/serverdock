package main

import (
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/forward/ports"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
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
		alert.Raise(refusalAlert(proto, port))
	}
	return ports.New(o)
}

// refusalAlert is quiet: anyone can cause it, forged UDP too, so it must not use up the
// messages of an hour that a failed backup needs.
func refusalAlert(proto string, port int) alerts.Alert {
	return alerts.Alert{Key: fmt.Sprintf("%s:%s:%d", alerts.KindPortRefusals, proto, port), Kind: alerts.KindPortRefusals, Event: true, Quiet: true,
		Title:  fmt.Sprintf("Many refused connections on %s port %d", proto, port),
		Detail: fmt.Sprintf("Public %s port %d refused many connections in a minute: from addresses that are not allowed, or too many at once. Open the port's activity to see them.", proto, port)}
}

// portAttention are the lines of Needs attention about public ports (plan 0043).
func portAttention(problems []deploy.PortProblem) []housekeeping.AttentionOut {
	out := []housekeeping.AttentionOut{}
	for _, p := range problems {
		a := housekeeping.AttentionOut{Code: "port_unconfirmed", Severity: "warning", Link: "/", Text: "A change of the public ports is not confirmed by the server. It is tried again."}
		if p.Port != 0 {
			of := ""
			if p.App != "" {
				of = " of " + p.App
			}
			a.Code, a.Text = "port_closed", fmt.Sprintf("Public %s port %d%s could not be opened: %s. Set it again to retry.", p.Proto, p.Port, of, p.Reason)
		}
		out = append(out, a)
	}
	return out
}

// portAlerts gives the routes their alerts. At a start no port is open, so an unconfirmed
// change of before the restart, which is only an open row now, is resolved.
func portAlerts(routes *deploy.Routes, engine *alerts.Engine) {
	routes.PortAlerts = engine
	engine.Resolve(deploy.PortUnconfirmedKey)
}
