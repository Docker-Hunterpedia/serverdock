package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type fakeNets struct {
	nets []dockerapi.NetworkSubnet
	err  error
}

func (f fakeNets) NetworkSubnetsAllFamilies(context.Context) ([]dockerapi.NetworkSubnet, error) {
	return f.nets, f.err
}

// checkEnv reads the app network, the project networks and every Docker network just
// before a check, and says so when Docker did not answer (the check then probes nothing).
func TestCheckEnvReadsEveryLocalNetwork(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, newData(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, q := range []string{
		`INSERT INTO meta(key, value) VALUES ('app_subnet', '93.184.216.0/24')`,
		`INSERT INTO projects(id, name, created_at, subnet) VALUES (1, 'p', 'x', '64.233.160.128/25')`,
		`INSERT INTO projects(id, name, created_at) VALUES (2, 'q', 'x')`,
	} {
		if _, err := st.W.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	docker := fakeNets{nets: []dockerapi.NetworkSubnet{{Name: "bridge", Subnets: []netip.Prefix{netip.MustParsePrefix("1.1.1.0/24")}}, {Name: "other", Subnets: []netip.Prefix{netip.MustParsePrefix("8.8.0.0/16")}},
		{Name: "v6", Subnets6: []netip.Prefix{netip.MustParsePrefix("2a00:1450:4001::/48")}}}}
	env, err := checkEnv(st, docker)(ctx)
	if err != nil || !env.Complete || len(env.Policy.Own) == 0 {
		t.Fatalf("%+v %v", env, err)
	}
	for _, a := range []string{"93.184.216.34", "64.233.160.130", "1.1.1.1", "8.8.8.8", "2a00:1450:4001::7"} {
		if env.Policy.Check(netip.MustParseAddr(a)) == nil {
			t.Errorf("%s is dialable though a local network holds it", a)
		}
	}
	if env.Policy.Check(netip.MustParseAddr("2a00:1450:4002::7")) != nil {
		t.Error("an IPv6 address outside every local network is refused")
	}
	// Every interface's on-link network is refused too, public ones included.
	pfx, err := policy.HostInterfacePrefixes()
	if err != nil || len(pfx) == 0 {
		t.Fatalf("%v %v", pfx, err)
	}
	for _, p := range pfx {
		if !p.Addr().IsLoopback() && env.Policy.Check(p.Addr()) == nil {
			t.Errorf("the host's own network %s is dialable", p)
		}
	}
	if env.Policy.Check(netip.MustParseAddr("64.233.160.5")) != nil || env.Policy.Check(netip.MustParseAddr("9.9.9.9")) != nil {
		t.Error("an address outside every local network is refused")
	}
	// Docker does not answer: the view is incomplete, the host's own addresses are still there.
	env, err = checkEnv(st, fakeNets{err: errors.New("no docker")})(ctx)
	if err != nil || env.Complete || len(env.Policy.Own) == 0 {
		t.Errorf("%+v %v", env, err)
	}
	if env, _ = checkEnv(st, nil)(ctx); env.Complete {
		t.Error("no Docker client counted as a complete view")
	}
}

// The "what this server serves" handshake shows the certificate presented for a name,
// without trusting it.
func TestServedLeafReturnsThePresentedCertificate(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.StartTLS()
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	for _, listen := range []string{":" + port, "0.0.0.0:" + port, "127.0.0.1:" + port} {
		leaf, err := servedLeaf(func() string { return listen })(context.Background(), "app.example.com")
		if err != nil || leaf == nil || leaf.Subject.String() == "" {
			t.Fatalf("%s: %v", listen, err)
		}
		if string(leaf.Raw) != string(srv.Certificate().Raw) {
			t.Errorf("%s: another certificate", listen)
		}
	}
	if _, err := servedLeaf(func() string { return "not an address" })(context.Background(), "a.example.com"); err == nil {
		t.Error("a bad listen address")
	}
}

func TestDomainCheckerSkipsCAAForACustomDirectory(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, newData(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if c := domainChecker(serverConfig{HTTPSListen: ":443"}, st, nil); c.CAIssuer != "letsencrypt.org" || c.ProbeAnswer == nil || c.Resolver == nil || c.Served == nil || c.Env == nil {
		t.Errorf("%+v", c)
	}
	for _, a := range []acmeFlags{{Directory: "https://ca.example/dir"}, {Issuer: "internal"}} {
		if c := domainChecker(serverConfig{HTTPSListen: ":443", ACME: a}, st, nil); c.CAIssuer != "" {
			t.Errorf("%+v checks CAA", a)
		}
	}
}

// The on-link network of an interface is refused whole, public ones included: a neighbour
// in the same public /24 is not an address to send a request to.
func TestCheckEnvRefusesTheOnLinkNetworkOfEveryInterface(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, newData(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	old := hostInterfacePrefixes
	hostInterfacePrefixes = func() ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("1.1.1.0/24"), netip.MustParsePrefix("2a00:1450:4001::/64")}, nil
	}
	defer func() { hostInterfacePrefixes = old }()
	env, err := checkEnv(st, fakeNets{})(ctx)
	if err != nil || !env.Complete {
		t.Fatalf("%+v %v", env, err)
	}
	for _, a := range []string{"1.1.1.9", "2a00:1450:4001::99"} {
		if env.Policy.Check(netip.MustParseAddr(a)) == nil {
			t.Errorf("%s, a neighbour on an interface's network, is dialable", a)
		}
	}
	if env.Policy.Check(netip.MustParseAddr("1.1.2.9")) != nil {
		t.Error("an address outside it is refused")
	}
	hostInterfacePrefixes = func() ([]netip.Prefix, error) { return nil, errors.New("no interfaces") }
	if env, _ = checkEnv(st, fakeNets{})(ctx); env.Complete {
		t.Error("an unreadable interface list counted as a complete view")
	}
}
