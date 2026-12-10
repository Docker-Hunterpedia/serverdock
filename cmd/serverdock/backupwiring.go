package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// s3Dialer is the outbound-URL rule for S3 targets (plan 0002 rule 10, plan 0008
// D11): every dial is judged on the address actually being dialed (so DNS rebinding
// and redirects cannot get around it). Without allow_private the address must be
// public and not this host's own nor a network it reaches (the same view as
// domains.check, read just before each dial). With allow_private (a LAN MinIO, set by
// an admin and audited) a private address is allowed, but loopback, link-local
// (cloud metadata included), unspecified and multicast never are.
func s3Dialer(st *store.Store, docker networkLister) func(allowPrivate bool) stream.DialFunc {
	env := checkEnv(st, docker)
	return func(allowPrivate bool) stream.DialFunc {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			var control func(network, address string, c syscall.RawConn) error
			if allowPrivate {
				control = privateControl
			} else {
				e, err := env(ctx)
				if err != nil {
					return nil, errors.New("this host's addresses cannot be read, so the S3 endpoint cannot be checked")
				}
				control = e.Policy.Control
			}
			d := &net.Dialer{Timeout: 15 * time.Second, Control: control}
			return d.DialContext(ctx, network, addr)
		}
	}
}

// privateControl allows any unicast address except loopback, link-local and the
// unspecified address.
func privateControl(network, address string, _ syscall.RawConn) error {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return netpolicy.ErrNotPublic
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return netpolicy.ErrNotPublic
	}
	a := netpolicy.Normalise(ap.Addr())
	if a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast() || a.IsUnspecified() || a.IsInterfaceLocalMulticast() {
		return netpolicy.ErrNotPublic
	}
	return nil
}
