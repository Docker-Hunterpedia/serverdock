package ports

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/portca"
)

// A port is reported open only when it is bound, a failed one is tried again on request,
// and OnOpen says when the first port opens and the last closes.
func TestApplyReportsWhatIsReallyOpen(t *testing.T) {
	var opened []bool
	s := New(Options{OnOpen: func(o bool) { opened = append(opened, o) }})
	defer s.Close()
	taken, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	port := taken.Addr().(*net.TCPAddr).Port
	list := []agentops.PortForward{{Proto: "tcp", Port: port, Service: 1, Target: "10.250.0.2:80", Allow: []string{"192.0.2.0/24"}}}
	targets := []netip.Prefix{netip.MustParsePrefix("10.250.0.0/16")}
	apply := func(retry bool, want string) {
		t.Helper()
		got, err := s.Apply(list, nil, targets, retry)
		if err != nil || len(got) != 1 || got[0].State != want {
			t.Fatal(got, err, "want", want)
		}
		if r := s.Read(); len(r) != 1 || r[0].State != want || r[0].Port != port {
			t.Fatal(r)
		}
	}
	apply(false, agentops.PortFailed)
	taken.Close()
	apply(false, agentops.PortFailed) // only asked for again
	apply(true, agentops.PortOpen)
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	list[0].Target = ""
	apply(false, agentops.PortWaiting)
	if c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
		c.Close()
		t.Error("a port without a target accepts")
	}
	if !slices.Equal(opened, []bool{true, false}) {
		t.Error(opened)
	}
}

// A certificate authority that cannot be read closes the database's port only, with the
// reason; the app's port opens.
func TestABrokenCAStopsOnlyTheDatabasePort(t *testing.T) {
	s := New(Options{CA: func() (*portca.CA, error) { return nil, errors.New("ca.pem is empty") }})
	t.Cleanup(s.Close)
	free := func() int {
		l, err := net.Listen("tcp", ":0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
	target := "10.250.0.2:5432"
	targets := []netip.Prefix{netip.MustParsePrefix("10.250.0.0/16")}
	got, err := s.Apply([]agentops.PortForward{
		{Proto: "tcp", Port: free(), Target: target, Allow: []string{"192.0.2.0/24"}, Mode: agentops.PortModePostgres, Names: []string{"db"},
			Verify: func(context.Context) error { return nil }},
		{Proto: "tcp", Port: free(), Target: target, Public: true},
	}, nil, targets, false)
	if err != nil || got[0].State != agentops.PortFailed || got[0].Error == "" || got[1].State != agentops.PortOpen {
		t.Fatal(got, err)
	}
}
