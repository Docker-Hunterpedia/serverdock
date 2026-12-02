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
				return cfg.ACME.spec(""), err // an unknown e-mail must not be sent as "none"
			}
			return cfg.ACME.spec(email.String), nil
		},
		Status:     client.CertStatus,
		KeepIPFlag: cfg.PanelKeepIP,
	}
}

// bootDomains is D4's boot order for the base config, before the agent starts the
// proxy: (1) the boot put pass, with the proxy's own function (the local agent runs
// in this process, so no session is needed yet); (2) the certificate-event callback,
// before the base load (earlier events wait in the agent's 64-entry buffer); (3) the
// restart budget over the names the base config would include; then the base part.
// Nothing here fails the boot: a problem is logged and the proxy starts with what it
// can.
func bootDomains(ctx context.Context, st *store.Store, acme acmeFlags, routes *deploy.Routes, ds *domainstore.Store, inv *actions.SystemInvoker, log *slog.Logger) (proxy.TLSPart, bool) {
	syncACMEDirectory(ctx, st, ds, acme, log)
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

// syncACMEDirectory remembers which CA the stored certificates came from. When the
// directory or the issuer flag differs from the last start's (a start before this check
// counts as Let's Encrypt production), what the database remembers as "a certificate was
// obtained" is not what the new CA would give, so it is forgotten and boot counts every
// name against the restart budget again (plan 0006 step 8).
func syncACMEDirectory(ctx context.Context, st *store.Store, ds *domainstore.Store, a acmeFlags, log *slog.Logger) {
	const key = "acme_ca_seen"
	cur := a.Directory + "|" + a.Issuer
	var seen sql.NullString
	if err := st.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&seen); err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Warn("the certificate authority of the last start could not be read", "err", err.Error())
		return
	}
	prev := "|"
	if seen.Valid {
		prev = seen.String
	}
	if prev != cur {
		if err := ds.ClearObtained(ctx); err != nil {
			log.Warn("the certificate authority changed but the obtained-certificate marks could not be cleared", "err", err.Error())
			return
		}
		log.Warn("the ACME directory or issuer changed since the last start: certificates are counted as not yet obtained from it")
	}
	if !seen.Valid || prev != cur {
		if _, err := st.W.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, cur); err != nil {
			log.Warn("the certificate authority could not be recorded", "err", err.Error())
		}
	}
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

// recordKeepIPFlag audits a change of --panel-keep-ip since the last start (plan 0006
// D14): the first start with the flag on, and the first start after it was removed,
// each write one audit row through the system invoker. A start that did not change it
// writes nothing. The last value is meta panel_keep_ip_flag_last.
func recordKeepIPFlag(ctx context.Context, st *store.Store, inv *actions.SystemInvoker, on bool, log *slog.Logger) {
	var last sql.NullString
	if err := st.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'panel_keep_ip_flag_last'`).Scan(&last); err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Warn("the --panel-keep-ip setting of the last start could not be read", "err", err.Error())
		return
	}
	was := last.String == "1"
	if was == on {
		return
	}
	raw, _ := json.Marshal(map[string]bool{"on": on})
	if _, err := inv.Invoke(ctx, "panel.record_keep_ip_flag", raw, actions.Options{}); err != nil {
		log.Warn("the --panel-keep-ip change could not be audited", "err", err.Error())
		return
	}
	if on {
		log.Warn("--panel-keep-ip is on: the panel keeps working on the IP address even when the panel domain is trusted")
	} else {
		log.Info("--panel-keep-ip is off again")
	}
}
