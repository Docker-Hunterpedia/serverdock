package agentops_test

import (
	"context"
	"net"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/forward/ports"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/portca"
)

// free is a port nothing listens on.
func free(t *testing.T) int {
	t.Helper()
	for {
		l, err := net.Listen("tcp", ":0")
		if err != nil {
			t.Fatal(err)
		}
		p := l.Addr().(*net.TCPAddr).Port
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		if p >= 1024 {
			return p
		}
	}
}

// With the real forwarder, which refuses a database target it cannot verify: while a
// database is open, another port can still be closed, lose its target or be narrowed,
// and so can the database's own list of addresses.
func TestPortsCloseAndNarrowWhileADatabaseIsOpen(t *testing.T) {
	ca, err := portca.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(db, app agentops.PortForward) []agentops.PortForward{
		"the app port is removed": func(db, _ agentops.PortForward) []agentops.PortForward { return []agentops.PortForward{db} },
		"the app port loses its target": func(db, app agentops.PortForward) []agentops.PortForward {
			app.Target = ""
			return []agentops.PortForward{db, app}
		},
		"the app port is narrowed": func(db, app agentops.PortForward) []agentops.PortForward {
			app.Public, app.Allow = false, []string{"198.51.100.1/32"}
			return []agentops.PortForward{db, app}
		},
		"the database is narrowed": func(db, app agentops.PortForward) []agentops.PortForward {
			db.Allow = []string{"192.0.2.7/32"}
			return []agentops.PortForward{db, app}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fw := ports.New(ports.Options{CA: func() (*portca.CA, error) { return ca, nil }})
			t.Cleanup(fw.Close)
			c, db := agentops.PortsOnly(t, fw)
			db.Port = free(t)
			app := agentops.PortForward{Proto: "tcp", Port: free(t), Service: 7, Target: db.Target, Public: true}
			states := func(list ...agentops.PortForward) (out []string) {
				t.Helper()
				got, err := c.PortsApply(context.Background(), list, false)
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range got {
					out = append(out, s.State)
				}
				return out
			}
			if got := states(db, app); !slices.Equal(got, []string{agentops.PortOpen, agentops.PortOpen}) {
				t.Fatal(got)
			}
			next := change(db, app)
			got := states(next...)
			for i, x := range next {
				want := agentops.PortOpen
				if x.Target == "" {
					want = agentops.PortWaiting
				}
				if got[i] != want {
					t.Error(x.Port, got[i], "want", want)
				}
			}
			for _, p := range fw.Read() {
				if !slices.ContainsFunc(next, func(x agentops.PortForward) bool { return x.Port == p.Port }) {
					t.Error("still there:", p.Port)
				}
			}
		})
	}
}
