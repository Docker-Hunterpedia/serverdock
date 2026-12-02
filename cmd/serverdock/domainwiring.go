package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The server's side of plan 0006 steps 6 and 7: the domain part of Routes, the boot
// order of D4 and the callback of the agent's certificate events.

// domainConfig is deploy.DomainConfig for the running server.
func domainConfig(st *store.Store, ds *domainstore.Store, client *agentops.Client, sched *jobs.Scheduler, cfg serverConfig) deploy.DomainConfig {
	return deploy.DomainConfig{
		Store: ds, Certs: client, Jobs: sched,
		PanelHosts: func() []string { return cfg.PanelHosts },
		ACME: func(ctx context.Context) (agentops.ACMESpec, error) {
			var email sql.NullString
			if err := st.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'acme_email'`).Scan(&email); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return agentops.ACMESpec{}, err // an unknown e-mail must not be sent as "none"
			}
			return agentops.ACMESpec{Email: email.String}, nil
		},
		Status: client.CertStatus,
	}
}

// bootDomains is D4's boot order for the base config, before the agent starts the
// proxy: (1) the boot put pass, with the proxy's own function (the local agent runs
// in this process, so no session is needed yet); (2) the certificate-event callback,
// before the base load (earlier events wait in the agent's 64-entry buffer); (3) the
// restart budget over the names the base config would include; then the base part.
// Nothing here fails the boot: a problem is logged and the proxy starts with what it
// can.
func bootDomains(ctx context.Context, routes *deploy.Routes, ds *domainstore.Store, inv *actions.SystemInvoker, log *slog.Logger) (proxy.TLSPart, bool) {
	rep, err := ds.BootPutPass(ctx, func(_ context.Context, host, chainPEM, keyPEM string) (string, error) {
		sum, err := proxy.PutCertificate(host, []byte(chainPEM), []byte(keyPEM))
		if errors.Is(err, proxy.ErrCertRefused) {
			return "", domainstore.ErrPutRefused
		}
		return sum, err
	})
	if err != nil {
		log.Warn("the uploaded certificates could not all be loaded at start", "err", err.Error())
	}
	if n := len(rep.KeyLost) + len(rep.Refused); n > 0 {
		log.Warn("some uploaded certificates are not served: see the domains list", "key_lost", len(rep.KeyLost), "refused", len(rep.Refused))
	}
	write := deploy.DomainEventWriter(func(ctx context.Context, name string, raw json.RawMessage) error {
		_, err := inv.Invoke(ctx, name, raw, actions.Options{})
		return err
	})
	proxy.SetEventWriter(func(ctx context.Context, e proxy.CertEvent) error {
		kind := "failed"
		if e.Kind == proxy.EventObtained {
			kind = "obtained"
		}
		return write(ctx, kind, e.Identifier, e.Renewal, e.At, e.Issuer, e.ProblemType, e.Detail)
	})
	if _, err := routes.BootBudget(ctx); err != nil {
		log.Warn("the certificate restart budget could not be recorded at start", "err", err.Error())
	}
	part, keep, err := routes.BootPart(ctx)
	if err != nil {
		log.Warn("the domains could not be read at start: the proxy starts with the panel alone", "err", err.Error())
		return proxy.TLSPart{}, false
	}
	return part, keep
}

// bootErrorer is what bootLoaded needs of the proxy applier.
type bootErrorer interface{ BootError() error }

// bootLoaded reports how Start went to the domain part (plan 0006 Revision 8, review
// fix 9): a clean boot seeds the applied set and the committed uploads from the base
// part; a fallback to the panel alone clears them and shows the fixed reason.
func bootLoaded(a bootErrorer, routes *deploy.Routes, log *slog.Logger) {
	berr := a.BootError()
	reason := ""
	if berr != nil {
		reason = proxy.ConfigReason(berr)
		log.Warn("the proxy started with the panel alone: the domain settings could not be loaded", "reason", reason)
	}
	routes.BootLoaded(berr, reason)
}

// wireDomainJobs gives the domain store the scheduler's jobs table, so a pause and its
// resume row (and the event that asks for a pause) are one commit (review fix 4).
func wireDomainJobs(ds *domainstore.Store, js *jobs.Store, sched *jobs.Scheduler) {
	ds.EnqueueSystem = func(ctx context.Context, tx *sql.Tx, kind string, at time.Time) error {
		_, _, err := jobs.EnqueueSystemTx(ctx, tx, kind, at, js.Now())
		return err
	}
	ds.Wake = sched.Notify
}

// runSystemJob runs one of the install-wide domain jobs as the system actor.
func runSystemJob(ctx context.Context, inv *actions.SystemInvoker, j jobs.Job) error {
	var name string
	switch j.Kind {
	case jobs.KindDomainsPause:
		name = "domains.pause_acme"
	case jobs.KindDomainsResume:
		name = "domains.resume_acme"
	default:
		return errors.New("not a system job")
	}
	_, err := inv.Invoke(ctx, name, json.RawMessage(`{}`), actions.Options{RequestID: jobs.RequestID(j.ID, j.Attempt)})
	return err
}
