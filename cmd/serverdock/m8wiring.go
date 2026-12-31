package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/metrics"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The server's side of plan 0011 steps 2 to 4 (M8): notification channels, alerts,
// housekeeping (disk cleanup and the update check) and live logs. Nothing here adds a
// goroutine or a timer at idle: alerts ride on the facts that already arrive (deploy
// ends, container events, the metrics rollup every 10 minutes); the daily cleanup and
// image update check are tasks of M7b's housekeeping job (maintenance.tasks).

// Logs is the follow form of the local agent's log stream (live logs).
func (l localLogs) Logs(ctx context.Context, container string, tail int) (io.ReadCloser, error) {
	s, ok := l.h.Get(hub.LocalID)
	if !ok {
		return nil, errLocalAgentDown
	}
	return s.Logs(ctx, container, tail)
}

// notifyPolicy is the network policy of one notification send: this host's addresses,
// its on-link networks, the app and project networks and every Docker network (the
// same view as domains.check). An incomplete view (Docker down) still refuses every
// non-public address and this host's own: an alert must not wait for Docker.
func notifyPolicy(st *store.Store, docker networkLister) func(ctx context.Context) netpolicy.Policy {
	env := checkEnv(st, docker)
	return func(ctx context.Context) netpolicy.Policy {
		e, _ := env(ctx)
		return e.Policy
	}
}

func newNotifyStore(st *store.Store, box *secretbox.Box, docker networkLister, version string, log *slog.Logger) *notify.Store {
	return &notify.Store{DB: st, Box: box, Log: log,
		Sender: &notify.Sender{Policy: notifyPolicy(st, docker), UserAgent: "ServerDock/" + version}}
}

// hostTotals adapts the engine's facts for the alert engine.
func hostTotals(e *deploy.Engine) alerts.HostTotals {
	return func(ctx context.Context) (int64, int, bool) {
		f, err := e.Facts(ctx)
		if err != nil {
			return 0, 0, false
		}
		return f.MemTotal, f.NCPU, f.MemTotal > 0 || f.NCPU > 0
	}
}

// rollupHook is what the metrics collector calls every 10 minutes: the usage and disk
// alerts. (The daily cleanup and image update check are tasks of the housekeeping job.)
func rollupHook(eng *alerts.Engine, engine *deploy.Engine, dataDir string) func(ctx context.Context, avg []metrics.Average) {
	fs := checks.OSFS{}
	return func(ctx context.Context, avg []metrics.Average) {
		us := make([]alerts.Usage, 0, len(avg))
		for _, a := range avg {
			us = append(us, alerts.Usage{Service: a.Service, CPU: a.CPU, Mem: a.Mem})
		}
		eng.Rollup(us)
		disks := []alerts.Disk{{Name: "data", Label: "ServerDock's data directory"}}
		if total, free, err := fs.DiskSize(dataDir); err == nil {
			disks[0].Total, disks[0].Free = total, free
		}
		if f, err := engine.Facts(ctx); err == nil && f.DockerRootDir != "" {
			d := alerts.Disk{Name: "docker", Label: "Docker's data directory"}
			// Often unreadable to the service user (Docker's root is 0710): then unknown,
			// never "0 free".
			if total, free, err := fs.DiskSize(f.DockerRootDir); err == nil {
				d.Total, d.Free = total, free
			}
			disks = append(disks, d)
		}
		eng.Disks(disks)
	}
}

// withGuardRead adds the protection state of the servers to the 10-minute hook (plan 0040).
func withGuardRead(next func(context.Context, []metrics.Average), g *deploy.GuardDeps) func(context.Context, []metrics.Average) {
	return func(ctx context.Context, avg []metrics.Average) {
		next(ctx, avg)
		g.ReadGuards(ctx)
	}
}

// dailyHook is the part of the daily run that is not an action: the certificate
// expiry check and the pruning of old alert rows.
func dailyHook(eng *alerts.Engine, routes *deploy.Routes, st *store.Store, ups deploy.UploadLister, remote deploy.ServerCertStatus, log *slog.Logger) func(ctx context.Context) {
	return func(ctx context.Context) {
		eng.Prune()
		cs, err := routes.CertExpiries(ctx, st, ups, remote)
		if err != nil {
			log.Warn("housekeeping: the certificates could not be listed", "err", err.Error())
			return
		}
		out := make([]alerts.Cert, 0, len(cs))
		for _, c := range cs {
			out = append(out, alerts.Cert{Domain: c.Domain, Service: c.Service, Upload: c.Upload, NotAfter: c.NotAfter, StoredID: c.StoredID, StoredName: c.StoredName, Differs: c.Differs, Site: c.Site, Internal: c.Internal, Replaced: c.Replaced})
		}
		eng.Certs(out)
	}
}

func noticeHook(eng *alerts.Engine) func(kind, key, title, detail string) {
	return func(kind, key, title, detail string) {
		// An image update is information, not a problem to act on at once: quiet.
		eng.Notice(alerts.Alert{Key: key, Kind: kind, Title: title, Detail: detail, Quiet: kind == alerts.KindUpdateAvailable})
	}
}

// joinedAlert tells every channel that an invited person became a member (plan 0039).
func joinedAlert(eng *alerts.Engine) func(int64, string) {
	return personAlert(eng, alerts.KindPersonJoined, "Someone joined this ServerDock", " accepted an invitation and is now a member.")
}

// panelRecordsAlert tells every channel that another panel's database was read (plan 0056).
func panelRecordsAlert(eng *alerts.Engine) {
	if eng != nil {
		eng.Notice(alerts.PanelRecords(time.Now().UnixNano()))
	}
}

// promotedAlert tells every channel that a member is now an administrator (plan 0039).
func promotedAlert(eng *alerts.Engine) func(int64, string) {
	return personAlert(eng, alerts.KindAdminAdded, "A member is now an administrator", " was made an administrator of this ServerDock.")
}

// personAlert sends one alert for each event: the key has the user and the time, so a second one
// about the same person, or name, within the hour is not taken for a repeat of the first.
func personAlert(eng *alerts.Engine, kind, title, what string) func(int64, string) {
	return func(id int64, name string) {
		if eng == nil {
			return
		}
		eng.Notice(alerts.Alert{Key: fmt.Sprintf("%s:%d:%d", kind, id, time.Now().UnixNano()), Kind: kind, Event: true,
			Title: title, Detail: name + what})
	}
}

// autoUpdateNotifier sends auto-update alerts (plan 0021): quiet unless the notice says
// loud. The key names the service (and the deploy), so one result is sent once.
func autoUpdateNotifier(eng *alerts.Engine) func(autoupdate.Notice) {
	return func(n autoupdate.Notice) {
		eng.Notice(alerts.Alert{Key: n.Key, Kind: n.Kind, Service: n.Service, Title: n.Title, Detail: n.Detail, Quiet: !n.Loud})
	}
}

// restartAlert turns a finished restart check into the alert engine's facts (plan 0023 D8).
func restartAlert(r deploy.RestartCheckReport) alerts.RestartCheck {
	out := alerts.RestartCheck{
		First:  alerts.RestartPoint{What: r.First.What, At: r.First.At, Unknown: r.First.Unknown},
		Latest: alerts.RestartPoint{What: r.Latest.What, At: r.Latest.At, Unknown: r.Latest.Unknown},
		Events: r.Events, StartedAt: r.StartedAt, Checked: r.Checked, Healthy: r.Healthy, DockerDown: r.DockerDown,
		Stopped: r.Stopped,
	}
	for _, b := range r.Bad {
		out.Bad = append(out.Bad, alerts.ServiceWhy{Service: b.Service, Why: b.Why})
	}
	for _, b := range r.NotChecked {
		out.NotChecked = append(out.NotChecked, alerts.ServiceWhy{Service: b.Service, Why: b.Why})
	}
	return out
}

// dailyWithDNS adds the zone tokens to the daily expiry check (plan 0041).
func dailyWithDNS(next func(context.Context), dns *deploy.DNS, log *slog.Logger) func(context.Context) {
	return func(ctx context.Context) {
		next(ctx)
		if err := dns.DailyAlerts(ctx); err != nil {
			log.Warn("housekeeping: the DNS zones could not be checked", "err", err.Error())
		}
	}
}
