package main

import (
	"context"
	"net"
	"net/netip"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/forward/ports"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

// The refusal alert is quiet, and Needs attention names a port that could not be opened.
func TestPortAlertsAndAttention(t *testing.T) {
	if a := refusalAlert("udp", 5000); !a.Quiet {
		t.Error("the refusal alert is loud")
	}
	got := portAttention([]deploy.PortProblem{{Proto: "tcp", Port: 5000, Reason: "address already in use"}, {Reason: "x"}})
	if len(got) != 2 || got[0].Severity != "warning" || !strings.Contains(got[0].Text, "tcp port 5000") || got[1].Code != "port_unconfirmed" || got[0].DismissKey != "" {
		t.Errorf("%+v", got)
	}
}

// Port problems are lines of Needs attention for an admin, and for nobody else.
func TestPortProblemsAreInNeedsAttentionForAdmins(t *testing.T) {
	g := newOffRig(t)
	g.m.portProblems = func() []deploy.PortProblem { return []deploy.PortProblem{{Proto: "tcp", Port: 5000, Reason: "x"}} }
	for role, want := range map[actions.Role]bool{actions.RoleAdmin: true, actions.RoleMember: false} {
		out, err := g.m.status(context.Background(), actions.UserActor("1", role, actions.ScopeAdmin, time.Time{}))
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.ContainsFunc(out.Attention, func(a housekeeping.AttentionOut) bool { return a.Code == "port_closed" }); got != want {
			t.Error(role, got, out.Attention)
		}
	}
}

// The soft memory limit is higher by the forwarder's need only while a public port is open.
func TestAnOpenPortRaisesTheSoftMemoryLimit(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "")
	before := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(before) })
	debug.SetMemoryLimit(serverMemLimit)
	s := publicPorts(nil, ports.Options{})
	defer s.Close()
	free, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	list := []agentops.PortForward{{Proto: "tcp", Port: port, Service: 1, Target: "10.250.0.2:80", Public: true}}
	apply := func(want int64) {
		t.Helper()
		if _, err := s.Apply(list, nil, []netip.Prefix{netip.MustParsePrefix("10.250.0.0/16")}, false); err != nil {
			t.Fatal(err)
		}
		if got := debug.SetMemoryLimit(-1); got != want {
			t.Fatal(got, "want", want)
		}
	}
	apply(serverMemLimit + forwarderMemory)
	list = nil
	apply(serverMemLimit)
}
