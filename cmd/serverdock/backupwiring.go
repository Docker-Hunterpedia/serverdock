package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// backupDirs builds the folders a local backup target may be (plan 0042): the default one
// and those below a --backup-root, judged by the rules of bind roots. A bad root refuses
// the start, and so does one that contains a bind root or lies in one: a container could
// then reach the copies.
func backupDirs(cfg serverConfig, docker *dockerapi.Client, binds *policy.BindRules) (targets.Dirs, error) {
	d := targets.Dirs{Data: cfg.Data}
	if len(cfg.BackupRoots) == 0 {
		return d, nil
	}
	rules, err := policy.NewBindRules(bindConfigFor(cfg.BackupRoots, cfg.Data, cfg.DockerSocket, cfg.ControlSocket, cfg.DebugSocket, docker))
	if err != nil {
		return d, fmt.Errorf("--backup-root: %w", err)
	}
	for _, a := range rules.Roots() {
		for _, b := range binds.Roots() {
			if inside(a, b) || inside(b, a) {
				return d, fmt.Errorf("--backup-root %s and --bind-root %s must not contain each other", a, b)
			}
		}
	}
	d.Rules = rules
	return d, nil
}

func inside(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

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
