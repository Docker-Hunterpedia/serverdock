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
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type fakeNets struct {
	nets []dockerapi.NetworkSubnet
	err  error
}

func (f fakeNets) NetworkSubnets(context.Context) ([]dockerapi.NetworkSubnet, error) {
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
	docker := fakeNets{nets: []dockerapi.NetworkSubnet{{Name: "bridge", Subnets: []netip.Prefix{netip.MustParsePrefix("1.1.1.0/24")}}, {Name: "other", Subnets: []netip.Prefix{netip.MustParsePrefix("8.8.0.0/16")}}}}
	env, err := checkEnv(st, docker)(ctx)
	if err != nil || !env.Complete || len(env.Policy.Own) == 0 {
		t.Fatalf("%+v %v", env, err)
	}
	for _, a := range []string{"93.184.216.34", "64.233.160.130", "1.1.1.1", "8.8.8.8"} {
		if env.Policy.Check(netip.MustParseAddr(a)) == nil {
			t.Errorf("%s is dialable though a local network holds it", a)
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
		leaf, err := servedLeaf(listen)(context.Background(), "app.example.com")
		if err != nil || leaf == nil || leaf.Subject.String() == "" {
			t.Fatalf("%s: %v", listen, err)
		}
		if string(leaf.Raw) != string(srv.Certificate().Raw) {
			t.Errorf("%s: another certificate", listen)
		}
	}
	if _, err := servedLeaf("not an address")(context.Background(), "a.example.com"); err == nil {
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
