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
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
)

// The refusal alert is quiet, and Needs attention names a port that could not be opened.
func TestPortAlertsAndAttention(t *testing.T) {
	if a := refusalAlert("udp", 5000); !a.Quiet {
		t.Error("the refusal alert is loud")
	}
	got := portAttention([]deploy.PortProblem{{Proto: "tcp", Port: 5000, App: "p/web", Reason: "address already in use"}, {Reason: "x"}})
	if len(got) != 2 || got[0].Severity != "warning" || !strings.Contains(got[0].Text, "tcp port 5000 of p/web") || got[1].Code != "port_unconfirmed" || got[0].DismissKey != "" {
		t.Errorf("%+v", got)
	}
	// Each line leads to the page where it can be put right.
	links := []string{}
	for _, a := range portAttention([]deploy.PortProblem{
		{Proto: "tcp", Port: 5000, App: "p/web"}, {Proto: "tcp", Port: 6000, App: "p/db", Database: true},
		{Proto: "tcp", Port: 6001, App: "p/db2", Database: true, Unchecked: true}, {Reason: "x"}, {Proto: "tcp", Port: 7000},
	}) {
		links = append(links, a.Code+" "+a.Link)
	}
	want := []string{"port_closed /services/p/web/settings#ports", "port_closed /databases/p/db#access",
		"database_unchecked /databases/p/db2#access", "port_unconfirmed /services", "port_closed /services"}
	if !slices.Equal(links, want) {
		t.Errorf("%q", links)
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

// The alert of an unconfirmed port does not stay open across a restart.
func TestAStartResolvesTheUnconfirmedPortAlert(t *testing.T) {
	g := newOffRig(t)
	e := &alerts.Engine{DB: g.m.st, Sender: noSender{}}
	t.Cleanup(e.Close)
	e.Raise(alerts.Alert{Key: deploy.PortUnconfirmedKey, Kind: alerts.KindPortUnconfirmed, Title: "A public port may still be open"})
	e.Wait()
	portAlerts(context.Background(), deploy.NewRoutes(g.m.st, nil, nil), e, nil)
	e.Wait()
	var open int
	if err := g.m.st.R.QueryRow(`SELECT count(*) FROM alerts WHERE key = ? AND resolved_at IS NULL`, deploy.PortUnconfirmedKey).Scan(&open); err != nil || open != 0 {
		t.Fatal(open, err)
	}
}

type noSender struct{}

func (noSender) Enabled(context.Context) ([]notify.Channel, error) { return nil, nil }

func (noSender) SendTo(context.Context, notify.Channel, notify.Message) error { return nil }

// The database CA is made at the first opening only; before that there is no certificate.
func TestTheDatabaseCAIsMadeAtTheFirstUse(t *testing.T) {
	get, cert := databaseCA(t.TempDir())
	if pem, err := cert(); err != nil || pem != nil {
		t.Fatal(pem, err)
	}
	a, err := get()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := get()
	if pem, err := cert(); err != nil || a != b || string(pem) != string(a.CertPEM()) || strings.Contains(string(pem), "PRIVATE KEY") {
		t.Fatal(err)
	}
}
