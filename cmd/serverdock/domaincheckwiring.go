package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"net"
	"net/netip"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The server's side of domains.check (plan 0006 step 9): what the check needs to know
// about this host, read just before each check.

// hostInterfacePrefixes is replaced by a test.
var hostInterfacePrefixes = policy.HostInterfacePrefixes

// networkLister is the part of the Docker client the check needs.
type networkLister interface {
	NetworkSubnetsAllFamilies(ctx context.Context) ([]dockerapi.NetworkSubnet, error)
}

// checkEnv reads this host's own addresses and every local network a probe must never
// enter: the app network (meta.app_subnet), the project networks and every Docker
// network. When Docker does not answer the view is incomplete and the check probes
// nothing (a local network could be missing); the host's own addresses are still known.
func checkEnv(st *store.Store, docker networkLister) func(ctx context.Context) (domaincheck.Env, error) {
	return func(ctx context.Context) (domaincheck.Env, error) {
		own, err := policy.HostInterfaceAddrs()
		if err != nil {
			return domaincheck.Env{}, err
		}
		env := domaincheck.Env{Policy: netpolicy.Policy{Own: own}, Complete: true}
		// The on-link network of every interface, public ones included.
		if pfx, err := hostInterfacePrefixes(); err != nil {
			env.Complete = false
		} else {
			env.Policy.Nets = append(env.Policy.Nets, pfx...)
		}
		add := func(s string) {
			if p, err := netip.ParsePrefix(s); err == nil {
				env.Policy.Nets = append(env.Policy.Nets, p.Masked())
			}
		}
		var app sql.NullString
		if err := st.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'app_subnet'`).Scan(&app); err != nil && !errors.Is(err, sql.ErrNoRows) {
			env.Complete = false
		}
		add(app.String)
		rs, err := st.R.QueryContext(ctx, `SELECT subnet FROM projects WHERE subnet IS NOT NULL`)
		if err != nil {
			env.Complete = false
		} else {
			for rs.Next() {
				var s string
				if rs.Scan(&s) == nil {
					add(s)
				}
			}
			if rs.Err() != nil {
				env.Complete = false
			}
			rs.Close()
		}
		if docker == nil {
			env.Complete = false
			return env, nil
		}
		nets, err := docker.NetworkSubnetsAllFamilies(ctx)
		if err != nil {
			env.Complete = false
			return env, nil
		}
		for _, n := range nets {
			env.Policy.Nets = append(env.Policy.Nets, n.Subnets...)
			env.Policy.Nets = append(env.Policy.Nets, n.Subnets6...)
		}
		return env, nil
	}
}

// servedLeaf is the local handshake of the "what this server serves" check: it connects
// to this process's own HTTPS listener with the name as SNI and returns the leaf. Nothing
// is sent after the handshake, and the certificate is not verified: the point is to see
// which certificate is presented, not to trust it.
func servedLeaf(httpsListen func() string) func(ctx context.Context, name string) (*x509.Certificate, error) {
	return func(ctx context.Context, name string) (*x509.Certificate, error) {
		host, port, err := net.SplitHostPort(httpsListen())
		if err != nil {
			return nil, err
		}
		if a, err := netip.ParseAddr(host); host == "" || err == nil && a.IsUnspecified() {
			host = "127.0.0.1"
		}
		d := net.Dialer{Timeout: 2 * time.Second}
		raw, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		if err != nil {
			return nil, err
		}
		defer raw.Close()
		conn := tls.Client(raw, &tls.Config{ServerName: name, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}) //nolint:gosec // we look at the certificate, we do not trust it
		defer conn.Close()
		if err := conn.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		certs := conn.ConnectionState().PeerCertificates
		if len(certs) == 0 {
			return nil, errors.New("no certificate")
		}
		return certs[0], nil
	}
}

// domainChecker builds the checker of domains.check. The CAA pre-check is for Let's
// Encrypt only: a custom directory or the internal issuer skips it.
func domainChecker(cfg serverConfig, st *store.Store, docker networkLister) *domaincheck.Checker {
	c := &domaincheck.Checker{
		Resolver:    domaincheck.SystemResolver{},
		Env:         checkEnv(st, docker),
		ProbeAnswer: proxy.ProbeAnswer,
		Served:      servedLeaf(cfg.httpsAddr),
	}
	if cfg.ACME.Directory == "" && cfg.ACME.Issuer == "" {
		c.CAIssuer = "letsencrypt.org"
	}
	return c
}
