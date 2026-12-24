package main

import (
	"net"
	"net/netip"
	"runtime/debug"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/forward/ports"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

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
