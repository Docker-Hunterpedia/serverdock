package agentops

import (
	"net/netip"
	"testing"
)

// PortsOnly is a rig for agentops_test, which can use the real forwarder: an app
// container of service 7 and a database port for it, its start checkable.
func PortsOnly(t *testing.T, fw Forwarder) (client *Client, db PortForward) {
	r, _ := portsRigOps(t, func(d *Deps) {
		d.Forwarder = fw
		d.addrs = func() ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("203.0.113.9")}, nil }
	})
	for _, c := range r.fd.containers {
		c.CapDrop, c.Started = []string{"NET_RAW"}, startedAt
	}
	c := r.fd.containers[0]
	return r.cl, PortForward{Proto: "tcp", Service: 7, Target: c.IP + ":5432", Allow: []string{"192.0.2.0/24"},
		Mode: PortModePostgres, Names: []string{"db.example.com"}, Container: c.ID, StartedAt: startedAt}
}
